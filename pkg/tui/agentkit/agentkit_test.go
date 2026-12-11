package agentkit_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type badgeBlockRenderer struct{}

func (badgeBlockRenderer) Measure(_ agentkit.Block, width int, _ *ui.MeasureCtx) int { return 1 }
func (badgeBlockRenderer) Paint(b agentkit.Block, r buffer.Rect, ctx *ui.PaintCtx) {
	ctx.Buf.DrawTextTrunc(r.X, r.Y, r.W, "[CUSTOM:"+b.Text+"]", ctx.Theme.Accent, color.None, buffer.AttrBold)
}

func TestShellEndToEndWelcomeStreamApprovalQuestionAndQueue(t *testing.T) {
	status := state.New(agentkit.RunStatus{
		Model:         "deepseek-chat",
		Mode:          "write",
		Workspace:     "cobo",
		Branch:        "main",
		ContextUsed:   12000,
		ContextWindow: 65536,
		CacheHitRatio: 0.85,
	})
	blocks := state.New([]agentkit.Block(nil))
	todos := state.New([]agentkit.TodoItem{
		{ID: "1", Content: "Read parser", Status: "completed"},
		{ID: "2", Content: "Fix edge case", Status: "in_progress"},
	})
	queue := state.New([]agentkit.QueuedInput{
		{ID: "q1", Text: "run race tests too", Steer: true},
	})
	untrusted := state.New(true)
	approval := state.New[*agentkit.ApprovalRequest](nil)
	question := state.New[*agentkit.QuestionSet](nil)

	var submitted []agentkit.SubmitEvent
	var decided agentkit.Decision
	var answered []string
	var withdrawn string

	slash := &edit.SlashProvider{Commands: func() []edit.SlashCommand {
		return []edit.SlashCommand{
			{Name: "/help", Description: "show shortcuts"},
			{Name: "/theme", Description: "pick theme"},
		}
	}}
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:       "TestAgent",
		Subtitle:    "Zero-dep pure Go agent TUI",
		Locale:      i18n.EnUS,
		Status:      status,
		Blocks:      blocks,
		Todos:       todos,
		Queue:       queue,
		Untrusted:   untrusted,
		Approval:    approval,
		Question:    question,
		Completions: []edit.AutocompleteProvider{slash},
		OnSubmit:    func(ev agentkit.SubmitEvent) { submitted = append(submitted, ev) },
		OnApprove: func(_ string, d agentkit.Decision) {
			decided = d
			approval.Set(nil)
		},
		OnAnswer: func(_ string, ans []string) {
			answered = ans
			question.Set(nil)
		},
		OnWithdrawQueue: func(q agentkit.QueuedInput) {
			withdrawn = q.ID
			queue.Set(nil)
		},
	})
	sh.Transcript().RegisterBlockRenderer("metric", badgeBlockRenderer{})

	rt := ui.NewRuntime(sh.Node(), theme.Builtins[0])
	defer rt.Close()
	h := testkit.New(90, 26, rt, theme.Builtins[0], nil)

	// 1. Blank session renders WelcomeView + TrustBanner + TodoStrip + QueueStrip.
	txt := h.PlainText()
	if !strings.Contains(txt, "TestAgent") || !strings.Contains(txt, "1/2") || !strings.Contains(txt, "Steer") {
		t.Fatalf("missing welcome/strips in initial render:\n%s", txt)
	}

	// 2. Focus composer, paste long snippet (folds to atomic pill), submit -> expands payload!
	rt.Focus().Focus(sh.Composer().Node(), h.Now)
	bigPaste := strings.Repeat("line of code\n", 8)
	h.Paste(bigPaste)
	if !strings.Contains(sh.Composer().Buf.Text(), "[paste #1") {
		t.Fatalf("expected long paste folded to atomic pill, got %q", sh.Composer().Buf.Text())
	}
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if len(submitted) != 1 || submitted[0].Text != strings.TrimSpace(bigPaste) {
		t.Fatalf("expected expanded payload on submit, got %+v", submitted)
	}

	// 3. Popover completion via "/" trigger.
	h.Type("/th")
	if !sh.Composer().CompletionOpen() {
		t.Fatal("expected completion popover open for /th")
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})
	if sh.Composer().CompletionOpen() {
		t.Fatal("expected Esc to dismiss completion popover")
	}
	sh.Composer().Clear()

	// 4. Populate transcript with all block types + incremental UpdateTail streaming.
	d := diffview.Compute("calc.go", "return a - b\n", "return a + b\n", false)
	blocks.Set([]agentkit.Block{
		{ID: "b1", Kind: agentkit.BlockUserTurn, Turn: 1, Text: "Fix calc.go"},
		{ID: "b2", Kind: agentkit.BlockReasoning, Text: "Checking sign operator."},
		{ID: "b3", Kind: agentkit.BlockToolGroup, Calls: []agentkit.ToolCall{
			{ID: "c1", Name: "read_file", Args: map[string]any{"path": "calc.go"}, State: "completed", DurationMs: 12},
			{ID: "c2", Name: "edit_file", Args: map[string]any{"path": "calc.go", "old": "a - b", "new": "a + b"}, State: "completed", DurationMs: 18},
		}},
		{ID: "b4", Kind: agentkit.BlockDiff, Diff: &d},
		{ID: "b5", Kind: agentkit.BlockSubagentTree, Subagents: []agentkit.SubagentInfo{
			{ID: "s1", Role: "explore", Model: "deepseek-chat", State: "completed", Turn: 2, Elapsed: 3 * time.Second},
		}},
		{ID: "b6", Kind: agentkit.BlockCustom, CustomKind: "metric", Text: "p99=1.2ms"},
		{ID: "b7", Kind: agentkit.BlockAssistant, Text: "Fixing", Streaming: true},
	})
	sh.Transcript().UpdateTail(agentkit.Block{ID: "b7", Kind: agentkit.BlockAssistant, Text: "Fixed `calc.go`.", Streaming: false})
	h.Render()
	out := h.PlainText()
	if !strings.Contains(out, "Fixed calc.go.") || !strings.Contains(out, "[CUSTOM:p99=1.2ms]") {
		t.Fatalf("missing transcript content:\n%s", out)
	}

	// Switch live locale to ZhCN -> ToolGroup narrative renders Chinese cleanly.
	rt.SetLocale(i18n.ZhCN)
	h.Render()
	if !strings.Contains(h.PlainText(), "读取 calc.go · 修改 calc.go") {
		t.Fatalf("expected ZhCN tool narrative after SetLocale:\n%s", h.PlainText())
	}

	// 5. Morph dock into ApprovalDock and press '1' (AllowOnce).
	approval.Set(&agentkit.ApprovalRequest{
		ID:       "ap1",
		ToolName: "shell",
		Headline: "Run go test ./...",
		Risk:     widget.ToneWarning,
	})
	h.Render()
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "1"})
	if decided.Kind != agentkit.DecisionAllowOnce || approval.Peek() != nil {
		t.Fatalf("expected AllowOnce decision, got %+v", decided)
	}

	// 6. Morph dock into multi-question QuestionWizard with (Recommended) + multi-select.
	question.Set(&agentkit.QuestionSet{
		ID: "qs1",
		Items: []agentkit.QuestionItem{
			{Question: "Mode?", Options: []string{"Fast", "Balanced (Recommended)"}, AllowCustom: true},
			{Question: "Checks?", Options: []string{"vet", "race", "bench"}, MultiSelect: true, AllowCustom: false},
		},
	})
	h.Render()
	// Q1 auto-focuses index 1 ("Balanced (Recommended)"); Enter advances to Q2.
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	// Q2 toggle index 0 ("vet"), move down, toggle index 1 ("race"), Enter -> summary, Enter -> submit.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: " "})
	h.Press(input.KeyEvent{Code: input.KeyDown})
	h.Press(input.KeyEvent{Code: input.KeyText, Text: " "})
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if len(answered) != 2 || answered[0] != "Balanced (Recommended)" || answered[1] != "vet; race" {
		t.Fatalf("unexpected QuestionWizard answers: %#v", answered)
	}
	_ = withdrawn
}

