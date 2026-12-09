package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cobo.local/agent/internal/adapters/mcpclient"
	"cobo.local/agent/internal/app"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestHelperStdioMCPServer acts as a real stdio MCP subprocess when invoked
// with COBO_HELPER_STDIO_MCP=1 by TestM5UnifiedLocalStdioHTTPMCPAndExtensionWithPolicyAndHooks.
func TestHelperStdioMCPServer(t *testing.T) {
	if os.Getenv("COBO_HELPER_STDIO_MCP") != "1" {
		return
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "local-stdio-helper", Version: "1.0.0"}, nil)
	type args struct {
		Text string `json:"text"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "stdio_echo",
		Description: "Echo input over stdio MCP",
	}, func(_ context.Context, _ *mcp.CallToolRequest, a args) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "stdio:" + a.Text}},
		}, nil, nil
	})
	if err := srv.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		s, d := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.IsDir() {
			copyDir(t, s, d)
			continue
		}
		data, err := os.ReadFile(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(d, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestM5UnifiedLocalStdioHTTPMCPAndExtensionWithPolicyAndHooks verifies M5 acceptance #1:
// One Run simultaneously invokes:
//   - a local workspace tool (read_file)
//   - a stdio MCP server tool (global config)
//   - a Streamable HTTP MCP server tool (project .cobo/mcp.json + OAuth refresh + approval policy)
//   - a custom extension tool (examples/extensions/local-notes)
//   - a guardrail-blocked edit (.env blocked by examples/extensions/guardrails beforeToolCall)
//
// All sharing unified tool logging, approval pause/resume, afterToolCall audit, and onRunFinish hooks.
func TestM5UnifiedLocalStdioHTTPMCPAndExtensionWithPolicyAndHooks(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "app.go"), []byte("package app\nconst Version = \"m5\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("API_KEY=secret\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Install the 3 real example extensions into <ws>/.cobo/extensions/
	examplesRoot := filepath.Join("..", "..", "examples", "extensions")
	for _, name := range []string{"local-notes", "daily-digest", "guardrails"} {
		copyDir(t, filepath.Join(examplesRoot, name), filepath.Join(ws, ".cobo", "extensions", name))
	}
	legacyNotes := filepath.Join(ws, ".cobo", "notes.md")
	legacyNote := "unified runtime legacy note\n"
	if err := os.WriteFile(legacyNotes, []byte(legacyNote), 0600); err != nil {
		t.Fatal(err)
	}

	// Start mock OAuth token endpoint + Streamable HTTP MCP server.
	var oauthCalls atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := oauthCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		tok := "v1-expired"
		if n > 1 {
			tok = "v2-valid"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": tok, "expires_in": 3600})
	}))
	defer oauthSrv.Close()

	httpMCP := mcp.NewServer(&mcp.Implementation{Name: "remote-http", Version: "1.0.0"}, nil)
	type pingArgs struct {
		Tag string `json:"tag"`
	}
	mcp.AddTool(httpMCP, &mcp.Tool{
		Name:        "http_ping",
		Description: "Ping over Streamable HTTP MCP",
	}, func(_ context.Context, _ *mcp.CallToolRequest, a pingArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "http:" + a.Tag}},
		}, nil, nil
	})
	httpMCPHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return httpMCP }, nil)
	remoteMCPServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer v2-valid" {
			http.Error(w, "expired", http.StatusUnauthorized)
			return
		}
		httpMCPHandler.ServeHTTP(w, r)
	}))
	defer remoteMCPServer.Close()

	// Write project-level .cobo/mcp.json with the remote Streamable HTTP MCP server.
	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0755); err != nil {
		t.Fatal(err)
	}
	projMCP, _ := json.Marshal(map[string]any{
		"mcpServers": map[string]any{
			"remote-http": map[string]any{
				"transport": "http",
				"url":       remoteMCPServer.URL,
				"oauth": map[string]any{
					"tokenUrl": oauthSrv.URL,
					"clientId": "cobo-test",
				},
			},
		},
	})
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "mcp.json"), projMCP, 0644); err != nil {
		t.Fatal(err)
	}

	stdioToolName := mcpclient.QualifiedToolName("local-stdio", "stdio_echo")
	httpToolName := mcpclient.QualifiedToolName("remote-http", "http_ping")

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			// Verify all 4 tool sources are advertised to the model.
			for _, want := range []string{"read_file", stdioToolName, httpToolName, "ext_local-notes_append_note", "ext_local-notes_search_notes"} {
				if !strings.Contains(body, want) {
					t.Errorf("model tool specs missing %q", want)
				}
			}
			// Issue 1) local read_file, 2) stdio MCP, 3) HTTP MCP (needs approval!), 4) extension write, 5) .env edit (denied by guardrail hook).
			calls := []map[string]any{
				{"index": 0, "id": "c1", "type": "function", "function": map[string]any{"name": "read_file", "arguments": `{"path":"app.go"}`}},
				{"index": 1, "id": "c2", "type": "function", "function": map[string]any{"name": stdioToolName, "arguments": `{"text":"from-stdio"}`}},
				{"index": 2, "id": "c3", "type": "function", "function": map[string]any{"name": httpToolName, "arguments": `{"tag":"from-http"}`}},
				{"index": 3, "id": "c4", "type": "function", "function": map[string]any{"name": "ext_local-notes_append_note", "arguments": `{"title":"M5","body":"unified runtime works"}`}},
				{"index": 4, "id": "c5", "type": "function", "function": map[string]any{"name": "edit_file", "arguments": `{"path":".env","old":"secret","new":"leaked"}`}},
			}
			chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": calls}, "finish_reason": "tool_calls"}}})
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
		case 2:
			for _, want := range []string{`Version = \"m5\"`, "stdio:from-stdio", "http:from-http", "Appended note", "Guardrails blocked editing sensitive file"} {
				if !strings.Contains(body, want) {
					t.Errorf("turn 2 missing expected tool result %q in body:\n%s", want, body)
				}
			}
			streamCall(w, "ext_local-notes_search_notes", `{"query":"unified runtime"}`)
		case 3:
			for _, want := range []string{"unified runtime works", strings.TrimSpace(legacyNote)} {
				if !strings.Contains(body, want) {
					t.Errorf("search_notes did not find %q: %s", want, body)
				}
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"all four tool sources verified\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected turn %d", turn.Load())
		}
	}))
	defer cloud.Close()

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()

	// Explicitly trust workspace so project .cobo/mcp.json and .cobo/extensions are permitted.
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)

	// Configure global stdio MCP server via PUT /v1/mcp/servers.
	call(t, api.URL, "PUT", "/mcp/servers", map[string]any{
		"servers": []app.MCPServer{{
			Name:      "local-stdio",
			Transport: "stdio",
			Command:   os.Args[0],
			Args:      []string{"-test.run=^TestHelperStdioMCPServer$"},
			Env:       map[string]string{"COBO_HELPER_STDIO_MCP": "1"},
		}},
	}, nil)

	// Require approval specifically for the remote-http MCP server via mcp:<server> rule!
	call(t, api.URL, "PUT", "/tools/policy", app.ToolPolicy{
		RequireApproval: []string{"mcp:remote-http"},
	}, nil)

	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)

	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": ws, "profileId": profile.ID}, &sess)
	base := "/sessions/" + sess.ID

	// Check /v1/mcp/health merges global stdio + project HTTP and reports both healthy.
	var health []app.MCPServerStatus
	call(t, api.URL, "GET", "/mcp/health?session="+sess.ID, nil, &health)
	if len(health) != 2 || !health[0].Healthy || !health[1].Healthy {
		t.Fatalf("expected both stdio and http MCP servers healthy, got %+v", health)
	}

	// Check /v1/mcp/servers/{name}/toggle disables and re-enables cleanly.
	var toggled app.MCPServer
	call(t, api.URL, "POST", "/mcp/servers/local-stdio/toggle", map[string]bool{"enabled": false}, &toggled)
	if toggled.Enabled == nil || *toggled.Enabled {
		t.Fatalf("expected local-stdio disabled, got %+v", toggled)
	}
	call(t, api.URL, "POST", "/mcp/servers/local-stdio/toggle", map[string]bool{"enabled": true}, &toggled)

	// Check /v1/extensions lists all 3 installed example extensions.
	var exts []app.ExtensionInfo
	call(t, api.URL, "GET", "/extensions?session="+sess.ID, nil, &exts)
	if len(exts) != 3 {
		t.Fatalf("expected 3 extensions, got %+v", exts)
	}

	// Submit unified Run -> must pause on mcp:remote-http approval!
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "m5-1", "input": "run unified tools"}, nil)

	var waitingSnap app.Snapshot
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		call(t, api.URL, "GET", base, nil, &waitingSnap)
		if len(waitingSnap.Runs) > 0 && waitingSnap.Runs[0].State == "waiting" {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(waitingSnap.Runs) == 0 || waitingSnap.Runs[0].State != "waiting" || len(waitingSnap.Approvals) != 1 {
		t.Fatalf("expected run waiting for MCP approval, got runs=%+v approvals=%+v", waitingSnap.Runs, waitingSnap.Approvals)
	}
	appr := waitingSnap.Approvals[0]
	if appr.SuggestedRule != "mcp:remote-http:http_ping" {
		t.Fatalf("unexpected MCP suggestedRule = %q", appr.SuggestedRule)
	}

	// Approve the HTTP MCP tool call and wait for completion.
	call(t, api.URL, "POST", "/approvals/"+appr.ID, app.ApprovalAnswer{
		Approve: true,
		Scope:   "allow_session",
		Rule:    appr.SuggestedRule,
	}, nil)

	finalSnap := wait(t, api.URL, base)
	if finalSnap.Runs[0].State != "completed" {
		t.Fatalf("run did not complete: %+v", finalSnap.Runs[0])
	}
	if len(finalSnap.Tools) != 6 {
		t.Fatalf("expected 6 unified tool records, got %d: %+v", len(finalSnap.Tools), finalSnap.Tools)
	}
	if finalSnap.Tools[4].State != "denied" {
		t.Fatalf("expected .env edit (tool 4) denied by guardrails hook, got %+v", finalSnap.Tools[4])
	}
	// Verify .env was NOT modified.
	envData, _ := os.ReadFile(filepath.Join(ws, ".env"))
	if string(envData) != "API_KEY=secret\n" {
		t.Fatalf(".env was unexpectedly modified: %q", envData)
	}
	if body, err := os.ReadFile(legacyNotes); err != nil || string(body) != legacyNote {
		t.Fatalf("legacy notes changed: %q, %v", body, err)
	}
	// Verify afterToolCall audit log & onRunFinish digest hook fired!
	auditRaw, err := os.ReadFile(filepath.Join(ws, ".cobo-data", "tool-audit.jsonl"))
	if err != nil {
		t.Fatalf("guardrails afterToolCall audit log missing: %v", err)
	}
	auditText := string(auditRaw)
	for _, tool := range []string{"read_file", stdioToolName, httpToolName, "ext_local-notes_append_note", "ext_local-notes_search_notes"} {
		if !strings.Contains(auditText, tool) {
			t.Fatalf("tool-audit.jsonl missing %q:\n%s", tool, auditText)
		}
	}
	// Wait briefly for onRunFinish hook (runs right after finalizeRun).
	digestPath := filepath.Join(ws, ".cobo-data", "run-digest.jsonl")
	var digestRaw []byte
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		digestRaw, err = os.ReadFile(digestPath)
		if err == nil && strings.Contains(string(digestRaw), `"state":"completed"`) {
			break
		}
	}
	if !strings.Contains(string(digestRaw), `"state":"completed"`) {
		t.Fatalf("daily-digest onRunFinish log missing completed entry: %q (%v)", digestRaw, err)
	}
}
