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

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

func TestLiveModeSwitchToFullAccessTakesEffectMidRunAndOnResume(t *testing.T) {
	ws := t.TempDir()
	extDir := t.TempDir()
	extFile := filepath.Join(extDir, "outside.txt")
	if err := os.WriteFile(filepath.Join(ws, "note.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var turn atomic.Int32
	var turn2HadWriteFile, turn2HadModeNotice atomic.Bool
	hitTurn1Hook := make(chan struct{}, 1)
	modeSwitched := make(chan struct{})

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			// Started in read-only: read note.txt while the user switches the session to full-access.
			streamCall(w, "read_file", `{"path":"note.txt"}`)
		case 2:
			if strings.Contains(body, `"name":"write_file"`) {
				turn2HadWriteFile.Store(true)
			}
			if strings.Contains(body, "Live Execution Mode Update") && strings.Contains(body, "full-access") {
				turn2HadModeNotice.Store(true)
			}
			args, _ := json.Marshal(map[string]string{
				"path":    extFile,
				"content": "written-outside-after-mode-switch\n",
			})
			streamCall(w, "write_file", string(args))
		case 3:
			shellArgs, _ := json.Marshal(map[string]string{
				"command": "cat " + extFile,
				"cwd":     extDir,
			})
			streamCall(w, "shell", string(shellArgs))
		default:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"done-full\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	svc, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()

	// Pause inside turn 1 read_file Before hook until the test switches session mode to full-access.
	svc.SetBeforeToolCall(func(ctx context.Context, ch agent.Check) (agent.Decision, error) {
		if ch.Call.Name == "read_file" {
			select {
			case hitTurn1Hook <- struct{}{}:
			default:
			}
			select {
			case <-modeSwitched:
			case <-ctx.Done():
				return agent.Decision{}, ctx.Err()
			}
		}
		return agent.Decision{Verdict: agent.Allow}, nil
	})

	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "deepseek-chat",
	}}, &prof)

	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{
		"workspace": ws, "title": "ModeSwitch", "profileId": prof.ID, "mode": "read-only",
	}, &sess)
	if sess.Mode != "read-only" {
		t.Fatalf("initial mode = %q, want read-only", sess.Mode)
	}

	call(t, api.URL, "POST", "/sessions/"+sess.ID+"/runs", map[string]string{
		"submissionId": "ms-1", "input": "read then write outside after mode switch",
	}, nil)

	select {
	case <-hitTurn1Hook:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for turn 1 read_file hook")
	}

	// Switch session to full-access MID-RUN!
	call(t, api.URL, "PUT", "/sessions/"+sess.ID+"/permission", map[string]string{"permission": "full-access"}, nil)
	close(modeSwitched)

	snap := wait(t, api.URL, "/sessions/"+sess.ID)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected completed run after live mode switch, got %+v", snap.Runs[0])
	}
	if !turn2HadWriteFile.Load() {
		t.Fatal("turn 2 did not unhide write_file after mid-run switch from read-only to full-access")
	}
	if !turn2HadModeNotice.Load() {
		t.Fatal("turn 2 did not receive live execution mode update in dynamic context")
	}
	got, err := os.ReadFile(extFile)
	if err != nil || string(got) != "written-outside-after-mode-switch\n" {
		t.Fatalf("external file after live full-access switch = %q (%v)", string(got), err)
	}
	if len(snap.Tools) != 3 {
		t.Fatalf("expected 3 completed tool calls, got %+v", snap.Tools)
	}
	for i, tl := range snap.Tools {
		if tl.State != "completed" {
			t.Fatalf("tool[%d] %s state=%s, want completed", i, tl.Name, tl.State)
		}
	}
	if snap.Tools[2].Execution == nil || snap.Tools[2].Execution.Sandbox != "full-access" {
		t.Fatalf("shell call after live switch ran with sandbox=%+v, want full-access", snap.Tools[2].Execution)
	}
}

func TestPausedApprovalResumeRespectsModeSwitchToFullAccess(t *testing.T) {
	ws := t.TempDir()
	extDir := t.TempDir()
	extOut := filepath.Join(extDir, "resumed.txt")

	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turn.Add(1) {
		case 1:
			shellArgs, _ := json.Marshal(map[string]string{
				"command": "printf 'resumed-full\\n' > " + extOut,
				"cwd":     extDir,
			})
			streamCall(w, "shell", string(shellArgs))
		default:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"resumed-ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()

	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"policy.requireApproval": []string{"shell"}},
	}, nil)

	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "deepseek-chat",
	}}, &prof)

	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{
		"workspace": ws, "title": "ResumeModeSwitch", "profileId": prof.ID, "mode": "workspace-write",
	}, &sess)

	call(t, api.URL, "POST", "/sessions/"+sess.ID+"/runs", map[string]string{
		"submissionId": "rms-1", "input": "run shell outside after approval",
	}, nil)

	// Wait for the run to pause on approval.
	var waiting app.Snapshot
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		call(t, api.URL, "GET", "/sessions/"+sess.ID, nil, &waiting)
		if len(waiting.Runs) == 1 && waiting.Runs[0].State == "waiting" && len(waiting.Approvals) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if len(waiting.Runs) != 1 || waiting.Runs[0].State != "waiting" || len(waiting.Approvals) != 1 {
		t.Fatalf("expected run waiting for approval, got runs=%+v approvals=%+v", waiting.Runs, waiting.Approvals)
	}

	// Switch permission to full-access while paused, then approve.
	call(t, api.URL, "PUT", "/sessions/"+sess.ID+"/permission", map[string]string{"permission": "full-access"}, nil)
	call(t, api.URL, "POST", "/approvals/"+waiting.Approvals[0].ID, app.ApprovalAnswer{
		Approve: true,
		Scope:   "allow_once",
	}, nil)

	snap := wait(t, api.URL, "/sessions/"+sess.ID)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("expected resumed run to complete in full-access, got %+v (tools=%+v)", snap.Runs[0], snap.Tools)
	}
	if len(snap.Tools) != 1 || snap.Tools[0].State != "completed" {
		t.Fatalf("expected completed shell tool, got %+v", snap.Tools)
	}
	if snap.Tools[0].Execution == nil || snap.Tools[0].Execution.Sandbox != "full-access" {
		t.Fatalf("resumed shell ran with sandbox=%+v, want full-access (must not revert to stale workspace-write)", snap.Tools[0].Execution)
	}
	got, err := os.ReadFile(extOut)
	if err != nil || string(got) != "resumed-full\n" {
		t.Fatalf("external file after paused mode switch + approve = %q (%v)", string(got), err)
	}
}