func TestShellScrollJumpDockedInRule(t *testing.T) {
	status := state.New(agentkit.RunStatus{
		Model:         "deepseek-flash",
		Mode:          "write",
		Workspace:     "cobo",
		ContextUsed:   8000,
		ContextWindow: 65536,
		CacheHitRatio: 0.84,
	})
	var blkList []agentkit.Block
	for i := range 25 {
		blkList = append(blkList,
			agentkit.Block{ID: fmt.Sprintf("u%d", i), Kind: agentkit.BlockUserTurn, Turn: i + 1, Text: fmt.Sprintf("Turn %d prompt", i+1)},
			agentkit.Block{ID: fmt.Sprintf("a%d", i), Kind: agentkit.BlockAssistant, Text: fmt.Sprintf("Answer body line for turn %d.", i+1)},
		)
	}
	blocks := state.New(blkList)
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:  "cobo",
		Locale: i18n.ZhCN,
		Status: status,
		Blocks: blocks,
	})
	rt := ui.NewRuntime(sh.Node(), theme.Builtins[1])
	rt.SetLocale(i18n.ZhCN)
	h := testkit.New(100, 20, rt, theme.Builtins[1], nil)
	h.Render()
	if !sh.Transcript().AtBottom() {
		t.Fatal("expected initial transcript at bottom")
	}

	// Scroll up: jump-to-bottom control should appear on the DockRule line (alongside model & ctx),
	// not floating over the transcript lines above it.
	sh.Transcript().ScrollToTop()
	h.Render()
	lines := h.Lines()
	ruleRow := -1
	for y, line := range lines {
		if strings.Contains(line, "deepseek-flash") && strings.Contains(line, "回到底部") {
			ruleRow = y
			break
		}
	}
	if ruleRow < 0 {
		t.Fatalf("expected jump-to-bottom control docked on status rule line:\n%s", h.PlainText())
	}
	// Clicking the docked jump-to-bottom badge returns to the bottom cleanly.
	jumpCol := strings.Index(lines[ruleRow], "↓")
	if jumpCol < 0 {
		t.Fatalf("missing jump arrow on rule row %q", lines[ruleRow])
	}
	// Measure display columns before '↓' to click the exact terminal cell.
	clickX := 0
	for _, r := range lines[ruleRow][:jumpCol] {
		if r > 0x7f && r != '●' && r != '─' && r != '·' && r != '↓' {
			clickX += 2
		} else {
			clickX++
		}
	}
	h.Click(clickX+1, ruleRow)
	h.Render()
	if !sh.Transcript().AtBottom() {
		t.Fatalf("expected clicking docked jump badge to scroll back to bottom (row=%d x=%d line=%q)", ruleRow, clickX+1, lines[ruleRow])
	}
}

