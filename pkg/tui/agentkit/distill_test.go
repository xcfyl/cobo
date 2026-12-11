package agentkit_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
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
	reg := toolrender.NewDefaultRegistry()
	steps := []agentkit.RawStep{
		// Consecutive typed read-only exploration (search + 2 reads) folds into ONE clue-rich beat.
		{
			ID:        "s1",
			Seq:       2,
			Reasoning: "Let me search gallery flags and inspect term/diff.",
			Calls: []agentkit.ToolCall{
				{
					ID:         "c1",
					Name:       "search",
					Args:       map[string]any{"pattern": "gallery", "path": "cmd/cobo-tui"},
					State:      "completed",
					DurationMs: 18,
				},
				{
					ID:         "c2",
					Name:       "read_file",
					Args:       map[string]any{"path": "pkg/tui/render/diff.go"},
					State:      "completed",
					DurationMs: 12,
				},
			},
		},
		{
			ID:        "s2",
			Seq:       4,
			Reasoning: "Also read term.go.",
			Calls: []agentkit.ToolCall{{
				ID:         "c3",
				Name:       "read_file",
				Args:       map[string]any{"path": "pkg/tui/term/term.go"},
				State:      "completed",
				DurationMs: 14,
			}},
		},
		// Edit file + verification shell command stand alone chronologically.
		{
			ID:        "s3",
			Seq:       6,
			Reasoning: "Patch term.go and run TUI unit tests.",
			Calls: []agentkit.ToolCall{
				{
					ID:         "c4",
					Name:       "edit_file",
					Args:       map[string]any{"path": "pkg/tui/term/term.go", "old": "false", "new": "true"},
					State:      "completed",
					DurationMs: 18,
				},
				{
					ID:         "c5",
					Name:       "shell",
					Args:       map[string]any{"command": `cd cobo && go test ./pkg/tui/... 2>&1 | tail -40`, "description": "Run TUI unit tests"},
					Result:     "ok  \tgithub.com/xcfyl/cobo/pkg/tui/render\t0.14s\nok  \tgithub.com/xcfyl/cobo/pkg/tui/scene\t0.18s\n",
					State:      "completed",
					DurationMs: 320,
				},
			},
		},
		// Final prose preceded by light persistent ◇ Thought anchor.
		{
			ID:                  "s4",
			Seq:                 8,
			Reasoning:           "All checks passed. Summarize clearly.",
			ReasoningDurationMs: 2400,
			Text:                "All checks passed and verified.",
		},
	}

	res := agentkit.DistillTurnSteps(steps, "", reg, false)
	// Expected single-stage Chronicle sequence:
	//   [0] BlockWorkBeat (clue-rich Explored diff.go, term.go · read 2 · search 1)
	//   [1] BlockToolGroup (edit_file)
	//   [2] BlockToolGroup (standalone shell command with OutcomeEcho "2 packages passed")
	//   [3] BlockReasoning (whisper-quiet clickable 1-line ◇ Thought · 2.4s)
	//   [4] BlockAssistant ("All checks passed and verified.")
	if len(res.Blocks) != 5 {
		t.Fatalf("expected 5 distilled blocks (explore + edit + cmd + thought + prose), got %d: %+v", len(res.Blocks), res.Blocks)
	}
	if res.Blocks[0].Kind != agentkit.BlockWorkBeat || res.Blocks[0].Beat == nil {
		t.Fatalf("block[0] want BlockWorkBeat, got %+v", res.Blocks[0])
	}
	beat := res.Blocks[0].Beat
	if beat.Reads != 2 || beat.Searches != 1 || len(beat.SampleFiles) < 2 || beat.SampleFiles[0] != "diff.go" || beat.SampleFiles[1] != "term.go" {
		t.Fatalf("expected concrete read filenames in beat, got %+v", beat)
	}
	hdr, _ := agentkit.FormatBeatHeader(i18n.EnUS, beat)
	if !strings.Contains(hdr, "Explored diff.go, term.go") {
		t.Fatalf("expected clue-rich beat header, got %q", hdr)
	}
	if res.Blocks[1].Kind != agentkit.BlockToolGroup || res.Blocks[1].Calls[0].Name != "edit_file" {
		t.Fatalf("block[1] want edit_file BlockToolGroup, got %+v", res.Blocks[1])
	}
	if res.Blocks[2].Kind != agentkit.BlockToolGroup || len(res.Blocks[2].Calls) != 1 || !strings.Contains(res.Blocks[2].Calls[0].Outcome, "2 packages passed") {
		t.Fatalf("block[2] want standalone shell with 2-pkg Outcome Echo, got %+v", res.Blocks[2])
	}
	if res.Blocks[3].Kind != agentkit.BlockReasoning || res.Blocks[3].DurationMs != 2400 {
		t.Fatalf("block[3] want persistent clickable BlockReasoning (2400ms), got %+v", res.Blocks[3])
	}
	if res.Blocks[4].Kind != agentkit.BlockAssistant || res.Blocks[4].Text != "All checks passed and verified." {
		t.Fatalf("block[4] want BlockAssistant, got %+v", res.Blocks[4])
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
	reg := toolrender.NewDefaultRegistry()
	steps := []agentkit.RawStep{
		// Step 1: reasoning + pure todo meta call (no visible tool calls) -> carries forward, ZERO ghost beat!
		{
			ID:        "s0",
			Seq:       1,
			Reasoning: "First plan the steps with todo.",
			Calls:     []agentkit.ToolCall{{ID: "t0", Name: "todo", State: "completed"}},
		},
		// Step 2: prose + 1 single read-only call -> emits ◇ Thought + prose BEFORE concrete 1-line ◇ Read!
		{
			ID:                  "s1",
			Seq:                 2,
			Reasoning:           "Announce start and inspect calc.go.",
			ReasoningDurationMs: 1500,
			Text:                "Starting repository inspection.",
			Calls: []agentkit.ToolCall{
				{ID: "c1", Name: "read_file", Args: map[string]any{"path": "pkg/calc/calc.go"}, State: "completed", DurationMs: 8},
			},
		},
		// Steps 3..7: 5 consecutive shell commands -> anti-flood folds oldest 3 into "3 earlier commands", keeps latest 2 standalone!
		{
			ID:    "s2",
			Seq:   3,
			Calls: []agentkit.ToolCall{{ID: "cmd1", Name: "shell", Args: map[string]any{"command": "go version"}, Result: "go1.24\n", State: "completed", DurationMs: 10}},
		},
		{
			ID:    "s3",
			Seq:   4,
			Calls: []agentkit.ToolCall{{ID: "cmd2", Name: "shell", Args: map[string]any{"command": "go env GOPATH"}, Result: "/go\n", State: "completed", DurationMs: 10}},
		},
		{
			ID:    "s4",
			Seq:   5,
			Calls: []agentkit.ToolCall{{ID: "cmd3", Name: "shell", Args: map[string]any{"command": "git status -s"}, Result: "M calc.go\n", State: "completed", DurationMs: 12}},
		},
		{
			ID:    "s5",
			Seq:   6,
			Calls: []agentkit.ToolCall{{ID: "cmd4", Name: "shell", Args: map[string]any{"command": "go vet ./...", "description": "Run go vet"}, State: "completed", DurationMs: 40}},
		},
		{
			ID:        "s6",
			Seq:       7,
			Reasoning: "Run unit tests now.",
			Calls: []agentkit.ToolCall{{
				ID:         "cmd5",
				Name:       "shell",
				Args:       map[string]any{"command": "go test ./...", "description": "Run all unit tests"},
				Result:     "ok  a/b  0.1s\n",
				State:      "completed",
				DurationMs: 110,
			}},
		},
	}

	res := agentkit.DistillTurnSteps(steps, "", reg, false)
	// Expected EXACT sequence:
	//   [0] BlockReasoning ("Thought · 1.5s", collapsed 1 line, text carries s0+s1)
	//   [1] BlockAssistant ("Starting repository inspection.")
	//   [2] BlockToolGroup (single concrete read_file pkg/calc/calc.go, NEVER anonymized to "Explored · read 1")
	//   [3] BlockWorkBeat (anti-flood "3 earlier commands" folding cmd1..cmd3)
	//   [4] BlockToolGroup (standalone cmd4 "Run go vet")
	//   [5] BlockToolGroup (standalone cmd5 "Run all unit tests" + ⎿ 1 packages passed)
	if len(res.Blocks) != 6 {
		t.Fatalf("expected 6 blocks with anti-flood + concrete single read + ◇ Thought, got %d: %+v", len(res.Blocks), res.Blocks)
	}
	if res.Blocks[0].Kind != agentkit.BlockReasoning || !strings.Contains(res.Blocks[0].Text, "First plan the steps") {
		t.Fatalf("block[0] must be persistent BlockReasoning carrying s0+s1, got %+v", res.Blocks[0])
	}
	if res.Blocks[1].Kind != agentkit.BlockAssistant || res.Blocks[1].Text != "Starting repository inspection." {
		t.Fatalf("block[1] must be BlockAssistant in causal order, got %+v", res.Blocks[1])
	}
	if res.Blocks[2].Kind != agentkit.BlockToolGroup || res.Blocks[2].Calls[0].Name != "read_file" {
		t.Fatalf("block[2] must promote single read_file to concrete BlockToolGroup, got %+v", res.Blocks[2])
	}
	if res.Blocks[3].Kind != agentkit.BlockWorkBeat || res.Blocks[3].Beat == nil || res.Blocks[3].Beat.Kind != "commands" || res.Blocks[3].Beat.Commands != 3 {
		t.Fatalf("block[3] must fold oldest 3 commands into anti-flood beat, got %+v", res.Blocks[3])
	}
	if res.Blocks[4].Kind != agentkit.BlockToolGroup || res.Blocks[4].Calls[0].ID != "cmd4" {
		t.Fatalf("block[4] must keep cmd4 standalone, got %+v", res.Blocks[4])
	}
	if res.Blocks[5].Kind != agentkit.BlockToolGroup || res.Blocks[5].Calls[0].ID != "cmd5" {
		t.Fatalf("block[5] must keep cmd5 standalone, got %+v", res.Blocks[5])
	}

	// Render default view: ◇ Thought · 1.5s visible (NO raw CoT leak!), concrete ◇ Read, ◇ 3 earlier commands, ▪ Run all unit tests.
	tv := agentkit.NewTranscriptView(reg)
	tv.SetBlocks(res.Blocks)
	rt := ui.NewRuntime(tv.Node(), theme.Builtins[0])
	rt.SetLocale(i18n.EnUS)
	defer rt.Close()
	h := testkit.New(110, 26, rt, theme.Builtins[0], nil)
	clean := h.PlainText()
	if !strings.Contains(clean, "◇ Thought") || !strings.Contains(clean, "1.5s") {
		t.Fatalf("expected whisper-quiet ◇ Thought anchor with right-aligned 1.5s:\n%s", clean)
	}
	if strings.Contains(clean, "First plan the steps") || strings.Contains(clean, "Run unit tests now.") {
		t.Fatalf("collapsed timeline must never leak raw CoT text:\n%s", clean)
	}
	if !strings.Contains(clean, "Read") || !strings.Contains(clean, "pkg/calc/calc.go") ||
		!strings.Contains(clean, "3 earlier commands") || !strings.Contains(clean, "Run all unit tests") ||
		!strings.Contains(clean, "thinking · 110ms") {
		t.Fatalf("expected Swiss verb/target alignment, thinking signifier, anti-flood beat, and standalone command:\n%s", clean)
	}
	if strings.Contains(clean, "⎿") {
		t.Fatalf("Chronicle Tape must use Cobo's own Telemetry Well rather than Claude's ⎿:\n%s", clean)
	}

	// Clicking ONLY the thought block expands ONLY that block in-place (not cmd5's reasoning).
	tv.ToggleExpand(res.Blocks[0].ID)
	h.Render()
	singleExp := h.PlainText()
	if !strings.Contains(singleExp, "First plan the steps") || strings.Contains(singleExp, "Run unit tests now.") {
		t.Fatalf("in-place thought toggle must expand only that thought block:\n%s", singleExp)
	}

	// Ctrl+R global X-Ray unfolds all reasoning across every block.
	tv.SetShowReasoning(true)
	h.Render()
	xray := h.PlainText()
	if !strings.Contains(xray, "Run unit tests now.") {
		t.Fatalf("X-Ray mode must unfold tool-attached reasoning:\n%s", xray)
	}
}

