package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

type funcModel struct {
	fn func(ctx context.Context, system string, messages []Message, specs []Spec) (Reply, error)
}

func (m funcModel) Generate(ctx context.Context, system string, messages []Message, specs []Spec, _ func(Fragment)) (Reply, error) {
	return m.fn(ctx, system, messages, specs)
}

func TestCompactionEliminatesCutZeroDeadlockAndHandlesInPlaceRefold(t *testing.T) {
	// Simulate bench-16 failure mode: bloated cp.Summary + small active tail so
	// active fits easily under tailTarget while cp.Summary + active > budget.
	bloated := Checkpoint{
		Through: 10,
		Summary: strings.Repeat("Previously investigated verbose summary line.\n", 180),
		Focus:   "Round totals half-up to 2 decimal places.",
		Ledger: &WorkLedger{
			Read:     []string{"alpha.mjs", "pipeline.mjs"},
			Modified: []string{"pipeline.mjs"},
			Checks:   []CheckRecord{{Family: "node:test", Passed: true}},
		},
	}
	active := []Entry{
		{Seq: 11, Message: Message{Role: "assistant", Calls: []Call{{ID: "c1", Name: "shell", Args: json.RawMessage(`{"command":"node --test"}`)}}}},
		{Seq: 12, Message: Message{Role: "tool", CallID: "c1", Text: "ok 1 - passes"}},
	}
	var sawIncremental bool
	mdl := funcModel{fn: func(_ context.Context, system string, msgs []Message, _ []Spec) (Reply, error) {
		if strings.Contains(msgs[0].Text, "<previous_summary>") && strings.HasPrefix(system, "Summarize prior work") {
			sawIncremental = true
		}
		return Reply{Text: "## Goal\nRound totals half-up.\n## Verified Evidence\nnode:test passed."}, nil
	}}

	res, err := prepareContext(context.Background(), prepareOpts{
		model:   mdl,
		history: active,
		cp:      bloated,
		budget:  2200,
	})
	if err != nil {
		t.Fatalf("expected deadlock-free compaction, got err=%v", err)
	}
	if !sawIncremental {
		t.Fatal("expected incremental <previous_summary> compaction prompt")
	}
	if res.after > 2200 {
		t.Fatalf("post-compaction tokens %d exceeded budget 2200", res.after)
	}
	if res.cp.Ledger == nil || len(res.cp.Ledger.Modified) != 1 || res.cp.Ledger.Modified[0] != "pipeline.mjs" {
		t.Fatalf("expected structured Ledger preserved, got %+v", res.cp.Ledger)
	}
	if !strings.Contains(res.messages[0].Text, "Working state (auto-tracked):") || !strings.Contains(res.messages[0].Text, "node:test=passed") {
		t.Fatalf("expected rendered ledger in summary message:\n%s", res.messages[0].Text)
	}

	// Zero active entries with oversized cp.Summary performs an in-place refold
	// (Through unchanged, Summary shrunk) so !next.Equal(cp) persists it.
	inPlace, err := prepareContext(context.Background(), prepareOpts{
		model:   mdl,
		history: nil,
		cp:      bloated,
		budget:  1200,
	})
	if err != nil {
		t.Fatalf("in-place refold failed: %v", err)
	}
	if inPlace.cp.Through != bloated.Through {
		t.Fatalf("Through changed: got %d want %d", inPlace.cp.Through, bloated.Through)
	}
	if inPlace.cp.Equal(bloated) {
		t.Fatal("expected Checkpoint.Equal to report change after in-place refold")
	}
}

