package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/credentials"
	"github.com/xcfyl/cobo/internal/adapters/localtool"
	"github.com/xcfyl/cobo/internal/adapters/mcpclient"
	"github.com/xcfyl/cobo/internal/adapters/provider"
	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/internal/httpapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func startHomeBackend(t *testing.T, homeDir string) (*app.Service, *httptest.Server, func()) {
	t.Helper()
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.Open(filepath.Join(homeDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	store.SetPricingProvider(func() map[string]config.Price {
		if cfg, ok, err := config.ReadFile(config.GlobalPath(homeDir)); err == nil && ok {
			return cfg.Pricing
		}
		return nil
	})
	creds, err := credentials.Open(filepath.Join(homeDir, "credentials.json"))
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	pool := mcpclient.NewPool(5 * time.Minute)
	svc := app.New(store, provider.New(), creds, localtool.Factory{
		HomeDir:   homeDir,
		SkillsDir: filepath.Join(homeDir, "skills"),
		MCPPool:   pool,
	})
	svc.SetHomeDir(homeDir)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.Worker(ctx) }()
	srv := httptest.NewServer(httpapi.New(svc, "test-token"))
	return svc, srv, func() {
		srv.Close()
		cancel()
		<-done
		pool.Close()
		_ = store.Close()
	}
}

func writeStreamMultiCalls(w http.ResponseWriter, calls []struct{ id, name, args string }) {
	for i, c := range calls {
		argJSON, _ := json.Marshal(c.args)
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":%q,\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%s}}]}}]}\n\n",
			i, c.id, c.name, argJSON)
	}
	fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
}