func TestHybridGalleryStageGrid(t *testing.T) {
	narrow := agentkit.ComputeTapeGrid(60)
	if narrow.PadX != 1 || narrow.SpineOff != 0 || narrow.TextOff != 2 {
		t.Fatalf("unexpected narrow grid: %+v", narrow)
	}
	std := agentkit.ComputeTapeGrid(104)
	if std.PadX != 3 || std.FrameW != 98 || std.SpineOff != 3 || std.TextOff != 5 || std.DiffX != std.PadX {
		t.Fatalf("unexpected standard grid: %+v", std)
	}
	wide := agentkit.ComputeTapeGrid(156)
	if wide.FrameW != agentkit.MaxEditorialFrameW || wide.PadX != (156-agentkit.MaxEditorialFrameW)/2 {
		t.Fatalf("expected centered editorial stage at 156 cols, got %+v", wide)
	}
	if wide.DiffW != wide.FrameW || wide.DiffX != wide.PadX {
		t.Fatalf("expected inline diff strictly flush with 102-col Swiss silhouette (zero belly bulge), got %+v", wide)
	}
}

func TestTranscriptDiffCardPanAndModePill(t *testing.T) {
	longOld := "    // InputSummary is the first-arg visible in the tool header before backfill.\n    InputSummary string\n"
	longNew := "    // InputSummary seeds the tool header's Input slot and carries a long suffix PAN_TARGET_TAIL_OK.\n    InputSummary string\n"
	d := diffview.Compute("internal/tui/model.go", longOld, longNew, false)

	tv := agentkit.NewTranscriptView(nil)
	tv.SetBlocks([]agentkit.Block{
		{ID: "u1", Kind: agentkit.BlockUserTurn, Turn: 1, Text: "Update comment"},
		{ID: "d1", Kind: agentkit.BlockDiff, Diff: &d, Reasoning: "Align comment with backfill flow.", DurationMs: 22},
	})
	rt := ui.NewRuntime(tv.Node(), theme.Builtins[0])
	rt.SetLocale(i18n.EnUS)
	h := testkit.New(138, 16, rt, theme.Builtins[0], nil)
	h.Render()

	lines := h.Lines()
	// 1. Strict 102-col Swiss alignment: Diff card left rail aligns with UserTurn left rail!
	turnRailX, diffRailX := -1, -1
	diffHdrY := -1
	for y, ln := range lines {
		if strings.Contains(ln, "Update comment") || strings.Contains(ln, "01") {
			if idx := strings.Index(ln, "┃"); idx >= 0 && turnRailX < 0 {
				turnRailX = len([]rune(ln[:idx]))
			}
		}
		if strings.Contains(ln, "internal/tui/model.go") {
			if idx := strings.Index(ln, "┃"); idx >= 0 {
				diffRailX = len([]rune(ln[:idx]))
				diffHdrY = y
			}
		}
	}
	if turnRailX < 0 || diffRailX < 0 || turnRailX != diffRailX {
		t.Fatalf("expected Diff Card rail (%d) flush with UserTurn rail (%d):\n%s", diffRailX, turnRailX, h.PlainText())
	}
	if diffHdrY < 0 || !strings.Contains(lines[diffHdrY], " unified ") || !strings.Contains(lines[diffHdrY], "thinking") {
		t.Fatalf("expected long-line Diff Card header with unified pill and thinking tag, got %q", lines[diffHdrY])
	}

	// 2. Horizontal trackpad swipe pans inside BlockDiff without disturbing vertical scroll.
	for range 4 {
		h.App.Dispatch(input.MouseEvent{Kind: input.MouseWheelRight, X: diffRailX + 12, Y: diffHdrY + 2}, h.Now)
	}
	h.Render()
	if !strings.Contains(h.PlainText(), "PAN_TARGET_TAIL_OK") || !strings.Contains(h.PlainText(), "◂") {
		t.Fatalf("expected horizontal wheel swipe on BlockDiff to reveal PAN_TARGET_TAIL_OK:\n%s", h.PlainText())
	}

	// 3. Clicking the " unified " pill switches mode to " split " WITHOUT expanding Thinking rationale.
	hdrRunes := []rune(h.Lines()[diffHdrY])
	pillCol := strings.Index(h.Lines()[diffHdrY], " unified ")
	if pillCol < 0 {
		t.Fatalf("missing unified pill in header: %q", h.Lines()[diffHdrY])
	}
	pillX := len([]rune(h.Lines()[diffHdrY][:pillCol])) + 2
	_ = hdrRunes
	h.Click(pillX, diffHdrY)
	if !strings.Contains(h.Lines()[diffHdrY], " split ") {
		t.Fatalf("expected clicking unified pill to flip BlockDiff to split, got %q", h.Lines()[diffHdrY])
	}
	if tv.IsExpanded("d1") {
		t.Fatal("clicking mode pill must NOT accidentally expand/collapse the Diff Card")
	}
}

