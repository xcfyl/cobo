package cobotui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

func findHitCell(h *testkit.Harness, target uint32) (int, int, bool) {
	hg := h.App.Buffer().HitGrid()
	for y := 0; y < hg.Height(); y++ {
		for x := 0; x < hg.Width(); x++ {
			if hg.At(x, y) == target {
				return x, y, true
			}
		}
	}
	return 0, 0, false
}

func waitForPost(t *testing.T, h *testkit.Harness, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.App.DrainPosts(h.Now) > 0 {
			h.Render()
		}
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for async UI Post callback")
}

func TestS2MultiQuestionAskUserInteractiveFlow(t *testing.T) {
	var mu sync.Mutex
	var gotID string
	var gotAns app.ApprovalAnswer
	var gotCount int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/approvals/") {
			var ans app.ApprovalAnswer
			if err := json.NewDecoder(r.Body).Decode(&ans); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotID = strings.TrimPrefix(r.URL.Path, "/v1/approvals/")
			gotAns = ans
			gotCount++
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(app.Approval{ID: gotID})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	home := t.TempDir()
	client := NewClient(home, srv.URL, "test-token")
	root := NewRoot(client, Options{HomeDir: home})
	defer root.Close()

	args := json.RawMessage(`{
		"questions": [
			{
				"question": "选择存储方案",
				"options": [
					"JSON 文件",
					"SQLite WAL (Recommended)",
					"PostgreSQL",
					"Redis 缓存",
					"纯内存"
				]
			},
			{
				"question": "需要启用哪些校验？",
				"multiSelect": true,
				"options": ["单元测试", "竞态检测", "OpenAPI 校验"]
			}
		]
	}`)
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_q", Title: "ask-user", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Runs:    []app.Run{{ID: "r_q", State: "waiting"}},
		Approvals: []app.Approval{{
			ID:     "appr_q_multi",
			RunID:  "r_q",
			Tool:   "ask_user",
			Kind:   "question",
			Reason: "需要确认实现细节",
			Args:   args,
		}},
	})

	// Compact height forces Q1's 5 options + custom row to scroll with a ↓ edge cue.
	h := testkit.New(84, 15, root, theme.Default(false), BuildKeymap())
	qw := root.Shell().QuestionWizard()
	if qw == nil {
		t.Fatal("expected QuestionWizard initialized for pending ask_user approval")
	}
	if qw.OptionCursor(0) != 1 {
		t.Fatalf("expected (Recommended) option #2 auto-focused (cursor=1), got %d", qw.OptionCursor(0))
	}
	plainQ1 := h.PlainText()
	if !strings.Contains(plainQ1, "选择存储方案") || !strings.Contains(plainQ1, "↓") {
		t.Fatalf("expected Q1 prompt and scroll-down hint in compact dock:\n%s", plainQ1)
	}

	// Move down once to PostgreSQL (index 2), verify cursor/scroll, press Enter -> auto-advance to Q2.
	h.Press(input.KeyEvent{Code: input.KeyDown})
	if qw.OptionCursor(0) != 2 {
		t.Fatalf("expected cursor=2 after KeyDown, got %d", qw.OptionCursor(0))
	}
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if qw.Step() != 1 {
		t.Fatalf("expected auto-advance to Q2 (step=1), got %d", qw.Step())
	}

	// Q2 multiSelect: toggle option 0 & option 1 via Space, then type custom note.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: " "})
	h.Press(input.KeyEvent{Code: input.KeyDown})
	h.Press(input.KeyEvent{Code: input.KeyText, Text: " "})
	plainQ2 := h.PlainText()
	if !strings.Contains(plainQ2, "✓  单元测试") || !strings.Contains(plainQ2, "✓  竞态检测") {
		t.Fatalf("expected checked boxes for Q2 multi-select:\n%s", plainQ2)
	}
	h.Type("extra-check")
	if qw.CustomText(1) != "extra-check" {
		t.Fatalf("expected direct typing to focus custom row, got %q", qw.CustomText(1))
	}

	// Enter advances to confirm summary tab.
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if !qw.OnSummary() {
		t.Fatalf("expected confirm summary tab (step=2), got %d", qw.Step())
	}
	summaryPlain := h.PlainText()
	if !strings.Contains(summaryPlain, "PostgreSQL") || !strings.Contains(summaryPlain, "extra-check") {
		t.Fatalf("expected summary tab to list both Q1 and Q2 answers:\n%s", summaryPlain)
	}

	// Shift+Tab navigates back to Q2, Tab returns to summary.
	h.Press(input.KeyEvent{Code: input.KeyTab, Mod: input.ModShift})
	if qw.Step() != 1 {
		t.Fatalf("expected Shift+Tab back to Q2, got %d", qw.Step())
	}
	h.Press(input.KeyEvent{Code: input.KeyTab})
	if !qw.OnSummary() {
		t.Fatalf("expected Tab back to summary, got %d", qw.Step())
	}

	// Enter on summary submits structured Q1/A1/Q2/A2 note.
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return gotCount == 1 && !root.approvalSending
	})

	mu.Lock()
	defer mu.Unlock()
	if gotID != "appr_q_multi" || !gotAns.Approve || gotAns.Scope != "allow_once" {
		t.Fatalf("unexpected approval submission: id=%s ans=%+v", gotID, gotAns)
	}
	wantNote := "Q1: 选择存储方案\nA1: PostgreSQL\n\nQ2: 需要启用哪些校验？\nA2: 单元测试; 竞态检测; extra-check"
	if gotAns.Note != wantNote {
		t.Fatalf("unexpected formatted note:\ngot:  %q\nwant: %q", gotAns.Note, wantNote)
	}
}

