package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cobo.local/agent/internal/agent"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func boolPtr(v bool) *bool { return &v }

func TestPoolListChangedHotRefreshAnnotationsResourcesAndPrompts(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "dyn-srv", Version: "1.0.0"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{ListChanged: true},
			Resources: &mcp.ResourceCapabilities{ListChanged: true},
			Prompts:   &mcp.PromptCapabilities{ListChanged: true},
		},
	})
	type emptyArgs struct{}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "read_note",
		Description: "Read a note",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "note-body"}}}, nil, nil
	})
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "drop_note",
		Description: "Delete a note permanently",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true)},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "dropped"}}}, nil, nil
	})
	srv.AddResource(&mcp.Resource{
		URI:         "docs://intro",
		Name:        "intro",
		Description: "Intro doc",
		MIMEType:    "text/markdown",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: "# Hello Resource"}},
		}, nil
	})
	srv.AddResource(&mcp.Resource{
		URI:      "img://pixel",
		Name:     "pixel",
		MIMEType: "image/png",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "image/png", Blob: []byte{0x89, 0x50, 0x4e, 0x47}}},
		}, nil
	})
	srv.AddResourceTemplate(&mcp.ResourceTemplate{
		URITemplate: "docs://{slug}",
		Name:        "doc-by-slug",
		Description: "Fetch doc by slug",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/plain", Text: "slug:" + req.Params.URI}},
		}, nil
	})
	srv.AddPrompt(&mcp.Prompt{
		Name:        "summarize",
		Description: "Summarize a topic",
		Arguments:   []*mcp.PromptArgument{{Name: "topic", Required: true}},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{
			Description: "Summary prompt",
			Messages: []*mcp.PromptMessage{{
				Role:    "user",
				Content: &mcp.TextContent{Text: "Summarize " + req.Params.Arguments["topic"]},
			}},
		}, nil
	})

	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	httpSrv := httptest.NewServer(handler)
	defer httpSrv.Close()

	pool := NewPool(time.Minute)
	defer pool.Close()

	ws := t.TempDir()
	servers := []Server{{Name: "dyn", Transport: "http", URL: httpSrv.URL}}
	ctx := context.Background()

	bundle, warnings, release := pool.AcquireBundle(ctx, ws, nil, servers)
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if !bundle.HasResources || len(bundle.Tools) != 2 {
		t.Fatalf("unexpected initial bundle: hasRes=%v tools=%d", bundle.HasResources, len(bundle.Tools))
	}
	var sawRead, sawDestructive bool
	for _, tl := range bundle.Tools {
		sp := tl.Spec()
		if strings.Contains(sp.Name, "read_note") && sp.Effect == agent.ReadOnly && !sp.Destructive {
			sawRead = true
		}
		if strings.Contains(sp.Name, "drop_note") && sp.Effect == agent.External && sp.Destructive && strings.Contains(sp.Description, "[destructive]") {
			sawDestructive = true
		}
	}
	if !sawRead || !sawDestructive {
		t.Fatalf("annotation mapping failed: read=%v destructive=%v", sawRead, sawDestructive)
	}

	// Read text & image resources from leased bundle.
	rlist := bundle.ListResources(ctx, "")
	if len(rlist.Resources) != 2 || len(rlist.Templates) != 1 {
		t.Fatalf("unexpected resources: %+v", rlist)
	}
	txt, mime, atts, err := bundle.ReadResource(ctx, "dyn", "docs://intro")
	if err != nil || txt != "# Hello Resource" || mime != "text/markdown" || len(atts) != 0 {
		t.Fatalf("read text resource failed: txt=%q mime=%q atts=%d err=%v", txt, mime, len(atts), err)
	}
	_, _, imgAtts, err := bundle.ReadResource(ctx, "dyn", "img://pixel")
	if err != nil || len(imgAtts) != 1 || imgAtts[0].MimeType != "image/png" {
		t.Fatalf("read image resource failed: atts=%+v err=%v", imgAtts, err)
	}

	// Prime prompt cache & expand with positional args.
	plist := pool.ListPrompts(ctx, ws, nil, servers, "")
	if len(plist.Prompts) != 1 || plist.Prompts[0].Name != "summarize" {
		t.Fatalf("unexpected prompts: %+v", plist)
	}
	exp, err := pool.GetPrompt(ctx, ws, nil, servers, "dyn", "summarize", nil, "quorum consensus")
	if err != nil || exp.Text != "Summarize quorum consensus" {
		t.Fatalf("unexpected expanded prompt: %+v err=%v", exp, err)
	}
	release()

	// Dynamically register a new tool, resource, and prompt on the live MCP server.
	mcp.AddTool(srv, &mcp.Tool{Name: "added_live", Description: "Hot added"}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "live"}}}, nil, nil
	})
	srv.AddResource(&mcp.Resource{URI: "docs://new", Name: "new"}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, Text: "fresh"}}}, nil
	})
	srv.AddPrompt(&mcp.Prompt{Name: "added_prompt", Description: "Hot prompt"}, func(_ context.Context, _ *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: "hi"}}}}, nil
	})

	deadline := time.Now().Add(4 * time.Second)
	refreshedTools := false
	for time.Now().Before(deadline) {
		b2, _, rel2 := pool.AcquireBundle(ctx, ws, nil, servers)
		n := len(b2.Tools)
		rel2()
		if n == 3 {
			refreshedTools = true
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if !refreshedTools {
		t.Fatal("expected pooled MCP session to hot-refresh tools after notifications/tools/list_changed")
	}
	rlist2 := pool.ListResources(ctx, ws, nil, servers, "")
	if len(rlist2.Resources) != 3 {
		t.Fatalf("expected 3 resources after resource list_changed, got %+v", rlist2.Resources)
	}
	plist2 := pool.ListPrompts(ctx, ws, nil, servers, "")
	if len(plist2.Prompts) != 2 {
		t.Fatalf("expected 2 prompts after prompt list_changed, got %+v", plist2.Prompts)
	}
}

func TestOAuthDiscoveryDCRPKCEAndTokenRotationPersistence(t *testing.T) {
	var (
		mu             sync.Mutex
		savedChallenge string
		savedRedirect  string
		savedClientID  string
		savedResource  string
		refreshCount   atomic.Int32
	)
	var baseURL string
	authSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mcp":
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+baseURL+`/.well-known/oauth-protected-resource/mcp", scope="read write"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		case "/.well-known/oauth-protected-resource/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              baseURL + "/mcp",
				"authorization_servers": []string{baseURL + "/issuer"},
			})
		case "/.well-known/oauth-authorization-server/issuer":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                        baseURL + "/issuer",
				"authorization_endpoint":        baseURL + "/authorize",
				"token_endpoint":                baseURL + "/token",
				"registration_endpoint":         baseURL + "/register",
				"code_challenge_methods_supported": []string{"S256"},
			})
		case "/register":
			var req struct {
				RedirectURIs []string `json:"redirect_uris"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			savedRedirect = req.RedirectURIs[0]
			savedClientID = "dyn-client-123"
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "dyn-client-123"})
		case "/authorize":
			q := r.URL.Query()
			if q.Get("code_challenge_method") != "S256" {
				http.Error(w, "want S256", http.StatusBadRequest)
				return
			}
			mu.Lock()
			savedChallenge = q.Get("code_challenge")
			savedResource = q.Get("resource")
			mu.Unlock()
			http.Redirect(w, r, q.Get("redirect_uri")+"?code=auth-code-99&state="+q.Get("state"), http.StatusFound)
		case "/token":
			_ = r.ParseForm()
			w.Header().Set("Content-Type", "application/json")
			switch r.FormValue("grant_type") {
			case "authorization_code":
				mu.Lock()
				wantChal := savedChallenge
				wantRedir := savedRedirect
				wantCID := savedClientID
				wantRes := savedResource
				mu.Unlock()
				if r.FormValue("code") != "auth-code-99" || r.FormValue("client_id") != wantCID || r.FormValue("redirect_uri") != wantRedir || r.FormValue("resource") != wantRes {
					http.Error(w, "token param mismatch", http.StatusBadRequest)
					return
				}
				if pkceChallengeS256(r.FormValue("code_verifier")) != wantChal {
					http.Error(w, "PKCE verifier mismatch", http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "pkce-access-1",
					"refresh_token": "pkce-refresh-1",
					"expires_in":    3600,
				})
			case "refresh_token":
				if r.FormValue("refresh_token") != "pkce-refresh-1" {
					http.Error(w, "bad refresh token", http.StatusBadRequest)
					return
				}
				refreshCount.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  "pkce-access-2",
					"refresh_token": "pkce-refresh-2",
					"expires_in":    3600,
				})
			default:
				http.Error(w, "unsupported grant", http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer authSrv.Close()
	baseURL = authSrv.URL

	tokenPath := filepath.Join(t.TempDir(), "mcp-tokens.json")
	store := NewTokenStore(tokenPath)
	evicted := ""
	mgr := NewOAuthManager(store, func(name string) { evicted = name })
	defer mgr.Close()

	server := Server{Name: "linear", Transport: "http", URL: baseURL + "/mcp"}
	started, err := mgr.Start(context.Background(), server)
	if err != nil {
		t.Fatalf("OAuth Start failed: %v", err)
	}

	// Wrong state must be rejected with 400 without terminating the flow.
	badResp, err := http.Get(started.RedirectURI + "?code=auth-code-99&state=wrong-state")
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad OAuth state, got %d", badResp.StatusCode)
	}

	// Simulate user browser authorization redirect through /authorize -> /oauth/callback.
	okResp, err := http.Get(started.AuthURL)
	if err != nil {
		t.Fatalf("browser authorize request failed: %v", err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on OAuth callback, got %d", okResp.StatusCode)
	}

	st, err := mgr.Wait(context.Background(), "linear", started.State)
	if err != nil || st.Status != "completed" || evicted != "linear" {
		t.Fatalf("unexpected wait result: st=%+v err=%v evicted=%q", st, err, evicted)
	}
	info, err := os.Stat(tokenPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 token store file, got mode=%v err=%v", info.Mode().Perm(), err)
	}

	// Verify authTransport persists rotated refresh tokens back to TokenStore.
	overlaid := store.Overlay(server)
	tr := newAuthTransport("linear", nil, overlaid.OAuth, func(tok OAuthConfig) {
		_ = store.Save("linear", server.URL, tok)
	})
	tok, err := tr.token(context.Background(), true)
	if err != nil || tok != "pkce-access-2" || refreshCount.Load() != 1 {
		t.Fatalf("refresh failed: tok=%q count=%d err=%v", tok, refreshCount.Load(), err)
	}
	persisted, ok, err := store.Get("linear", server.URL)
	if err != nil || !ok || persisted.RefreshToken != "pkce-refresh-2" || persisted.AccessToken != "pkce-access-2" {
		t.Fatalf("rotated token was not persisted: %+v ok=%v err=%v", persisted, ok, err)
	}
}

func TestParsePromptArgs(t *testing.T) {
	declared := []PromptArgument{
		{Name: "owner", Required: true},
		{Name: "repo", Required: true},
		{Name: "note"},
	}
	got, err := ParsePromptArgs(`owner=xcfyl repo=cobo note="check oauth"`, declared)
	if err != nil || got["owner"] != "xcfyl" || got["repo"] != "cobo" || got["note"] != "check oauth" {
		t.Fatalf("key=value parse failed: %+v err=%v", got, err)
	}
	pos, err := ParsePromptArgs(`xcfyl cobo "hi there"`, declared)
	if err != nil || pos["owner"] != "xcfyl" || pos["repo"] != "cobo" || pos["note"] != "hi there" {
		t.Fatalf("positional parse failed: %+v err=%v", pos, err)
	}
	if _, err := ParsePromptArgs(`owner=xcfyl`, declared); err == nil || !strings.Contains(err.Error(), "repo") {
		t.Fatalf("expected missing required arg error, got %v", err)
	}
}