func TestApprovalDockTabStaysFocused(t *testing.T) {
	approval := state.New[*agentkit.ApprovalRequest](&agentkit.ApprovalRequest{
		ID:           "ap-tab",
		ToolName:     "edit_file",
		Headline:     "Confirm edit · calc.go",
		AllowSession: true,
		Risk:         widget.ToneWarning,
	})
	var got agentkit.Decision
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:    "cobo",
		Locale:   i18n.EnUS,
		Approval: approval,
		Blocks: state.New([]agentkit.Block{
			{ID: "u1", Kind: agentkit.BlockUserTurn, Turn: 1, Text: "fix calc"},
		}),
		OnApprove: func(_ string, d agentkit.Decision) {
			got = d
			approval.Set(nil)
		},
	})
	rt := ui.NewRuntime(sh.Node(), theme.Builtins[0])
	h := testkit.New(100, 24, rt, theme.Builtins[0], nil)
	h.Render()

	// Pressing Tab inside ApprovalDock must cycle choices rather than transferring focus to TranscriptView.
	h.Press(input.KeyEvent{Code: input.KeyTab})
	if sh.ApprovalDock() == nil || sh.ApprovalDock().Selected() != 1 {
		t.Fatalf("expected Tab to advance ApprovalDock selection to 1, got %v", sh.ApprovalDock())
	}
	h.Press(input.KeyEvent{Code: input.KeyTab, Mod: input.ModShift})
	if sh.ApprovalDock().Selected() != 0 {
		t.Fatalf("expected Shift+Tab to return ApprovalDock selection to 0, got %d", sh.ApprovalDock().Selected())
	}
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if got.Kind != agentkit.DecisionAllowOnce || approval.Peek() != nil {
		t.Fatalf("expected Enter after Tab to approve once, got %+v", got)
	}
}

