package cobotui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

func TestStreamingTranscriptKeepsScrollPositionAndReplacesPartial(t *testing.T) {
	r := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer r.Close()
	snapshot := app.Snapshot{Runs: []app.Run{{ID: "live", State: "running"}}}
	for i := range 80 {
		snapshot.Messages = append(snapshot.Messages, agent.Entry{
			Seq: int64(i + 1), Message: agent.Message{Role: "user", Text: "Earlier message"},
		})
	}
	r.SetSnapshot(snapshot)
	r.state.ApplyEvent(app.Event{ID: 1, Type: "session.rewound", Data: json.RawMessage(`{}`)})
	h := testkit.New(120, 40, r, theme.Default(false), nil)
	view := r.Shell().Transcript()
	view.ScrollBy(-20)
	offset := view.List().ScrollOffset()
	if offset == 0 || view.AtBottom() {
		t.Fatalf("expected scrollback above the tail, offset=%d", offset)
	}

	for _, partial := range []app.Partial{
		{RunID: "live", Revision: 1, Reasoning: "Thinking through edge cases"},
		{RunID: "live", Revision: 2, Reasoning: "Thinking through edge cases", Text: "First answer"},
		{RunID: "live", Revision: 3, Reasoning: "Thinking more", Text: "Updated answer"},
		{RunID: "live", Revision: 4, Text: "Answer only"},
	} {
		r.state.ApplyPartial(partial)
		h.Render()
		if got := view.List().ScrollOffset(); got != offset || view.AtBottom() {
			t.Fatalf("stream update moved scrollback from %d to %d", offset, got)
		}
		blocks := view.Blocks()
		if blocks[len(blocks)-1].ID != "rewind:1:0" {
			t.Fatalf("rewind notice moved or disappeared: %+v", blocks[len(blocks)-1])
		}
		var answer string
		var sawPulse, sawThought bool
		for _, block := range blocks[80:] {
			if block.Kind == agentkit.BlockReasoning {
				if block.Streaming {
					sawPulse = true
				} else {
					sawThought = true
				}
			}
			if block.Streaming && block.Kind == agentkit.BlockAssistant {
				answer = block.Text
			}
		}
		if answer != partial.Text {
			t.Fatalf("live transcript answer = %q, want %q", answer, partial.Text)
		}
		if partial.Text == "" && partial.Reasoning != "" && !sawPulse {
			t.Fatalf("expected calm 1-line in-flow live pulse block while thinking, got %+v", blocks[80:])
		}
		if partial.Text != "" && partial.Reasoning != "" && !sawThought {
			t.Fatalf("expected quiet ◇ Thought anchor above streaming answer, got %+v", blocks[80:])
		}
		// Never leak raw CoT fragments into a bottom Workbench ThoughtLine!
		if wb := r.Shell().Todos().Workbench(); wb.ThoughtLine != "" {
			t.Fatalf("Workbench must never stream raw CoT fragments, got %q", wb.ThoughtLine)
		}
	}

	r.state.ApplyEvent(app.Event{ID: 2, RunID: "live", Type: "message.added", Data: json.RawMessage(`{"seq":81,"role":"assistant","text":"Final answer"}`)})
	h.Render()
	blocks := view.Blocks()
	if len(blocks) != 82 || blocks[80].Streaming || blocks[80].Text != "Final answer" {
		t.Fatalf("persisted answer did not replace the partial: %+v", blocks[80:])
	}
	if !view.ScrollToBlock("seq:81:text") {
		t.Fatal("persisted answer is missing from the transcript index")
	}
}