func TestS2SingleQuestionQuickDigitEscAndFallback(t *testing.T) {
	var mu sync.Mutex
	var answers []app.ApprovalAnswer
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ans app.ApprovalAnswer
		_ = json.NewDecoder(r.Body).Decode(&ans)
		mu.Lock()
		answers = append(answers, ans)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(app.Approval{ID: "ok"})
	}))
	defer srv.Close()

	home := t.TempDir()
	root := NewRoot(NewClient(home, srv.URL, "tok"), Options{HomeDir: home})
	defer root.Close()

	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_1", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Runs:    []app.Run{{ID: "r_1", State: "waiting"}},
		Approvals: []app.Approval{{
			ID: "appr_single", RunID: "r_1", Tool: "ask_user", Kind: "question",
			Args: json.RawMessage(`{"questions":[{"question":"是否继续？","options":["立即执行","仅生成计划"]}]}`),
		}},
	})
	h := testkit.New(90, 20, root, theme.Default(false), BuildKeymap())
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "2"})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(answers) == 1 && !root.approvalSending
	})
	if !answers[0].Approve || answers[0].Note != "仅生成计划" {
		t.Fatalf("expected digit 2 to submit second option, got %+v", answers[0])
	}

	// Second question with malformed JSON args still renders fallback cleanly and Esc skips.
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_1", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Runs:    []app.Run{{ID: "r_2", State: "waiting"}},
		Approvals: []app.Approval{{
			ID: "appr_bad", RunID: "r_2", Tool: "ask_user", Kind: "question",
			Reason: "fallback reason",
			Args:   json.RawMessage(`{invalid`),
		}},
	})
	h.App.StepFrame(h.Now, true)
	if !strings.Contains(h.PlainText(), "Proceed with recommended approach") {
		t.Fatalf("expected graceful fallback option:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(answers) == 2 && !root.approvalSending
	})
	if answers[1].Approve || answers[1].Scope != "deny" {
		t.Fatalf("expected Esc to skip/deny question, got %+v", answers[1])
	}
}

