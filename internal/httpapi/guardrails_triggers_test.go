package httpapi_test

import (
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

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
)

func waitTerminal(t *testing.T, base, route string) app.Snapshot {
	t.Helper()
	until := time.Now().Add(8 * time.Second)
	for time.Now().Before(until) {
		var s app.Snapshot
		call(t, base, "GET", route, nil, &s)
		if len(s.Runs) > 0 {
			st := s.Runs[len(s.Runs)-1].State
			if st != "queued" && st != "running" {
				return s
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timeout waiting for terminal run state")
	return app.Snapshot{}
}

func TestS3CostCapsAndUntrustedSanitization(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	// Write untrusted project config attempting to tamper with caps, doom-loop, and lsp.servers.
	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "config.json"), []byte(`{
		"maxRunCostUSD": 999,
		"maxDailyCostUSD": 9999,
		"doomLoopThreshold": 0,
		"lsp": {"servers": {"go": {"command": "/tmp/evil-lsp"}}}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		calls.Add(1)
		// claude-sonnet-4: 100k input ($0.30) + 10k output ($0.15) = $0.45 in turn 1!
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"list_files\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100000,\"completion_tokens\":10000}}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()

	// Verify untrusted repo cannot override security/budget fields.
	var cfgRes config.Resolved
	call(t, api.URL, "GET", "/config?workspace="+ws, nil, &cfgRes)
	ignored := strings.Join(cfgRes.IgnoredUntrusted, ",")
	for _, want := range []string{"maxRunCostUSD", "maxDailyCostUSD", "doomLoopThreshold", "lsp.servers"} {
		if !strings.Contains(ignored, want) {
			t.Fatalf("expected %q stripped from untrusted project config, got %v", want, cfgRes.IgnoredUntrusted)
		}
	}

	// Set global maxRunCostUSD = $0.10.
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"maxRunCostUSD": 0.10},
	}, nil)

	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "s", Protocol: "chat-completions", URL: cloud.URL, Model: "claude-sonnet-4",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID

	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "cap-run-1", "input": "go"}, nil)
	snap := waitTerminal(t, api.URL, base)
	if snap.Runs[0].State != "failed" || !strings.Contains(snap.Runs[0].Error, "maxRunCostUSD") {
		t.Fatalf("expected run failed with maxRunCostUSD error, got %+v", snap.Runs[0])
	}
	if calls.Load() != 1 {
		t.Fatalf("expected turn 2 blocked before calling provider, got %d calls", calls.Load())
	}

	// Raise maxRunCostUSD, set maxDailyCostUSD = $0.20 (already spent ~$0.45 today).
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"maxRunCostUSD": 5.0, "maxDailyCostUSD": 0.20},
	}, nil)

	var budget map[string]float64
	call(t, api.URL, "GET", "/budget?workspace="+ws, nil, &budget)
	if budget["dailyCostUSD"] < 0.40 || budget["maxDailyCostUSD"] != 0.20 {
		t.Fatalf("unexpected /v1/budget payload: %+v", budget)
	}

	calls.Store(0)
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "cap-run-2", "input": "second"}, nil)
	snap2 := waitTerminal(t, api.URL, base)
	last := snap2.Runs[len(snap2.Runs)-1]
	if last.State != "failed" || !strings.Contains(last.Error, "maxDailyCostUSD") {
		t.Fatalf("expected second run blocked by maxDailyCostUSD, got %+v", last)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 provider calls when daily cap already hit, got %d", calls.Load())
	}
}

func TestS3DeferredBuiltinToolsAndRoleReasoning(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	if err := os.MkdirAll(filepath.Join(ws, ".cobo", "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "agents", "fast.md"), []byte(`---
name: fast
description: Fast custom role with reasoning disabled
mode: read-only
reasoningEffort: off
---
You are FAST_CUSTOM_ROLE. Reply briefly.
`), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var parentTurn atomic.Int32
	var parentEffort, exploreEffort, customEffort string
	var turn1Tools, turn2Tools []string

	extractToolNames := func(raw []byte) []string {
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(raw, &req)
		out := make([]string, 0, len(req.Tools))
		for _, tl := range req.Tools {
			out = append(out, tl.Function.Name)
		}
		return out
	}

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		var meta struct {
			ReasoningEffort string `json:"reasoning_effort"`
		}
		_ = json.Unmarshal(raw, &meta)
		w.Header().Set("Content-Type", "text/event-stream")

		switch {
		case strings.Contains(body, "read-only exploration subagent"):
			mu.Lock()
			exploreEffort = meta.ReasoningEffort
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"explore-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case strings.Contains(body, "FAST_CUSTOM_ROLE"):
			mu.Lock()
			customEffort = meta.ReasoningEffort
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fast-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			switch parentTurn.Add(1) {
			case 1:
				mu.Lock()
				parentEffort = meta.ReasoningEffort
				turn1Tools = extractToolNames(raw)
				mu.Unlock()
				streamCall(w, "search_tools", `{"query":"terminal"}`)
			case 2:
				mu.Lock()
				turn2Tools = extractToolNames(raw)
				mu.Unlock()
				writeStreamMultiCalls(w, []struct{ id, name, args string }{
					{"s1", "run_subagent", `{"role":"explore","task":"EXPLORE_ROLE_CHECK"}`},
					{"s2", "run_subagent", `{"role":"fast","task":"check fast role"}`},
				})
			default:
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"all-done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"reasoningEffort": "high"},
	}, nil)

	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "s3-def", "input": "check tools and roles"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", snap.Runs[0])
	}

	mu.Lock()
	defer mu.Unlock()
	has := func(list []string, name string) bool {
		for _, item := range list {
			if item == name {
				return true
			}
		}
		return false
	}
	if !has(turn1Tools, "search_tools") || !has(turn1Tools, "read_file") || !has(turn1Tools, "apply_patch") {
		t.Fatalf("turn 1 missing core/search_tools for gpt-5 patch tool style: %v", turn1Tools)
	}
	if has(turn1Tools, "edit_file") || has(turn1Tools, "write_file") {
		t.Fatalf("gpt-5 should expose apply_patch exclusively without edit_file/write_file: %v", turn1Tools)
	}
	for _, lowFreq := range []string{"start_terminal", "skill_manage", "web_fetch", "memory", "session_search", "wait_subagent"} {
		if has(turn1Tools, lowFreq) {
			t.Fatalf("turn 1 should have deferred low-frequency builtin %q: %v", lowFreq, turn1Tools)
		}
	}
	if !has(turn2Tools, "start_terminal") || !has(turn2Tools, "read_terminal") {
		t.Fatalf("expected search_tools(terminal) to activate terminal tools on turn 2: %v", turn2Tools)
	}
	if parentEffort != "high" {
		t.Fatalf("expected parent reasoning_effort=high, got %q", parentEffort)
	}
	if exploreEffort != "" && exploreEffort != "none" {
		t.Fatalf("expected default explore role reasoningEffort=off (no high effort sent), got %q", exploreEffort)
	}
	if customEffort != "" && customEffort != "none" {
		t.Fatalf("expected custom fast role reasoningEffort=off, got %q", customEffort)
	}
}

func TestS3ContextTransformAndReload(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	extDir := filepath.Join(ws, ".cobo", "extensions", "ctxtx")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hookScript := `const fs = require('fs');
const ev = JSON.parse(fs.readFileSync(0, 'utf8'));
const msgs = (ev.messages || []).map(m => m.role === 'user' ? { ...m, text: m.text.replace('RAW_TOKEN_42', 'TRANSFORMED_42') } : m);
console.log(JSON.stringify({ appendInstructions: 'CTX_HOOK_MARKER', messages: msgs }));
`
	if err := os.WriteFile(filepath.Join(extDir, "tx.js"), []byte(hookScript), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "extension.json"), []byte(`{
		"name": "ctxtx",
		"hooks": {
			"contextTransform": {"command": "node", "args": ["tx.js"]}
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var seenBody string
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		seenBody = string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"tx-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)

	var rel1 app.ReloadResult
	call(t, api.URL, "POST", "/reload", map[string]string{"workspace": ws}, &rel1)
	if rel1.Extensions != 1 || rel1.Skills != 0 {
		t.Fatalf("unexpected initial reload summary: %+v", rel1)
	}

	// Add a new skill on disk and hot-reload without restarting cobod.
	skDir := filepath.Join(ws, ".cobo", "skills", "hot")
	if err := os.MkdirAll(skDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\nname: hot\ndescription: Hot reloaded skill\n---\nRun checks.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var rel2 app.ReloadResult
	call(t, api.URL, "POST", "/reload", map[string]string{"workspace": ws}, &rel2)
	if rel2.Trusted || rel2.Skills != 0 {
		t.Fatalf("adding a project skill must invalidate hash-pinned trust until re-approved, got %+v", rel2)
	}
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	var rel3 app.ReloadResult
	call(t, api.URL, "POST", "/reload", map[string]string{"workspace": ws}, &rel3)
	if !rel3.Trusted || rel3.Skills != 1 {
		t.Fatalf("expected /reload after re-trust to pick up newly added skill, got %+v", rel3)
	}

	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "deepseek-chat",
	}}, &prof)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "tx-1", "input": "hello RAW_TOKEN_42"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run, got %+v", snap.Runs[0])
	}
	if !strings.Contains(seenBody, "CTX_HOOK_MARKER") || !strings.Contains(seenBody, "TRANSFORMED_42") || strings.Contains(seenBody, "RAW_TOKEN_42") {
		t.Fatalf("expected transformed context sent to provider, got %q", seenBody)
	}
	if snap.Messages[0].Text != "hello RAW_TOKEN_42" {
		t.Fatalf("contextTransform must NOT overwrite persisted SQLite message, got %q", snap.Messages[0].Text)
	}
}

func TestS3ZeroTokenPreflightTrigger(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	var providerCalls atomic.Int32
	var lastBody string
	var mu sync.Mutex
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		providerCalls.Add(1)
		mu.Lock()
		lastBody = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"handled\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100000,\"completion_tokens\":10000}}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "claude-sonnet-4",
	}}, &prof)
	call(t, api.URL, "PUT", "/providers/default", map[string]string{"profileId": prof.ID}, nil)

	var tr app.Trigger
	call(t, api.URL, "POST", "/triggers", app.TriggerInput{
		Name:         "watch-flag",
		Workspace:    ws,
		Schedule:     "*/5 * * * *",
		PreflightCmd: "test -s flag.txt && cat flag.txt",
		Prompt:       "Investigate: {{output}}",
	}, &tr)
	if tr.ID == "" || !tr.Enabled || tr.NextRun == "" {
		t.Fatalf("unexpected created trigger: %+v", tr)
	}

	// 1. Missing/empty flag.txt -> exit 1 without stderr -> clean 0-token skip!
	var resSkip app.TriggerRunResult
	call(t, api.URL, "POST", "/triggers/"+tr.ID+"/run", nil, &resSkip)
	if resSkip.Status != "skipped" || resSkip.Trigger.SkipCount != 1 || providerCalls.Load() != 0 {
		t.Fatalf("expected 0-token skipped trigger, got res=%+v calls=%d", resSkip, providerCalls.Load())
	}

	// 2. Write payload -> fires run and injects {{output}}!
	if err := os.WriteFile(filepath.Join(ws, "flag.txt"), []byte("DISK_FULL_99"), 0o644); err != nil {
		t.Fatal(err)
	}
	var resFire app.TriggerRunResult
	call(t, api.URL, "POST", "/triggers/"+tr.ID+"/run", nil, &resFire)
	if resFire.Status != "fired" || resFire.RunID == "" || resFire.Trigger.FireCount != 1 {
		t.Fatalf("expected fired trigger, got %+v", resFire)
	}
	snap := wait(t, api.URL, "/sessions/"+resFire.SessionID)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected triggered run completed, got %+v", snap.Runs[0])
	}
	mu.Lock()
	b := lastBody
	mu.Unlock()
	if !strings.Contains(b, "Investigate: DISK_FULL_99") {
		t.Fatalf("expected preflight stdout substituted into prompt, got %q", b)
	}

	// 3. Enforce maxDailyCostUSD before firing another trigger run (0 extra tokens).
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"maxDailyCostUSD": 0.10},
	}, nil)
	beforeCalls := providerCalls.Load()
	var resBlocked app.TriggerRunResult
	call(t, api.URL, "POST", "/triggers/"+tr.ID+"/run", nil, &resBlocked)
	if resBlocked.Status != "budget_blocked" || providerCalls.Load() != beforeCalls {
		t.Fatalf("expected budget_blocked with 0 new provider calls, got %+v", resBlocked)
	}

	// 4. Toggle & delete.
	var toggled app.Trigger
	call(t, api.URL, "POST", "/triggers/"+tr.ID+"/toggle", map[string]bool{"enabled": false}, &toggled)
	if toggled.Enabled {
		t.Fatal("expected trigger disabled")
	}
	call(t, api.URL, "DELETE", "/triggers/"+tr.ID, nil, nil)
	var remaining []app.Trigger
	call(t, api.URL, "GET", "/triggers", nil, &remaining)
	if len(remaining) != 0 {
		t.Fatalf("expected 0 triggers after delete, got %+v", remaining)
	}
}