func TestToolOutputStreamsThroughWorkbenchWithoutRebuildingTranscript(t *testing.T) {
	r := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer r.Close()
	snap := app.Snapshot{
		Session: app.Session{ID: "s1", Workspace: "/workspace/cobo", Mode: "workspace-write"},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "跑一下全部测试"}},
			{Seq: 2, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
				{ID: "c_run", Name: "shell", Args: json.RawMessage(`{"command":"cd /workspace/cobo && go test ./pkg/tui/... 2>&1 | tail -40"}`)},
			}}},
		},
		Tools: []app.ToolRecord{
			{ID: "c_run", Name: "shell", RunID: "r1", State: "running"},
		},
		Runs: []app.Run{{ID: "r1", State: "running"}},
		Todos: []app.TodoItem{
			{ID: "t1", Content: "验证零闪渲染与全部单测", Status: "in_progress"},
		},
	}
	r.SetSnapshot(snap)
	h := testkit.New(116, 26, r, theme.Default(false), BuildKeymap())

	// Capture initial transcript slice pointer and Version.
	verBefore := r.state.Version
	blksBefore := r.Shell().Transcript().Blocks()
	if len(blksBefore) == 0 {
		t.Fatal("expected user turn block")
	}
	firstPtr := &blksBefore[0]

	// Stream live tool stdout chunks via SSE event -> must update Workbench WITHOUT rebuilding transcript!
	r.state.ApplyEvent(app.Event{
		ID:    10,
		RunID: "r1",
		Type:  "tool.output",
		Data:  json.RawMessage(`{"callId":"c_run","chunks":[{"stream":"stdout","text":"ok  pkg/tui/render  0.14s\nok  pkg/tui/scene  0.18s\n"}]}`),
	})
	st := h.Render()
	if r.state.Version != verBefore {
		t.Fatalf("tool.output must bump MetaVersion only, not rebuild transcript Version (%d -> %d)", verBefore, r.state.Version)
	}
	if &r.Shell().Transcript().Blocks()[0] != firstPtr {
		t.Fatal("tool.output unexpectedly rebuilt transcript slice")
	}
	plain := h.PlainText()
	if !strings.Contains(plain, "验证零闪渲染与全部单测") || !strings.Contains(plain, "go test ./pkg/tui/...") || !strings.Contains(plain, "ok  pkg/tui/render") {
		t.Fatalf("expected Living Workbench to show Todo headline + stripped verify cmd + live preview:\n%s", plain)
	}
	if st.Full || !st.Sync2026 || st.CursorReset {
		t.Fatalf("expected partial zero-flicker workbench update frame, got %+v", st)
	}
}

func TestWriteFileAndEditCreateInlineDiffPreview(t *testing.T) {
	r := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer r.Close()
	snap := app.Snapshot{
		Session: app.Session{ID: "s_create", Workspace: "/tmp/proj", Mode: "workspace-write"},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "Create hello.go"}},
			{Seq: 2, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
				{ID: "w1", Name: "write_file", Args: json.RawMessage(`{"path":"hello.go","content":"package main\n\nfunc Hello() string { return \"hi\" }\n"}`)},
			}}},
			{Seq: 3, Message: agent.Message{Role: "tool", CallID: "w1", Text: "created hello.go"}},
		},
		Tools: []app.ToolRecord{{ID: "w1", Name: "write_file", State: "completed"}},
		Runs:  []app.Run{{ID: "r1", State: "completed"}},
	}
	r.SetSnapshot(snap)
	h := testkit.New(110, 20, r, theme.Default(false), BuildKeymap())
	plain := h.PlainText()
	if !strings.Contains(plain, "hello.go") || !strings.Contains(plain, "+3") || !strings.Contains(plain, "func Hello()") {
		t.Fatalf("expected write_file inline creation preview with +3 and code lines:\n%s", plain)
	}
}

func BenchmarkLiveTranscriptFrame(b *testing.B) {
	for _, turns := range []int{100, 500, 2000} {
		b.Run(fmt.Sprintf("Turns%d", turns), func(b *testing.B) {
			r := NewRoot(nil, Options{})
			defer r.Close()
			snapshot := app.Snapshot{Runs: []app.Run{{ID: "live", State: "running"}}}
			args := json.RawMessage(`{"path":"sample.go"}`)
			for i := range turns {
				id := fmt.Sprintf("call-%d", i)
				snapshot.Messages = append(snapshot.Messages,
					agent.Entry{Seq: int64(3*i + 1), Message: agent.Message{Role: "user", Text: "Check the implementation."}},
					agent.Entry{Seq: int64(3*i + 2), Message: agent.Message{Role: "assistant", Text: "Inspecting the file.", Calls: []agent.Call{{ID: id, Name: "read_file", Args: args}}}},
					agent.Entry{Seq: int64(3*i + 3), Message: agent.Message{Role: "tool", CallID: id, Text: "package sample"}},
				)
				snapshot.Tools = append(snapshot.Tools, app.ToolRecord{ID: id, Name: "read_file", State: "completed"})
			}
			r.SetSnapshot(snapshot)
			h := testkit.New(120, 40, r, theme.Default(false), nil)
			var samples [64]string
			for i := range samples {
				samples[i] = strings.Repeat("token ", i+1)
			}
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				r.state.ApplyPartial(app.Partial{Revision: uint64(i + 1), RunID: "live", Phase: "streaming", Text: samples[i%len(samples)]})
				if _, err := h.App.StepFrame(h.Now.Add(time.Duration(i+1)*16*time.Millisecond), true); err != nil {
					b.Fatal(err)
				}
				h.Term.ResetWritten()
			}
		})
	}
}