func TestS2InlineTodoLiveStripQueuedInputsAndWithdraw(t *testing.T) {
	var mu sync.Mutex
	var deletedPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/runs/") {
			mu.Lock()
			deletedPaths = append(deletedPaths, r.URL.Path)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/11") {
				_ = json.NewEncoder(w).Encode(app.RunInput{ID: 11, RunID: "r1", Kind: "steering", Text: "先改路由层"})
				return
			}
			_ = json.NewEncoder(w).Encode(app.RunInput{ID: 12, RunID: "r1", Kind: "followup", Text: "补完单测"})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	home := t.TempDir()
	root := NewRoot(NewClient(home, srv.URL, "tok"), Options{HomeDir: home})
	defer root.Close()

	// 1. Idle session with completed todos -> 0 live strip rows (zero idle chrome).
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_live", Title: "cobo", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Todos:   []app.TodoItem{{ID: "t1", Content: "已完成任务", Status: "completed"}},
	})
	if rows := root.Shell().Todos().Rows(); rows != 0 {
		t.Fatalf("expected 0 strip rows when idle and all todos completed, got %d", rows)
	}

	// 2. Active run requesting first token without tools/todos -> quiet telemetry + elapsed timer, no forbidden words.
	h := testkit.New(100, 26, root, theme.Default(false), BuildKeymap())
	h.App.OnAction(root.HandleAction)
	started := h.Now.Add(-12 * time.Second).UTC().Format(time.RFC3339)
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_live", Title: "cobo", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Runs:    []app.Run{{ID: "r1", State: "running", Started: started}},
		Partial: app.Partial{RunID: "r1", Revision: 1, Phase: "requesting"},
	})
	root.activeRunStart = h.Now.Add(-12 * time.Second)
	h.App.StepFrame(h.Now, true)
	reqPlain := h.PlainText()
	if !strings.Contains(reqPlain, "Thinking…") || !strings.Contains(reqPlain, "12s") {
		t.Fatalf("expected calm Thinking strip with elapsed clock 12s:\n%s", reqPlain)
	}
	if strings.Contains(reqPlain, "first token") || strings.Contains(reqPlain, "首字") {
		t.Fatalf("live strip must never expose API protocol jargon:\n%s", reqPlain)
	}

	// 3. Retrying phase shows attempt count.
	root.state.ApplyPartial(app.Partial{RunID: "r1", Revision: 2, Phase: "retrying", Attempt: 2})
	h.App.StepFrame(h.Now, true)
	if !strings.Contains(h.PlainText(), "Retrying (attempt 2)") {
		t.Fatalf("expected retrying strip with attempt 2:\n%s", h.PlainText())
	}

	// 4. Incomplete todos + 2 queued inputs (steering + followup).
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_live", Title: "cobo", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Runs:    []app.Run{{ID: "r1", State: "running", Started: started}},
		Todos: []app.TodoItem{
			{ID: "t1", Content: "梳理协议字段", Status: "completed"},
			{ID: "t2", Content: "实现撤回接口", Status: "in_progress"},
			{ID: "t3", Content: "补充回归测试", Status: "pending"},
		},
		PendingInputs: []app.RunInput{
			{ID: 11, RunID: "r1", Kind: "steering", Text: "先改路由层"},
			{ID: 12, RunID: "r1", Kind: "followup", Text: "补完单测"},
		},
	})
	root.activeRunStart = h.Now.Add(-12 * time.Second)
	h.App.StepFrame(h.Now, true)
	stripPlain := h.PlainText()
	if !strings.Contains(stripPlain, "1/3") || !strings.Contains(stripPlain, "实现撤回接口") {
		t.Fatalf("expected collapsed 1-line todo strip:\n%s", stripPlain)
	}
	if strings.Contains(stripPlain, "补充回归测试") {
		t.Fatalf("collapsed todo strip should not show pending row:\n%s", stripPlain)
	}
	if !strings.Contains(stripPlain, "Steer") || !strings.Contains(stripPlain, "Follow-up") || !strings.Contains(stripPlain, " Withdraw ") {
		t.Fatalf("expected steering & followup queued rows with Withdraw pill:\n%s", stripPlain)
	}

	// Ctrl+X u expands inline todos; clicking TodoStrip node collapses back.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "x", Mod: input.ModCtrl})
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "u"})
	if !root.Shell().Todos().Expanded() || !strings.Contains(h.PlainText(), "补充回归测试") {
		t.Fatalf("expected Ctrl+X u to expand inline todos:\n%s", h.PlainText())
	}
	tx, ty, ok := findHitCell(h, uint32(root.Shell().Todos().Node().ID()))
	if !ok {
		t.Fatal("expected TodoStrip hit cell registered")
	}
	h.Click(tx, ty)
	if root.Shell().Todos().Expanded() {
		t.Fatal("expected clicking todo strip to collapse inline todos")
	}

	// Click [撤回] on row 0 (steering input ID=11) -> HTTP DELETE + restores text + sets SteerMode=true.
	wx, wy, ok := findHitCell(h, root.Shell().Queue().WithdrawHitID(0))
	if !ok {
		t.Fatal("expected QueueStrip withdraw hit cell for [撤回]")
	}
	h.Click(wx, wy)
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(deletedPaths) == 1 && len(root.state.Snap.PendingInputs) == 1
	})
	if deletedPaths[0] != "/v1/runs/r1/inputs/11" {
		t.Fatalf("unexpected DELETE path: %s", deletedPaths[0])
	}
	if root.composer.Buf.Text() != "先改路由层" || !root.composer.SteerMode {
		t.Fatalf("expected steering text restored with SteerMode=true, got text=%q steer=%v", root.composer.Buf.Text(), root.composer.SteerMode)
	}

	// Ctrl+X w withdraws latest remaining queued input (ID=12) and appends into composer.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "x", Mod: input.ModCtrl})
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "w"})
	waitForPost(t, h, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(deletedPaths) == 2 && len(root.state.Snap.PendingInputs) == 0
	})
	if deletedPaths[1] != "/v1/runs/r1/inputs/12" {
		t.Fatalf("unexpected second DELETE path: %s", deletedPaths[1])
	}
	if !strings.Contains(root.composer.Buf.Text(), "补完单测") {
		t.Fatalf("expected second withdrawn input restored into composer, got %q", root.composer.Buf.Text())
	}

	// 5. SessionState.ApplyEvent folding for input.accepted, input.withdrawn, message.added, and run.completed.
	st := NewSessionState(app.Snapshot{Runs: []app.Run{{ID: "r2", State: "running"}}})
	inA, _ := json.Marshal(app.RunInput{ID: 21, RunID: "r2", Kind: "followup", Text: "alpha"})
	inB, _ := json.Marshal(app.RunInput{ID: 22, RunID: "r2", Kind: "steering", Text: "beta"})
	inC, _ := json.Marshal(app.RunInput{ID: 23, RunID: "r2", Kind: "followup", Text: "gamma"})
	st.ApplyEvent(app.Event{ID: 1, RunID: "r2", Type: "input.accepted", Data: inA})
	st.ApplyEvent(app.Event{ID: 2, RunID: "r2", Type: "input.accepted", Data: inA}) // dedup by ID
	st.ApplyEvent(app.Event{ID: 3, RunID: "r2", Type: "input.accepted", Data: inB})
	st.ApplyEvent(app.Event{ID: 4, RunID: "r2", Type: "input.accepted", Data: inC})
	if len(st.Snap.PendingInputs) != 3 {
		t.Fatalf("expected 3 deduped pending inputs, got %+v", st.Snap.PendingInputs)
	}
	st.ApplyEvent(app.Event{ID: 5, RunID: "r2", Type: "input.withdrawn", Data: inB})
	if len(st.Snap.PendingInputs) != 2 || st.Snap.PendingInputs[0].ID != 21 || st.Snap.PendingInputs[1].ID != 23 {
		t.Fatalf("expected input 22 withdrawn, got %+v", st.Snap.PendingInputs)
	}
	userMsg, _ := json.Marshal(agent.Entry{Seq: 1, Message: agent.Message{Role: "user", Text: "alpha"}})
	st.ApplyEvent(app.Event{ID: 6, RunID: "r2", Type: "message.added", Data: userMsg})
	if len(st.Snap.PendingInputs) != 1 || st.Snap.PendingInputs[0].ID != 23 {
		t.Fatalf("expected matching user message to pop input 21, got %+v", st.Snap.PendingInputs)
	}
	runDone, _ := json.Marshal(app.Run{ID: "r2", State: "completed"})
	st.ApplyEvent(app.Event{ID: 7, RunID: "r2", Type: "run.completed", Data: runDone})
	if len(st.Snap.PendingInputs) != 0 {
		t.Fatalf("expected terminal run.completed to clear pending inputs, got %+v", st.Snap.PendingInputs)
	}
}