func TestLiveExplorationBeatStaysSingleLineWithZeroHeightJump(t *testing.T) {
	reg := toolrender.NewDefaultRegistry()
	liveSteps := []agentkit.RawStep{
		{
			ID:  "s1",
			Seq: 1,
			Calls: []agentkit.ToolCall{
				{ID: "c1", Name: "list_files", Args: map[string]any{"path": "pkg/tui"}, State: "completed", DurationMs: 8},
				{ID: "c2", Name: "read_file", Args: map[string]any{"path": "pkg/tui/term/term.go"}, State: "running"},
			},
		},
	}
	liveRes := agentkit.DistillTurnSteps(liveSteps, "", reg, true)
	if len(liveRes.Blocks) != 1 || liveRes.Blocks[0].Kind != agentkit.BlockWorkBeat || liveRes.Blocks[0].Beat.ActiveCall == nil {
		t.Fatalf("expected single live exploration beat in-place, got %+v", liveRes.Blocks)
	}

	tv := agentkit.NewTranscriptView(reg)
	tv.SetBlocks(liveRes.Blocks)
	rt := ui.NewRuntime(tv.Node(), theme.Builtins[0])
	defer rt.Close()
	h := testkit.New(100, 12, rt, theme.Builtins[0], nil)
	liveH := tv.List().ItemHeight(0)
	liveText := h.PlainText()
	// Live exploration beat must render calmly as ◇ Explored (never strobing ● Exploring
	// or flashing bright green/white for 10ms reads while the tail heartbeat owns motion).
	if !strings.Contains(liveText, "◇ Explored") || !strings.Contains(liveText, "term.go") || !strings.Contains(liveText, "list 1") {
		t.Fatalf("expected calm monotonic ◇ Explored row while active read runs:\n%s", liveText)
	}
	if strings.Contains(liveText, "● Exploring") {
		t.Fatalf("exploration beat must not flash ● Exploring:\n%s", liveText)
	}
	if tv.HasLiveBlock() {
		t.Fatal("exploration beat alone should not trigger 200ms pulse ticks")
	}

	// Settling c2 must preserve IDENTICAL row height, icon, verb, and target (zero strobe!).
	liveSteps[0].Calls[1].State = "completed"
	liveSteps[0].Calls[1].DurationMs = 11
	settledRes := agentkit.DistillTurnSteps(liveSteps, "", reg, false)
	tv.SetBlocks(settledRes.Blocks)
	h.Render()
	settledH := tv.List().ItemHeight(0)
	if liveH != settledH {
		t.Fatalf("expected zero height jump from live (%d) to settled (%d) exploration beat", liveH, settledH)
	}
	if settled := h.PlainText(); !strings.Contains(settled, "◇ Explored") || !strings.Contains(settled, "term.go") {
		t.Fatalf("expected settled clue-rich exploration line:\n%s", settled)
	}
}

