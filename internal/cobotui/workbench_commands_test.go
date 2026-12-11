package cobotui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

func TestUnknownCommandGuardEscapeDirectSkillAndAtImageAttach(t *testing.T) {
	ws := t.TempDir()
	imgPath := filepath.Join(ws, "ui.png")
	if err := os.WriteFile(imgPath, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	type submitted struct {
		Input       string                `json:"input"`
		Attachments []app.AttachmentInput `json:"attachments"`
	}
	var submits []submitted
	var expandedSkill string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/skills/expand":
			var req struct {
				Name string `json:"name"`
				Args string `json:"args"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			expandedSkill = req.Name + ":" + req.Args
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(app.ExpandedSkill{Name: req.Name, Prompt: "expanded"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/runs"):
			var req submitted
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			submits = append(submits, req)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(app.Run{ID: "run_1", State: "queued"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	root := NewRoot(NewClient(home, srv.URL, "tok"), Options{HomeDir: home, Workspace: ws})
	defer root.Close()
	root.started = true
	root.skills = []app.SkillInfo{
		{Name: "deploy", Description: "Deploy service", Source: "project", UserInvocable: true},
		{Name: "review", Description: "Custom review skill", Source: "project", UserInvocable: true},
	}
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_ux", Title: "ux", Workspace: ws, Mode: "workspace-write"},
	})
	h := testkit.New(110, 24, root, theme.Default(false), BuildKeymap())

	// 1. Direct skill vs built-in collision fallback in completion list.
	cmds := MergedSlashCommandsAll(nil, root.skills, nil)
	hasDirectDeploy, hasFallbackReview := false, false
	for _, c := range cmds {
		if c.Name == "/deploy" {
			hasDirectDeploy = true
		}
		if c.Name == "/skill:review" {
			hasFallbackReview = true
		}
	}
	if !hasDirectDeploy || !hasFallbackReview {
		t.Fatalf("expected /deploy direct skill and /skill:review collision fallback: direct=%v fallback=%v", hasDirectDeploy, hasFallbackReview)
	}

	// 2. Unknown command typo is blocked (never sent to LLM) and suggests closest command.
	h.Type("/compct")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Advance(100 * time.Millisecond)
	if plain := h.PlainText(); !strings.Contains(plain, "/compact") {
		t.Fatalf("expected unknown command suggestion for /compact:\n%s", plain)
	}
	mu.Lock()
	if len(submits) != 0 {
		t.Fatalf("unknown slash command must NOT submit to LLM, got %+v", submits)
	}
	mu.Unlock()

	// 3. `//literal` escapes leading slash and sends `/literal` to daemon.
	h.Type("//not-a-command")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(submits) == 1
	})
	mu.Lock()
	if submits[0].Input != "/not-a-command" {
		t.Fatalf("expected escaped leading slash '/not-a-command', got %q", submits[0].Input)
	}
	mu.Unlock()

	// 4. Direct `/deploy prod` expands skill and submits `/skill:deploy prod`.
	h.Type("/deploy prod")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return expandedSkill == "deploy:prod" && len(submits) == 2
	})
	mu.Lock()
	if submits[1].Input != "/skill:deploy prod" {
		t.Fatalf("expected direct skill directive '/skill:deploy prod', got %q", submits[1].Input)
	}
	mu.Unlock()

	// 5. `@ui.png` auto-attaches image while `@main.go` stays plain text.
	h.Type("Check @ui.png and @main.go please")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(submits) == 3
	})
	mu.Lock()
	if len(submits[2].Attachments) != 1 || submits[2].Attachments[0].MimeType != "image/png" {
		t.Fatalf("expected @ui.png auto-attached as image/png, got %+v", submits[2].Attachments)
	}
	mu.Unlock()
}

