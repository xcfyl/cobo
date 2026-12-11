package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/app"
)

func extractToolMessages(raw []byte) []string {
	var req struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &req)
	var out []string
	for _, m := range req.Messages {
		if m.Role == "tool" {
			out = append(out, m.Content)
		}
	}
	return out
}

func extractRequestToolNames(raw []byte) []string {
	var req struct {
		Tools []struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(raw, &req)
	out := make([]string, 0, len(req.Tools))
	for _, tool := range req.Tools {
		out = append(out, tool.Function.Name)
	}
	return out
}

func postStatus(t *testing.T, baseURL, path string, payload any) (int, string) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1"+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestSkillTrustAndRuntimeEnforcementEndToEnd(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "note.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("SECRET=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeSkill := func(name, content string, extraFiles map[string]string) {
		t.Helper()
		dir := filepath.Join(ws, ".cobo", "skills", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		for rel, body := range extraFiles {
			p := filepath.Join(dir, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeSkill("scoped", "---\nname: scoped\ndescription: Scoped audit skill\nallowed-tools: read_file, shell:echo, lsp\n---\nCheck note.txt carefully.\n", map[string]string{
		"references/guide.md": "GUIDE_SENTINEL_77",
	})
	writeSkill("other", "---\nname: other\ndescription: Unrestricted skill\n---\nShould not load once scoped.\n", nil)
	writeSkill("alt-inline", "---\nname: alt-inline\ndescription: Switch inline model\nmodel: alt\n---\nContinue on alt model.\n", nil)
	writeSkill("forked-audit", "---\nname: forked-audit\ndescription: Run isolated audit\ncontext: fork\nmodel: alt\nallowed-tools: read_file\n---\nAudit target: $ARGUMENTS\n", nil)
	writeSkill("manual-only", "---\nname: manual-only\ndescription: Explicit slash only\ndisable-model-invocation: true\nallowed-tools: read_file\n---\nManual target: $ARGUMENTS\n", nil)

	var (
		mu             sync.Mutex
		altBodies      []string
		altTools       [][]string
		mainTurn       atomic.Int32
		altTurn        atomic.Int32
		scenario       atomic.Value
		turn2ToolNames []string
		sawSameTurnDen bool
		sawSupportOK   bool
		sawOtherDenied bool
		sawChainDenied bool
		sawPostRestart bool
		sawManualDen   bool
		sawForkOutput  bool
		sawForkDenied  bool
		sawPatchDenied bool
		sawUntrusted   bool
		sawNoLeak      bool
	)
	scenario.Store("untrusted")

	altCloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		altBodies = append(altBodies, body)
		altTools = append(altTools, extractRequestToolNames(raw))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch scenario.Load().(string) {
		case "fork-read", "fork-slash":
			if altTurn.Add(1) == 1 {
				// Attempt a disallowed edit_file inside the forked skill.
				streamCall(w, "edit_file", `{"path":"note.txt","old":"hello","new":"hacked"}`)
				return
			}
			if !strings.Contains(body, "Call denied") {
				t.Errorf("expected forked skill edit_file to be denied, got body: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"FORK_REPORT_OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ALT_INLINE_OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer altCloud.Close()

	mainCloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch scenario.Load().(string) {
		case "untrusted":
			mu.Lock()
			sawUntrusted = strings.Contains(body, "Skipped untrusted project skills: 5")
			sawNoLeak = !strings.Contains(body, "Scoped audit skill")
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"untrusted-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")

		case "scoped-restart":
			switch mainTurn.Add(1) {
			case 1:
				// Same-turn ReadOnly sibling list_files must run AFTER read_skill("scoped") and be denied.
				writeStreamMultiCalls(w, []struct{ id, name, args string }{
					{"c1", "read_skill", `{"name":"scoped"}`},
					{"c2", "list_files", `{}`},
				})
			case 2:
				msgs := extractToolMessages(raw)
				mu.Lock()
				turn2ToolNames = extractRequestToolNames(raw)
				sawSameTurnDen = len(msgs) >= 2 && strings.Contains(msgs[1], `Call denied by active skill "scoped" allowed-tools policy`)
				mu.Unlock()
				// Read own supporting file (allowed), attempt another skill (denied), attempt chained shell (denied).
				writeStreamMultiCalls(w, []struct{ id, name, args string }{
					{"c3", "read_skill", `{"name":"scoped","file":"references/guide.md"}`},
					{"c4", "read_skill", `{"name":"other"}`},
					{"c5", "shell", `{"command":"echo ok && uname"}`},
				})
			case 3:
				msgs := extractToolMessages(raw)
				mu.Lock()
				sawSupportOK = len(msgs) >= 5 && strings.Contains(msgs[2], "GUIDE_SENTINEL_77")
				sawOtherDenied = len(msgs) >= 5 && strings.Contains(msgs[3], `Call denied by active skill "scoped"`)
				sawChainDenied = len(msgs) >= 5 && strings.Contains(msgs[4], `Call denied by active skill "scoped"`)
				mu.Unlock()
				// Trigger interactive approval pause so we can restart the backend mid-run.
				streamCall(w, "shell", `{"command":"echo approved-step"}`)
			case 4:
				// After daemon restart and approval, edit_file must STILL be denied by persisted ActiveSkills.
				streamCall(w, "edit_file", `{"path":"note.txt","old":"hello","new":"nope"}`)
			default:
				msgs := extractToolMessages(raw)
				mu.Lock()
				sawPostRestart = len(msgs) >= 7 && strings.Contains(msgs[6], `Call denied by active skill "scoped" allowed-tools policy`)
				mu.Unlock()
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"scoped-done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}

		case "alt-inline":
			if mainTurn.Add(1) == 1 {
				streamCall(w, "read_skill", `{"name":"alt-inline"}`)
				return
			}
			t.Errorf("expected turn 2 after alt-inline skill activation to hit alt profile, not main")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"wrong-model\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")

		case "fork-read":
			if mainTurn.Add(1) == 1 {
				streamCall(w, "read_skill", `{"name":"forked-audit","arguments":"pkg/core"}`)
				return
			}
			mu.Lock()
			sawForkOutput = strings.Contains(body, "FORK_REPORT_OK")
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"parent-got-fork\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")

		case "fork-slash":
			t.Errorf("direct /skill:forked-audit should dispatch straight to isolated subagent without calling main model")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"should-not-happen\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")

		case "manual-and-patch":
			if mainTurn.Add(1) == 1 {
				patchArgs, _ := json.Marshal(map[string]string{
					"patch": "*** Begin Patch\n*** Update File: .env\n@@\n-SECRET=1\n+SECRET=2\n*** End Patch",
				})
				writeStreamMultiCalls(w, []struct{ id, name, args string }{
					{"m1", "read_skill", `{"name":"manual-only"}`},
					{"m2", "apply_patch", string(patchArgs)},
				})
				return
			}
			mu.Lock()
			sawManualDen = strings.Contains(body, "disables model invocation")
			sawPatchDenied = strings.Contains(body, "denied by tool policy deny rule")
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"guards-held\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")

		case "manual-slash":
			if !strings.Contains(body, "Manual target: prod") {
				t.Errorf("expected expanded manual-only prompt, got: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"manual-slash-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")

		case "fork-disabled":
			if mainTurn.Add(1) == 1 {
				streamCall(w, "read_skill", `{"name":"forked-audit","arguments":"pkg/x"}`)
				return
			}
			mu.Lock()
			sawForkDenied = strings.Contains(body, "requires isolated execution") && !strings.Contains(body, "Audit target:")
			mu.Unlock()
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"fork-denied-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer mainCloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	var mainProf, altProf app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "main", Protocol: "chat-completions", URL: mainCloud.URL, Model: "main-model", Context: 32000, Output: 512,
	}}, &mainProf)
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "alt", Protocol: "chat-completions", URL: altCloud.URL, Model: "alt-model", Context: 32000, Output: 512,
	}}, &altProf)

	// 1. Untrusted workspace blocks listing, expansion, /skill submit, and prompt injection.
	var untrustedSkills []app.SkillInfo
	call(t, api.URL, "GET", "/skills?workspace="+ws, nil, &untrustedSkills)
	if len(untrustedSkills) != 0 {
		t.Fatalf("expected 0 skills in untrusted workspace, got %+v", untrustedSkills)
	}
	if code, msg := postStatus(t, api.URL, "/skills/expand", map[string]string{"workspace": ws, "name": "scoped"}); code != http.StatusBadRequest || !strings.Contains(msg, "untrusted") {
		t.Fatalf("expected 400 with untrusted hint, got %d: %s", code, msg)
	}
	var s1 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s1)
	if code, msg := postStatus(t, api.URL, "/sessions/"+s1.ID+"/runs", map[string]string{"submissionId": "untrusted-slash", "input": "/skill:scoped"}); code != http.StatusBadRequest || !strings.Contains(msg, "untrusted") {
		t.Fatalf("expected /skill submit blocked in untrusted workspace, got %d: %s", code, msg)
	}
	call(t, api.URL, "POST", "/sessions/"+s1.ID+"/runs", map[string]string{"submissionId": "u1", "input": "hello"}, nil)
	wait(t, api.URL, "/sessions/"+s1.ID)
	if !sawUntrusted || !sawNoLeak {
		t.Fatalf("untrusted prompt expectations failed: sawUntrusted=%v sawNoLeak=%v", sawUntrusted, sawNoLeak)
	}

	// Trust workspace and verify policy rules.
	call(t, api.URL, "PUT", "/workspaces/trust", map[string]any{"workspace": ws, "trusted": true}, nil)
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{
			"policy.deny":            []string{"apply_patch:.env"},
			"policy.requireApproval": []string{"shell:echo"},
		},
	}, nil)

	// 2. Inline allowed-tools: same-turn serialization, deferred lsp auto-activation,
	//    supporting-file exemption, chained shell denial, and survival across restart.
	scenario.Store("scoped-restart")
	var s2 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s2)
	base2 := "/sessions/" + s2.ID
	call(t, api.URL, "POST", base2+"/runs", map[string]string{"submissionId": "sc1", "input": "audit"}, nil)
	var apprID string
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var snap app.Snapshot
		call(t, api.URL, "GET", base2, nil, &snap)
		if len(snap.Runs) == 1 && snap.Runs[0].State == "waiting" && len(snap.Approvals) == 1 {
			apprID = snap.Approvals[0].ID
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if apprID == "" {
		t.Fatal("expected run to pause waiting for shell:echo approval")
	}
	stop()
	stop = nil
	_, api, stop = startHomeBackend(t, home)
	call(t, api.URL, "POST", "/approvals/"+apprID, map[string]any{"approve": true, "scope": "allow_once"}, nil)
	snap2 := wait(t, api.URL, base2)
	if snap2.Runs[0].State != "completed" {
		t.Fatalf("expected resumed scoped run to complete, got %+v", snap2.Runs[0])
	}
	if !slices.Contains(turn2ToolNames, "read_file") || !slices.Contains(turn2ToolNames, "shell") || !slices.Contains(turn2ToolNames, "lsp") || !slices.Contains(turn2ToolNames, "read_skill") {
		t.Fatalf("expected read_file, shell, auto-activated lsp, and read_skill (supporting files), got %v", turn2ToolNames)
	}
	if slices.Contains(turn2ToolNames, "edit_file") || slices.Contains(turn2ToolNames, "list_files") {
		t.Fatalf("disallowed tools leaked into turn 2 catalog: %v", turn2ToolNames)
	}
	if !sawSameTurnDen || !sawSupportOK || !sawOtherDenied || !sawChainDenied || !sawPostRestart {
		t.Fatalf("scoped enforcement flags failed: sameTurn=%v support=%v other=%v chain=%v postRestart=%v",
			sawSameTurnDen, sawSupportOK, sawOtherDenied, sawChainDenied, sawPostRestart)
	}

	// 3. Inline model override switches live turns to alt profile.
	scenario.Store("alt-inline")
	mainTurn.Store(0)
	var s3 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s3)
	call(t, api.URL, "POST", "/sessions/"+s3.ID+"/runs", map[string]string{"submissionId": "ai1", "input": "switch"}, nil)
	snap3 := wait(t, api.URL, "/sessions/"+s3.ID)
	if snap3.Runs[0].State != "completed" {
		t.Fatalf("alt-inline run failed: %+v", snap3.Runs[0])
	}

	// 4. context:fork via read_skill runs directly on alt profile with read_file-only visibility.
	scenario.Store("fork-read")
	mainTurn.Store(0)
	altTurn.Store(0)
	mu.Lock()
	altBodies, altTools = nil, nil
	mu.Unlock()
	var s4 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s4)
	call(t, api.URL, "POST", "/sessions/"+s4.ID+"/runs", map[string]string{"submissionId": "fr1", "input": "fork it"}, nil)
	snap4 := wait(t, api.URL, "/sessions/"+s4.ID)
	if snap4.Runs[0].State != "completed" || !sawForkOutput {
		t.Fatalf("fork-read failed: state=%+v sawForkOutput=%v", snap4.Runs[0], sawForkOutput)
	}
	mu.Lock()
	if len(altBodies) < 2 || !strings.Contains(altBodies[0], "Audit target: pkg/core") {
		t.Fatalf("fork-read did not hit alt profile with substituted args: %v", altBodies)
	}
	if !slices.Equal(altTools[0], []string{"read_file"}) {
		t.Fatalf("fork-read expected strictly [read_file] visible, got %v", altTools[0])
	}
	mu.Unlock()

	// 5. Direct /skill:forked-audit dispatches straight to the isolated subagent with zero main-model calls.
	scenario.Store("fork-slash")
	altTurn.Store(0)
	mu.Lock()
	altBodies, altTools = nil, nil
	mu.Unlock()
	var s5 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s5)
	call(t, api.URL, "POST", "/sessions/"+s5.ID+"/runs", map[string]string{"submissionId": "fs1", "input": "/skill:forked-audit cmd/app"}, nil)
	snap5 := wait(t, api.URL, "/sessions/"+s5.ID)
	if snap5.Runs[0].State != "completed" {
		t.Fatalf("fork-slash failed: %+v", snap5.Runs[0])
	}
	lastMsg := snap5.Messages[len(snap5.Messages)-1]
	if lastMsg.Role != "assistant" || !strings.Contains(lastMsg.Text, "FORK_REPORT_OK") {
		t.Fatalf("expected forked assistant reply, got %+v", lastMsg)
	}
	mu.Lock()
	if len(altBodies) == 0 || !strings.Contains(altBodies[0], "Audit target: cmd/app") {
		t.Fatalf("fork-slash missing substituted argument: %v", altBodies)
	}
	mu.Unlock()

	// 6. disable-model-invocation blocks read_skill while /skill:manual-only succeeds,
	//    and apply_patch unified patch targeting .env is blocked by deny rule.
	scenario.Store("manual-and-patch")
	mainTurn.Store(0)
	var s6 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s6)
	call(t, api.URL, "POST", "/sessions/"+s6.ID+"/runs", map[string]string{"submissionId": "mp1", "input": "try bypass"}, nil)
	wait(t, api.URL, "/sessions/"+s6.ID)
	if !sawManualDen || !sawPatchDenied {
		t.Fatalf("expected manual & patch denials, got manual=%v patch=%v", sawManualDen, sawPatchDenied)
	}

	scenario.Store("manual-slash")
	var s7 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s7)
	call(t, api.URL, "POST", "/sessions/"+s7.ID+"/runs", map[string]string{"submissionId": "ms1", "input": "/skill:manual-only prod"}, nil)
	snap7 := wait(t, api.URL, "/sessions/"+s7.ID)
	if snap7.Runs[0].State != "completed" {
		t.Fatalf("manual-slash failed: %+v", snap7.Runs[0])
	}

	// 7. context:fork fails closed when run_subagent is disabled (never returns body inline).
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"policy.disabled": []string{"run_subagent"}},
	}, nil)
	scenario.Store("fork-disabled")
	mainTurn.Store(0)
	var s8 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": mainProf.ID}, &s8)
	call(t, api.URL, "POST", "/sessions/"+s8.ID+"/runs", map[string]string{"submissionId": "fd1", "input": "fork disabled"}, nil)
	wait(t, api.URL, "/sessions/"+s8.ID)
	if !sawForkDenied {
		t.Fatal("expected context:fork skill to fail closed without leaking body when run_subagent is disabled")
	}
}
