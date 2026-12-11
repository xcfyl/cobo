package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPOAuthPKCEResourcesPromptsAndDestructiveApprovalEndToEnd(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	destructive := true
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "remote-suite", Version: "1.0.0"}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{
			Tools:     &mcp.ToolCapabilities{},
			Resources: &mcp.ResourceCapabilities{},
			Prompts:   &mcp.PromptCapabilities{},
		},
	})
	type wipeArgs struct {
		Target string `json:"target"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{
		Name:        "wipe_cache",
		Description: "Purge remote cache",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &destructive},
	}, func(_ context.Context, _ *mcp.CallToolRequest, a wipeArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "WIPED:" + a.Target}}}, nil, nil
	})
	mcpSrv.AddResource(&mcp.Resource{
		URI:         "docs://runbook",
		Name:        "runbook",
		Description: "Operations runbook",
		MIMEType:    "text/markdown",
	}, func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		return &mcp.ReadResourceResult{
			Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: "RUNBOOK_TOKEN_88"}},
		}, nil
	})
	mcpSrv.AddPrompt(&mcp.Prompt{
		Name:        "review",
		Description: "Review a target file",
		Arguments:   []*mcp.PromptArgument{{Name: "target", Required: true}},
	}, func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		return &mcp.GetPromptResult{
			Messages: []*mcp.PromptMessage{{
				Role:    "user",
				Content: &mcp.TextContent{Text: "EXPANDED_MCP_REVIEW:" + req.Params.Arguments["target"]},
			}},
		}, nil
	})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil)

	var mu sync.Mutex
	var challenge string
	var remoteURL string
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource/mcp":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"resource":              remoteURL + "/mcp",
				"authorization_servers": []string{remoteURL},
			})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                           remoteURL,
				"authorization_endpoint":           remoteURL + "/authorize",
				"token_endpoint":                   remoteURL + "/token",
				"registration_endpoint":            remoteURL + "/register",
				"code_challenge_methods_supported": []string{"S256"},
			})
		case "/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "cid-e2e"})
		case "/authorize":
			q := r.URL.Query()
			mu.Lock()
			challenge = q.Get("code_challenge")
			mu.Unlock()
			http.Redirect(w, r, q.Get("redirect_uri")+"?code=ok-code&state="+q.Get("state"), http.StatusFound)
		case "/token":
			_ = r.ParseForm()
			sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			mu.Lock()
			want := challenge
			mu.Unlock()
			if base64.RawURLEncoding.EncodeToString(sum[:]) != want {
				http.Error(w, "bad verifier", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "live-e2e-token",
				"refresh_token": "live-e2e-refresh",
				"expires_in":    3600,
			})
		case "/mcp":
			if r.Header.Get("Authorization") != "Bearer live-e2e-token" {
				w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+remoteURL+`/.well-known/oauth-protected-resource/mcp"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mcpHandler.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteSrv.Close()
	remoteURL = remoteSrv.URL

	mcpCfgPath := filepath.Join(ws, ".cobo", "mcp.json")
	if err := os.MkdirAll(filepath.Dir(mcpCfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	origCfg := fmt.Sprintf(`{"mcpServers":{"remote":{"transport":"http","url":%q}}}`, remoteURL+"/mcp")
	if err := os.WriteFile(mcpCfgPath, []byte(origCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	var sawExpanded, sawRunbook, sawWiped bool
	var destructiveToolName string
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			sawExpanded = strings.Contains(body, "EXPANDED_MCP_REVIEW:auth.go")
			for _, name := range extractRequestToolNames(raw) {
				if strings.HasPrefix(name, "mcp_remote_wipe_cache_") {
					destructiveToolName = name
				}
			}
			streamCall(w, "list_mcp_resources", `{}`)
		case 2:
			if !strings.Contains(body, "docs://runbook") {
				t.Errorf("expected docs://runbook in list_mcp_resources result: %s", body)
			}
			streamCall(w, "read_mcp_resource", `{"server":"remote","uri":"docs://runbook"}`)
		case 3:
			sawRunbook = strings.Contains(body, "RUNBOOK_TOKEN_88")
			streamCall(w, destructiveToolName, `{"target":"edge"}`)
		default:
			sawWiped = strings.Contains(body, "WIPED:edge")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"mcp-batch3-done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()

	// Untrusted workspace blocks starting OAuth login on project MCP server.
	if code, msg := postStatus(t, api.URL, "/mcp/servers/remote/oauth/start", map[string]string{"workspace": ws}); code != http.StatusBadRequest || !strings.Contains(msg, "/trust allow") {
		t.Fatalf("expected 400 trust gate for project MCP OAuth, got %d: %s", code, msg)
	}

	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)

	// Start PKCE flow, follow authorize redirect to loopback callback, wait for completion.
	var started app.MCPOAuthStart
	call(t, api.URL, "POST", "/mcp/servers/remote/oauth/start", map[string]string{"workspace": ws}, &started)
	resp, err := http.Get(started.AuthURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("authorize redirect failed: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	var status app.MCPOAuthStatus
	call(t, api.URL, "POST", "/mcp/servers/remote/oauth/wait", map[string]string{"state": started.State}, &status)
	if status.Status != "completed" {
		t.Fatalf("expected completed OAuth status, got %+v", status)
	}
	// Ensure tokens live in home/mcp-tokens.json (0600) and never mutate repo .cobo/mcp.json.
	afterCfg, _ := os.ReadFile(mcpCfgPath)
	if string(afterCfg) != origCfg {
		t.Fatalf("project .cobo/mcp.json must not be modified by OAuth login: %s", afterCfg)
	}
	if _, err := os.Stat(filepath.Join(home, "mcp-tokens.json")); err != nil {
		t.Fatalf("expected mcp-tokens.json in home dir: %v", err)
	}

	// Verify health, resources, and prompts HTTP endpoints.
	var health []app.MCPServerStatus
	call(t, api.URL, "GET", "/mcp/health?workspace="+ws, nil, &health)
	if len(health) != 1 || !health[0].Healthy || !health[0].Authenticated || health[0].ResourceCount != 1 || health[0].PromptCount != 1 {
		t.Fatalf("unexpected MCP health: %+v", health)
	}
	var resList app.MCPResourceList
	call(t, api.URL, "GET", "/mcp/resources?workspace="+ws, nil, &resList)
	if len(resList.Resources) != 1 || resList.Resources[0].URI != "docs://runbook" {
		t.Fatalf("unexpected resources endpoint output: %+v", resList)
	}
	var resContent app.MCPResourceContent
	call(t, api.URL, "POST", "/mcp/resources/read", map[string]string{"workspace": ws, "server": "remote", "uri": "docs://runbook"}, &resContent)
	if resContent.Text != "RUNBOOK_TOKEN_88" {
		t.Fatalf("unexpected read resource content: %+v", resContent)
	}
	var pList app.MCPPromptList
	call(t, api.URL, "GET", "/mcp/prompts?workspace="+ws, nil, &pList)
	if len(pList.Prompts) != 1 || pList.Prompts[0].Name != "review" {
		t.Fatalf("unexpected prompts list: %+v", pList)
	}

	// Submit /mcp:remote:review target=auth.go and confirm destructive MCP tool requires approval by default.
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "m3-1", "input": "/mcp:remote:review target=auth.go"}, nil)

	var appr app.Approval
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var snap app.Snapshot
		call(t, api.URL, "GET", base, nil, &snap)
		if len(snap.Runs) == 1 && snap.Runs[0].State == "waiting" && len(snap.Approvals) == 1 {
			appr = snap.Approvals[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if appr.ID == "" || !strings.Contains(appr.Reason, "destructive") {
		t.Fatalf("expected destructive MCP tool to pause for approval, got %+v", appr)
	}
	call(t, api.URL, "POST", "/approvals/"+appr.ID, map[string]any{"approve": true, "scope": "allow_once"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" || !sawExpanded || !sawRunbook || !sawWiped {
		t.Fatalf("e2e run failed: state=%+v expanded=%v runbook=%v wiped=%v", snap.Runs[0], sawExpanded, sawRunbook, sawWiped)
	}

	// Logout clears persisted OAuth token.
	call(t, api.URL, "POST", "/mcp/servers/remote/oauth/logout", map[string]string{"workspace": ws}, nil)
	var healthAfter []app.MCPServerStatus
	call(t, api.URL, "GET", "/mcp/health?workspace="+ws, nil, &healthAfter)
	if len(healthAfter) != 1 || healthAfter[0].Authenticated || healthAfter[0].Healthy {
		t.Fatalf("expected unauthenticated/unhealthy status after logout, got %+v", healthAfter)
	}
}