func TestShellAndEditShareUnifiedStageXPlateAndCoralFailPolarity(t *testing.T) {
	reg := toolrender.NewDefaultRegistry()
	d := diffview.Compute("internal/tui/composer.go", "func (c *composer) String() string { return string(c.text) }\n", "func (c composer) String() string { return string(c.text) }\n", false)
	tv := agentkit.NewTranscriptView(reg)
	tv.SetBlocks([]agentkit.Block{
		{ID: "d1", Kind: agentkit.BlockDiff, Diff: &d},
		{ID: "s1", Kind: agentkit.BlockToolGroup, Calls: []agentkit.ToolCall{
			{
				ID: "c1", Name: "shell",
				Args:         map[string]any{"command": "go test ./internal/tui/ -count=1 2>&1 | tail -30"},
				OutcomeLines: []string{"FAIL\tgithub.com/dql/openagent/internal/tui\t0.463s", "FAIL"},
				OmittedLines: 27,
				State:        "completed",
				DurationMs:   1100,
			},
		}},
	})
	th := theme.Builtins[0]
	rt := ui.NewRuntime(tv.Node(), th)
	defer rt.Close()
	h := testkit.New(138, 16, rt, th, nil)
	h.Render()

	lines := h.Lines()
	editRailX, shellRailX, shellBodyRailX := -1, -1, -1
	failRowY := -1
	for y, ln := range lines {
		if strings.Contains(ln, "internal/tui/composer.go") {
			if idx := strings.Index(ln, "┃"); idx >= 0 {
				editRailX = len([]rune(ln[:idx]))
			}
		}
		if strings.Contains(ln, "go test ./internal/tui/") {
			if idx := strings.Index(ln, "┃"); idx >= 0 {
				shellRailX = len([]rune(ln[:idx]))
			}
		}
		if strings.Contains(ln, "FAIL") && strings.Contains(ln, "0.463s") {
			failRowY = y
			if idx := strings.Index(ln, "│"); idx >= 0 {
				shellBodyRailX = len([]rune(ln[:idx]))
			}
		}
	}
	if editRailX < 0 || shellRailX < 0 || editRailX != shellRailX || shellBodyRailX != editRailX {
		t.Fatalf("expected Edit (┃@%d) and Shell (┃@%d, │@%d) to lock onto identical stageX left rail:\n%s",
			editRailX, shellRailX, shellBodyRailX, h.PlainText())
	}
	if failRowY < 0 {
		t.Fatalf("missing FAIL row:\n%s", h.PlainText())
	}
	// Verify FAIL line receives coral Danger coloring even when shell exit code was masked by | tail.
	failIdx := strings.Index(lines[failRowY], "FAIL")
	failX := len([]rune(lines[failRowY][:failIdx]))
	if got := h.Cell(failX, failRowY).FG; got != th.Danger {
		t.Fatalf("expected piped FAIL line to render in Danger (%v), got %v", th.Danger, got)
	}
}