func TestS2UntrustedWorkspaceBannerOpenAndDismiss(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/workspaces/trust" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(app.WorkspaceTrust{
				Workspace:  "/tmp/untrusted-repo",
				HasProject: true,
				Trusted:    false,
				ConfigHash: "sha256:test",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	home := t.TempDir()
	root := NewRoot(NewClient(home, srv.URL, "tok"), Options{HomeDir: home})
	defer root.Close()
	root.SetSnapshot(app.Snapshot{
		Session: app.Session{ID: "s_t", Workspace: "/tmp/untrusted-repo", Mode: "workspace-write"},
	})
	root.SetWorkspaceTrust(app.WorkspaceTrust{
		Workspace:  "/tmp/untrusted-repo",
		HasProject: true,
		Trusted:    false,
	})
	h := testkit.New(96, 22, root, theme.Default(false), BuildKeymap())
	if !strings.Contains(h.PlainText(), "Untrusted workspace config detected") {
		t.Fatalf("expected untrusted workspace warning strip:\n%s", h.PlainText())
	}

	// Clicking the banner opens the /trust overlay.
	tb := root.Shell().TrustBannerNode()
	if tb == nil || len(tb.Children()) < 3 {
		t.Fatalf("expected mounted TrustBanner with message + action + dismiss children")
	}
	ox, oy, ok := findHitCell(h, uint32(tb.Children()[1].ID()))
	if !ok {
		t.Fatal("expected TrustBanner text hit cell registered")
	}
	h.Click(ox, oy)
	waitForPost(t, h, func() bool { return h.App.HasOverlay() })
	h.Press(input.KeyEvent{Code: input.KeyEscape})
	if h.App.HasOverlay() {
		t.Fatal("expected Esc to close trust overlay")
	}

	// Clicking × dismisses the banner without blocking work.
	dismissNode := tb.Children()[len(tb.Children())-1]
	dx, dy, ok := findHitCell(h, uint32(dismissNode.ID()))
	if !ok {
		t.Fatal("expected TrustBanner dismiss × hit cell registered")
	}
	h.Click(dx, dy)
	if root.showTrustStrip() || strings.Contains(h.PlainText(), "Untrusted workspace config detected") {
		t.Fatalf("expected clicking × to dismiss trust strip:\n%s", h.PlainText())
	}

	// Switching to a different untrusted workspace resets dismiss state.
	root.SetWorkspaceTrust(app.WorkspaceTrust{
		Workspace:  "/tmp/another-untrusted",
		HasProject: true,
		Trusted:    false,
	})
	if !root.showTrustStrip() {
		t.Fatal("expected workspace switch to re-show untrusted strip")
	}
}

