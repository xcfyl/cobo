package agentkit_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func TestDistillTurnStepsCoalescesReconAndSurfacesVerifyEvidence(t *testing.T) {
	reg := toolrender.NewLocalizedRegistry(i18n.ZhCN)
	steps := []agentkit.RawStep{
		{
			ID:        "s1",
			Seq:       2,
			Reasoning: "The user wants me to inspect cobo.",
			Calls: []agentkit.ToolCall{{
				ID:         "c1",
				Name:       "shell",
				Args:       map[string]any{"command": `cd cobo && go version; ls build 2>&1 | head`},
				State:      "completed",
				DurationMs: 25,
			}},
		},
		{
			ID:        "s2",
			Seq:       4,
			Reasoning: "Let me grep gallery flags.",
			Calls: []agentkit.ToolCall{{
				ID:         "c2",
				Name:       "shell",
				Args:       map[string]any{"command": `cd cobo && grep -rn "gallery" cmd/cobo-tui 2>/dev/null | head -20`},
				State:      "completed",
				DurationMs: 32,
			}},
		},
		{
			ID:        "s3",
			Seq:       6,
			Reasoning: "Try /tmp/cobo-shots first.",
			Calls: []agentkit.ToolCall{{
				ID:         "c3",
				Name:       "shell",
				Args:       map[string]any{"command": `cd cobo && mkdir -p /tmp/cobo-shots`},
				Result:     "mkdir: /tmp/cobo-shots: Operation not permitted",
				State:      "failed",
				DurationMs: 12,
			}},
		},
		{
			ID:        "s4",
			Seq:       8,
			Reasoning: "Sandbox blocked /tmp, run go test instead.",
			Calls: []agentkit.ToolCall{{
				ID:         "c4",
				Name:       "shell",
				Args:       map[string]any{"command": `cd cobo && go test ./pkg/tui/... 2>&1 | tail -40`},
				Result:     "ok  \tgithub.com/xcfyl/cobo/pkg/tui/render\t0.14s\nok  \tgithub.com/xcfyl/cobo/pkg/tui/scene\t0.18s\n",
				State:      "completed",
				DurationMs: 320,
			}},
		},
		{
			ID:        "s5",
			Seq:       10,
			Reasoning: "All checks passed. Summarize in Chinese.",
			Text:      "已经完成检查，所有测试通过。",
		},
	}

	res := agentkit.DistillTurnSteps(steps, "勘察 cobo 仓库基线", reg, false)
	// Expected Chronicle structure:
	//   [0] BlockWorkBeat (coalesces s1 recon + s2 recon + s3 recovered detour + s4 pre-verify reasoning)
	//   [1] BlockToolGroup (Tier 3 Verify: go test ./pkg/tui/... with Outcome Echo "2 个包通过")
	//   [2] BlockAssistant (Tier 4 Prose with attached s5 reasoning for X-Ray)
	if len(res.Blocks) != 3 {
		t.Fatalf("expected 3 distilled blocks (beat + verify + prose), got %d: %+v", len(res.Blocks), res.Blocks)
	}
	if res.Blocks[0].Kind != agentkit.BlockWorkBeat || res.Blocks[0].Beat == nil {
		t.Fatalf("block[0] want BlockWorkBeat, got %+v", res.Blocks[0])
	}
	beat := res.Blocks[0].Beat
	if beat.Title != "勘察 cobo 仓库基线" || beat.Commands != 3 || beat.RecoveredErrors != 1 || beat.HasUnresolvedError {
		t.Fatalf("unexpected distilled beat summary: %+v", beat)
	}
	if res.Blocks[1].Kind != agentkit.BlockToolGroup || len(res.Blocks[1].Calls) != 1 {
		t.Fatalf("block[1] want Tier-3 BlockToolGroup, got %+v", res.Blocks[1])
	}
	if !strings.Contains(res.Blocks[1].Calls[0].Outcome, "2 个包通过") {
		t.Fatalf("expected Outcome Echo on verify call, got %q", res.Blocks[1].Calls[0].Outcome)
	}
	if res.Blocks[2].Kind != agentkit.BlockAssistant || res.Blocks[2].Reasoning == "" {
		t.Fatalf("block[2] want BlockAssistant with attached X-Ray reasoning, got %+v", res.Blocks[2])
	}
}

