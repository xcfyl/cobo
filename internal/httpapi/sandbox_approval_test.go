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
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
)

// TestM2SandboxAndExecutionModes verifies M2 acceptance criterion #1:
//   - workspace-write blocks writes outside authorized paths at the OS level
//     while allowing workspace builds/tests without approval
//   - read-only (Plan Mode) blocks edit_file by policy and blocks workspace
//     writes at the OS level
func TestM2SandboxAndExecutionModes(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	ws := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "host-secret.txt")
	for name, body := range map[string]string{
		"go.mod":     "module example.org/m2sandbox\n\ngo 1.25.0\n",
		"ok.go":      "package m2sandbox\n\nfunc One() int { return 1 }\n",
		"ok_test.go": "package m2sandbox\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) { if One() != 1 { t.Fatal() } }\n",
	} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			// workspace-write: attempt a write into a read-only grant.
			args, _ := json.Marshal(map[string]any{"command": "echo evil > " + outsideFile})
			streamCall(w, "shell", string(args))
		case 2:
			if !strings.Contains(body, "[sandbox:") {
				t.Errorf("sandbox denial hint missing from model context: %s", body)
			}
			// workspace-write: workspace go test succeeds without approval.
			streamCall(w, "shell", `{"command":"go test ./..."}`)
		case 3:
			if !strings.Contains(body, "ok") {
				t.Errorf("go test output missing: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"workspace-write verified\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case 4:
			// read-only (Plan Mode): verify Plan Mode instructions and that edit_file is denied.
			if !strings.Contains(body, "Plan Mode") {
				t.Errorf("Plan Mode instruction missing: %s", body)
			}
			streamCall(w, "edit_file", `{"path":"ok.go","old":"return 1","new":"return 2"}`)
		case 5:
			if !strings.Contains(body, "read-only (Plan) mode") {
				t.Errorf("expected Plan Mode denial message: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"plan only\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected turn %d", turn.Load())
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, t.TempDir())
	defer stop()
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"sandbox": map[string]any{"extraReadDirs": []string{outsideDir}}},
	}, nil)
	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &sess)
	if sess.Mode != "workspace-write" {
		t.Fatalf("default session mode = %q, want workspace-write", sess.Mode)
	}
	base := "/sessions/" + sess.ID

	// Run 1 in default workspace-write mode.
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sb-1", "input": "test sandbox"}, nil)
	snap := wait(t, api.URL, base)
	if len(snap.Tools) != 2 {
		t.Fatalf("expected 2 tools in run 1, got %+v", snap.Tools)
	}
	if snap.Tools[0].Execution == nil || snap.Tools[0].Execution.Sandbox != "workspace-write" || !snap.Tools[0].Execution.SandboxDenied {
		t.Fatalf("first command should record sandbox denial: %+v", snap.Tools[0])
	}
	if snap.Tools[1].State != "completed" || snap.Tools[1].Execution == nil || snap.Tools[1].Execution.Sandbox != "workspace-write" || snap.Tools[1].Execution.SandboxDenied {
		t.Fatalf("second command (go test) should succeed under workspace-write: %+v", snap.Tools[1])
	}
	if _, err := os.Stat(outsideFile); !os.IsNotExist(err) {
		t.Fatalf("host file should not exist: %v", err)
	}

	// Switch to read-only (Plan Mode) and confirm edit_file is denied cleanly.
	call(t, api.URL, "PUT", base+"/permission", map[string]string{"permission": "read-only"}, nil)
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sb-2", "input": "try editing"}, nil)
	snap = wait(t, api.URL, base)
	if snap.Session.Mode != "read-only" || snap.Tools[2].State != "denied" {
		t.Fatalf("expected denied edit in read-only mode: session=%+v tool=%+v", snap.Session, snap.Tools[2])
	}
	okGo, _ := os.ReadFile(filepath.Join(ws, "ok.go"))
	if !strings.Contains(string(okGo), "return 1") {
		t.Fatalf("ok.go should remain unmodified in read-only mode: %q", okGo)
	}
}