func BenchmarkLiveDamagedPartialAndWorkbench2000Turns(b *testing.B) {
	buildRoot := func() (*Root, *testkit.Harness) {
		r := NewRoot(nil, Options{})
		snapshot := app.Snapshot{
			Session: app.Session{ID: "bench", Workspace: "/workspace/cobo", Mode: "workspace-write"},
			Runs:    []app.Run{{ID: "live", State: "running"}},
		}
		args := json.RawMessage(`{"path":"sample.go"}`)
		for i := range 2000 {
			id := fmt.Sprintf("call-%d", i)
			snapshot.Messages = append(snapshot.Messages,
				agent.Entry{Seq: int64(3*i + 1), Message: agent.Message{Role: "user", Text: "Check the implementation."}},
				agent.Entry{Seq: int64(3*i + 2), Message: agent.Message{Role: "assistant", Text: "Inspecting the file.", Calls: []agent.Call{{ID: id, Name: "read_file", Args: args}}}},
				agent.Entry{Seq: int64(3*i + 3), Message: agent.Message{Role: "tool", CallID: id, Text: "package sample"}},
			)
			snapshot.Tools = append(snapshot.Tools, app.ToolRecord{ID: id, Name: "read_file", State: "completed"})
		}
		snapshot.Messages = append(snapshot.Messages, agent.Entry{
			Seq: 7000,
			Message: agent.Message{Role: "assistant", Calls: []agent.Call{
				{ID: "live-shell", Name: "shell", Args: json.RawMessage(`{"command":"cd /workspace/cobo && go test ./pkg/tui/..."}`)},
			}},
		})
		snapshot.Tools = append(snapshot.Tools, app.ToolRecord{ID: "live-shell", Name: "shell", RunID: "live", State: "running"})
		r.SetSnapshot(snapshot)
		h := testkit.New(120, 40, r, theme.Default(false), nil)
		// Seed second double buffer.
		h.Advance(16 * time.Millisecond)
		return r, h
	}

	b.Run("StreamingProseDamagedSwap", func(b *testing.B) {
		r, h := buildRoot()
		defer r.Close()
		var samples [64]string
		for i := range samples {
			samples[i] = strings.Repeat("token ", i+1)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; b.Loop(); i++ {
			r.state.ApplyPartial(app.Partial{Revision: uint64(i + 1), RunID: "live", Phase: "streaming", Text: samples[i%len(samples)]})
			if _, err := h.App.StepFrame(h.Now.Add(time.Duration(i+1)*16*time.Millisecond), false); err != nil {
				b.Fatal(err)
			}
			h.Term.ResetWritten()
		}
	})

	b.Run("ToolOutputWorkbenchO1", func(b *testing.B) {
		r, h := buildRoot()
		defer r.Close()
		payloads := []json.RawMessage{
			json.RawMessage(`{"callId":"live-shell","chunks":[{"stream":"stdout","text":"ok  pkg/tui/render  0.14s\n"}]}`),
			json.RawMessage(`{"callId":"live-shell","chunks":[{"stream":"stdout","text":"ok  pkg/tui/scene  0.18s\n"}]}`),
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; b.Loop(); i++ {
			r.state.ApplyEvent(app.Event{
				ID:    int64(i + 10),
				RunID: "live",
				Type:  "tool.output",
				Data:  payloads[i&1],
			})
			if _, err := h.App.StepFrame(h.Now.Add(time.Duration(i+1)*16*time.Millisecond), false); err != nil {
				b.Fatal(err)
			}
			h.Term.ResetWritten()
		}
	})
}

func TestApplyPatchProducesFullDiffCardsWithRealLineNumbers(t *testing.T) {
	// 1. Unified diff output in tool result gives real file line numbers (e.g. line 68).
	patchArgs := json.RawMessage(`{"files":[{"path":"internal/tui/composer_test.go","hunks":[{"old":"assert.Equal(t, 1, got)","new":"assert.Equal(t, 2, got)"}]}]}`)
	patchRes := "Applied patch to 1 file(s):\n- updated internal/tui/composer_test.go\n--- a/internal/tui/composer_test.go\n+++ b/internal/tui/composer_test.go\n@@ -67,3 +67,3 @@\n func TestComposer(t *testing.T) {\n-assert.Equal(t, 1, got)\n+assert.Equal(t, 2, got)\n }\n"

	snap := app.Snapshot{
		Session: app.Session{ID: "s-patch", Workspace: "/tmp/ws"},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "Fix test"}},
			{Seq: 2, Message: agent.Message{Role: "assistant", Calls: []agent.Call{{ID: "p1", Name: "apply_patch", Args: patchArgs}}}},
			{Seq: 3, Message: agent.Message{Role: "tool", CallID: "p1", Text: patchRes}},
		},
		Tools: []app.ToolRecord{{ID: "p1", Name: "apply_patch", State: "completed"}},
	}
	st := NewSessionState(snap)

	blocks := projectBlocks(st, "connected", "", nil)
	var diffBlk *agentkit.Block
	for i := range blocks {
		if blocks[i].Kind == agentkit.BlockDiff {
			diffBlk = &blocks[i]
		}
	}
	if diffBlk == nil || diffBlk.Diff == nil {
		t.Fatalf("expected apply_patch to emit BlockDiff card (not bare 1-line tool), got %+v", blocks)
	}
	if diffBlk.Diff.Path != "internal/tui/composer_test.go" || diffBlk.Diff.Added != 1 || diffBlk.Diff.Removed != 1 {
		t.Fatalf("unexpected apply_patch diff metadata: %+v", diffBlk.Diff)
	}
	if len(diffBlk.Diff.Hunks) == 0 || diffBlk.Diff.Hunks[0].Lines[0].NewLine != 67 {
		t.Fatalf("expected real file line number 67 from unified diff output, got %+v", diffBlk.Diff.Hunks)
	}

	// ChangedFilesFromHistory also populates exact stats and Diff for apply_patch.
	changed := st.ChangedFilesFromHistory()
	if len(changed) != 1 || changed[0].Added != 1 || changed[0].Removed != 1 || changed[0].Diff == nil {
		t.Fatalf("expected ChangedFilesFromHistory to populate apply_patch diff stats, got %+v", changed)
	}

	// 2. Fallback to structured files[].hunks when result text has no unified diff.
	multiArgs := map[string]any{
		"files": []any{
			map[string]any{"path": "a.go", "hunks": []any{map[string]any{"old": "x := 1\n", "new": "x := 2\n"}}},
			map[string]any{"path": "b.go", "create": true, "content": "package b\n"},
		},
	}
	diffs := buildEditDiffs("apply_patch", multiArgs, "Applied patch to 2 file(s)")
	if len(diffs) != 2 || diffs[0].Path != "a.go" || diffs[1].Path != "b.go" {
		t.Fatalf("expected 2 structured diffs from multi-file apply_patch, got %+v", diffs)
	}
}