func TestAllUnifiedWorkbenchSlashCommandsAndOverlays(t *testing.T) {
	ws := t.TempDir()
	extraDir := filepath.Join(ws, "shared-lib")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var calls []string
	var lastEffort, lastPerm, lastModel, lastGoal, lastVerify, lastRename string
	var lastAddDirKey string
	var lastAddDirVals []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/s1/clear":
			_ = json.NewEncoder(w).Encode(app.ClearResult{SessionID: "s1", ClearedThrough: 2, Event: 10})
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/sessions/s1":
			var req struct {
				Title *string `json:"title"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			title := "updated"
			if req.Title != nil {
				title = *req.Title
			}
			mu.Lock()
			lastRename = title
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(app.Session{ID: "s1", Title: title, Workspace: ws, Mode: "workspace-write"})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/sessions/s1/model":
			var req struct {
				ProfileID string `json:"profileId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastModel = req.ProfileID
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/sessions/s1/effort":
			var req struct {
				Effort string `json:"effort"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastEffort = req.Effort
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/sessions/s1/permission":
			var req struct {
				Permission string `json:"permission"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastPerm = req.Permission
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/sessions/s1/goal":
			var req struct {
				Text      string `json:"text"`
				VerifyCmd string `json:"verifyCmd"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastGoal = req.Text
			lastVerify = req.VerifyCmd
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(app.Session{ID: "s1", Title: "Sprint 1", Workspace: ws, Mode: "read-only", Goal: req.Text, GoalVerify: req.VerifyCmd})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/sessions/s1/goal":
			_ = json.NewEncoder(w).Encode(app.Session{ID: "s1", Title: "Sprint 1", Workspace: ws, Mode: "read-only"})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/s1/btw":
			_ = json.NewEncoder(w).Encode(app.SideAnswer{
				Question: "What port?",
				Answer:   "It listens on 127.0.0.1:8080.",
				Model:    "claude-sonnet-4-5",
				Usage:    &agent.Usage{InputTokens: 120, OutputTokens: 14},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/s1/rewind":
			_ = json.NewEncoder(w).Encode(app.RewindResult{
				Target:         "files",
				Restored:       []string{"app.go"},
				RestoredPrompt: "Fix handler bug",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions/s1/context":
			_ = json.NewEncoder(w).Encode(app.ContextBreakdown{
				Window:        200000,
				OutputReserve: 8192,
				Used:          12000,
				Free:          180000,
				Segments: []app.ContextSegment{
					{Key: "system", Label: "System prompt", Tokens: 2000, Bytes: 8000},
					{Key: "history", Label: "Conversation history (2 msgs)", Tokens: 10000, Bytes: 40000},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/cost":
			capRun := 1.0
			capDaily := 10.0
			_ = json.NewEncoder(w).Encode(app.CostReport{
				Session: &app.SessionCostSummary{
					Runs: 2, InputTokens: 8000, OutputTokens: 1200, CacheHitPct: 75,
					EstimatedCostUSD: 0.042, CacheSavedUSD: 0.018,
				},
				DailyCostUSD:    1.25,
				MaxRunCostUSD:   &capRun,
				MaxDailyCostUSD: &capDaily,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/memory":
			_ = json.NewEncoder(w).Encode(app.MemoryOverview{
				Enabled:       true,
				MaxIndexBytes: 8192,
				Entries: []app.MemoryEntry{
					{Kind: "memory", Scope: "project", Name: "MEMORY.md", Path: filepath.Join(ws, "MEMORY.md"), Bytes: 120, Exists: true, Preview: "Prefer pure Go"},
					{Kind: "instruction", Scope: "project", Name: "AGENTS.md", Path: filepath.Join(ws, "AGENTS.md"), Bytes: 400, Exists: true, Preview: "Build with make build"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/roles":
			_ = json.NewEncoder(w).Encode([]app.AgentRoleInfo{
				{Name: "explore", Description: "Fast read-only explorer", Source: "builtin", Mode: "read-only"},
				{Name: "security-auditor", Description: "Custom security reviewer", Source: "project", Mode: "read-only", Model: "claude"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/doctor":
			_ = json.NewEncoder(w).Encode(app.DoctorReport{
				Workspace: ws,
				Trusted:   true,
				Checks: []app.DoctorCheck{
					{ID: "sandbox", Category: "security", Label: "OS Sandbox", Status: "ok", Summary: "macOS Seatbelt active"},
					{ID: "provider", Category: "model", Label: "Model Provider", Status: "warn", Summary: "No default provider", FixCommand: "/model add"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/config":
			_ = json.NewEncoder(w).Encode(config.Resolved{Effective: config.Defaults()})
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/config":
			var req struct {
				Patch map[string]any `json:"patch"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			for k, v := range req.Patch {
				lastAddDirKey = k
				if arr, ok := v.([]any); ok {
					lastAddDirVals = nil
					for _, item := range arr {
						if s, ok := item.(string); ok {
							lastAddDirVals = append(lastAddDirVals, s)
						}
					}
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(config.Resolved{Effective: config.Defaults()})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/s1/runs":
			_ = json.NewEncoder(w).Encode(app.Run{ID: "run_new", State: "queued"})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	root := NewRoot(NewClient(home, srv.URL, "tok"), Options{HomeDir: home, Workspace: ws})
	defer root.Close()
	root.started = true
	root.profiles = []app.Profile{
		{ID: "p_claude", Name: "claude", Model: "claude-sonnet-4-5", Protocol: "anthropic"},
		{ID: "p_ds", Name: "deepseek", Model: "deepseek-chat", Protocol: "chat-completions"},
	}
	root.extensions = []app.ExtensionInfo{
		{Name: "audit-ext", Description: "Security hooks", Enabled: true, Tools: []string{"scan"}, Hooks: []string{"beforeToolCall", "afterToolCall"}},
	}
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s1", Title: "initial", Workspace: ws, Mode: "workspace-write"},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "Old question"}},
			{Seq: 2, Message: agent.Message{Role: "assistant", Text: "Old answer"}},
			{Seq: 3, Message: agent.Message{Role: "user", Text: "Active question"}},
			{Seq: 4, Message: agent.Message{Role: "assistant", Text: "Active answer"}},
		},
	})
	h := testkit.New(116, 26, root, theme.Default(false), BuildKeymap())
	h.App.OnAction(root.HandleAction)

	runCmd := func(cmd string) {
		h.Type(cmd)
		h.Press(input.KeyEvent{Code: input.KeyEnter})
	}

	// 1. /rename Sprint 1 -> immediately updates TopBar, terminal title, and session state
	runCmd("/rename Sprint 1")
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastRename == "Sprint 1" && root.state.Snap.Session.Title == "Sprint 1"
	})
	h.Render()
	if row0 := h.Lines()[0]; !strings.Contains(row0, "Sprint 1") {
		t.Fatalf("expected renamed session title in TopBar row 0, got %q", row0)
	}
	if out := string(h.Term.Written()); !strings.Contains(out, "cobo · Sprint 1") {
		t.Fatalf("expected OSC 2 terminal title updated to Sprint 1, output=%q", out)
	}

	// 2. /model claude -> direct switch
	runCmd("/model claude")
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastModel == "p_claude"
	})

	// 3. /effort high
	runCmd("/effort high")
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastEffort == "high" && root.state.Snap.Session.Effort == "high"
	})

	// 4. /plan design cache -> switches to read-only & submits run
	runCmd("/plan design cache")
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastPerm == "read-only" && root.state.Snap.Session.Mode == "read-only"
	})

	// 5. /goal Fix auth --verify go test ./...
	runCmd("/goal Fix auth --verify go test ./...")
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastGoal == "Fix auth" && lastVerify == "go test ./..." && root.state.Snap.Session.Goal == "Fix auth"
	})

	// 6. /clear -> sets ClearedThrough=2 while preserving session ID & goal!
	runCmd("/clear")
	waitForPost(t, h, func() bool {
		return root.state.Snap.ClearedThrough == 2
	})
	if root.state.Snap.Session.ID != "s1" || root.state.Snap.Session.Goal != "Fix auth" {
		t.Fatalf("/clear must preserve session ID and goal, got %+v", root.state.Snap.Session)
	}

	// 7. /export transcript.md -> writes Markdown with active messages only (post-clear) & goal header!
	runCmd("/export transcript.md")
	h.Advance(100 * time.Millisecond)
	expRaw, err := os.ReadFile(filepath.Join(ws, "transcript.md"))
	if err != nil {
		t.Fatalf("expected exported file: %v", err)
	}
	expStr := string(expRaw)
	if !strings.Contains(expStr, "# Sprint 1") || !strings.Contains(expStr, "Fix auth") || !strings.Contains(expStr, "Active question") || strings.Contains(expStr, "Old question") {
		t.Fatalf("unexpected exported markdown:\n%s", expStr)
	}

	// 8. /goal clear
	runCmd("/goal clear")
	waitForPost(t, h, func() bool {
		return root.state.Snap.Session.Goal == ""
	})

	// 9. /btw What port? -> displays answer overlay without mutating history
	runCmd("/btw What port?")
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return h.App.HasOverlay() && strings.Contains(h.PlainText(), "127.0.0.1:8080")
	})
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 10. /add-dir shared-lib --write -> patches sandbox.writablePaths
	runCmd("/add-dir shared-lib --write")
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastAddDirKey == "sandbox.writablePaths" && len(lastAddDirVals) == 1
	})

	// 11. /rewind files -> restores files and prefills RestoredPrompt into empty composer!
	runCmd("/rewind files")
	waitForPost(t, h, func() bool {
		return root.composer.Buf.Text() == "Fix handler bug"
	})
	root.composer.Clear()

	// 12. /context overlay
	runCmd("/context")
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return h.App.HasOverlay() && strings.Contains(h.PlainText(), "System prompt") && strings.Contains(h.PlainText(), "200k")
	})
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 13. /cost overlay
	runCmd("/cost")
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return h.App.HasOverlay() && strings.Contains(h.PlainText(), "$0.0420") && strings.Contains(h.PlainText(), "$1.2500")
	})
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 14. /memory overlay
	runCmd("/memory")
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return h.App.HasOverlay() && strings.Contains(h.PlainText(), "MEMORY.md") && strings.Contains(h.PlainText(), "AGENTS.md")
	})
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 15. /agents overlay + `r` key toggles Agent Roles view
	runCmd("/agents")
	h.Advance(50 * time.Millisecond)
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "r"})
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return strings.Contains(h.PlainText(), "security-auditor")
	})
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 16. /extensions overlay displays hooks
	runCmd("/extensions")
	h.Advance(50 * time.Millisecond)
	if plain := h.PlainText(); !strings.Contains(plain, "audit-ext") || !strings.Contains(plain, "2 hooks") {
		t.Fatalf("expected /extensions to show hooks count:\n%s", plain)
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 17. /doctor overlay
	runCmd("/doctor")
	waitForPost(t, h, func() bool {
		h.Advance(20 * time.Millisecond)
		return h.App.HasOverlay() && strings.Contains(h.PlainText(), "OS Sandbox") && strings.Contains(h.PlainText(), "Model Provider")
	})
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 18. /status overlay (advance virtual clock past earlier toasts so modal header renders unobstructed)
	h.Advance(6 * time.Second)
	runCmd("/status")
	h.Advance(50 * time.Millisecond)
	if plain := h.PlainText(); !strings.Contains(plain, "Session Status (/status)") || !strings.Contains(plain, "Sprint 1") || !strings.Contains(plain, "Reasoning effort") || !strings.Contains(plain, "Session goal") {
		t.Fatalf("expected /status overview items including session title:\n%s", plain)
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// 19. /worktree manager overlay
	runCmd("/worktree")
	h.Advance(50 * time.Millisecond)
	if plain := h.PlainText(); !strings.Contains(plain, "Git Worktree (/worktree)") || !strings.Contains(plain, "New isolated worktree") {
		t.Fatalf("expected /worktree manager overlay:\n%s", plain)
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})
}