func TestCompactionHandlesLargeReasoningToolTurnIn8kWindow(t *testing.T) {
	entries := []Entry{
		{Seq: 1, Message: Message{Role: "user", Text: "Fix rounding bug."}},
		{Seq: 2, Message: Message{
			Role:      "assistant",
			Reasoning: strings.Repeat("deep reasoning chain step verifying rounding invariant. ", 450),
			Calls:     []Call{{ID: "c1", Name: "edit_file", Args: json.RawMessage(`{"path":"pipeline.mjs","old":"a","new":"b"}`)}},
		}},
		{Seq: 3, Message: Message{Role: "tool", CallID: "c1", Text: "Updated pipeline.mjs"}},
	}
	res, err := prepareContext(context.Background(), prepareOpts{
		model:   summaryModel{},
		history: entries,
		budget:  7680, // 8192 - 512
	})
	if err != nil {
		t.Fatalf("8k compaction with huge reasoning failed: %v", err)
	}
	if res.after > 7680 {
		t.Fatalf("after=%d exceeds 7680", res.after)
	}
	if res.cp.Through != 3 {
		t.Fatalf("expected huge reasoning tool turn folded into checkpoint (Through=3), got %d", res.cp.Through)
	}
}

func TestMicroCompactionLatchPreservesByteIdenticalPrefix(t *testing.T) {
	entries := []Entry{
		{Seq: 1, Message: Message{Role: "user", Text: "Check logs."}},
		{Seq: 2, Message: Message{Role: "assistant", Calls: []Call{{ID: "c_old", Name: "shell", Args: json.RawMessage(`{}`)}}}},
		{Seq: 3, Message: Message{Role: "tool", CallID: "c_old", Text: "HEAD_LINE\n" + strings.Repeat("noise line ok\n", 900) + "@spill/call_old.log\nTAIL_FATAL"}},
		{Seq: 4, Message: Message{Role: "assistant", Calls: []Call{{ID: "c_r1", Name: "read_file", Args: json.RawMessage(`{}`)}}}},
		{Seq: 5, Message: Message{Role: "tool", CallID: "c_r1", Text: "small file 1"}},
		{Seq: 6, Message: Message{Role: "assistant", Calls: []Call{{ID: "c_r2", Name: "read_file", Args: json.RawMessage(`{}`)}}}},
		{Seq: 7, Message: Message{Role: "tool", CallID: "c_r2", Text: "small file 2"}},
	}
	res1, err := prepareContext(context.Background(), prepareOpts{
		model:      panicModel{},
		history:    entries,
		budget:     3600,
		allowMicro: true,
	})
	if err != nil {
		t.Fatalf("turn 1 micro-compact err: %v", err)
	}
	if res1.tier != "micro" || res1.pruned["c_old"] == "" {
		t.Fatalf("expected latched micro-compact for c_old, got tier=%q pruned=%v", res1.tier, res1.pruned)
	}
	if !strings.Contains(res1.messages[2].Text, "@spill/call_old.log") || !strings.Contains(res1.messages[2].Text, "HEAD_LINE") || !strings.Contains(res1.messages[2].Text, "TAIL_FATAL") {
		t.Fatalf("pruned output lost spill ref / head / tail:\n%s", res1.messages[2].Text)
	}

	// Next turn appends one small tool call; with latch preserved, no re-pruning occurs
	// and prefix messages [0..6] stay byte-identical for KV-cache reuse.
	entries2 := append(entries,
		Entry{Seq: 8, Message: Message{Role: "assistant", Calls: []Call{{ID: "c_r3", Name: "read_file", Args: json.RawMessage(`{}`)}}}},
		Entry{Seq: 9, Message: Message{Role: "tool", CallID: "c_r3", Text: "small file 3"}},
	)
	res2, err := prepareContext(context.Background(), prepareOpts{
		model:      panicModel{},
		history:    entries2,
		budget:     3600,
		allowMicro: true,
		pruned:     res1.pruned,
	})
	if err != nil {
		t.Fatalf("turn 2 err: %v", err)
	}
	if res2.tier != "" {
		t.Fatalf("expected cache-hit turn with tier=\"\", got %q", res2.tier)
	}
	for i := range res1.messages {
		if res2.messages[i].Text != res1.messages[i].Text {
			t.Fatalf("prefix message %d diverged (cache busted):\nold=%q\nnew=%q", i, res1.messages[i].Text, res2.messages[i].Text)
		}
	}
}