func TestS2ParallelSubagentTreeAndSpillNameSafety(t *testing.T) {
	snap := app.Snapshot{
		Session: app.Session{ID: "s_sub", Title: "sub", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Runs:    []app.Run{{ID: "r_sub", State: "running"}},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "并行检查代码"}},
			{Seq: 2, Message: agent.Message{
				Role: "assistant",
				Calls: []agent.Call{
					{ID: "c1", Name: "run_subagent", Args: json.RawMessage(`{"role":"explore","task":"扫描路由层"}`)},
					{ID: "c2", Name: "run_subagent", Args: json.RawMessage(`{"role":"explore","task":"扫描存储层"}`)},
					{ID: "c3", Name: "run_subagent", Args: json.RawMessage(`{"role":"review","task":"审计权限边界"}`)},
				},
			}},
		},
		Tools: []app.ToolRecord{
			{ID: "c1", Name: "run_subagent", RunID: "r_sub", State: "running"},
			{ID: "c2", Name: "run_subagent", RunID: "r_sub", State: "running"},
			{ID: "c3", Name: "run_subagent", RunID: "r_sub", State: "running"},
		},
		Subagents: []app.SubagentEvent{
			{ID: "sa1", CallID: "c1", Role: "explore", Model: "deepseek-chat", Turn: 2, Phase: "running", Task: "扫描路由层"},
			{ID: "sa2", CallID: "c2", Role: "explore", Model: "deepseek-chat", Turn: 1, Phase: "running", Task: "扫描存储层"},
			{ID: "sa3", CallID: "c3", Role: "review", Model: "deepseek-reasoner", Turn: 3, Phase: "running", Task: "审计权限边界"},
		},
	}

	root := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer root.Close()
	root.SetSnapshot(snap)

	h := testkit.New(116, 26, root, theme.Default(false), BuildKeymap())
	wide := h.PlainText()
	for _, want := range []string{"explore", "扫描路由层", "t2 · deepseek-chat", "扫描存储层", "t1 · deepseek-chat", "review", "审计权限边界", "t3 · deepseek-reasoner"} {
		if !strings.Contains(wide, want) {
			t.Fatalf("missing %q in wide parallel subagent plate:\n%s", want, wide)
		}
	}
	if strings.Contains(wide, "├─") || strings.Contains(wide, "└─") {
		t.Fatalf("expected unified Swiss subagent plate without legacy ├─/└─ chrome:\n%s", wide)
	}

	// Narrow screen hides model suffix to preserve role + task + turn clarity.
	h.Resize(58, 22)
	narrow := h.PlainText()
	if strings.Contains(narrow, "deepseek-reasoner") {
		t.Fatalf("expected narrow screen to drop subagent model name:\n%s", narrow)
	}
	if !strings.Contains(narrow, "explore") || !strings.Contains(narrow, "t2") || !strings.Contains(narrow, "review") || !strings.Contains(narrow, "t3") {
		t.Fatalf("expected role and turn count preserved on narrow screen:\n%s", narrow)
	}

	// @spill/ filename extractor & path-traversal rejection.
	cases := []struct {
		in, want string
	}{
		{"output truncated -> see @spill/call_1.log for full log", "call_1.log"},
		{"full output in `@spill/call_2.log`", "call_2.log"},
		{`saved "@spill/out-9.txt"`, "out-9.txt"},
		{"完整日志见 @spill/zh.log。", "zh.log"},
		{"no spill marker here", ""},
		{"empty @spill/ foo", ""},
		{"traversal @spill/../secret.txt", ""},
		{"nested @spill/sub/file.log", ""},
	}
	for _, tc := range cases {
		if got := extractSpillName(tc.in); got != tc.want {
			t.Errorf("extractSpillName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestS2NarrowAndWideLayoutRegression(t *testing.T) {
	sizes := [][2]int{{56, 16}, {76, 20}, {120, 30}}
	checkBuf := func(t *testing.T, label string, h *testkit.Harness, w, rows int, mustContain ...string) {
		t.Helper()
		lines := h.Lines()
		if len(lines) != rows {
			t.Fatalf("%s (%dx%d): expected %d lines, got %d", label, w, rows, rows, len(lines))
		}
		for i, ln := range lines {
			if !utf8.ValidString(ln) {
				t.Fatalf("%s (%dx%d): invalid UTF-8 on line %d: %q", label, w, rows, i, ln)
			}
		}
		plain := h.PlainText()
		for _, want := range mustContain {
			if !strings.Contains(plain, want) {
				t.Fatalf("%s (%dx%d): missing %q:\n%s", label, w, rows, want, plain)
			}
		}
	}

	for _, sz := range sizes {
		w, rows := sz[0], sz[1]
		root := NewRoot(nil, Options{HomeDir: t.TempDir()})

		// 1. Welcome state.
		root.SetSnapshot(app.Snapshot{
			Session: app.Session{ID: "s_w", Title: "中文工作区", Workspace: "/workspace/中文项目", Mode: "workspace-write"},
		})
		h := testkit.New(w, rows, root, theme.Default(false), BuildKeymap())
		checkBuf(t, "welcome", h, w, rows, "cobo")

		// 2. Active transcript + trust + todo + queued input strips.
		root.SetWorkspaceTrust(app.WorkspaceTrust{Workspace: "/workspace/中文项目", HasProject: true, Trusted: false})
		root.SetSnapshot(app.Snapshot{
			Session: app.Session{ID: "s_w", Title: "中文工作区", Workspace: "/workspace/中文项目", Mode: "workspace-write"},
			Runs:    []app.Run{{ID: "r1", State: "running"}},
			Messages: []agent.Entry{
				{Seq: 1, Message: agent.Message{Role: "user", Text: "检查 S2 窄屏布局"}},
				{Seq: 2, Message: agent.Message{Role: "assistant", Text: "正在逐项验证窄屏与宽屏断行。"}},
			},
			Todos:         []app.TodoItem{{ID: "t1", Content: "验证窄屏", Status: "in_progress"}},
			PendingInputs: []app.RunInput{{ID: 1, RunID: "r1", Kind: "followup", Text: "顺便检查 diff"}},
		})
		h.App.StepFrame(h.Now, true)
		checkBuf(t, "strips", h, w, rows, "cobo", "0/1", "顺便检查", " Withdraw ")

		// 3. Tool approval diff dock.
		root.SetSnapshot(app.Snapshot{
			Session: app.Session{ID: "s_w", Title: "审批测试", Workspace: "/workspace/proj", Mode: "workspace-write"},
			Runs:    []app.Run{{ID: "r1", State: "waiting"}},
			Approvals: []app.Approval{{
				ID: "a1", RunID: "r1", Tool: "edit_file",
				Reason: "修改核心配置文件需要人工确认以防破坏生产环境",
				Args:   json.RawMessage(`{"path":"main.go","old":"a := 1\n","new":"a := 2\n"}`),
			}},
		})
		h.App.StepFrame(h.Now, true)
		checkBuf(t, "approval", h, w, rows, "Approval", "main.go", "Allow once")

		// 4. Multi-question ask_user dock.
		root.SetSnapshot(app.Snapshot{
			Session: app.Session{ID: "s_w", Title: "提问测试", Workspace: "/workspace/proj", Mode: "workspace-write"},
			Runs:    []app.Run{{ID: "r1", State: "waiting"}},
			Approvals: []app.Approval{{
				ID: "q1", RunID: "r1", Tool: "ask_user", Kind: "question",
				Args: json.RawMessage(`{"questions":[{"question":"选择方案","options":["A (Recommended)","B"]},{"question":"第二题","multiSelect":true,"options":["X","Y"]}]}`),
			}},
		})
		h.App.StepFrame(h.Now, true)
		checkBuf(t, "question", h, w, rows, "选择方案", "A (Recommended)")

		root.Close()
	}
}
