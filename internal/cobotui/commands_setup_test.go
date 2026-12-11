package cobotui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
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
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return strings.Contains(h.PlainText(), "3 skills · 2 ext · 1 roles")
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
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return strings.Contains(h.PlainText(), "0 token")
	})
	h.Advance(200 * time.Millisecond)
	if !strings.Contains(h.PlainText(), "0 token") {
		t.Fatalf("expected 0 token skipped toast:\n%s", h.PlainText())
	}
}

func TestS4SetupProviderPresetsAndBracketedPasteAPIKey(t *testing.T) {
	var mu sync.Mutex
	var savedProf app.Profile
	var savedKey string
	var setDefaultCalls, selectModelCalls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/v1/providers":
			var req struct {
				Profile app.Profile `json:"profile"`
				Key     string      `json:"key"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			savedProf = req.Profile
			savedKey = req.Key
			mu.Unlock()
			req.Profile.ID = "prof_ds"
			_ = json.NewEncoder(w).Encode(req.Profile)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/providers/default":
			mu.Lock()
			setDefaultCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/model"):
			mu.Lock()
			selectModelCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/providers":
			_ = json.NewEncoder(w).Encode(map[string]any{"profiles": []app.Profile{{ID: "prof_ds", Name: "deepseek", Model: "deepseek-chat"}}, "defaultId": "prof_ds"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	root := NewRoot(NewClient(home, srv.URL, "tok"), Options{HomeDir: home})
	defer root.Close()
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_new", Title: "cobo", Workspace: "/tmp/proj", Mode: "workspace-write"},
	})
	h := testkit.New(100, 26, root, theme.Default(false), BuildKeymap())

	// /model add opens built-in provider preset picker with DeepSeek first.
	h.Type("/model add")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Advance(200 * time.Millisecond)
	plain := h.PlainText()
	if !strings.Contains(plain, "DeepSeek Chat") || !strings.Contains(plain, "Anthropic Claude") || !strings.Contains(plain, "Ollama") {
		t.Fatalf("expected built-in provider presets in /model add picker:\n%s", plain)
	}

	// Enter selects DeepSeek Chat -> pre-fills URL/protocol/model & focuses API Key.
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Advance(200 * time.Millisecond)
	formPlain := h.PlainText()
	if !strings.Contains(formPlain, "https://api.deepseek.com/v1") || !strings.Contains(formPlain, "deepseek-chat") {
		t.Fatalf("expected pre-filled DeepSeek form:\n%s", formPlain)
	}

	// Bracketed paste (Cmd+V) inserts API key (stripping accidental newline), Enter saves & auto-selects!
	h.Paste("sk-deepseek-demo-key\n")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return savedKey == "sk-deepseek-demo-key" && setDefaultCalls == 1 && selectModelCalls == 1
	})
	mu.Lock()
	defer mu.Unlock()
	if savedProf.Protocol != "chat-completions" || savedProf.URL != "https://api.deepseek.com/v1" || savedProf.Model != "deepseek-chat" || savedProf.Context != 128000 {
		t.Fatalf("unexpected saved preset profile: %+v", savedProf)
	}
}