func TestCompactionOverflowRetryAndFallbackPreservesLedger(t *testing.T) {
	entries := []Entry{
		{Seq: 1, Message: Message{Role: "user", Text: "Fix bug"}},
		{Seq: 2, Message: Message{Role: "assistant", Calls: []Call{{ID: "c1", Name: "read_file", Args: json.RawMessage(`{"path":"a.go"}`)}}}},
		{Seq: 3, Message: Message{Role: "tool", CallID: "c1", Text: strings.Repeat("code line\n", 1200)}},
	}
	ledgerFn := func(prev *WorkLedger, _ []Entry) *WorkLedger {
		return &WorkLedger{Read: []string{"a.go"}, Modified: []string{"b.go"}}
	}

	t.Run("halves input on ErrContextOverflow", func(t *testing.T) {
		var lens []int
		mdl := funcModel{fn: func(_ context.Context, _ string, msgs []Message, _ []Spec) (Reply, error) {
			lens = append(lens, len(msgs[0].Text))
			if len(lens) == 1 {
				return Reply{}, &ModelError{Kind: ErrContextOverflow, Status: 400, Detail: "too long"}
			}
			return Reply{Text: "Condensed after retry."}, nil
		}}
		res, err := prepareContext(context.Background(), prepareOpts{
			model:         mdl,
			history:       entries,
			budget:        2500,
			ledgerUpdater: ledgerFn,
		})
		if err != nil {
			t.Fatalf("expected recovery after overflow retry, got %v", err)
		}
		if len(lens) != 2 || lens[1] >= lens[0] {
			t.Fatalf("expected halved input on retry, got lens=%v", lens)
		}
		if res.cp.Summary != "Condensed after retry." {
			t.Fatalf("unexpected summary: %q", res.cp.Summary)
		}
	})

	t.Run("falls back deterministically on summarizer error keeping Ledger", func(t *testing.T) {
		mdl := funcModel{fn: func(context.Context, string, []Message, []Spec) (Reply, error) {
			return Reply{}, errors.New("upstream unavailable")
		}}
		res, err := prepareContext(context.Background(), prepareOpts{
			model:         mdl,
			history:       entries,
			budget:        2000,
			ledgerUpdater: ledgerFn,
		})
		if err != nil {
			t.Fatalf("expected fallback instead of error, got %v", err)
		}
		if res.tier != "fallback" || res.after > 2000 {
			t.Fatalf("unexpected fallback result: tier=%q after=%d", res.tier, res.after)
		}
		if res.cp.Ledger == nil || len(res.cp.Ledger.Modified) != 1 || res.cp.Ledger.Modified[0] != "b.go" {
			t.Fatalf("fallback lost Ledger: %+v", res.cp.Ledger)
		}
	})

	t.Run("trims oversized LLM summary while keeping Ledger intact", func(t *testing.T) {
		mdl := funcModel{fn: func(context.Context, string, []Message, []Spec) (Reply, error) {
			return Reply{Text: strings.Repeat("Overlong verbose summary prose. ", 600)}, nil
		}}
		res, err := prepareContext(context.Background(), prepareOpts{
			model:         mdl,
			history:       entries,
			budget:        1500,
			ledgerUpdater: ledgerFn,
		})
		if err != nil {
			t.Fatalf("expected summary trim to fit, got %v", err)
		}
		if res.after > 1500 {
			t.Fatalf("after=%d exceeded 1500", res.after)
		}
		if res.cp.Ledger == nil || res.cp.Ledger.Read[0] != "a.go" || res.cp.Ledger.Modified[0] != "b.go" {
			t.Fatalf("trim lost Ledger: %+v", res.cp.Ledger)
		}
	})
}

