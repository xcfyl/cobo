package agent

import (
	"context"
	"encoding/json"
	"errors"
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
	first, checkpoint, _, err := prepare(context.Background(), summaryModel{}, "", nil, entries, Checkpoint{}, 4000, nil)
	if err != nil || checkpoint.Through != 3 || !strings.Contains(first[0].Text, entries[0].Text) {
		t.Fatalf("first compact: %+v %v", checkpoint, err)
	}
	entries = append(entries,
		Entry{4, Message{Role: "assistant", Calls: []Call{{ID: "b", Name: "run", Args: json.RawMessage("{}")}}}},
		Entry{5, Message{Role: "tool", CallID: "b", Text: strings.Repeat("more details. ", 1200)}},
	)
	next, checkpoint, _, err := prepare(context.Background(), summaryModel{}, "", nil, entries, checkpoint, 4000, nil)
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