func TestOverflowWrappingAcrossApprovalQuestionAndExpandedTodo(t *testing.T) {
	// 1) ApprovalDock wraps long shell commands so users never approve a truncated command.
	longCmd := "Run command · $ git diff --stat HEAD~3 && go test -race -count=1 ./internal/adapters/workspace/... ./pkg/tui/... --verify-flag=final-tail-token"
	ad := agentkit.NewApprovalDock(agentkit.ApprovalRequest{
		ID:       "a_long",
		ToolName: "shell",
		Headline: longCmd,
		Detail:   "Reason: shell commands touching external verification harnesses require explicit user confirmation before executing.",
	}, i18n.EnUS, nil)
	rtAd := ui.NewRuntime(ui.VStack(ui.Spacer(), ad.Node()), theme.Builtins[0])
	hAd := testkit.New(84, 24, rtAd, theme.Builtins[0], nil)
	hAd.Render()
	if out := hAd.PlainText(); !strings.Contains(out, "final-tail-token") || !strings.Contains(out, "before executing.") {
		t.Fatalf("ApprovalDock truncated long command or detail:\n%s", out)
	}

	// 2) QuestionWizard wraps long questions and long options in full.
	qw := agentkit.NewQuestionWizard(agentkit.QuestionSet{
		ID: "q_long",
		Items: []agentkit.QuestionItem{{
			Question: "Which execution strategy should we apply when migrating the workspace module path and updating the external Homebrew formula?",
			Options: []string{
				"(Recommended) Migrate go.mod to github.com/xcfyl/cobo and keep standalone pkg/tui purity checks green",
				"Keep cobo.local/agent temporarily and defer public go install support until v0.2.0 milestone",
			},
			AllowCustom: true,
		}},
	}, nil, nil)
	rtQw := ui.NewRuntime(ui.VStack(ui.Spacer(), qw.Node()), theme.Builtins[0])
	hQw := testkit.New(76, 24, rtQw, theme.Builtins[0], nil)
	hQw.Render()
	if out := hQw.PlainText(); !strings.Contains(out, "Homebrew") || !strings.Contains(out, "formula?") || !strings.Contains(out, "purity checks green") || !strings.Contains(out, "v0.2.0 milestone") {
		t.Fatalf("QuestionWizard truncated long question or option:\n%s", out)
	}

	// 3) Expanded TodoStrip wraps long CJK tasks cleanly with hanging indent.
	ts := agentkit.NewTodoStrip()
	ts.SetItems([]agentkit.TodoItem{
		{ID: "1", Status: "in_progress", Content: "重构终端所有弹窗与卡片的长文本溢出架构，确保在窄屏与宽屏下都能完整阅读关键内容而不被静默截断"},
	})
	ts.SetExpanded(true)
	rtTs := ui.NewRuntime(ui.VStack(ui.Spacer(), ts.Node()), theme.Builtins[0])
	hTs := testkit.New(72, 16, rtTs, theme.Builtins[0], nil)
	hTs.Render()
	if out := hTs.PlainText(); !strings.Contains(out, "不被静默截断") {
		t.Fatalf("expanded TodoStrip truncated long task text:\n%s", out)
	}
}