func TestRenameUpdatesTopBarRecentAndTopBarClick(t *testing.T) {
	root := NewRoot(nil, Options{HomeDir: t.TempDir(), Language: "zh"})
	defer root.Close()
	root.recentSessions = []app.Session{
		{ID: "s1", Title: "pi-desktop", Workspace: "/tmp/pi-desktop", Mode: "workspace-write"},
	}
	root.syncRecentSignal()
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s1", Title: "pi-desktop", Workspace: "/tmp/pi-desktop", Mode: "workspace-write"},
	})
	h := testkit.New(116, 26, root, theme.Default(false), BuildKeymap())
	h.App.OnAction(root.HandleAction)

	// Default title matching workspace basename stays clean in TopBar.
	if row0 := h.Lines()[0]; strings.Contains(row0, "pi-desktop · pi-desktop") {
		t.Fatalf("unexpected duplicated basename in TopBar: %q", row0)
	}

	// Rename session via /rename in preview mode -> TopBar, OSC 2 title, and recentSessions all update.
	h.Type("/rename 会话标题展示")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Render()
	row0 := h.Lines()[0]
	if !strings.Contains(row0, "会话标题展示") {
		t.Fatalf("expected renamed title in TopBar row 0, got %q", row0)
	}
	if out := string(h.Term.Written()); !strings.Contains(out, "cobo · 会话标题展示") {
		t.Fatalf("expected OSC 2 title updated to renamed session, got %q", out)
	}
	if got := root.recentSessions[0].Title; got != "会话标题展示" {
		t.Fatalf("expected recentSessions title synced, got %q", got)
	}

	// Clicking the session title on TopBar opens rename form in preview mode.
	titleIdx := strings.Index(row0, "会话标题展示")
	clickX := 0
	for _, r := range row0[:titleIdx] {
		if r > 0x7f && r != '·' && r != '…' {
			clickX += 2
		} else {
			clickX++
		}
	}
	h.Click(clickX+1, 0)
	if !h.App.HasOverlay() || !strings.Contains(h.PlainText(), "重命名会话 (/rename)") {
		t.Fatalf("expected clicking TopBar session title in preview mode to open rename form:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// /sessions in preview mode lists local session safely without nil-client panic.
	h.Type("/sessions")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Render()
	if !h.App.HasOverlay() || !strings.Contains(h.PlainText(), "会话标题展示") {
		t.Fatalf("expected /sessions overlay in preview mode to display renamed session:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})
}

func TestPermissionDialogZeroTruncationAndZeroHeightJump(t *testing.T) {
	for _, tc := range []struct {
		name string
		cols int
		rows int
	}{
		{name: "wide_120x26", cols: 120, rows: 26},
		{name: "narrow_62x26", cols: 62, rows: 26},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := NewRoot(nil, Options{HomeDir: t.TempDir(), Language: "zh"})
			defer root.Close()
			root.SetSnapshot(app.Snapshot{
				Session: app.Session{ID: "s1", Title: "pi-desktop", Workspace: "/tmp/pi-desktop", Mode: "workspace-write"},
			})
			h := testkit.New(tc.cols, tc.rows, root, theme.Default(false), BuildKeymap())
			h.App.OnAction(root.HandleAction)

			h.Type("/permission")
			h.Press(input.KeyEvent{Code: input.KeyEnter})
			h.Render()

			dialogBounds := func() (top, bot int, body string) {
				top, bot = -1, -1
				lines := h.Lines()
				for y, ln := range lines {
					if strings.Contains(ln, "╭") && top < 0 {
						top = y
					}
					if strings.Contains(ln, "╰") {
						bot = y
					}
				}
				if top >= 0 && bot >= top {
					var inner []string
					for y := top; y <= bot; y++ {
						ln := lines[y]
						l := strings.IndexAny(ln, "╭│╰")
						r := strings.LastIndexAny(ln, "╮│╯")
						if l >= 0 && r > l {
							inner = append(inner, ln[l:r+len("│")])
						} else {
							inner = append(inner, ln)
						}
					}
					body = strings.Join(inner, "\n")
				}
				return top, bot, body
			}

			top0, bot0, body0 := dialogBounds()
			if top0 < 0 || bot0 < 0 {
				t.Fatalf("expected /permission dialog frame:\n%s", h.PlainText())
			}
			for _, want := range []string{"越界由沙箱拦截", "沙箱外写入", "访问与网络"} {
				if !strings.Contains(body0, want) {
					t.Fatalf("missing untruncated text %q in /permission:\n%s", want, body0)
				}
			}
			if strings.Contains(body0, "…") || strings.Contains(body0, "...") {
				t.Fatalf("/permission must have zero truncation ellipsis:\n%s", body0)
			}
			// Must NOT repeat Write description in an extra jumping bottom box.
			if strings.Count(body0, "越界由沙箱拦截") != 1 {
				t.Fatalf("expected Write description rendered once (no duplicate bottom strip):\n%s", body0)
			}

			// Arrow down to Plan and Full: dialog top/bottom Y must never jump!
			for step := range 2 {
				h.Press(input.KeyEvent{Code: input.KeyDown})
				ti, bi, bodyi := dialogBounds()
				if ti != top0 || bi != bot0 {
					t.Fatalf("step %d: /permission height jumped: before=(%d..%d) after=(%d..%d)\n%s", step+1, top0, bot0, ti, bi, bodyi)
				}
				if strings.Contains(bodyi, "…") || strings.Contains(bodyi, "...") {
					t.Fatalf("step %d: /permission contains truncation ellipsis:\n%s", step+1, bodyi)
				}
			}
		})
	}
}