func TestDistillTurnStepsKeepsUnresolvedFailureOpen(t *testing.T) {
	reg := toolrender.NewLocalizedRegistry(i18n.ZhCN)
	steps := []agentkit.RawStep{
		{
			ID:  "s1",
			Seq: 2,
			Calls: []agentkit.ToolCall{{
				ID:     "c1",
				Name:   "shell",
				Args:   map[string]any{"command": `ls /Users/dql`},
				Result: "ls: /Users/dql: Operation not permitted",
				State:  "failed",
			}},
		},
	}
	res := agentkit.DistillTurnSteps(steps, "", reg, false)
	if len(res.Blocks) != 1 || res.Blocks[0].Kind != agentkit.BlockToolGroup {
		t.Fatalf("unresolved failure must remain surfaced at Tier 3, got %+v", res.Blocks)
	}
	if !strings.Contains(res.Blocks[0].Calls[0].Outcome, "Operation not permitted") {
		t.Fatalf("expected failure outcome echo, got %q", res.Blocks[0].Calls[0].Outcome)
	}
}

func TestApprovalDockGraceWindowBlocksPrematureConfirm(t *testing.T) {
	approval := state.New[*agentkit.ApprovalRequest](nil)
	var decidedCount int
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:    "cobo",
		Locale:   i18n.ZhCN,
		Approval: approval,
		OnApprove: func(_ string, _ agentkit.Decision) {
			decidedCount++
			approval.Set(nil)
		},
	})
	rt := ui.NewRuntime(sh.Node(), theme.Builtins[0])
	defer rt.Close()
	h := testkit.New(90, 22, rt, theme.Builtins[0], nil)

	approval.Set(&agentkit.ApprovalRequest{
		ID:       "ap_grace",
		ToolName: "shell",
		Headline: "Run rm -rf build/",
		Risk:     widget.ToneDanger,
	})
	h.Render()

	// Premature buffered keypress 60ms after mount must be safely ignored.
	h.Advance(60 * time.Millisecond)
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "1"})
	if decidedCount != 0 || approval.Peek() == nil {
		t.Fatalf("approval grace guard failed to block premature confirm: decided=%d", decidedCount)
	}

	// After 250ms grace window elapses, intentional confirmation succeeds.
	h.Advance(220 * time.Millisecond)
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "1"})
	if decidedCount != 1 || approval.Peek() != nil {
		t.Fatalf("expected confirmation after grace window, decided=%d", decidedCount)
	}
}

func TestTranscriptDragSelectionCopiesLogicalTextAndTurnJump(t *testing.T) {
	blocks := state.New([]agentkit.Block{
		{ID: "u1", Kind: agentkit.BlockUserTurn, Turn: 1, Text: "First turn question"},
		{ID: "a1", Kind: agentkit.BlockAssistant, Text: "ALPHA_COPY_TARGET_TOKEN is rendered here."},
		{ID: "u2", Kind: agentkit.BlockUserTurn, Turn: 2, Text: "Second turn question"},
		{ID: "a2", Kind: agentkit.BlockAssistant, Text: strings.Repeat("Long filler line.\n\n", 18)},
	})
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:  "cobo",
		Locale: i18n.ZhCN,
		Blocks: blocks,
	})
	rt := ui.NewRuntime(sh.Node(), theme.Builtins[0])
	defer rt.Close()
	rt.SetLocale(i18n.ZhCN)
	h := testkit.New(90, 16, rt, theme.Builtins[0], nil)

	// Scroll to top and drag-select across ALPHA_COPY_TARGET_TOKEN.
	sh.Transcript().ScrollToTop()
	h.Render()

	targetY := -1
	startX := -1
	for y, line := range h.Lines() {
		if idx := strings.Index(line, "ALPHA_COPY_TARGET_TOKEN"); idx >= 0 {
			targetY = y
			startX = idx
			break
		}
	}
	if targetY < 0 {
		t.Fatalf("target token not found in transcript:\n%s", h.PlainText())
	}
	h.Term.ResetWritten()
	h.Drag(startX, targetY, startX+len("ALPHA_COPY_TARGET_TOKEN")-1, targetY)
	written := string(h.Term.Written())
	// InSSH=true in testkit emits OSC 52 clipboard sequence containing base64("ALPHA_COPY_TARGET_TOKEN").
	if !strings.Contains(written, "\x1b]52;c;") {
		t.Fatalf("expected drag-release to copy selection via OSC 52, written=%q", written)
	}
	if !strings.Contains(h.PlainText(), "已复制") {
		t.Fatalf("expected copied toast after drag selection:\n%s", h.PlainText())
	}

	// Turn quick-jump moves between Turn 1 and Turn 2 cleanly.
	if !sh.Transcript().JumpNextTurn() {
		t.Fatal("expected JumpNextTurn from top to jump to Turn 2")
	}
	h.Render()
	if sh.Transcript().List().ScrollOffset() == 0 {
		t.Fatal("expected non-zero scroll offset after JumpNextTurn")
	}
	if !sh.Transcript().JumpPrevTurn() {
		t.Fatal("expected JumpPrevTurn to return to Turn 1")
	}
	if sh.Transcript().List().ScrollOffset() != 0 {
		t.Fatalf("expected offset 0 after JumpPrevTurn, got %d", sh.Transcript().List().ScrollOffset())
	}
}