func TestShellTopBarSessionTitleDisplayAndClick(t *testing.T) {
	status := state.New(agentkit.RunStatus{
		SessionTitle: "pi-desktop",
		Workspace:    "~/Try/pi-desktop",
		Mode:         "write",
		DiffFiles:    2,
	})
	clicks := 0
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:          "cobo",
		Locale:         i18n.ZhCN,
		Status:         status,
		OnClickSession: func() { clicks++ },
	})
	rt := ui.NewRuntime(sh.Node(), theme.Builtins[0])
	defer rt.Close()
	h := testkit.New(116, 20, rt, theme.Builtins[0], nil)
	h.Render()

	// 1. Default session title equal to workspace basename stays clean and non-redundant.
	row0 := h.Lines()[0]
	if !strings.Contains(row0, "cobo · ~/Try/pi-desktop") || strings.Contains(row0, "pi-desktop · pi-desktop") {
		t.Fatalf("expected non-redundant default TopBar, got %q", row0)
	}

	// 2. Renamed CJK session title appears immediately beside workspace while preserving right chips.
	status.Set(agentkit.RunStatus{
		SessionTitle: "修复会话名称展示",
		Workspace:    "~/Try/pi-desktop",
		Mode:         "write",
		DiffFiles:    2,
	})
	h.Render()
	row0 = h.Lines()[0]
	if !strings.Contains(row0, "cobo · ~/Try/pi-desktop · 修复会话名称展示") {
		t.Fatalf("expected renamed session title in TopBar, got %q", row0)
	}
	if !strings.Contains(row0, "Δ2 · write") {
		t.Fatalf("expected right telemetry chips preserved in TopBar, got %q", row0)
	}

	// Clicking the rendered session title invokes OnClickSession; clicking row 1 does not.
	titleByteIdx := strings.Index(row0, "修复会话名称展示")
	clickX := 0
	for _, r := range row0[:titleByteIdx] {
		if r > 0x7f && r != '·' && r != '…' && r != 'Δ' && r != '⊕' {
			clickX += 2
		} else {
			clickX++
		}
	}
	h.Click(clickX+1, 1)
	if clicks != 0 {
		t.Fatalf("expected click on breathing row 1 to be ignored, got %d", clicks)
	}
	h.Click(clickX+1, 0)
	if clicks != 1 {
		t.Fatalf("expected click on TopBar session title to invoke OnClickSession, got %d", clicks)
	}

	// 3. Deep workspace path on narrow viewport compacts directory path so the full title fits.
	hNarrow := testkit.New(62, 20, rt, theme.Builtins[0], nil)
	status.Set(agentkit.RunStatus{
		SessionTitle: "修复会话名称展示",
		Workspace:    "~/Documents/Projects/acme/services/pi-desktop",
		Mode:         "write",
	})
	hNarrow.Render()
	narrowRow0 := hNarrow.Lines()[0]
	if !strings.Contains(narrowRow0, "…/pi-desktop · 修复会话名称展示") || !strings.Contains(narrowRow0, "write") {
		t.Fatalf("expected compacted workspace + full title on narrow TopBar, got %q", narrowRow0)
	}

	// 4. Empty workspace renders Brand · SessionTitle (branch).
	status.Set(agentkit.RunStatus{
		SessionTitle: "Sprint 1",
		Branch:       "feat/ui",
		Mode:         "write",
	})
	h.Render()
	row0 = h.Lines()[0]
	if !strings.Contains(row0, "cobo · Sprint 1 (feat/ui)") {
		t.Fatalf("expected workspace-less TopBar with session title and branch, got %q", row0)
	}
}