func TestWireAccurateEstimateExcludesNonWireFields(t *testing.T) {
	base := Message{Role: "assistant", Text: "Done."}
	withMeta := base
	withMeta.Reasoning = strings.Repeat("internal thought ", 500) // plain answer: not replayed
	withMeta.Failed = true
	withMeta.Usage = &Usage{InputTokens: 99999, OutputTokens: 88888, CacheReadTokens: 77777}
	if estimateMessageTokens(withMeta) != estimateMessageTokens(base) {
		t.Fatalf("non-wire fields inflated estimate: base=%d withMeta=%d", estimateMessageTokens(base), estimateMessageTokens(withMeta))
	}

	// Tool-call assistant reasoning IS replayed and counted.
	withCall := Message{
		Role:      "assistant",
		Reasoning: strings.Repeat("step ", 120),
		Calls:     []Call{{ID: "c1", Name: "read_file", Args: json.RawMessage(`{"path":"a.go"}`)}},
	}
	noReasoning := withCall
	noReasoning.Reasoning = ""
	if estimateMessageTokens(withCall) <= estimateMessageTokens(noReasoning) {
		t.Fatalf("replayed tool-call reasoning should increase estimate: with=%d without=%d", estimateMessageTokens(withCall), estimateMessageTokens(noReasoning))
	}

	// Opaque ReasoningEncrypted blob is capped instead of counted at len/2.
	enc := Message{Role: "assistant", Text: "ok", ReasoningEncrypted: strings.Repeat("A", 20000)}
	if got := estimateMessageTokens(enc); got > 400 {
		t.Fatalf("encrypted reasoning blob inflated estimate to %d", got)
	}
}

func TestDoomTrackerSoftNudgesAndInvalidCap(t *testing.T) {
	classify := func(c Call, _ Result) StepInfo {
		switch c.Name {
		case "check":
			return StepInfo{Kind: StepCheck, Family: "go:test", Label: "test"}
		case "write":
			return StepInfo{Kind: StepWrite, Label: "edit_file"}
		case "inspect":
			return StepInfo{Kind: StepRead, Label: "inspect"}
		default:
			return StepInfo{Kind: StepOther}
		}
	}
	dt := doomTracker{classify: classify}

	// First check pass: no note.
	w, err := dt.observe(3, Call{Name: "check", Args: json.RawMessage(`{"f":"1"}`)}, Result{Status: Completed, Text: "ok 1"})
	if w != "" || err != nil {
		t.Fatalf("first check unexpected: w=%q err=%v", w, err)
	}
	// Second check pass with different args (same family): soft note, NEVER halts.
	w, err = dt.observe(3, Call{Name: "check", Args: json.RawMessage(`{"f":"2"}`)}, Result{Status: Completed, Text: "ok 2"})
	if err != nil || !strings.Contains(w, "already passed 2 times") {
		t.Fatalf("second check expected soft note, got w=%q err=%v", w, err)
	}
	// Intervening write resets family pass streak.
	_, err = dt.observe(3, Call{Name: "write", Args: json.RawMessage(`{}`)}, Result{Status: Completed, Text: "updated"})
	if err != nil {
		t.Fatal(err)
	}
	w, err = dt.observe(3, Call{Name: "check", Args: json.RawMessage(`{"f":"3"}`)}, Result{Status: Completed, Text: "ok 3"})
	if w != "" || err != nil {
		t.Fatalf("check after write should be cleared, got w=%q err=%v", w, err)
	}

	// 4 consecutive inspect calls trigger soft note without halting.
	for i := 1; i <= 4; i++ {
		w, err = dt.observe(3, Call{Name: "inspect", Args: json.RawMessage(`{"i":` + string(rune('0'+i)) + `}`)}, Result{Status: Completed, Text: "out"})
		if err != nil {
			t.Fatalf("inspect %d should not halt: %v", i, err)
		}
	}
	if !strings.Contains(w, "4 consecutive command-line inspection") {
		t.Fatalf("expected inspect streak soft note, got %q", w)
	}

	// Consecutive Invalid calls count toward hard consecutive-failure cap.
	dtInv := doomTracker{}
	for i := 1; i <= 4; i++ {
		_, err = dtInv.observe(2, Call{Name: "edit", Args: json.RawMessage(`{"bad":` + string(rune('0'+i)) + `}`)}, Result{Status: Invalid, Text: "bad"})
	}
	if !errors.Is(err, ErrDoomLoop) {
		t.Fatalf("expected ErrDoomLoop on 4 consecutive Invalid calls, got %v", err)
	}
}