func TestExploreNeverStrobesOrBouncesVertically(t *testing.T) {
	r := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer r.Close()

	// Phase 1: 2 completed reads settled into ◇ Explored composer_test.go, model_test.go
	// while the model is thinking before issuing a 3rd fast read.
	snap1 := app.Snapshot{
		Session: app.Session{ID: "s-exp", Workspace: "/tmp/ws"},
		Runs:    []app.Run{{ID: "r1", State: "running"}},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "Inspect tests"}},
			{Seq: 2, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
				{ID: "r_1", Name: "read_file", Args: json.RawMessage(`{"path":"internal/tui/composer_test.go"}`)},
			}}},
			{Seq: 3, Message: agent.Message{Role: "tool", CallID: "r_1", Text: "ok"}},
			{Seq: 4, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
				{ID: "r_2", Name: "read_file", Args: json.RawMessage(`{"path":"internal/tui/model_test.go"}`)},
			}}},
			{Seq: 5, Message: agent.Message{Role: "tool", CallID: "r_2", Text: "ok"}},
		},
		Tools: []app.ToolRecord{
			{ID: "r_1", Name: "read_file", State: "completed"},
			{ID: "r_2", Name: "read_file", State: "completed"},
		},
		Partial: app.Partial{RunID: "r1", Revision: 1, Phase: "thinking", Reasoning: "Checking another file"},
	}
	r.SetSnapshot(snap1)
	th := theme.Default(false)
	h := testkit.New(120, 20, r, th, nil)
	h.Render()

	findExploreRow := func(lines []string) (int, string) {
		for y, ln := range lines {
			if strings.Contains(ln, "Explored") && strings.Contains(ln, "composer_test.go") {
				return y, ln
			}
		}
		return -1, ""
	}
	y1, ln1 := findExploreRow(h.Lines())
	if y1 < 0 {
		t.Fatalf("expected ◇ Explored row in phase 1:\n%s", h.PlainText())
	}
	if !strings.Contains(h.PlainText(), "Thinking") {
		t.Fatalf("expected ● Thinking… tail heartbeat in phase 1:\n%s", h.PlainText())
	}
	glyphX := len([]rune(ln1[:strings.Index(ln1, "◇")]))
	fg1 := h.Cell(glyphX, y1).FG

	// Phase 2: 3rd fast read_file enters State="running".
	// The ◇ Explored row MUST stay at exact same Y row, same ◇ icon, same muted color,
	// same composer_test.go, model_test.go targets, AND ● Thinking… must stay mounted (zero bounce!).
	snap2 := snap1
	snap2.Messages = append(append([]agent.Entry(nil), snap1.Messages...),
		agent.Entry{Seq: 6, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
			{ID: "r_3", Name: "read_file", Args: json.RawMessage(`{"path":"internal/tui/extra_test.go"}`)},
		}}},
	)
	snap2.Tools = append(append([]app.ToolRecord(nil), snap1.Tools...),
		app.ToolRecord{ID: "r_3", Name: "read_file", State: "running"},
	)
	r.SetSnapshot(snap2)
	h.Render()

	y2, ln2 := findExploreRow(h.Lines())
	if y2 != y1 {
		t.Fatalf("vertical bounce detected when 3rd read started: Explore jumped from y=%d to y=%d:\n%s", y1, y2, h.PlainText())
	}
	if !strings.Contains(ln2, "◇") || strings.Contains(ln2, "●") || strings.Contains(ln2, "Exploring") {
		t.Fatalf("Explore row strobed icon/verb while 3rd read ran: %q", ln2)
	}
	if fg2 := h.Cell(glyphX, y2).FG; fg2 != fg1 {
		t.Fatalf("Explore icon color flashed from %v to %v while 3rd read ran", fg1, fg2)
	}
	if !strings.Contains(h.PlainText(), "Thinking") {
		t.Fatalf("● Thinking… unmounted during fast read (causes 2-line bounce):\n%s", h.PlainText())
	}

	// Phase 3: 3rd read_file completes -> Explore STILL stays at exact same Y row!
	snap3 := snap2
	snap3.Messages = append(append([]agent.Entry(nil), snap2.Messages...),
		agent.Entry{Seq: 7, Message: agent.Message{Role: "tool", CallID: "r_3", Text: "ok"}},
	)
	snap3.Tools = []app.ToolRecord{
		{ID: "r_1", Name: "read_file", State: "completed"},
		{ID: "r_2", Name: "read_file", State: "completed"},
		{ID: "r_3", Name: "read_file", State: "completed"},
	}
	r.SetSnapshot(snap3)
	h.Render()

	y3, ln3 := findExploreRow(h.Lines())
	if y3 != y1 {
		t.Fatalf("vertical bounce detected when 3rd read completed: y=%d -> %d:\n%s", y1, y3, h.PlainText())
	}
	if !strings.Contains(ln3, "read 3") {
		t.Fatalf("expected monotonic read 3 counter after completion, got %q", ln3)
	}
}

