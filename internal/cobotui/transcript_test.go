package cobotui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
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
	r.state.ApplyEvent(app.Event{ID: 1, Type: "workspace.undone", Data: json.RawMessage(`{}`)})
	h := testkit.New(120, 40, r, theme.Default(false), nil)
	view := r.Shell().Transcript()
	view.ScrollBy(-20)
	offset := view.List().ScrollOffset()
	if offset == 0 || view.AtBottom() {
		t.Fatalf("expected scrollback above the tail, offset=%d", offset)
	}

	for _, partial := range []app.Partial{
		{RunID: "live", Revision: 1, Reasoning: "Thinking"},
		{RunID: "live", Revision: 2, Reasoning: "Thinking", Text: "First answer"},
		{RunID: "live", Revision: 3, Reasoning: "Thinking more", Text: "Updated answer"},
		{RunID: "live", Revision: 4, Text: "Answer only"},
	} {
		r.state.ApplyPartial(partial)
		h.Render()
		if got := view.List().ScrollOffset(); got != offset || view.AtBottom() {
			t.Fatalf("stream update moved scrollback from %d to %d", offset, got)
		}
		blocks := view.Blocks()
		if blocks[len(blocks)-1].ID != "undo:1:0" {
			t.Fatalf("undo notice moved or disappeared: %+v", blocks[len(blocks)-1])
		}
		var reasoning, answer string
		for _, block := range blocks[80:] {
			if block.Streaming && block.Kind == agentkit.BlockReasoning {
				reasoning = block.Text
			}
			if block.Streaming && block.Kind == agentkit.BlockAssistant {
				answer = block.Text
			}
		}
		if reasoning != partial.Reasoning || answer != partial.Text {
			t.Fatalf("live blocks show reasoning %q and answer %q, wanted %+v", reasoning, answer, partial)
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