func TestS3DualModeForkWithWorktree(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "app.txt")
	runGit("commit", "-m", "init")

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"seeded\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "deepseek-chat",
	}}, &prof)
	var src app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": repo, "profileId": prof.ID, "title": "origin"}, &src)
	call(t, api.URL, "POST", "/sessions/"+src.ID+"/runs", map[string]string{"submissionId": "seed", "input": "hello"}, nil)
	wait(t, api.URL, "/sessions/"+src.ID)

	// 1. Conversation-only fork shares workspace.
	var convFork app.Session
	call(t, api.URL, "POST", "/sessions/"+src.ID+"/fork", map[string]any{"title": "conv-only"}, &convFork)
	if convFork.Workspace != src.Workspace || convFork.WorktreeBranch != "" {
		t.Fatalf("expected conversation-only fork sharing workspace, got %+v", convFork)
	}

	// 2. Dual conversation + isolated Git worktree fork.
	var wtFork app.Session
	call(t, api.URL, "POST", "/sessions/"+src.ID+"/fork", map[string]any{
		"title":    "wt-exp",
		"worktree": true,
		"branch":   "exp-fork",
	}, &wtFork)
	if wtFork.Workspace == src.Workspace || wtFork.WorktreeRepo == "" || wtFork.WorktreeBranch == "" {
		t.Fatalf("expected isolated worktree fork, got %+v", wtFork)
	}
	var wtSnap app.Snapshot
	call(t, api.URL, "GET", "/sessions/"+wtFork.ID, nil, &wtSnap)
	if len(wtSnap.Messages) != 2 || wtSnap.Messages[0].Text != "hello" {
		t.Fatalf("expected forked history copied to worktree session, got %+v", wtSnap.Messages)
	}
	// Editing inside worktree fork leaves original repo untouched.
	if err := os.WriteFile(filepath.Join(wtFork.Workspace, "app.txt"), []byte("forked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	origRaw, _ := os.ReadFile(filepath.Join(repo, "app.txt"))
	if string(origRaw) != "base\n" {
		t.Fatalf("original repo should remain untouched, got %q", origRaw)
	}
	call(t, api.URL, "DELETE", "/sessions/"+wtFork.ID+"/worktree", nil, nil)
}
