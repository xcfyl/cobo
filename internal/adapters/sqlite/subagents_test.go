package sqlite

import (
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

func TestSubagentHistoryMigrationPreservesLegacyStatuses(t *testing.T) {
	store, path, _ := openTestStore(t)
	run, err := store.Submit("s1", "sub-1", "Delegate a task", nil, app.Profile{Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	active := app.SubagentEvent{ID: "legacy-active", RunID: run.ID, Phase: "running"}
	done := app.SubagentEvent{ID: "legacy-done", RunID: run.ID, CallID: "legacy-call", Phase: "completed", Summary: "Saved summary"}
	delegated := agent.Call{ID: done.CallID, Name: "run_subagent", Args: []byte(`{"task":"Inspect the whole project"}`)}
	if _, err := store.Reply(run, agent.Message{Role: "assistant", Calls: []agent.Call{delegated}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(run, delegated); err != nil {
		t.Fatal(err)
	}
	report := "## Report\n\nFull findings returned to the parent."
	if _, err := store.FinishCall(run, delegated, agent.Result{Status: agent.Completed,
		Text: "[subagent:explore · model:test · turns:2]\n" + report}); err != nil {
		t.Fatal(err)
	}
	if err := store.tx(func(tx *transaction) error {
		for _, status := range []app.SubagentEvent{active, done} {
			if err := event(tx, run, "subagent.updated", status); err != nil {
				return err
			}
		}
		_, err := tx.Exec("DROP TABLE subagent_inputs; DROP TABLE subagent_runs; DROP TABLE subagent_events; DROP INDEX subagent_status; ALTER TABLE approvals DROP COLUMN args; ALTER TABLE tool_calls DROP COLUMN effective_args; PRAGMA user_version=7;")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	upgraded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if err := upgraded.Recover(); err != nil {
		t.Fatal(err)
	}
	if err := upgraded.Recover(); err != nil {
		t.Fatal(err)
	}
	legacy, err := upgraded.SubagentSnapshot("s1", done.ID)
	if err != nil || !legacy.Legacy || legacy.Agent.Summary != done.Summary ||
		legacy.Agent.Task != "Inspect the whole project" || legacy.Report != report || len(legacy.Events) != 0 {
		t.Fatalf("legacy completed snapshot = %+v, %v", legacy, err)
	}
	recovered, err := upgraded.SubagentSnapshot("s1", active.ID)
	if err != nil || !recovered.Legacy || recovered.Agent.Phase != "interrupted" || len(recovered.Events) != 1 {
		t.Fatalf("legacy interrupted snapshot = %+v, %v", recovered, err)
	}
}