func TestExpandedToolCardRevealsFullWrappedHeredocAndLongCommand(t *testing.T) {
	reg := toolrender.NewDefaultRegistry()
	heredocCmd := strings.Join([]string{
		"cat > internal/tui/zz_debug_test.go <<'EOF'",
		"package tui",
		"import (",
		"\t\"fmt\"",
		"\t\"testing\"",
		")",
		"func TestZZDebug(t *testing.T) {",
		"\tfmt.Println(\"[A] after 1 up\")",
		"}",
		"EOF",
		"go test -v -run TestZZDebug ./internal/tui/",
	}, "\n")
	longSingleLine := "go test -v -race -count=1 -run TestVeryLongVerificationNameAcrossMultiplePackages ./pkg/tui/agentkit/... ./pkg/tui/widget/... ./internal/cobotui/... 2>&1 | tail -40"
	shortCmd := "go test ./pkg/tui/..."

	tv := agentkit.NewTranscriptView(reg)
	tv.SetBlocks([]agentkit.Block{
		{ID: "cmd-heredoc", Kind: agentkit.BlockToolGroup, Calls: []agentkit.ToolCall{{
			ID:           "c1",
			Name:         "shell",
			Args:         map[string]any{"command": heredocCmd},
			Result:       "=== RUN   TestZZDebug\n[A] after 1 up\n--- PASS: TestZZDebug (0.00s)\nPASS\nok  \tgithub.com/dql/openagent/internal/tui\t0.517s\n",
			OutcomeLines: []string{"1 package passed"},
			State:        "completed",
			DurationMs:   929,
		}}},
		{ID: "cmd-long", Kind: agentkit.BlockToolGroup, Calls: []agentkit.ToolCall{{
			ID:           "c2",
			Name:         "shell",
			Args:         map[string]any{"command": longSingleLine},
			Result:       "ok  pkg/tui/agentkit  0.42s\n",
			OutcomeLines: []string{"1 package passed"},
			State:        "completed",
			DurationMs:   420,
		}}},
		{ID: "cmd-short", Kind: agentkit.BlockToolGroup, Calls: []agentkit.ToolCall{{
			ID:           "c3",
			Name:         "shell",
			Args:         map[string]any{"command": shortCmd},
			Result:       "ok  pkg/tui  0.11s\n",
			OutcomeLines: []string{"1 package passed"},
			State:        "completed",
			DurationMs:   110,
		}}},
	})
	th := theme.Builtins[0]
	rt := ui.NewRuntime(tv.Node(), th)
	defer rt.Close()
	h := testkit.New(116, 40, rt, th, nil)
	h.Render()

	// Collapsed state keeps 1-line truncated headlines without dumping heredoc body.
	collapsed := h.PlainText()
	if strings.Contains(collapsed, "func TestZZDebug") || strings.Contains(collapsed, "./internal/cobotui/...") {
		t.Fatalf("collapsed shell cards should stay single-line:\n%s", collapsed)
	}

	// Expand all 3 cards:
	// 1. Heredoc card reveals full multi-line command + hairline + full test output.
	// 2. Long single-line command wraps in full inside body (no hidden tail).
	// 3. Short command that fits completely in row 0 does NOT duplicate "$ go test ./pkg/tui/...".
	tv.ToggleExpand("cmd-heredoc")
	tv.ToggleExpand("cmd-long")
	tv.ToggleExpand("cmd-short")
	h.Render()
	expanded := h.PlainText()

	for _, want := range []string{
		"$ cat > internal/tui/zz_debug_test.go <<'EOF'",
		"package tui",
		`"fmt"`,
		"func TestZZDebug(t *testing.T)",
		"go test -v -run TestZZDebug ./internal/tui/",
		"=== RUN   TestZZDebug",
		"--- PASS: TestZZDebug",
		"./internal/cobotui/... 2>&1 | tail -40",
	} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded card missing full command/output fragment %q:\n%s", want, expanded)
		}
	}
	if strings.Contains(expanded, "$ go test ./pkg/tui/...") {
		t.Fatalf("short untruncated shell command should not duplicate itself inside body:\n%s", expanded)
	}
}