func TestAppleTerminalAutoQuietPulseZeroExtraTicks(t *testing.T) {
	sigStatus := state.New(agentkit.RunStatus{
		Model:   "deepseek-flash",
		Running: true,
		Phase:   "verifying",
		Elapsed: 5 * time.Second,
	})
	sigWB := state.New(agentkit.WorkbenchState{
		Active:      true,
		Phase:       "verifying",
		Headline:    "Run full test suite",
		ThoughtLine: "Checking pkg/tui race tests...",
		Elapsed:     5 * time.Second,
	})
	sigTodos := state.New([]agentkit.TodoItem{
		{ID: "1", Content: "Run full test suite", Status: "in_progress"},
	})
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Status:    sigStatus,
		Workbench: sigWB,
		Todos:     sigTodos,
	})
	rt := ui.NewRuntime(sh.Node(), theme.Builtins[0])
	defer rt.Close()

	appleCaps := term.DetectEnvCapabilities(func(k string) string {
		switch k {
		case "TERM_PROGRAM":
			return "Apple_Terminal"
		case "TERM":
			return "xterm-256color"
		default:
			return ""
		}
	})
	mt := term.NewMemory(100, 24, appleCaps)
	_, _ = mt.Enter(term.DefaultOptions())
	app, err := scene.NewApp(mt, rt, theme.Builtins[0], nil)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(100, 0)
	app.StepFrame(now, true)
	app.StepFrame(now.Add(10*time.Millisecond), false) // settle initial elapsedSec

	if !rt.ReducedMotion() {
		t.Fatal("expected Apple_Terminal without SyncOutput2026 to auto-enable ReducedMotion")
	}
	mt.ResetWritten()
	// Advance across 3 pulse steps (+200ms, +400ms, +600ms) within the same elapsed second:
	// Apple Terminal must emit ZERO timer-driven pulse repaints!
	for _, dt := range []time.Duration{200 * time.Millisecond, 400 * time.Millisecond, 600 * time.Millisecond} {
		app.StepFrame(now.Add(dt), false)
	}
	if len(mt.Written()) != 0 {
		t.Fatalf("expected 0 pulse bytes on Apple_Terminal during same second, got %d bytes (%q)", len(mt.Written()), string(mt.Written()))
	}
}

