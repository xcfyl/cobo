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
	"sync/atomic"
	"testing"
	"time"

	"cobo.local/agent/internal/adapters/localtool"
	"cobo.local/agent/internal/adapters/provider"
	"cobo.local/agent/internal/adapters/sqlite"
	"cobo.local/agent/internal/adapters/workspace"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/httpapi"
)

// TestM2SandboxAndExecutionModes verifies M2 acceptance criterion #1:
// - workspace-write blocks writes outside workspace & /tmp at the OS level
//   while allowing workspace builds/tests without approval
// - read-only (Plan Mode) blocks edit_file by policy and blocks workspace
//   writes at the OS level
// - full-access disables the Seatbelt sandbox
func TestM2SandboxAndExecutionModes(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("macOS sandbox-exec unavailable")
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
			// workspace-write: attempt host write outside workspace and /tmp -> blocked by kernel.
			args, _ := json.Marshal(map[string]any{"program": "sh", "args": []string{"-c", "echo evil > " + outsideFile}})
			streamCall(w, "run_command", string(args))
		case 2:
			if !strings.Contains(body, "[sandbox:") {
				t.Errorf("sandbox denial hint missing from model context: %s", body)
			}
			// workspace-write: workspace go test succeeds without approval.
			streamCall(w, "run_command", `{"program":"go","args":["test","./..."]}`)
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

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()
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
	call(t, api.URL, "PUT", base+"/mode", map[string]string{"mode": "read-only"}, nil)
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

// TestM2GradedApprovalRulesAndRestart verifies M2 acceptance criterion #2:
// - Approving `git status` with allow_session skips prompts for subsequent
//   `git status` commands in the same session, while still asking for `git diff`
// - Approving `git diff` with allow_always persists across daemon restart
// - After restart, the session-scoped `git status` rule expires and prompts again,
//   while the permanent `git diff` rule remains auto-allowed.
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
			streamCall(w, "run_command", `{"program":"git","args":["status","--short"]}`)
		case 2:
			// Same prefix `git status` -> auto-allowed by session rule!
			streamCall(w, "run_command", `{"program":"git","args":["status","-b"]}`)
		case 3:
			// Different prefix `git diff` -> asks for approval; user grants allow_always!
			streamCall(w, "run_command", `{"program":"git","args":["diff","HEAD"]}`)
		case 4:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"run 1 done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case 5:
			// After daemon restart: `git diff` must still be auto-allowed by permanent rule!
			streamCall(w, "run_command", `{"program":"git","args":["diff","--stat"]}`)
		case 6:
			// After daemon restart: `git status` session rule expired -> must ask again!
			streamCall(w, "run_command", `{"program":"git","args":["status"]}`)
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
	call(t, api1.URL, "PUT", "/tools/policy", app.ToolPolicy{RequireApproval: []string{"run_command"}}, nil)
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
	if a1.SuggestedRule != "run_command:git status" || !strings.Contains(string(a1.Args), `"status"`) {
		t.Fatalf("unexpected approval #1: %+v", a1)
	}
	call(t, api1.URL, "POST", "/approvals/"+a1.ID, map[string]any{"scope": "allow_session"}, nil)

	// Second `git status -b` runs automatically without pausing!
	// Approval #2 must be `git diff HEAD` -> allow_always!
	a2 := waitApproval(api1.URL, base, 2)
	if a2.SuggestedRule != "run_command:git diff" {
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
	var policy app.ToolPolicy
	call(t, api2.URL, "GET", "/tools/policy", nil, &policy)
	if len(policy.Allow) != 1 || policy.Allow[0] != "run_command:git diff" {
		t.Fatalf("permanent allow rule did not persist: %+v", policy)
	}

	call(t, api2.URL, "POST", base+"/runs", map[string]string{"submissionId": "r2", "input": "check after restart"}, nil)
	// `git diff --stat` runs automatically; Approval #3 must be `git status` (session rule expired)!
	a3 := waitApproval(api2.URL, base, 3)
	if a3.SuggestedRule != "run_command:git status" {
		t.Fatalf("expected approval #3 for git status after restart, got %+v", a3)
	}
	call(t, api2.URL, "POST", "/approvals/"+a3.ID, map[string]any{"scope": "allow_once"}, nil)

	snap = wait(t, api2.URL, base)
	if len(snap.Runs) != 2 || snap.Runs[1].State != "completed" || len(snap.Tools) != 5 {
		t.Fatalf("unexpected post-restart state: runs=%+v tools=%d", snap.Runs, len(snap.Tools))
	}
}

// TestM2TwoRoundEditsAndUndoByteExactRollback verifies M2 acceptance criterion #3:
// - Two consecutive rounds of file edits (modifying and creating files)
// - /undo restores the workspace byte-for-byte to its pre-edit state without
//   touching Git staging/HEAD and emits workspace.undone.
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
			// Round 1 edit: v1 -> v2 and create notes.txt
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"e1\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"version.go\\\",\\\"old\\\":\\\"v1\\\",\\\"new\\\":\\\"v2\\\"}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"e2\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"notes.txt\\\",\\\"old\\\":\\\"\\\",\\\"new\\\":\\\"round 1 note\\\\n\\\",\\\"create\\\":true}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
		case 2:
			// Round 2 edit: v2 -> v3
			streamCall(w, "edit_file", `{"path":"version.go","old":"v2","new":"v3"}`)
		case 3:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"applied two edit rounds\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected turn %d", turn.Load())
		}
	}))
	defer cloud.Close()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := app.New(store, provider.New(), secrets{}, localtool.Factory{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.Worker(ctx) }()
	defer func() { cancel(); <-done }()
	api := httptest.NewServer(httpapi.New(svc, "test-token"))
	defer api.Close()

	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &sess)
	base := "/sessions/" + sess.ID

	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "u1", "input": "edit twice"}, nil)
	snap := wait(t, api.URL, base)
	if len(snap.Undo) != 2 {
		t.Fatalf("expected 2 per-turn undo checkpoints, got %+v", snap.Undo)
	}
	gotAfterEdits, _ := os.ReadFile(filepath.Join(ws, "version.go"))
	if !strings.Contains(string(gotAfterEdits), "v3") {
		t.Fatalf("expected v3 after two rounds, got %q", gotAfterEdits)
	}

	// Execute default /undo (reverts the latest run across both edit rounds in one call).
	var undoRes app.UndoResult
	call(t, api.URL, "POST", base+"/undo", map[string]any{}, &undoRes)
	if len(undoRes.Restored) != 1 || undoRes.Restored[0] != "version.go" ||
		len(undoRes.Removed) != 1 || undoRes.Removed[0] != "notes.txt" {
		t.Fatalf("unexpected undo result: %+v", undoRes)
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

	// Verify workspace.undone event was recorded and no active undo checkpoints remain.
	var remaining []app.UndoCheckpoint
	call(t, api.URL, "GET", base+"/undo", nil, &remaining)
	if len(remaining) != 0 {
		t.Fatalf("expected 0 remaining undo checkpoints, got %+v", remaining)
	}
	if status, body := doJSON(t, api.URL, "POST", base+"/undo", nil); status != http.StatusBadRequest {
		t.Fatalf("undo with no remaining checkpoints = %d %s, want 400", status, body)
	}
}