func TestInvalidAndDeniedToolsRenderFailedPolarityAndWrapLongErrorOnExpand(t *testing.T) {
	reg := toolrender.NewDefaultRegistry()
	longErr := `arguments: json: unknown field "path". Provide exactly one of files (array of {path, hunks:[{old,new}]} or create/overwrite/delete/renameTo) or patch text (*** Begin Patch ... *** End Patch).`

	res := agentkit.DistillTurnSteps([]agentkit.RawStep{{
		ID:  "s1",
		Seq: 1,
		Calls: []agentkit.ToolCall{{
			ID:     "p_bad",
			Name:   "apply_patch",
			Args:   map[string]any{"path": "internal/tui/composer.go"},
			Result: longErr,
			State:  "invalid",
		}},
	}}, "", reg, false)
	if len(res.Blocks) != 1 {
		t.Fatalf("expected 1 failed tool block, got %+v", res.Blocks)
	}

	tv := agentkit.NewTranscriptView(reg)
	tv.SetBlocks(res.Blocks)
	th := theme.Builtins[0]
	rt := ui.NewRuntime(tv.Node(), th)
	defer rt.Close()
	h := testkit.New(116, 14, rt, th, nil)
	h.Render()

	// Collapsed invalid call MUST render as coral Danger failed card (never green success or hidden error!).
	collapsed := h.PlainText()
	if !strings.Contains(collapsed, "✕") || !strings.Contains(collapsed, "failed") || !strings.Contains(collapsed, `unknown field "path"`) {
		t.Fatalf("expected invalid tool call to show ✕, failed badge, and error summary:\n%s", collapsed)
	}
	for y, ln := range h.Lines() {
		if strings.Contains(ln, "✕") {
			x := len([]rune(ln[:strings.Index(ln, "✕")]))
			if got := h.Cell(x, y).FG; got != th.Danger {
				t.Fatalf("expected ✕ icon in Danger (%v), got %v", th.Danger, got)
			}
		}
	}

	// Expanding the card MUST wrap the entire 190-char error message with zero hidden tail truncation.
	tv.ToggleExpand(res.Blocks[0].ID)
	h.Render()
	expanded := h.PlainText()
	for _, want := range []string{
		"✕",
		"failed",
		`arguments: json: unknown field "path".`,
		"create/overwrite/delete/renameTo",
		"End Patch).",
	} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expanded failed card missing wrapped error fragment %q:\n%s", want, expanded)
		}
	}
}

