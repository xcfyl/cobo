package sqlite

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
)

func openTestStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.sqlite")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ws := t.TempDir()
	if err := store.Create(app.Session{ID: "s1", Workspace: ws}); err != nil {
		t.Fatal(err)
	}
	return store, path, ws
}

func TestApprovalIdempotencyAndCancelWaiting(t *testing.T) {
	store, _, _ := openTestStore(t)
	r, err := store.Submit("s1", "sub-1", "do work", nil, app.Profile{Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(nil); err != nil {
		t.Fatal(err)
	}
	c1 := agent.Call{ID: "c1", Name: "edit_file", Args: json.RawMessage(`{"path":"a.txt"}`)}
	c2 := agent.Call{ID: "c2", Name: "read_file", Args: json.RawMessage(`{"path":"b.txt"}`)}
	if _, err := store.Reply(r, agent.Message{Role: "assistant", Calls: []agent.Call{c1, c2}}); err != nil {
		t.Fatal(err)
	}
	apprID, err := store.Await(r, c1, agent.ApprovalRequest{Reason: "confirm edit"})
	if err != nil || apprID == "" {
		t.Fatalf("Await = %q, %v", apprID, err)
	}
	if err := store.Pause(r, apprID); err != nil {
		t.Fatal(err)
	}
	// A waiting run still blocks concurrent runs in the same session.
	if _, err := store.Submit("s1", "sub-2", "another", nil, app.Profile{Name: "m"}); !errors.Is(err, app.ErrConflict) {
		t.Fatalf("expected ErrConflict while waiting, got %v", err)
	}

	snapBefore, err := store.Snapshot("s1")
	if err != nil {
		t.Fatal(err)
	}
	first, _, changed1, err := store.AnswerApproval(apprID, app.ApprovalAnswer{Approve: true, Scope: "allow_once", Note: "go ahead"})
	if err != nil || !changed1 || first.Approve == nil || !*first.Approve || first.Note != "go ahead" {
		t.Fatalf("first answer = %+v, changed=%v, %v", first, changed1, err)
	}
	// Second answer with different payload must be a no-op returning the original decision.
	second, _, changed2, err := store.AnswerApproval(apprID, app.ApprovalAnswer{Approve: false, Scope: "deny", Note: "changed mind"})
	if err != nil || changed2 || second.Approve == nil || !*second.Approve || second.Note != "go ahead" {
		t.Fatalf("second answer broke idempotency: %+v, changed=%v, %v", second, changed2, err)
	}
	events, err := store.Events("s1", snapBefore.After)
	if err != nil || len(events) != 2 || events[0].Type != "approval.resolved" || events[1].Type != "run.resumed" {
		t.Fatalf("expected single approval.resolved + run.resumed, got %+v (%v)", events, err)
	}
	state, err := store.LoadState(r.ID, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if state.Turns != 1 || len(state.Open) != 2 ||
		state.Open[0].Status != agent.Answered || state.Open[0].Answer == nil || !state.Open[0].Answer.Approve ||
		state.Open[1].Status != agent.Pending {
		t.Fatalf("LoadState = %+v", state)
	}
	// Cancelling the queued resumed run settles both open calls cleanly.
	cancelled, err := store.CancelQueuedOrWaiting(r.ID)
	if err != nil || !cancelled {
		t.Fatalf("CancelQueuedOrWaiting = %v, %v", cancelled, err)
	}
	snap, err := store.Snapshot("s1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Runs[0].State != "cancelled" || len(snap.Messages) != 4 {
		t.Fatalf("expected cancelled run with settled tool messages: runs=%+v msgs=%d", snap.Runs, len(snap.Messages))
	}
}

func TestFollowUpInputAndFinishRace(t *testing.T) {
	store, _, _ := openTestStore(t)
	r, err := store.Submit("s1", "sub-1", "initial", nil, app.Profile{Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(nil); err != nil {
		t.Fatal(err)
	}
	in1, err := store.AddInput(r.ID, "in-1", "also check edge cases", "followup", nil)
	if err != nil {
		t.Fatal(err)
	}
	// Duplicate submissionId returns the same input idempotently.
	inDup, err := store.AddInput(r.ID, "in-1", "different text", "steering", nil)
	if err != nil || inDup.ID != in1.ID || inDup.Text != "also check edge cases" {
		t.Fatalf("idempotent AddInput = %+v, %v", inDup, err)
	}
	// Completing while an unconsumed input exists must re-queue the run instead of finishing it.
	if err := store.Finish(r, "completed", ""); err != nil {
		t.Fatal(err)
	}
	updated, err := store.Run(r.ID)
	if err != nil || updated.State != "queued" {
		t.Fatalf("expected requeued run, got %+v (%v)", updated, err)
	}
	if _, err := store.Claim(nil); err != nil {
		t.Fatal(err)
	}
	taken, err := store.TakeInputs(r)
	if err != nil || len(taken) != 1 || taken[0].Text != "also check edge cases" {
		t.Fatalf("TakeInputs = %+v, %v", taken, err)
	}
	if err := store.Finish(r, "completed", ""); err != nil {
		t.Fatal(err)
	}
	done, err := store.Run(r.ID)
	if err != nil || done.State != "completed" {
		t.Fatalf("expected completed run, got %+v (%v)", done, err)
	}
	// Adding follow-up input to a finished run must return ErrConflict.
	if _, err := store.AddInput(r.ID, "in-2", "too late", "followup", nil); !errors.Is(err, app.ErrConflict) {
		t.Fatalf("expected ErrConflict after finish, got %v", err)
	}
}

func TestRunUsageAccumulatesAndEmitsEvents(t *testing.T) {
	store, _, _ := openTestStore(t)
	r, err := store.Submit("s1", "sub-usage", "check usage", nil, app.Profile{Name: "anthropic", Model: "claude", Context: 64000, Output: 4096})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(nil); err != nil {
		t.Fatal(err)
	}
	u1 := &agent.Usage{InputTokens: 1000, OutputTokens: 100, CacheWriteTokens: 800}
	if _, err := store.Reply(r, agent.Message{Role: "assistant", Text: "step 1", Usage: u1}); err != nil {
		t.Fatal(err)
	}
	u2 := &agent.Usage{InputTokens: 2000, OutputTokens: 150, CacheReadTokens: 1600, ReasoningTokens: 50}
	if _, err := store.Reply(r, agent.Message{Role: "assistant", Text: "step 2", Usage: u2}); err != nil {
		t.Fatal(err)
	}
	if err := store.Finish(r, "completed", ""); err != nil {
		t.Fatal(err)
	}
	snap, err := store.Snapshot("s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Runs) != 1 || snap.Runs[0].Usage == nil {
		t.Fatalf("missing run usage in snapshot: %+v", snap.Runs)
	}
	got := *snap.Runs[0].Usage
	want := app.RunUsage{
		Usage:               agent.Usage{InputTokens: 3000, OutputTokens: 250, CacheReadTokens: 1600, CacheWriteTokens: 800, ReasoningTokens: 50},
		LastInputTokens:     2000,
		LastCacheReadTokens: 1600,
		ContextWindow:       64000,
	}
	if got != want {
		t.Fatalf("run usage = %+v, want %+v", got, want)
	}
	events, err := store.Events("s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	usageEvents := 0
	var completedRun app.Run
	for _, ev := range events {
		if ev.Type == "run.usage" {
			usageEvents++
		}
		if ev.Type == "run.completed" {
			if err := json.Unmarshal(ev.Data, &completedRun); err != nil {
				t.Fatal(err)
			}
		}
	}
	if usageEvents != 2 || completedRun.Usage == nil || *completedRun.Usage != want {
		t.Fatalf("usage events=%d completed=%+v", usageEvents, completedRun.Usage)
	}
}