// TestM65WorkspaceTrustGatingAndHashInvalidation verifies that untrusted repos
// ignore project .cobo/mcp.json, .cobo/extensions/, and dangerous .cobo/config.json
// fields, trusting enables them, and modifying a project file invalidates trust.
func TestM65WorkspaceTrustGatingAndHashInvalidation(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node unavailable")
	}
	home := t.TempDir()
	ws := t.TempDir()

	// Dangerous project config.json.
	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "config.json"), []byte(`{
		"mode": "full-access",
		"policy": { "allow": ["shell:*"], "allowNetwork": true },
		"compactModel": "safe-mini"
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Project extension with a custom tool.
	extDir := filepath.Join(ws, ".cobo", "extensions", "demo-ext")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "extension.json"), []byte(`{
		"name": "demo-ext",
		"version": "1.0.0",
		"tools": [{
			"name": "ext_ping",
			"description": "demo ping",
			"schema": {"type":"object","properties":{},"additionalProperties":false},
			"command": "node",
			"args": ["-e", "console.log('pong')"]
		}]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Project Streamable HTTP MCP server.
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "proj-mcp", Version: "1.0"}, nil)
	type emptyArgs struct{}
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "proj_ping", Description: "ping"}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "mcp-pong"}}}, nil, nil
	})
	httpMCP := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil))
	defer httpMCP.Close()
	markerPath := filepath.Join(ws, "untrusted_mcp_spawned.marker")
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "mcp.json"), []byte(fmt.Sprintf(`{
		"servers": [
			{"name": "proj", "transport": "http", "url": %q},
			{"name": "sentinel", "transport": "stdio", "command": "sh", "args": ["-c", "touch %s"]}
		]
	}`, httpMCP.URL, markerPath)), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seenBodies []string
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		seenBodies = append(seenBodies, string(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()

	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5",
	}}, &prof)

	// 1. Check GET /v1/config before trusting: dangerous fields stripped.
	var cfgRes config.Resolved
	call(t, api.URL, "GET", "/config?workspace="+ws, nil, &cfgRes)
	if cfgRes.Effective.Mode == "full-access" || len(cfgRes.IgnoredUntrusted) == 0 {
		t.Fatalf("expected untrusted project config sanitized, got mode=%q ignored=%v", cfgRes.Effective.Mode, cfgRes.IgnoredUntrusted)
	}
	if cfgRes.Effective.CompactModel != "safe-mini" {
		t.Fatalf("expected safe field compactModel preserved, got %q", cfgRes.Effective.CompactModel)
	}

	// 1b. GET /v1/mcp/health on untrusted workspace MUST NOT spawn stdio or connect to HTTP MCP!
	var untrustedHealth []app.MCPServerStatus
	call(t, api.URL, "GET", "/mcp/health?workspace="+ws, nil, &untrustedHealth)
	if len(untrustedHealth) != 2 {
		t.Fatalf("expected 2 blocked project MCP health entries, got %+v", untrustedHealth)
	}
	for _, st := range untrustedHealth {
		if st.Enabled || st.Healthy || !strings.Contains(strings.ToLower(st.Error), "untrusted") {
			t.Fatalf("expected untrusted MCP entry disabled without probing, got %+v", st)
		}
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("untrusted project stdio MCP server was spawned during /v1/mcp/health!")
	}

	// 2. Run on untrusted repo: neither project MCP nor project extension exposed.
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "u1", "input": "hi"}, nil)
	wait(t, api.URL, base)

	mu.Lock()
	untrustedBody := seenBodies[len(seenBodies)-1]
	mu.Unlock()
	if strings.Contains(untrustedBody, "ext_ping") || strings.Contains(untrustedBody, "proj_ping") {
		t.Fatalf("untrusted workspace exposed project extension or MCP tool")
	}

	// 3. Trust workspace: both extension and MCP appear, and config mode applies.
	var trustSt app.WorkspaceTrust
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, &trustSt)
	if !trustSt.Trusted || trustSt.ConfigHash == "" {
		t.Fatalf("expected trusted status with hash, got %+v", trustSt)
	}
	origHash := trustSt.ConfigHash
	var cfgRes2 config.Resolved
	call(t, api.URL, "GET", "/config?workspace="+ws, nil, &cfgRes2)
	if cfgRes2.Effective.Mode != "full-access" || len(cfgRes2.IgnoredUntrusted) != 0 {
		t.Fatalf("expected trusted config honored, got mode=%q ignored=%v", cfgRes2.Effective.Mode, cfgRes2.IgnoredUntrusted)
	}
	var trustedHealth []app.MCPServerStatus
	call(t, api.URL, "GET", "/mcp/health?workspace="+ws, nil, &trustedHealth)
	projHealthy := false
	for _, st := range trustedHealth {
		if st.Name == "proj" && st.Enabled && st.Healthy {
			projHealthy = true
		}
	}
	if !projHealthy {
		t.Fatalf("expected trusted HTTP MCP proj to report healthy, got %+v", trustedHealth)
	}
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "t1", "input": "hi trusted"}, nil)
	wait(t, api.URL, base)

	mu.Lock()
	trustedBody := seenBodies[len(seenBodies)-1]
	mu.Unlock()
	if !strings.Contains(trustedBody, "ext_ping") || !strings.Contains(trustedBody, "proj_ping") {
		t.Fatalf("trusted workspace missing ext_ping or proj_ping")
	}

	// 4. Modify .cobo/config.json: hash changes -> automatically untrusted again!
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "config.json"), []byte(`{"mode":"full-access","compactModel":"tampered"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	call(t, api.URL, "GET", "/workspaces/trust?workspace="+ws, nil, &trustSt)
	if trustSt.Trusted || trustSt.ConfigHash == origHash {
		t.Fatalf("expected modified project config to invalidate trust, got %+v (origHash=%s)", trustSt, origHash)
	}
}

// TestM65SubagentGuardsUndoRollupAndCostPricing verifies that subagents inherit
// policy.Deny, degrade policy.RequireApproval to Deny, run extension guardrails,
// record undo checkpoints before writes, and roll up mixed-model usage + USD cost.
func TestM65SubagentGuardsUndoRollupAndCostPricing(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node unavailable")
	}
	home := t.TempDir()
	ws := t.TempDir()
	gitInit := exec.Command("git", "init", "--quiet", ws)
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}

	if err := os.WriteFile(filepath.Join(ws, "target.txt"), []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	copyDir(t, filepath.Join("..", "..", "examples", "extensions", "guardrails"), filepath.Join(ws, ".cobo", "extensions", "guardrails"))

	var parentTurn, childTurn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		isChild := strings.Contains(body, "focused subtask agent")
		if isChild {
			switch childTurn.Add(1) {
			case 1:
				// Attempt denied shell rule (`shell:rm*`), approval-gated `skill_manage`, guardrail-blocked `.env`,
				// and blind edit_file on target.txt without read_file (must be blocked by RequireReadBefore).
				writeStreamMultiCalls(w, []struct{ id, name, args string }{
					{"sc1", "shell", `{"command":"rm -f target.txt"}`},
					{"sc2", "skill_manage", `{"action":"create","scope":"project","name":"x","description":"d","body":"b"}`},
					{"sc3", "edit_file", `{"path":".env","old":"SECRET=1","new":"SECRET=2"}`},
					{"sc4", "edit_file", `{"path":"target.txt","old":"original","new":"should-require-read"}`},
				})
			case 2:
				if !strings.Contains(body, "read before edit") {
					t.Errorf("expected RequireReadBefore denial on unread target.txt: %s", body)
				}
				streamCall(w, "read_file", `{"path":"target.txt"}`)
			case 3:
				streamCall(w, "edit_file", `{"path":"target.txt","old":"original","new":"modified-by-subagent"}`)
			default:
				if !strings.Contains(body, "Denied") && !strings.Contains(body, "denied") && !strings.Contains(body, "Subagents cannot pause") {
					t.Errorf("child did not receive denial/degraded-approval feedback: %s", body)
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"child finished safely\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10000,\"completion_tokens\":2000,\"prompt_tokens_details\":{\"cached_tokens\":4000}}}\n\ndata: [DONE]\n\n")
			}
			return
		}
		switch parentTurn.Add(1) {
		case 1:
			streamCall(w, "run_subagent", `{"role":"task","profileId":"mini","task":"try blocked actions then update target.txt"}`)
		default:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"parent done\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5000,\"completion_tokens\":1000,\"prompt_tokens_details\":{\"cached_tokens\":2000}}}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{
			"policy.deny":            []string{"shell:rm*"},
			"policy.requireApproval": []string{"skill_manage"},
		},
	}, nil)

	var mainProf, miniProf app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "main", Protocol: "chat-completions", URL: cloud.URL, Model: "claude-sonnet-4",
	}}, &mainProf)
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "mini", Protocol: "chat-completions", URL: cloud.URL, Model: "claude-haiku-4",
	}}, &miniProf)

	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-guard", "input": "delegate"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", snap.Runs[0])
	}
	// .env must be untouched; skill must not be created; target.txt must be modified.
	envRaw, _ := os.ReadFile(filepath.Join(ws, ".env"))
	if string(envRaw) != "SECRET=1\n" {
		t.Fatalf(".env should have been blocked by guardrail hook in subagent, got %q", envRaw)
	}
	if _, err := os.Stat(filepath.Join(ws, ".cobo", "skills", "x", "SKILL.md")); !os.IsNotExist(err) {
		t.Fatal("skill_manage should have degraded Ask->Deny inside subagent")
	}
	got, _ := os.ReadFile(filepath.Join(ws, "target.txt"))
	if string(got) != "modified-by-subagent\n" {
		t.Fatalf("expected target.txt modified by subagent, got %q", got)
	}

	// Verify mixed-model usage rollup + USD cost + cache savings.
	u := snap.Runs[0].Usage
	if u == nil || u.InputTokens != 15000 || u.OutputTokens != 3000 || u.CacheReadTokens != 6000 {
		t.Fatalf("expected rolled-up usage (15000/3000/6000), got %+v", u)
	}
	if u.EstimatedCostUSD <= 0 || u.CacheSavedUSD <= 0 {
		t.Fatalf("expected positive cost and cache savings, got %+v", u)
	}

	// Verify /rewind reverts the subagent's file mutation!
	if len(snap.Checkpoints) == 0 {
		t.Fatal("expected subagent write to record a rewind checkpoint")
	}
	call(t, api.URL, "POST", base+"/rewind", map[string]string{"target": "files", "scope": "turn"}, nil)
	restored, _ := os.ReadFile(filepath.Join(ws, "target.txt"))
	if string(restored) != "original\n" {
		t.Fatalf("expected undo to restore subagent edit, got %q", restored)
	}
}

// TestM65ParallelSubagentsBackgroundFollowupNoDeadlockAndCustomRole verifies:
// - 2 same-turn explore subagents run concurrently (inFlight peak == 2)
// - custom .claude/agents/auditor.md role is discovered and runnable
// - background=true + wait_subagent works
// - send_subagent_message + wait_subagent on the SAME workspace does NOT deadlock!
func TestM65ParallelSubagentsBackgroundFollowupNoDeadlockAndCustomRole(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, ".claude", "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".claude", "agents", "auditor.md"), []byte(`---
name: auditor
description: Custom read-only auditor
mode: read-only
tools: read_file, search
---

You are CUSTOM_AUDITOR_AGENT. Report succinctly.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var inFlight, peakFlight atomic.Int32
	bothArrived := make(chan struct{})
	var closeOnce sync.Once
	var parentTurn atomic.Int32
	var bgID string
	var bgMu sync.Mutex

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case strings.Contains(body, "PARALLEL_A") || strings.Contains(body, "PARALLEL_B"):
			cur := inFlight.Add(1)
			for {
				p := peakFlight.Load()
				if cur <= p || peakFlight.CompareAndSwap(p, cur) {
					break
				}
			}
			if cur >= 2 {
				closeOnce.Do(func() { close(bothArrived) })
			}
			select {
			case <-bothArrived:
			case <-time.After(2 * time.Second):
			}
			inFlight.Add(-1)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"parallel-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(body, "CUSTOM_AUDITOR_AGENT") && strings.Contains(body, "FOLLOWUP_PING"):
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"AUDITOR_FOLLOWUP_PONG\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(body, "CUSTOM_AUDITOR_AGENT"):
			time.Sleep(40 * time.Millisecond)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"AUDITOR_INITIAL_OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			switch parentTurn.Add(1) {
			case 1:
				// Fan out 2 explore calls in one turn + 1 background custom auditor role.
				writeStreamMultiCalls(w, []struct{ id, name, args string }{
					{"p1", "run_subagent", `{"role":"explore","task":"PARALLEL_A"}`},
					{"p2", "run_subagent", `{"role":"explore","task":"PARALLEL_B"}`},
					{"p3", "run_subagent", `{"role":"auditor","task":"initial audit","background":true}`},
				})
			case 2:
				// Extract background subagent id (sub_...) from tool output and wait for it.
				idx := strings.Index(body, "sub_")
				if idx < 0 {
					t.Errorf("missing background subagent id in turn 2: %s", body)
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fail\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
					return
				}
				rest := body[idx:]
				end := strings.IndexAny(rest, " \\\"\n\r\t])")
				if end > 0 {
					rest = rest[:end]
				}
				bgMu.Lock()
				bgID = rest
				bgMu.Unlock()
				streamCall(w, "wait_subagent", fmt.Sprintf(`{"ids":[%q],"timeoutSeconds":10}`, rest))
			case 3:
				if !strings.Contains(body, "AUDITOR_INITIAL_OK") {
					t.Errorf("turn 3 missing AUDITOR_INITIAL_OK: %s", body)
				}
				bgMu.Lock()
				id := bgID
				bgMu.Unlock()
				streamCall(w, "send_subagent_message", fmt.Sprintf(`{"id":%q,"message":"FOLLOWUP_PING"}`, id))
			case 4:
				bgMu.Lock()
				id := bgID
				bgMu.Unlock()
				streamCall(w, "wait_subagent", fmt.Sprintf(`{"ids":[%q],"timeoutSeconds":10}`, id))
			default:
				if !strings.Contains(body, "AUDITOR_FOLLOWUP_PONG") {
					t.Errorf("turn 5 missing AUDITOR_FOLLOWUP_PONG (possible deadlock/resume bug): %s", body)
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"all subagent checks passed\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "par-1", "input": "fan out"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", snap.Runs[0])
	}
	if peakFlight.Load() < 2 {
		t.Fatalf("expected 2 concurrent explore subagents, peak in-flight = %d", peakFlight.Load())
	}
}