func TestDualChannelCausalThinkingEyebrowAndActionSeparation(t *testing.T) {
	reg := toolrender.NewDefaultRegistry()

	// 1. Cross-step isolation: todo-only step reasoning must NOT bleed into an unrelated shell step.
	isoSteps := []agentkit.RawStep{
		{
			ID:        "meta1",
			Seq:       1,
			Reasoning: "Update internal todo checklist first.",
			Calls:     []agentkit.ToolCall{{ID: "t1", Name: "todo", State: "completed"}},
		},
		{
			ID:        "sh1",
			Seq:       2,
			Reasoning: "Let me check Go file sizes under internal/.",
			Calls: []agentkit.ToolCall{{
				ID:           "c1",
				Name:         "shell",
				Args:         map[string]any{"command": "find internal -name '*.go' | sort | xargs wc -l"},
				Result:       "  414 internal/agent/agent.go\n  727 internal/agent/agent_test.go\n  189 internal/cli/agent_env.go\n  218 internal/cli/bridge_test.go\n",
				OutcomeLines: []string{"414 internal/agent/agent.go", "727 internal/agent/agent_test.go"},
				OmittedLines: 2,
				State:        "completed",
				DurationMs:   18,
			}},
		},
	}
	isoRes := agentkit.DistillTurnSteps(isoSteps, "", reg, false)
	if len(isoRes.Blocks) != 1 {
		t.Fatalf("expected 1 shell block, got %d: %+v", len(isoRes.Blocks), isoRes.Blocks)
	}
	if strings.Contains(isoRes.Blocks[0].Reasoning, "Update internal todo checklist") {
		t.Fatalf("todo step reasoning bled into unrelated shell block: %q", isoRes.Blocks[0].Reasoning)
	}
	if isoRes.Blocks[0].Reasoning != "Let me check Go file sizes under internal/." {
		t.Fatalf("expected shell step's own reasoning preserved, got %q", isoRes.Blocks[0].Reasoning)
	}

	// 2. Dual-channel click separation across Shell (BlockToolGroup), Edit (BlockDiff), and Explored (BlockWorkBeat).
	d := diffview.Compute("internal/tui/composer.go", "idx = len(hist) + 1\n", "idx = len(hist)\n", false)
	blocks := []agentkit.Block{
		isoRes.Blocks[0],
		{
			ID:         "d1",
			Kind:       agentkit.BlockDiff,
			Diff:       &d,
			Reasoning:  "Fix off-by-one history cursor clamping.",
			DurationMs: 14,
		},
		{
			ID:   "b1",
			Kind: agentkit.BlockWorkBeat,
			Beat: &agentkit.WorkBeatSummary{
				Kind:        "explore",
				Reads:       2,
				SampleFiles: []string{"composer.go", "model.go"},
				TotalMs:     12,
				Steps: []agentkit.BeatStep{{
					Reasoning: "Read composer and model before patching.",
					Calls: []agentkit.ToolCall{
						{ID: "r1", Name: "read_file", Args: map[string]any{"path": "composer.go"}, State: "completed"},
						{ID: "r2", Name: "read_file", Args: map[string]any{"path": "model.go"}, State: "completed"},
					},
				}},
			},
		},
	}

	tv := agentkit.NewTranscriptView(reg)
	tv.SetBlocks(blocks)
	th := theme.Builtins[0]
	rt := ui.NewRuntime(tv.Node(), th)
	rt.SetLocale(i18n.EnUS)
	defer rt.Close()
	h := testkit.New(124, 34, rt, th, nil)
	h.Render()

	findLine := func(substr string) (int, string) {
		for y, ln := range h.Lines() {
			if strings.Contains(ln, substr) {
				return y, ln
			}
		}
		return -1, ""
	}
	clickSubstr := func(y int, ln, sub string) {
		t.Helper()
		idx := strings.Index(ln, sub)
		if idx < 0 {
			t.Fatalf("missing %q on row %d: %q", sub, y, ln)
		}
		x := len([]rune(ln[:idx])) + 2
		h.Click(x, y)
	}

	// Default: no CoT prose leaked anywhere.
	if strings.Contains(h.PlainText(), "Let me check Go file sizes") || strings.Contains(h.PlainText(), "Fix off-by-one") {
		t.Fatalf("default collapsed view must not leak reasoning text:\n%s", h.PlainText())
	}

	// 2a. Click Shell card body (left side) -> expands ONLY output (ZERO thinking clutter!).
	shY, shLn := findLine("find internal -name")
	clickSubstr(shY, shLn, "find internal")
	if !tv.IsExpanded(blocks[0].ID) || tv.IsThinkingExpanded(blocks[0].ID) {
		t.Fatalf("clicking Shell body must expand tool ONLY, got expanded=%v thinking=%v",
			tv.IsExpanded(blocks[0].ID), tv.IsThinkingExpanded(blocks[0].ID))
	}
	if !strings.Contains(h.PlainText(), "internal/cli/bridge_test.go") || strings.Contains(h.PlainText(), "Let me check Go file sizes") {
		t.Fatalf("expanded Shell body must show full output without thinking intrusion:\n%s", h.PlainText())
	}

	// 2b. Click "thinking" tag on Shell header -> opens Causal Thinking Eyebrow ABOVE Shell!
	shY, shLn = findLine("find internal -name")
	clickSubstr(shY, shLn, "thinking")
	if !tv.IsThinkingExpanded(blocks[0].ID) || !tv.IsExpanded(blocks[0].ID) {
		t.Fatalf("clicking thinking pill must open thinking while keeping Shell expanded, got expanded=%v thinking=%v",
			tv.IsExpanded(blocks[0].ID), tv.IsThinkingExpanded(blocks[0].ID))
	}
	eyeY, _ := findLine("Let me check Go file sizes")
	newShY, _ := findLine("find internal -name")
	if eyeY < 0 || newShY < 0 || eyeY >= newShY {
		t.Fatalf("Causal Thinking Eyebrow (y=%d) must appear ABOVE Shell header (y=%d):\n%s", eyeY, newShY, h.PlainText())
	}

	// 2c. Click the open Thinking eyebrow -> collapses ONLY Thinking, keeping Shell expanded.
	h.Click(20, eyeY)
	if tv.IsThinkingExpanded(blocks[0].ID) || !tv.IsExpanded(blocks[0].ID) {
		t.Fatalf("clicking Thinking eyebrow must collapse only thinking, got expanded=%v thinking=%v",
			tv.IsExpanded(blocks[0].ID), tv.IsThinkingExpanded(blocks[0].ID))
	}

	// 2d. Click "thinking" tag on BlockDiff header -> opens Causal Thinking Eyebrow ABOVE Edit header!
	diffY, diffLn := findLine("internal/tui/composer.go")
	clickSubstr(diffY, diffLn, "thinking")
	if !tv.IsThinkingExpanded("d1") || tv.IsExpanded("d1") {
		t.Fatalf("clicking Diff thinking tag must open only thinking, got expanded=%v thinking=%v",
			tv.IsExpanded("d1"), tv.IsThinkingExpanded("d1"))
	}
	diffEyeY, _ := findLine("Fix off-by-one")
	newDiffY, _ := findLine("internal/tui/composer.go")
	if diffEyeY < 0 || newDiffY < 0 || diffEyeY >= newDiffY {
		t.Fatalf("Diff Thinking eyebrow (y=%d) must appear ABOVE Edit header (y=%d):\n%s", diffEyeY, newDiffY, h.PlainText())
	}

	// 2e. Click "thinking" tag on BlockWorkBeat header -> opens Causal Thinking Eyebrow ABOVE Explored WITHOUT expanding steps!
	beatY, beatLn := findLine("Explored")
	clickSubstr(beatY, beatLn, "thinking")
	if !tv.IsThinkingExpanded("b1") || tv.IsExpanded("b1") {
		t.Fatalf("clicking Beat thinking tag must open only thinking, got expanded=%v thinking=%v",
			tv.IsExpanded("b1"), tv.IsThinkingExpanded("b1"))
	}
	beatEyeY, _ := findLine("Read composer and model before patching.")
	newBeatY, _ := findLine("Explored")
	if beatEyeY < 0 || newBeatY < 0 || beatEyeY >= newBeatY {
		t.Fatalf("Beat Thinking eyebrow (y=%d) must appear ABOVE Explored row (y=%d):\n%s", beatEyeY, newBeatY, h.PlainText())
	}
}