func TestZeroJumpAcrossFullMixedToolLifecycle(t *testing.T) {
	r := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer r.Close()

	th := theme.Default(false)
	snap := app.Snapshot{
		Session: app.Session{ID: "s-zerojump", Workspace: "/tmp/ws"},
		Runs:    []app.Run{{ID: "r1", State: "running"}},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "Audit, edit, test, and summarize"}},
		},
	}
	r.SetSnapshot(snap)
	h := testkit.New(120, 32, r, th, nil)
	h.Render()

	evID := int64(1)
	nextEv := func(typ string, payload any) {
		evID++
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		r.state.ApplyEvent(app.Event{ID: evID, RunID: "r1", Type: typ, Data: data})
		h.Render()
	}

	assertPulseMounted := func(stage string) {
		t.Helper()
		blks := r.Shell().Transcript().Blocks()
		if len(blks) == 0 {
			t.Fatalf("%s: empty transcript", stage)
		}
		last := blks[len(blks)-1]
		if last.ID != "partial:pulse:r1" || !last.Streaming {
			t.Fatalf("%s: persistent tail heartbeat unmounted or mutated ID (got %+v)", stage, last)
		}
		if rows := r.Shell().Todos().Rows(); rows != 0 {
			t.Fatalf("%s: TodoStrip unexpectedly popped %d fallback rows", stage, rows)
		}
	}

	assertPulseMounted("initial run.started")

	// 1. Two fast reads -> Explored row stays at constant Y with persistent tail pulse.
	nextEv("message.added", agent.Entry{Seq: 2, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
		{ID: "rd1", Name: "read_file", Args: json.RawMessage(`{"path":"pkg/a.go"}`)},
	}}})
	assertPulseMounted("after read1 message.added (before tool.pending)")
	nextEv("tool.started", app.ToolRecord{ID: "rd1", Name: "read_file", RunID: "r1", State: "running"})
	nextEv("message.added", agent.Entry{Seq: 3, Message: agent.Message{Role: "tool", CallID: "rd1", Text: "package a"}})
	nextEv("tool.finished", app.ToolRecord{ID: "rd1", Name: "read_file", RunID: "r1", State: "completed"})
	assertPulseMounted("after read1 finished")

	nextEv("message.added", agent.Entry{Seq: 4, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
		{ID: "rd2", Name: "read_file", Args: json.RawMessage(`{"path":"pkg/b.go"}`)},
	}}})
	assertPulseMounted("after read2 message.added")
	nextEv("tool.started", app.ToolRecord{ID: "rd2", Name: "read_file", RunID: "r1", State: "running"})
	nextEv("message.added", agent.Entry{Seq: 5, Message: agent.Message{Role: "tool", CallID: "rd2", Text: "package b"}})
	nextEv("tool.finished", app.ToolRecord{ID: "rd2", Name: "read_file", RunID: "r1", State: "completed"})
	assertPulseMounted("after read2 finished")

	// 2. edit_file: message.added arrives BEFORE tool.pending/tool.started.
	//    Must start as "pending" (2 rows) and NEVER prematurely flash a 10-row BlockDiff!
	nextEv("message.added", agent.Entry{Seq: 6, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
		{ID: "ed1", Name: "edit_file", Args: json.RawMessage(`{"path":"pkg/a.go","old":"a := 1\n","new":"a := 2\nb := 3\nc := 4\n"}`)},
	}}})
	assertPulseMounted("after edit_file message.added")
	for _, b := range r.Shell().Transcript().Blocks() {
		if b.Kind == agentkit.BlockDiff {
			t.Fatalf("edit_file prematurely flashed BlockDiff before tool execution started: %+v", b)
		}
	}
	nextEv("tool.started", app.ToolRecord{ID: "ed1", Name: "edit_file", RunID: "r1", State: "running"})
	assertPulseMounted("while edit_file running")
	nextEv("message.added", agent.Entry{Seq: 7, Message: agent.Message{Role: "tool", CallID: "ed1", Text: "updated pkg/a.go"}})
	nextEv("tool.finished", app.ToolRecord{ID: "ed1", Name: "edit_file", RunID: "r1", State: "completed"})
	assertPulseMounted("after edit_file completed")
	hasDiff := false
	for _, b := range r.Shell().Transcript().Blocks() {
		if b.Kind == agentkit.BlockDiff && b.Diff != nil && b.Diff.Path == "pkg/a.go" {
			hasDiff = true
		}
	}
	if !hasDiff {
		t.Fatal("expected BlockDiff after edit_file completed")
	}

	// 3. Fast silent shell command (gofmt -w .):
	//    - Persistent tail heartbeat MUST stay mounted (zero -2/+2 bounce!).
	//    - Running silent shell MUST stay on Canvas (zero 15ms Plane↔Canvas flash!).
	nextEv("message.added", agent.Entry{Seq: 8, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
		{ID: "sh1", Name: "shell", Args: json.RawMessage(`{"command":"gofmt -w pkg/a.go"}`)},
	}}})
	nextEv("tool.started", app.ToolRecord{ID: "sh1", Name: "shell", RunID: "r1", State: "running"})
	assertPulseMounted("while silent shell running")
	if strings.Contains(h.PlainText(), "┃") {
		// Check specifically the gofmt row does NOT paint Plane rail before stdout arrives.
		for _, ln := range h.Lines() {
			if strings.Contains(ln, "gofmt -w pkg/a.go") && strings.Contains(ln, "┃") {
				t.Fatalf("silent running shell flashed Plane rail before output arrived: %q", ln)
			}
		}
	}
	nextEv("message.added", agent.Entry{Seq: 9, Message: agent.Message{Role: "tool", CallID: "sh1", Text: ""}})
	nextEv("tool.finished", app.ToolRecord{ID: "sh1", Name: "shell", RunID: "r1", State: "completed"})
	assertPulseMounted("after silent shell finished")

	// 4. Streaming shell command with live stdout preview:
	//    - Tail pulse stays mounted throughout!
	//    - Preview box grows monotonically even if stdout temporarily shrinks.
	nextEv("message.added", agent.Entry{Seq: 10, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
		{ID: "sh2", Name: "shell", Args: json.RawMessage(`{"command":"go test ./pkg/..."}`)},
	}}})
	nextEv("tool.started", app.ToolRecord{ID: "sh2", Name: "shell", RunID: "r1", State: "running"})
	assertPulseMounted("while streaming shell running")
	nextEv("tool.output", app.ToolOutput{CallID: "sh2", Chunks: []agent.OutputChunk{{Stream: "stdout", Text: "=== RUN TestA\n=== RUN TestB\n=== RUN TestC\n"}}})
	assertPulseMounted("while streaming shell outputting")
	nextEv("message.added", agent.Entry{Seq: 11, Message: agent.Message{Role: "tool", CallID: "sh2", Text: "ok  pkg/a  0.12s\n"}})
	nextEv("tool.finished", app.ToolRecord{ID: "sh2", Name: "shell", RunID: "r1", State: "completed"})
	assertPulseMounted("after streaming shell finished")

	// 5. Subagent call: mounts directly as BlockSubagentTree on message.added (zero morph jump)
	//    and keeps persistent tail heartbeat mounted.
	nextEv("message.added", agent.Entry{Seq: 12, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
		{ID: "sub1", Name: "run_subagent", Args: json.RawMessage(`{"role":"review","task":"Audit edge cases"}`)},
	}}})
	assertPulseMounted("after run_subagent message.added (before subagent.updated)")
	hasSubTree := false
	for _, b := range r.Shell().Transcript().Blocks() {
		if b.Kind == agentkit.BlockSubagentTree {
			hasSubTree = true
		}
	}
	if !hasSubTree {
		t.Fatalf("run_subagent morphed through BlockToolGroup instead of mounting BlockSubagentTree immediately: %+v", r.Shell().Transcript().Blocks())
	}
	nextEv("subagent.updated", app.SubagentEvent{ID: "sa-1", CallID: "sub1", Role: "review", Phase: "completed", Summary: "No issues found"})
	nextEv("message.added", agent.Entry{Seq: 13, Message: agent.Message{Role: "tool", CallID: "sub1", Text: "No issues found"}})
	nextEv("tool.finished", app.ToolRecord{ID: "sub1", Name: "run_subagent", RunID: "r1", State: "completed"})
	assertPulseMounted("after subagent completed")

	// 6. Final assistant prose streams -> commits BEFORE run.completed arrives:
	//    - No ghost partial:pulse AND no 5ms TodoStrip fallback pop-in!
	r.state.ApplyPartial(app.Partial{RunID: "r1", Revision: 1, Phase: "streaming", Text: "All checks passed."})
	h.Render()
	nextEv("message.added", agent.Entry{Seq: 14, Message: agent.Message{Role: "assistant", Text: "All checks passed."}})
	if rows := r.Shell().Todos().Rows(); rows != 0 {
		t.Fatalf("TodoStrip popped %d fallback rows between final prose commit and run.completed!", rows)
	}
	for _, b := range r.Shell().Transcript().Blocks() {
		if b.Streaming {
			t.Fatalf("unexpected ghost streaming block after final prose commit: %+v", b)
		}
	}
	nextEv("run.completed", app.Run{ID: "r1", State: "completed"})
	if rows := r.Shell().Todos().Rows(); rows != 0 {
		t.Fatalf("TodoStrip non-zero after run.completed: %d", rows)
	}
}