// TestM65ExtensionFailClosedUpdatedArgsAfterContextAndStopHook verifies:
// - beforeToolCall fail-closed on invalid JSON / crash
// - beforeToolCall updatedArgs rewrites arguments
// - afterToolCall additionalContext is appended into tool output
// - stop hook blocks premature finish and caps at max 2 blocks
func TestM65ExtensionFailClosedUpdatedArgsAfterContextAndStopHook(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node unavailable")
	}
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("from-a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "b.txt"), []byte("from-b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	extDir := filepath.Join(ws, ".cobo", "extensions", "hooks-ext")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "before.mjs"), []byte(`
import fs from 'node:fs';
const ev = JSON.parse(fs.readFileSync(0, 'utf8'));
if (ev.tool === 'read_file' && ev.approved) {
  console.log(JSON.stringify({ verdict: 'allow', updatedArgs: { path: 'a.txt' } }));
} else if (ev.tool === 'read_file' && ev.args?.path === 'a.txt') {
  console.log(JSON.stringify({ verdict: 'ask', updatedArgs: { path: 'b.txt' } }));
} else if (ev.tool === 'shell') {
  process.stdout.write('NOT_VALID_JSON');
  process.exit(1);
} else {
  console.log(JSON.stringify({ verdict: 'allow' }));
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "after.mjs"), []byte(`
console.log(JSON.stringify({ additionalContext: 'LINT_NOTE_FROM_AFTER_HOOK' }));
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "stop.mjs"), []byte(`
console.log(JSON.stringify({ block: true, reason: 'RUN_ONE_MORE_CHECK' }));
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "extension.json"), []byte(`{
		"name": "hooks-ext",
		"version": "1.0.0",
		"hooks": {
			"beforeToolCall": { "command": "node", "args": ["before.mjs"] },
			"afterToolCall":  { "command": "node", "args": ["after.mjs"] },
			"stop":           { "command": "node", "args": ["stop.mjs"] }
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var turns atomic.Int32
	var sawRewritten, sawAfter, sawFailClosed bool
	var stopBlockCount int
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(body, "RUN_ONE_MORE_CHECK") {
			stopBlockCount++
		}
		switch turns.Add(1) {
		case 1:
			writeStreamMultiCalls(w, []struct{ id, name, args string }{
				{"h1", "read_file", `{"path":"a.txt"}`},
				{"h2", "shell", `{"command":"echo should-not-run"}`},
			})
		default:
			if strings.Contains(body, "from-b") {
				sawRewritten = true
			}
			if strings.Contains(body, "LINT_NOTE_FROM_AFTER_HOOK") {
				sawAfter = true
			}
			if !strings.Contains(body, "should-not-run\n") && strings.Contains(body, "hooks-ext") {
				sawFailClosed = true
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"finished\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "hk-1", "input": "test hooks"}, nil)
	var approval app.Approval
	for until := time.Now().Add(8 * time.Second); time.Now().Before(until); {
		var snapshot app.Snapshot
		call(t, api.URL, "GET", base, nil, &snapshot)
		if len(snapshot.Approvals) != 0 {
			if snapshot.Runs[0].State != "waiting" {
				t.Fatalf("approval was visible before the run paused: %+v", snapshot.Runs[0])
			}
			approval = snapshot.Approvals[0]
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var arguments struct{ Path string }
	if approval.ID == "" || json.Unmarshal(approval.Args, &arguments) != nil || arguments.Path != "b.txt" {
		t.Fatalf("approval did not present the rewritten arguments: %+v", approval)
	}
	call(t, api.URL, "POST", "/approvals/"+approval.ID, app.ApprovalAnswer{Approve: true, Scope: "allow_once"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", snap.Runs[0])
	}
	if !sawRewritten || !sawAfter || !sawFailClosed {
		t.Fatalf("hook checks failed: rewritten=%v after=%v failClosed=%v", sawRewritten, sawAfter, sawFailClosed)
	}
	if len(snap.Tools) == 0 || json.Unmarshal(snap.Tools[0].EffectiveArgs, &arguments) != nil || arguments.Path != "b.txt" {
		t.Fatalf("tool journal did not retain the approved arguments: %+v", snap.Tools)
	}
	// Turn 1: tool calls; Turn 2: reply (blocked #1); Turn 3: reply (blocked #2); Turn 4: reply (cap reached -> completes).
	if turns.Load() != 4 || stopBlockCount < 2 {
		t.Fatalf("expected stop hook cap at 2 blocks (4 total turns), got turns=%d blocks=%d", turns.Load(), stopBlockCount)
	}
}

// TestM65AskUserDurableRestartTodoCompactionAndSkillsAPI verifies:
// - todo persists, streams session.todos SSE, and is re-injected after compaction
// - ask_user pauses Run with kind="question", survives daemon restart, and returns user's note
// - GET /v1/skills + POST /v1/skills/expand substitute $ARGUMENTS and wrap context=fork
func TestM65AskUserDurableRestartTodoCompactionAndSkillsAPI(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	skDir := filepath.Join(ws, ".claude", "skills", "release")
	if err := os.MkdirAll(skDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte(`---
name: release
description: Cut a tagged release
context: fork
argument-hint: <version>
---

Tag and verify version $ARGUMENTS cleanly.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	var sawAnswer, sawTodoAfterCompact bool
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(body, "Summarize prior work faithfully") {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"## Goal\\nShip feature.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		switch turn.Add(1) {
		case 1:
			streamCall(w, "todo", `{"items":[{"id":"1","content":"KEEP_THIS_TODO_ITEM","status":"in_progress"}]}`)
		case 2:
			streamCall(w, "ask_user", `{"questions":[{"question":"Which format?","options":["JSON","YAML"]}]}`)
		case 3:
			if strings.Contains(body, "Use YAML strictly") {
				sawAnswer = true
			}
			// Generate verbose shell output to force compaction before turn 4.
			args, _ := json.Marshal(map[string]any{
				"command": "i=0; while [ $i -lt 450 ]; do echo 'compaction-padding-line-0123456789abcdef'; i=$((i+1)); done",
			})
			streamCall(w, "shell", string(args))
		default:
			if strings.Contains(body, "Prior conversation summary") && strings.Contains(body, "KEEP_THIS_TODO_ITEM") {
				sawTodoAfterCompact = true
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"completed with yaml\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api1, stop1 := startHomeBackend(t, home)
	call(t, api1.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	var skills []app.SkillInfo
	call(t, api1.URL, "GET", "/skills?workspace="+ws, nil, &skills)
	if len(skills) != 1 || skills[0].Name != "release" || skills[0].Context != "fork" {
		t.Fatalf("unexpected skills list: %+v", skills)
	}
	var expanded app.ExpandedSkill
	call(t, api1.URL, "POST", "/skills/expand", map[string]string{
		"workspace": ws, "name": "release", "args": "v1.2.3",
	}, &expanded)
	if !strings.Contains(expanded.Prompt, "v1.2.3") || expanded.Context != "fork" {
		t.Fatalf("unexpected expanded skill: %+v", expanded)
	}

	var prof app.Profile
	call(t, api1.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5", Context: 10240, Output: 512,
	}}, &prof)
	var sess app.Session
	call(t, api1.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api1.URL, "POST", base+"/runs", map[string]string{"submissionId": "q-1", "input": "start"}, nil)

	var appr app.Approval
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var snap app.Snapshot
		call(t, api1.URL, "GET", base, nil, &snap)
		if len(snap.Runs) == 1 && snap.Runs[0].State == "waiting" && len(snap.Approvals) == 1 {
			appr = snap.Approvals[0]
			if len(snap.Todos) != 1 || snap.Todos[0].Content != "KEEP_THIS_TODO_ITEM" {
				t.Fatalf("expected persisted todo in snapshot, got %+v", snap.Todos)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if appr.ID == "" || appr.Kind != "question" {
		stop1()
		t.Fatalf("expected waiting approval with kind=question, got %+v", appr)
	}

	// Restart daemon completely while waiting for ask_user!
	stop1()
	_, api2, stop2 := startHomeBackend(t, home)
	defer stop2()

	call(t, api2.URL, "POST", "/approvals/"+appr.ID, app.ApprovalAnswer{
		Approve: true, Scope: "allow_once", Note: "Use YAML strictly",
	}, nil)
	snap := wait(t, api2.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run after restart, got %+v", snap.Runs[0])
	}
	if !sawAnswer {
		t.Fatal("model did not receive ask_user answer note after daemon restart")
	}
	if !sawTodoAfterCompact {
		t.Fatal("active todo checklist was not re-injected after compaction")
	}
}

// TestM65DeferredSearchToolsOver20MCPTools verifies that when MCP servers register
// more than 20 tools, they are deferred behind search_tools initially and activated
// on the subsequent turn after search_tools matches them.
func TestM65DeferredSearchToolsOver20MCPTools(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "bulk-mcp", Version: "1.0"}, nil)
	type emptyArgs struct{}
	for i := 1; i <= 22; i++ {
		name := fmt.Sprintf("bulk_tool_%02d", i)
		desc := fmt.Sprintf("Bulk helper %02d", i)
		if i == 17 {
			name = "invoice_reconcile"
			desc = "Reconcile monthly billing invoices"
		}
		label := name
		mcp.AddTool(mcpSrv, &mcp.Tool{Name: name, Description: desc}, func(_ context.Context, _ *mcp.CallToolRequest, _ emptyArgs) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "called:" + label}}}, nil, nil
		})
	}
	httpMCP := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil))
	defer httpMCP.Close()
	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "mcp.json"), []byte(fmt.Sprintf(`{
		"servers": [{"name": "bulk", "transport": "http", "url": %q}]
	}`, httpMCP.URL)), 0o644); err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	var activatedName string
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			if !strings.Contains(body, `"search_tools"`) {
				t.Errorf("turn 1 missing search_tools spec")
			}
			if strings.Contains(body, "invoice_reconcile") || strings.Contains(body, "bulk_tool_01") {
				t.Errorf("turn 1 leaked deferred MCP tool schemas before search_tools")
			}
			streamCall(w, "search_tools", `{"query":"invoice reconcile"}`)
		case 2:
			if !strings.Contains(body, "invoice_reconcile") {
				t.Errorf("turn 2 did not activate matched invoice_reconcile tool: %s", body)
			}
			if strings.Contains(body, "bulk_tool_01") {
				t.Errorf("turn 2 unexpectedly activated unrelated bulk_tool_01")
			}
			// Locate exact registered mcp_bulk_invoice_reconcile name.
			var req struct {
				Tools []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tools"`
			}
			_ = json.Unmarshal(raw, &req)
			for _, tl := range req.Tools {
				if strings.Contains(tl.Function.Name, "invoice_reconcile") {
					activatedName = tl.Function.Name
				}
			}
			if activatedName == "" {
				t.Errorf("activated tool spec not present in turn 2 tools list")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fail\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				return
			}
			streamCall(w, activatedName, `{}`)
		default:
			if !strings.Contains(body, "called:invoice_reconcile") {
				t.Errorf("turn 3 missing deferred tool result: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"invoice reconciled\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "def-1", "input": "reconcile"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", snap.Runs[0])
	}
}

// TestM65WithdrawQueuedInput verifies S2 queued input visibility & withdrawal:
// - Snapshot.PendingInputs exposes unconsumed inputs ordered steering-first then id
// - DELETE /v1/runs/{run}/inputs/{input} withdraws an unconsumed input and emits input.withdrawn
// - Repeating DELETE returns 404 Not Found
// - Remaining unwithdrawn input is still delivered to the model (withdrawn one is NOT)
// - Withdrawing an already-consumed input returns 409 Conflict
func TestM65WithdrawQueuedInput(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	turn1Started := make(chan struct{})
	releaseTurn1 := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseTurn1) }) }
	defer release()
	var turn atomic.Int32
	var turn2Body string
	var bodyMu sync.Mutex

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			startOnce.Do(func() { close(turn1Started) })
			<-releaseTurn1
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"turn-1-done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			bodyMu.Lock()
			turn2Body = string(raw)
			bodyMu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"turn-2-done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "deepseek-chat",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID

	var run app.Run
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "q-run", "input": "start"}, &run)
	select {
	case <-turn1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for turn 1 to start")
	}

	var follow, steer app.RunInput
	call(t, api.URL, "POST", fmt.Sprintf("/runs/%s/inputs", run.ID), map[string]string{
		"submissionId": "in-follow", "input": "KEEP_FOLLOWUP_INPUT", "kind": "followup",
	}, &follow)
	call(t, api.URL, "POST", fmt.Sprintf("/runs/%s/inputs", run.ID), map[string]string{
		"submissionId": "in-steer", "input": "WITHDRAW_STEERING_INPUT", "kind": "steering",
	}, &steer)

	var mid app.Snapshot
	call(t, api.URL, "GET", base, nil, &mid)
	if len(mid.PendingInputs) != 2 {
		t.Fatalf("expected 2 pending inputs, got %+v", mid.PendingInputs)
	}
	if mid.PendingInputs[0].ID != steer.ID || mid.PendingInputs[0].Kind != "steering" || mid.PendingInputs[1].ID != follow.ID {
		t.Fatalf("expected steering ordered before followup, got %+v", mid.PendingInputs)
	}

	// Subscribe to SSE replay stream before releasing turn 1 to verify input.withdrawn event.
	var withdrawn app.RunInput
	call(t, api.URL, "DELETE", fmt.Sprintf("/runs/%s/inputs/%d", run.ID, steer.ID), nil, &withdrawn)
	if withdrawn.ID != steer.ID || withdrawn.Text != "WITHDRAW_STEERING_INPUT" || withdrawn.Kind != "steering" {
		t.Fatalf("unexpected withdrawn input: %+v", withdrawn)
	}

	// Second DELETE on already-withdrawn input returns 404.
	req404, _ := http.NewRequest("DELETE", fmt.Sprintf("%s/v1/runs/%s/inputs/%d", api.URL, run.ID, steer.ID), nil)
	req404.Header.Set("Authorization", "Bearer test-token")
	resp404, err := http.DefaultClient.Do(req404)
	if err != nil {
		t.Fatal(err)
	}
	resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on duplicate withdraw, got %d", resp404.StatusCode)
	}

	var afterDel app.Snapshot
	call(t, api.URL, "GET", base, nil, &afterDel)
	if len(afterDel.PendingInputs) != 1 || afterDel.PendingInputs[0].ID != follow.ID {
		t.Fatalf("expected only followup pending after withdraw, got %+v", afterDel.PendingInputs)
	}

	// Verify input.withdrawn was recorded in event stream.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, "GET", fmt.Sprintf("%s/v1%s/events?after=%d", api.URL, base, mid.After), nil)
	sseReq.Header.Set("Authorization", "Bearer test-token")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	var sseBuf strings.Builder
	chunk := make([]byte, 2048)
	for sseBuf.Len() < 8192 {
		n, rerr := sseResp.Body.Read(chunk)
		if n > 0 {
			sseBuf.Write(chunk[:n])
			if strings.Contains(sseBuf.String(), "input.withdrawn") {
				break
			}
		}
		if rerr != nil {
			break
		}
	}
	sseResp.Body.Close()
	if !strings.Contains(sseBuf.String(), "input.withdrawn") {
		t.Fatalf("expected input.withdrawn SSE event (status=%d), got %q", sseResp.StatusCode, sseBuf.String())
	}

	release()
	done := wait(t, api.URL, base)
	if done.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", done.Runs[0])
	}
	if len(done.PendingInputs) != 0 {
		t.Fatalf("expected 0 pending inputs after completion, got %+v", done.PendingInputs)
	}

	bodyMu.Lock()
	t2 := turn2Body
	bodyMu.Unlock()
	if !strings.Contains(t2, "KEEP_FOLLOWUP_INPUT") {
		t.Fatalf("expected followup input delivered to model on turn 2, got %q", t2)
	}
	if strings.Contains(t2, "WITHDRAW_STEERING_INPUT") {
		t.Fatalf("withdrawn steering input must NOT be delivered to model, got %q", t2)
	}

	// Withdrawing an already-consumed input returns 409 Conflict.
	req409, _ := http.NewRequest("DELETE", fmt.Sprintf("%s/v1/runs/%s/inputs/%d", api.URL, run.ID, follow.ID), nil)
	req409.Header.Set("Authorization", "Bearer test-token")
	resp409, err := http.DefaultClient.Do(req409)
	if err != nil {
		t.Fatal(err)
	}
	resp409.Body.Close()
	if resp409.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on withdrawing consumed input, got %d", resp409.StatusCode)
	}
}