func TestSyncBlocksPreservesPrefixScrollbackAnchorAndPreviewHighWater(t *testing.T) {
	reg := toolrender.NewDefaultRegistry()
	tv := agentkit.NewTranscriptView(reg)
	rt := ui.NewRuntime(tv.Node(), theme.Builtins[0])
	defer rt.Close()

	// Build 40 history blocks so the viewport overflows cleanly.
	var blocks []agentkit.Block
	for i := range 40 {
		blocks = append(blocks, agentkit.Block{
			ID:   fmt.Sprintf("u:%d", i),
			Kind: agentkit.BlockUserTurn,
			Turn: i + 1,
			Text: fmt.Sprintf("Turn %d message body", i+1),
		})
	}
	tv.SetBlocks(blocks)
	h := testkit.New(100, 20, rt, theme.Builtins[0], nil)
	h.Render()

	// 1. Exact no-op SyncBlocks must keep backing slice untouched.
	firstPtr := &tv.Blocks()[0]
	dup := append([]agentkit.Block(nil), blocks...)
	tv.SyncBlocks(dup)
	if &tv.Blocks()[0] != firstPtr {
		t.Fatal("exact no-op SyncBlocks unexpectedly replaced backing slice")
	}

	// 2. Scroll up to inspect turn 25; fold turns 5..8 ABOVE the viewport -> visible rows must NOT jump!
	tv.ScrollToBlock("u:25")
	h.Render()
	topBefore := strings.Join(h.Lines()[:3], "\n")
	if !strings.Contains(topBefore, "Turn 26") {
		t.Fatalf("expected u:25 (Turn 26) at top of viewport, got:\n%s", topBefore)
	}
	folded := append([]agentkit.Block(nil), blocks[:5]...)
	folded = append(folded, agentkit.Block{ID: "folded:5-8", Kind: agentkit.BlockNotice, Text: "folded"})
	folded = append(folded, blocks[9:]...)
	tv.SyncBlocks(folded)
	h.Render()
	if topAfter := strings.Join(h.Lines()[:3], "\n"); topAfter != topBefore {
		t.Fatalf("scrollback jumped after fold above viewport:\nbefore:\n%s\nafter:\n%s", topBefore, topAfter)
	}

	// 2b. Same-length key shift above viewport (e.g. 4th shell folds earlier commands keeping total len equal):
	sameLenShift := append([]agentkit.Block(nil), folded[:4]...)
	sameLenShift = append(sameLenShift, agentkit.Block{ID: "beat:cmds:4", Kind: agentkit.BlockNotice, Text: "2 earlier commands"})
	sameLenShift = append(sameLenShift, folded[6:]...)
	sameLenShift = append(sameLenShift, agentkit.Block{ID: "u:tail-extra", Kind: agentkit.BlockUserTurn, Turn: 41, Text: "Tail extra"})
	if len(sameLenShift) != len(folded) {
		t.Fatalf("expected same-length shift test setup, got %d vs %d", len(sameLenShift), len(folded))
	}
	tv.SyncBlocks(sameLenShift)
	h.Render()
	if topAfterShift := strings.Join(h.Lines()[:3], "\n"); topAfterShift != topBefore {
		t.Fatalf("scrollback jumped after same-length key shift above viewport:\nbefore:\n%s\nafter:\n%s", topBefore, topAfterShift)
	}
	folded = sameLenShift

	// 3. Monotonic live preview high-water: Preview length 1 -> 3 -> 1 while running must never shrink height!
	tv.ScrollToBottom()
	runBlock := func(prev []string, st string) agentkit.Block {
		return agentkit.Block{
			ID:   "cmd:live",
			Kind: agentkit.BlockToolGroup,
			Calls: []agentkit.ToolCall{{
				ID:      "call-live",
				Name:    "shell",
				Args:    map[string]any{"command": "go test ./..."},
				Preview: prev,
				State:   st,
			}},
		}
	}
	withLive := append(append([]agentkit.Block(nil), folded...), runBlock([]string{"line 1"}, "running"))
	tv.SyncBlocks(withLive)
	h.Render()
	h1 := tv.List().ItemHeight(tv.Len() - 1)

	withLive[len(withLive)-1] = runBlock([]string{"line 1", "line 2", "line 3"}, "running")
	tv.SyncBlocks(withLive)
	h.Render()
	h3 := tv.List().ItemHeight(tv.Len() - 1)
	if h3 <= h1 {
		t.Fatalf("expected height to grow with 3 preview lines: h1=%d h3=%d", h1, h3)
	}

	// Simulate carriage-return overwrite dropping preview back to 1 line mid-command.
	withLive[len(withLive)-1] = runBlock([]string{"overwritten 1"}, "running")
	tv.SyncBlocks(withLive)
	h.Render()
	hAfterOverwrite := tv.List().ItemHeight(tv.Len() - 1)
	if hAfterOverwrite != h3 {
		t.Fatalf("live preview well shrank mid-command (%d -> %d)", h3, hAfterOverwrite)
	}
}