func TestHomeWorkspaceRunsShellWithoutUndoSnapshot(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "probe.txt"), []byte("home shell verified"), 0600); err != nil {
		t.Fatal(err)
	}
	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if turn.Add(1) == 1 {
			streamCall(w, "shell", `{"command":"cat probe.txt","timeoutSeconds":2}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "home shell verified") {
			t.Error("model did not receive the shell output")
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"verified\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	service, api, stop := startHomeBackend(t, filepath.Join(home, ".cobo"))
	defer stop()
	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "local probe", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var session app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": home, "profileId": profile.ID}, &session)
	base := "/sessions/" + session.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "home-shell", "input": "read the probe"}, nil)
	snapshot := wait(t, api.URL, base)
	if len(snapshot.Tools) != 1 || snapshot.Tools[0].State != "completed" {
		t.Fatalf("home workspace shell did not complete: %+v", snapshot.Tools)
	}
	checkpoints, err := service.RewindCheckpoints(session.ID)
	if err != nil || len(checkpoints) != 0 {
		t.Fatalf("home workspace checkpoint count = %d, error = %v", len(checkpoints), err)
	}
	var status app.RewindStatus
	call(t, api.URL, "GET", base+"/rewind", nil, &status)
	if status.State != "unsupported" {
		t.Fatalf("home workspace rewind status = %q, want unsupported", status.State)
	}
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "local", "workspace": home, "patch": map[string]any{"snapshot": false},
	}, nil)
	call(t, api.URL, "GET", base+"/rewind", nil, &status)
	if status.State != "disabled" {
		t.Fatalf("rewind status after disabling snapshots = %q, want disabled", status.State)
	}
}

// TestM2GradedApprovalRulesAndRestart verifies M2 acceptance criterion #2:
//   - Approving `git status` with allow_session skips prompts for subsequent
//     `git status` commands in the same session, while still asking for `git diff`
//   - Approving `git diff` with allow_always persists across daemon restart
//   - After restart, the session-scoped `git status` rule expires and prompts again,
//     while the permanent `git diff` rule remains auto-allowed.
func TestM2GradedApprovalRulesAndRestart(t *testing.T) {
	ws := t.TempDir()
	db := filepath.Join(t.TempDir(), "state.sqlite")
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir = ws
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "--quiet")
	runGit("add", "hello.txt")
	runGit("commit", "--quiet", "--no-gpg-sign", "-m", "init")

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			streamCall(w, "shell", `{"command":"git status --short"}`)
		case 2:
			// Same prefix `git status` -> auto-allowed by session rule!
			streamCall(w, "shell", `{"command":"git status -b"}`)
		case 3:
			// Different prefix `git diff` -> asks for approval; user grants allow_always!
			streamCall(w, "shell", `{"command":"git diff HEAD"}`)
		case 4:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"run 1 done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case 5:
			// After daemon restart: `git diff` must still be auto-allowed by permanent rule!
			streamCall(w, "shell", `{"command":"git diff --stat"}`)
		case 6:
			// After daemon restart: `git status` session rule expired -> must ask again!
			streamCall(w, "shell", `{"command":"git status"}`)
		case 7:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"run 2 done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected turn %d", turn.Load())
		}
	}))
	defer cloud.Close()

	waitApproval := func(apiURL, base string, count int) app.Approval {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			var snap app.Snapshot
			call(t, apiURL, "GET", base, nil, &snap)
			if len(snap.Approvals) == count && snap.Approvals[count-1].Approve == nil {
				return snap.Approvals[count-1]
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("did not receive approval #%d", count)
		return app.Approval{}
	}

	// Daemon #1
	_, api1, stop1 := startBackend(t, db, nil)
	call(t, api1.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"policy.requireApproval": []string{"shell"}},
	}, nil)
	var profile app.Profile
	call(t, api1.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var sess app.Session
	call(t, api1.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &sess)
	base := "/sessions/" + sess.ID

	call(t, api1.URL, "POST", base+"/runs", map[string]string{"submissionId": "r1", "input": "check git"}, nil)

	// Approval #1: `git status --short` -> allow_session
	a1 := waitApproval(api1.URL, base, 1)
	if a1.SuggestedRule != "shell:git status" || !strings.Contains(string(a1.Args), `status`) {
		t.Fatalf("unexpected approval #1: %+v", a1)
	}
	call(t, api1.URL, "POST", "/approvals/"+a1.ID, map[string]any{"scope": "allow_session"}, nil)

	// Second `git status -b` runs automatically without pausing!
	// Approval #2 must be `git diff HEAD` -> allow_always!
	a2 := waitApproval(api1.URL, base, 2)
	if a2.SuggestedRule != "shell:git diff" {
		t.Fatalf("expected approval #2 for git diff (git status -b should have been auto-allowed), got %+v", a2)
	}
	call(t, api1.URL, "POST", "/approvals/"+a2.ID, map[string]any{"scope": "allow_always"}, nil)

	snap := wait(t, api1.URL, base)
	if len(snap.Approvals) != 2 || snap.Runs[0].State != "completed" {
		t.Fatalf("run 1 state: approvals=%d run=%+v", len(snap.Approvals), snap.Runs[0])
	}
	stop1()

	// Daemon #2 (fresh process state -> sessionAllow cleared, permanent policy.Allow persisted)
	_, api2, stop2 := startBackend(t, db, nil)
	defer stop2()
	var cfg config.Resolved
	call(t, api2.URL, "GET", "/config", nil, &cfg)
	if cfg.Effective.Policy == nil || len(cfg.Effective.Policy.Allow) != 1 || cfg.Effective.Policy.Allow[0] != "shell:git diff" {
		t.Fatalf("permanent allow rule did not persist: %+v", cfg.Effective.Policy)
	}

	call(t, api2.URL, "POST", base+"/runs", map[string]string{"submissionId": "r2", "input": "check after restart"}, nil)
	// `git diff --stat` runs automatically; Approval #3 must be `git status` (session rule expired)!
	a3 := waitApproval(api2.URL, base, 3)
	if a3.SuggestedRule != "shell:git status" {
		t.Fatalf("expected approval #3 for git status after restart, got %+v", a3)
	}
	call(t, api2.URL, "POST", "/approvals/"+a3.ID, map[string]any{"scope": "allow_once"}, nil)

	snap = wait(t, api2.URL, base)
	if len(snap.Runs) != 2 || snap.Runs[1].State != "completed" || len(snap.Tools) != 5 {
		t.Fatalf("unexpected post-restart state: runs=%+v tools=%d", snap.Runs, len(snap.Tools))
	}
}

// TestM2TwoRoundEditsAndUndoByteExactRollback verifies M2 acceptance criterion #3:
//   - Two consecutive rounds of file edits (modifying and creating files)
//   - /undo restores the workspace byte-for-byte to its pre-edit state without
//     touching Git staging/HEAD and emits workspace.undone.
func TestM2TwoRoundEditsAndUndoByteExactRollback(t *testing.T) {
	ws := t.TempDir()
	original := "package app\n\nconst Version = \"v1\"\n"
	if err := os.WriteFile(filepath.Join(ws, "version.go"), []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=t@example.invalid"}, args...)...)
		cmd.Dir = ws
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	runGit("init", "--quiet")
	runGit("add", "version.go")
	runGit("commit", "--quiet", "--no-gpg-sign", "-m", "initial")
	headBefore := strings.TrimSpace(runGit("rev-parse", "HEAD"))
	indexBefore, err := os.ReadFile(filepath.Join(ws, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			streamCall(w, "read_file", `{"path":"version.go"}`)
		case 2:
			// Round 1 edit: v1 -> v2 and create notes.txt
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"e1\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"version.go\\\",\\\"old\\\":\\\"v1\\\",\\\"new\\\":\\\"v2\\\"}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"e2\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"notes.txt\\\",\\\"old\\\":\\\"\\\",\\\"new\\\":\\\"round 1 note\\\\n\\\",\\\"create\\\":true}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
		case 3:
			// Round 2 edit: v2 -> v3
			streamCall(w, "edit_file", `{"path":"version.go","old":"v2","new":"v3"}`)
		case 4:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"applied two edit rounds\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected turn %d", turn.Load())
		}
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, t.TempDir())
	defer stop()

	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &sess)
	base := "/sessions/" + sess.ID

	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "u1", "input": "edit twice"}, nil)
	snap := wait(t, api.URL, base)
	if len(snap.Checkpoints) != 2 {
		t.Fatalf("expected 2 per-turn rewind checkpoints, got %+v", snap.Checkpoints)
	}
	gotAfterEdits, _ := os.ReadFile(filepath.Join(ws, "version.go"))
	if !strings.Contains(string(gotAfterEdits), "v3") {
		t.Fatalf("expected v3 after two rounds, got %q", gotAfterEdits)
	}

	// Execute default /rewind (reverts the latest run across both edit rounds in one call).
	var rewindRes app.RewindResult
	call(t, api.URL, "POST", base+"/rewind", map[string]any{"target": "files"}, &rewindRes)
	if len(rewindRes.Restored) != 1 || rewindRes.Restored[0] != "version.go" ||
		len(rewindRes.Removed) != 1 || rewindRes.Removed[0] != "notes.txt" {
		t.Fatalf("unexpected rewind result: %+v", rewindRes)
	}

	gotRestored, err := os.ReadFile(filepath.Join(ws, "version.go"))
	if err != nil || string(gotRestored) != original {
		t.Fatalf("version.go not restored byte-for-byte: got %q, want %q (%v)", gotRestored, original, err)
	}
	if _, err := os.Stat(filepath.Join(ws, "notes.txt")); !os.IsNotExist(err) {
		t.Fatalf("notes.txt should have been removed on undo: %v", err)
	}

	// Verify Git index and HEAD were never touched.
	headAfter := strings.TrimSpace(runGit("rev-parse", "HEAD"))
	indexAfter, _ := os.ReadFile(filepath.Join(ws, ".git", "index"))
	if headAfter != headBefore || string(indexAfter) != string(indexBefore) {
		t.Fatalf("Git state was polluted by snapshot/undo: head %s vs %s", headBefore, headAfter)
	}

	// Verify session.rewound event was recorded and no active checkpoints remain.
	var remaining app.RewindStatus
	call(t, api.URL, "GET", base+"/rewind", nil, &remaining)
	if len(remaining.Checkpoints) != 0 || remaining.State != "empty" {
		t.Fatalf("expected 0 remaining rewind checkpoints, got %+v", remaining)
	}
	if status, body := doJSON(t, api.URL, "POST", base+"/rewind", map[string]any{"target": "files"}); status != http.StatusBadRequest {
		t.Fatalf("rewind with no remaining checkpoints = %d %s, want 400", status, body)
	}
}
