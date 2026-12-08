package cobotui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"cobo.local/agent/internal/app"
	"cobo.local/agent/pkg/tui/input"
	"cobo.local/agent/pkg/tui/testkit"
	"cobo.local/agent/pkg/tui/theme"
)

func TestS3DualModeForkReloadAndTriggersSlashCommands(t *testing.T) {
	var mu sync.Mutex
	var lastFork struct {
		ThroughSeq int64  `json:"throughSeq"`
		Title      string `json:"title"`
		Worktree   bool   `json:"worktree"`
		Branch     string `json:"branch"`
	}
	var forkCalls, reloadCalls, triggerRunCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/fork"):
			mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&lastFork)
			forkCalls++
			wt := lastFork.Worktree
			br := lastFork.Branch
			if wt && br == "" {
				br = "cobo/fork-1"
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(app.Session{
				ID: "s_forked", Title: "origin (fork)", Workspace: "/tmp/wt", WorktreeBranch: br,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/reload":
			mu.Lock()
			reloadCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(app.ReloadResult{
				Workspace: "/tmp/proj", Trusted: true, Workers: 4, Skills: 3, Extensions: 2, CustomAgents: 1, MCPServers: 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/triggers":
			_ = json.NewEncoder(w).Encode([]app.Trigger{{
				ID: "trg_1", Name: "watch-ci", Schedule: "*/10 * * * *",
				PreflightCmd: "git status -s", Enabled: true, SkipCount: 4, FireCount: 1, LastStatus: "skipped",
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/triggers/trg_1/run":
			mu.Lock()
			triggerRunCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(app.TriggerRunResult{Status: "skipped"})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
			_ = json.NewEncoder(w).Encode(app.Snapshot{
				Session: app.Session{ID: "s_forked", Title: "origin (fork)", Workspace: "/tmp/wt", WorktreeBranch: "cobo/fork-1"},
			})
		default:
			_ = json.NewEncoder(w).Encode([]any{})
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	root := NewRoot(NewClient(home, srv.URL, "tok"), Options{HomeDir: home})
	defer root.Close()
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_orig", Title: "origin", Workspace: "/tmp/proj", Mode: "workspace-write"},
	})
	h := testkit.New(100, 24, root, theme.Default(false), BuildKeymap())

	// 1. Bare /fork opens dual-mode picker overlay (conversation-only vs conversation + worktree).
	h.Type("/fork")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Advance(200 * time.Millisecond)
	if !h.App.HasOverlay() || !strings.Contains(h.PlainText(), "Git Worktree") {
		t.Fatalf("expected /fork picker overlay with Git Worktree choice:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 2. /fork 4 --worktree --branch feat-x sends structured fork request.
	h.Type("/fork 4 --worktree --branch feat-x")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return forkCalls == 1
	})
	mu.Lock()
	if lastFork.ThroughSeq != 4 || !lastFork.Worktree || lastFork.Branch != "feat-x" {
		t.Fatalf("unexpected fork payload: %+v", lastFork)
	}
	mu.Unlock()

	// 3. /reload invokes POST /v1/reload and displays summary toast.
	h.Type("/reload")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return reloadCalls == 1
	})
	h.Advance(200 * time.Millisecond)
	if !strings.Contains(h.PlainText(), "3 skills · 2 ext · 1 roles") {
		t.Fatalf("expected /reload toast summary:\n%s", h.PlainText())
	}

	// 4. /triggers opens overlay and Enter triggers zero-token preflight run.
	h.Type("/triggers")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool { return h.App.HasOverlay() })
	h.Advance(200 * time.Millisecond)
	if !strings.Contains(h.PlainText(), "watch-ci") {
		t.Fatalf("expected watch-ci in /triggers dialog:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return triggerRunCalls == 1
	})
	h.Advance(200 * time.Millisecond)
	if !strings.Contains(h.PlainText(), "0 token") {
		t.Fatalf("expected 0 token skipped toast:\n%s", h.PlainText())
	}
}