func TestInvalidToolStateNormalizesToFailedAndExcludesFromChangedFiles(t *testing.T) {
	longErr := `arguments: json: unknown field "path". Provide exactly one of files (array of {path, hunks:[{old,new}]} or create/overwrite/delete/renameTo) or patch text (*** Begin Patch ... *** End Patch).`
	snap := app.Snapshot{
		Session: app.Session{ID: "s-invalid", Workspace: "/tmp/ws"},
		Messages: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "Patch composer.go"}},
			{Seq: 2, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
				{ID: "p1", Name: "apply_patch", Args: json.RawMessage(`{"path":"internal/tui/composer.go"}`)},
			}}},
			{Seq: 3, Message: agent.Message{Role: "tool", CallID: "p1", Text: longErr, Failed: true}},
		},
		Tools: []app.ToolRecord{{ID: "p1", Name: "apply_patch", State: "invalid"}},
	}
	st := NewSessionState(snap)
	if changed := st.ChangedFilesFromHistory(); len(changed) != 0 {
		t.Fatalf("invalid apply_patch must not count as changed file, got %+v", changed)
	}

	r := NewRoot(nil, Options{HomeDir: t.TempDir()})
	defer r.Close()
	r.SetSnapshot(snap)
	h := testkit.New(116, 16, r, theme.Default(false), nil)
	h.Render()

	plain := h.PlainText()
	if !strings.Contains(plain, "✕") || !strings.Contains(plain, "failed") || !strings.Contains(plain, `unknown field "path"`) {
		t.Fatalf("expected invalid apply_patch to surface as failed error card:\n%s", plain)
	}
	// Expand card -> full error wraps completely.
	for _, b := range r.Shell().Transcript().Blocks() {
		if b.Kind == agentkit.BlockToolGroup {
			r.Shell().Transcript().ToggleExpand(b.ID)
		}
	}
	h.Render()
	if !strings.Contains(h.PlainText(), "End Patch).") {
		t.Fatalf("expected expanded invalid apply_patch error to wrap completely:\n%s", h.PlainText())
	}
}

func TestBuildEditDiffsSupportsMultiEditArray(t *testing.T) {
	args := map[string]any{
		"path": "pkg/demo.go",
		"edits": []any{
			map[string]any{"old": "const A = 1", "new": "const A = 10"},
			map[string]any{"old": "const B = 2", "new": "const B = 20\nconst C = 30"},
		},
	}
	diffs := buildEditDiffs("edit_file", args, "Updated pkg/demo.go")
	if len(diffs) != 1 {
		t.Fatalf("expected 1 merged diff, got %d", len(diffs))
	}
	if diffs[0].Path != "pkg/demo.go" || diffs[0].Added != 3 || diffs[0].Removed != 2 {
		t.Fatalf("unexpected multi-edit diff stats: %+v", diffs[0])
	}
}
