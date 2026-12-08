package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type summaryModel struct{}

func (summaryModel) Generate(_ context.Context, _ string, msg []Message, tools []Spec, _ func(Fragment)) (Reply, error) {
	if len(tools) != 0 {
		panic("tools exposed to compactor")
	}
	return Reply{Text: "Previous change inspected."}, nil
}

func TestCompactKeepsOriginalRequestAcrossCompactions(t *testing.T) {
	entries := []Entry{
		{1, Message{Role: "user", Text: "Fix the original failing test."}},
		{2, Message{Role: "assistant", Calls: []Call{{ID: "a", Name: "run", Args: json.RawMessage("{}")}}}},
		{3, Message{Role: "tool", CallID: "a", Text: strings.Repeat("verbose tests. ", 1200)}},
	}
	first, checkpoint, _, err := prepare(context.Background(), summaryModel{}, "", nil, entries, Checkpoint{}, 4000, "active todo: run tests", true, nil)
	if err != nil || checkpoint.Through != 3 || !strings.Contains(first[0].Text, entries[0].Text) || !strings.Contains(first[0].Text, "active todo: run tests") {
		t.Fatalf("first compact: %+v %v", checkpoint, err)
	}
	entries = append(entries,
		Entry{4, Message{Role: "assistant", Calls: []Call{{ID: "b", Name: "run", Args: json.RawMessage("{}")}}}},
		Entry{5, Message{Role: "tool", CallID: "b", Text: strings.Repeat("more details. ", 1200)}},
	)
	next, checkpoint, _, err := prepare(context.Background(), summaryModel{}, "", nil, entries, checkpoint, 4000, "", true, nil)
	if err != nil || checkpoint.Through != 5 || !strings.Contains(next[0].Text, entries[0].Text) {
		t.Fatalf("repeat compact failed to preserve user request: %+v %v", checkpoint, err)
	}
}

func TestCompactNowForcesCompactionAndPreservesLatestUserRequest(t *testing.T) {
	entries := []Entry{
		{1, Message{Role: "user", Text: "Refactor auth handler."}},
		{2, Message{Role: "assistant", Text: "Refactored auth.go and ran tests."}},
	}
	cp, stats, err := CompactNow(context.Background(), summaryModel{}, "", nil, entries, Checkpoint{}, 32000)
	if err != nil {
		t.Fatal(err)
	}
	if cp.Through != 2 || cp.Summary != "Previous change inspected." || cp.Focus != "Refactor auth handler." {
		t.Fatalf("unexpected checkpoint: %+v", cp)
	}
	if stats.Reason != "manual" || stats.Estimate <= 0 || stats.Budget != 32000 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	// Compacting again with no newer messages returns ErrNothingToCompact.
	if _, _, err := CompactNow(context.Background(), summaryModel{}, "", nil, entries, cp, 32000); !errors.Is(err, ErrNothingToCompact) {
		t.Fatalf("expected ErrNothingToCompact, got %v", err)
	}
}

func TestLimitHeadTailAndSpillPreservesTrailingError(t *testing.T) {
	body := "HEADER_START\n" + strings.Repeat("INFO noise line ok\n", 1500) + "FATAL_TAIL_ERROR: nil pointer\n"
	spillDir := t.TempDir()
	out := limitWithSpill(body, 2000, spillDir, "call_abc")
	if !strings.Contains(out, "HEADER_START") {
		t.Fatalf("missing head marker:\n%s", out)
	}
	if !strings.Contains(out, "FATAL_TAIL_ERROR: nil pointer") {
		t.Fatalf("missing tail error:\n%s", out)
	}
	if !strings.Contains(out, "@spill/call_abc.log") {
		t.Fatalf("missing spill hint:\n%s", out)
	}
	raw, err := os.ReadFile(filepath.Join(spillDir, "call_abc.log"))
	if err != nil || string(raw) != body {
		t.Fatalf("spill file mismatch: len=%d want=%d err=%v", len(raw), len(body), err)
	}
}

type panicModel struct{}

func (panicModel) Generate(context.Context, string, []Message, []Spec, func(Fragment)) (Reply, error) {
	panic("LLM summarize should not have been called when micro-compaction suffices")
}

func TestMicroCompactionAvoidsSummarization(t *testing.T) {
	entries := []Entry{
		{1, Message{Role: "user", Text: "Investigate test suite."}},
		{2, Message{Role: "assistant", Calls: []Call{{ID: "c1", Name: "shell", Args: json.RawMessage("{}")}}}},
		{3, Message{Role: "tool", CallID: "c1", Text: strings.Repeat("old log line\n", 800) + "OLD_END"}},
	}
	seq := int64(4)
	for i := 0; i < 4; i++ {
		id := "recent_" + string(rune('a'+i))
		entries = append(entries,
			Entry{seq, Message{Role: "assistant", Calls: []Call{{ID: id, Name: "read_file", Args: json.RawMessage("{}")}}}},
			Entry{seq + 1, Message{Role: "tool", CallID: id, Text: "small recent result"}},
		)
		seq += 2
	}
	msgs, cp, _, err := prepare(context.Background(), panicModel{}, "", nil, entries, Checkpoint{}, 3500, "", true, nil)
	if err != nil {
		t.Fatalf("expected micro-compaction to succeed without LLM: %v", err)
	}
	if cp.Through != 0 {
		t.Fatalf("expected no checkpoint advance, got %d", cp.Through)
	}
	if !strings.Contains(msgs[2].Text, "pruned stale shell output") || !strings.Contains(msgs[2].Text, "OLD_END") {
		t.Fatalf("unexpected pruned message: %s", msgs[2].Text)
	}
}