func TestCompletionPopoverWrapsWithoutEllipsisOrHeightJump(t *testing.T) {
	slash := &edit.SlashProvider{Commands: func() []edit.SlashCommand {
		return []edit.SlashCommand{
			{Name: "/permission", Description: "选择只读、工作区写入或完全访问沙箱模式并管理细粒度工具规则"},
			{Name: "/help", Description: "帮助"},
			{Name: "/clear", Description: "清空当前会话上下文并清屏（保留当前会话、模型与 Worktree）"},
		}
	}}
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:       "cobo",
		Locale:      i18n.ZhCN,
		Completions: []edit.AutocompleteProvider{slash},
	})
	rt := ui.NewRuntime(sh.Node(), theme.Builtins[0])
	defer rt.Close()
	h := testkit.New(62, 24, rt, theme.Builtins[0], nil)
	rt.Focus().Focus(sh.Composer().Node(), h.Now)

	h.Type("/")
	if !sh.Composer().CompletionOpen() {
		t.Fatal("expected completion popover open for /")
	}
	popSpan := func() (int, int) {
		top, bot := -1, -1
		for y, ln := range h.Lines() {
			if strings.Contains(ln, "╭") && top < 0 {
				top = y
			}
			if strings.Contains(ln, "╰") {
				bot = y
			}
		}
		return top, bot
	}

	out0 := h.PlainText()
	top0, bot0 := popSpan()
	if !strings.Contains(out0, "细粒度工具规则") || !strings.Contains(out0, "Worktree）") {
		t.Fatalf("narrow CompletionPopover should wrap all descriptions cleanly without truncation:\n%s", out0)
	}
	if top0 < 0 || bot0 < 0 {
		t.Fatalf("expected popover border in output:\n%s", out0)
	}
	for y := top0; y <= bot0; y++ {
		if strings.Contains(h.Lines()[y], "…") {
			t.Fatalf("CompletionPopover must not truncate descriptions with ellipsis on row %d: %q", y, h.Lines()[y])
		}
	}

	// Arrow down to short "/help" item -> popover height must stay 100% identical (zero jump).
	h.Press(input.KeyEvent{Code: input.KeyDown})
	top1, bot1 := popSpan()
	if top0 != top1 || bot0 != bot1 {
		t.Fatalf("CompletionPopover height jumped on selection change: before=(%d..%d) after=(%d..%d)", top0, bot0, top1, bot1)
	}
}

func BenchmarkStreaming500Turns(b *testing.B) {
	tv := agentkit.NewTranscriptView(agentkit.DefaultToolRegistry(i18n.EnUS))
	blocks := make([]agentkit.Block, 0, 1001)
	for i := range 500 {
		blocks = append(blocks,
			agentkit.Block{ID: fmt.Sprintf("u%d", i), Kind: agentkit.BlockUserTurn, Turn: i + 1, Text: "Explain incremental layout invalidation."},
			agentkit.Block{ID: fmt.Sprintf("a%d", i), Kind: agentkit.BlockAssistant, Text: "Each block caches its layout height inside a Fenwick tree for O(log N) scrolling."},
		)
	}
	blocks = append(blocks, agentkit.Block{ID: "live", Kind: agentkit.BlockAssistant, Text: "Streaming: ", Streaming: true})
	tv.SetBlocks(blocks)

	rt := ui.NewRuntime(ui.VStack(tv.Node().Flex(1)), theme.Builtins[0])
	h := testkit.New(120, 40, rt, theme.Builtins[0], nil)

	var sb strings.Builder
	sb.WriteString("Streaming: ")
	b.ResetTimer()
	for i := range b.N {
		if i%64 == 0 {
			sb.Reset()
			sb.WriteString("Streaming: ")
		}
		sb.WriteString("token ")
		tv.UpdateTail(agentkit.Block{ID: "live", Kind: agentkit.BlockAssistant, Text: sb.String(), Streaming: true})
		h.Render()
	}
}