func TestDistillNeverEmitsEmptyGhostBeatsAndPreservesCausalOrder(t *testing.T) {
	reg := toolrender.NewLocalizedRegistry(i18n.ZhCN)
	steps := []agentkit.RawStep{
		// Step 1: reasoning + pure todo meta call (no visible tool calls) -> must NOT spawn empty beat!
		{
			ID:        "s0",
			Seq:       1,
			Reasoning: "First plan the steps with todo.",
			Calls:     []agentkit.ToolCall{{ID: "t0", Name: "todo", State: "completed"}},
		},
		// Step 2: prose + recon call -> prose appears BEFORE calls, recon coalesces with Step 3!
		{
			ID:        "s1",
			Seq:       2,
			Reasoning: "Announce start and inspect repo.",
			Text:      "开始检查代码结构。",
			Calls: []agentkit.ToolCall{
				{ID: "c1", Name: "shell", Args: map[string]any{"command": "for f in go.mod go.work; do head -5 $f; done"}, State: "completed", DurationMs: 12},
			},
		},
		// Step 3: more recon (awk/xargs/gh) -> merges into the SAME beat as Step 2!
		{
			ID:        "s2",
			Seq:       3,
			Reasoning: "Count lines with xargs wc and awk.",
			Calls: []agentkit.ToolCall{
				{ID: "c2", Name: "shell", Args: map[string]any{"command": "find pkg -name '*.go' | xargs wc -l | awk '{print $1}'"}, State: "completed", DurationMs: 18},
			},
		},
		// Step 4: reasoning + ShellMutate -> flushes beat, attaches reasoning to BlockToolGroup (NO empty ghost beat!).
		{
			ID:        "s3",
			Seq:       4,
			Reasoning: "Create output directory.",
			Calls: []agentkit.ToolCall{
				{ID: "c3", Name: "shell", Args: map[string]any{"command": "mkdir -p out"}, State: "completed", DurationMs: 5},
			},
		},
		// Step 5: reasoning + ShellVerify -> attaches reasoning to BlockToolGroup (NO empty ghost beat!).
		{
			ID:        "s4",
			Seq:       5,
			Reasoning: "Run unit tests now.",
			Calls: []agentkit.ToolCall{
				{ID: "c4", Name: "shell", Args: map[string]any{"command": "go test ./..."}, Result: "ok  a/b  0.1s\n", State: "completed", DurationMs: 110},
			},
		},
	}

	res := agentkit.DistillTurnSteps(steps, "", reg, false)
	// Expected EXACT sequence:
	//   [0] BlockAssistant ("开始检查代码结构。", Reasoning contains s0+s1)
	//   [1] BlockWorkBeat (Commands: 2 coalesced from s1+s2)
	//   [2] BlockToolGroup (mkdir -p out, Reasoning: "Create output directory.")
	//   [3] BlockToolGroup (go test ./..., Reasoning: "Run unit tests now.")
	if len(res.Blocks) != 4 {
		t.Fatalf("expected 4 blocks with ZERO empty ghost beats, got %d: %+v", len(res.Blocks), res.Blocks)
	}
	if res.Blocks[0].Kind != agentkit.BlockAssistant || res.Blocks[0].Text != "开始检查代码结构。" {
		t.Fatalf("block[0] must be BlockAssistant in causal order, got %+v", res.Blocks[0])
	}
	if res.Blocks[1].Kind != agentkit.BlockWorkBeat || res.Blocks[1].Beat == nil || res.Blocks[1].Beat.Commands != 2 {
		t.Fatalf("block[1] must coalesce s1+s2 recon into 1 beat (Commands=2), got %+v", res.Blocks[1])
	}
	if res.Blocks[2].Kind != agentkit.BlockToolGroup || res.Blocks[2].Reasoning != "Create output directory." {
		t.Fatalf("block[2] must be mkdir BlockToolGroup with attached reasoning, got %+v", res.Blocks[2])
	}
	if res.Blocks[3].Kind != agentkit.BlockToolGroup || res.Blocks[3].Reasoning != "Run unit tests now." {
		t.Fatalf("block[3] must be go test BlockToolGroup with attached reasoning, got %+v", res.Blocks[3])
	}

	// Verify Clean Chronicle hides BlockToolGroup.Reasoning, and X-Ray (SetShowReasoning(true)) reveals it!
	tv := agentkit.NewTranscriptView(reg)
	tv.SetBlocks(res.Blocks)
	rt := ui.NewRuntime(tv.Node(), theme.Builtins[0])
	rt.SetLocale(i18n.ZhCN)
	defer rt.Close()
	h := testkit.New(110, 26, rt, theme.Builtins[0], nil)
	clean := h.PlainText()
	if strings.Contains(clean, "Create output directory.") || strings.Contains(clean, "Run unit tests now.") {
		t.Fatalf("Clean Chronicle must hide tool-attached reasoning:\n%s", clean)
	}
	tv.SetShowReasoning(true)
	h.Render()
	xray := h.PlainText()
	if !strings.Contains(xray, "Create output directory.") || !strings.Contains(xray, "Run unit tests now.") {
		t.Fatalf("X-Ray mode must unfold tool-attached reasoning:\n%s", xray)
	}
}