func BenchmarkSyncBlocks500(b *testing.B) {
	reg := toolrender.NewDefaultRegistry()
	tv := agentkit.NewTranscriptView(reg)
	rt := ui.NewRuntime(tv.Node(), theme.Builtins[0])
	defer rt.Close()

	d := diffview.Compute("sample.go", "x := 1\n", "x := 2\n", false)
	base := make([]agentkit.Block, 0, 500)
	for i := range 125 {
		base = append(base,
			agentkit.Block{ID: fmt.Sprintf("u:%d", i), Kind: agentkit.BlockUserTurn, Turn: i + 1, Text: "Review module"},
			agentkit.Block{ID: fmt.Sprintf("e:%d", i), Kind: agentkit.BlockToolGroup, Calls: []agentkit.ToolCall{{ID: fmt.Sprintf("r:%d", i), Name: "read_file", Args: map[string]any{"path": "sample.go"}, State: "completed", DurationMs: 6}}},
			agentkit.Block{ID: fmt.Sprintf("d:%d", i), Kind: agentkit.BlockDiff, Diff: &d},
			agentkit.Block{ID: fmt.Sprintf("a:%d", i), Kind: agentkit.BlockAssistant, Text: "Checked `sample.go` and verified invariants."},
		)
	}
	base = append(base, agentkit.Block{ID: "partial:pulse:r1", Kind: agentkit.BlockReasoning, Title: "Thinking…", Streaming: true})
	tv.SetBlocks(base)
	h := testkit.New(120, 40, rt, theme.Builtins[0], nil)
	h.Render()

	next := make([]agentkit.Block, len(base))
	copy(next, base)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		next[len(next)-2].Text = fmt.Sprintf("Updated summary #%d", i)
		tv.SyncBlocks(next)
	}
}
