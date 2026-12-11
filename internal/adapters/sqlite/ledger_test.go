package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	_ "modernc.org/sqlite"
)

func TestCheckpointLedgerRoundTripAndFork(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cobo.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	prof := app.Profile{ID: "p1", Name: "P1", Protocol: "chat", Model: "deepseek-flash", Context: 32000, Output: 2048}
	if err := st.SaveProfile(prof); err != nil {
		t.Fatal(err)
	}
	sess := app.Session{ID: "sess_ledger", Title: "s1", Workspace: t.TempDir(), ProfileID: prof.ID}
	if err := st.Create(sess); err != nil {
		t.Fatal(err)
	}
	run, err := st.Submit(sess.ID, "sub1", "fix rounding", nil, prof)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := st.Reply(run, agent.Message{Role: "assistant", Text: "done step 1"})
	if err != nil {
		t.Fatal(err)
	}

	wantLedger := &agent.WorkLedger{
		Read:     []string{"alpha.mjs", "pipeline.mjs"},
		Modified: []string{"pipeline.mjs"},
		Checks: []agent.CheckRecord{
			{Family: "node:test", Passed: true, Stale: false},
			{Family: "eslint:lint", Passed: false, Stale: true},
		},
	}
	cp := agent.Checkpoint{
		Through: seq,
		Summary: "Compacted summary.",
		Focus:   "fix rounding",
		Ledger:  wantLedger,
	}
	if err := st.Compact(run, cp, agent.CompactStats{Reason: "budget", Estimate: 6000, Budget: 5000}); err != nil {
		t.Fatal(err)
	}

	loaded, err := st.LoadState(run.ID, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Checkpoint.Equal(cp) {
		t.Fatalf("LoadState checkpoint mismatch:\ngot  %+v (ledger=%+v)\nwant %+v (ledger=%+v)", loaded.Checkpoint, loaded.Checkpoint.Ledger, cp, cp.Ledger)
	}

	// Fork carries the structured ledger over to the child session.
	forked, err := st.ForkSession(sess.ID, seq, "fork")
	if err != nil {
		t.Fatal(err)
	}
	_, forkCP, _, err := st.CompactionState(forked.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !forkCP.Ledger.Equal(wantLedger) {
		t.Fatalf("ForkSession lost Ledger: got %+v want %+v", forkCP.Ledger, wantLedger)
	}

	// Finish run so manual CompactSession can persist an updated ledger too.
	if err := st.Finish(run, "completed", ""); err != nil {
		t.Fatal(err)
	}
	seq2, err := st.Reply(run, agent.Message{Role: "assistant", Text: "step 2"})
	if err != nil {
		t.Fatal(err)
	}
	cp2 := cp
	cp2.Through = seq2
	cp2.Ledger = &agent.WorkLedger{Read: []string{"alpha.mjs", "pipeline.mjs", "beta.mjs"}, Modified: []string{"pipeline.mjs"}}
	if _, err := st.CompactSession(sess.ID, run, cp2, agent.CompactStats{Reason: "manual", Estimate: 2000, Budget: 5000}); err != nil {
		t.Fatal(err)
	}
	_, reloadedCP, _, err := st.CompactionState(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reloadedCP.Equal(cp2) {
		t.Fatalf("CompactSession ledger mismatch: got %+v want %+v", reloadedCP.Ledger, cp2.Ledger)
	}
}

func TestMigrateCheckpointLedgerFromV12(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "v12.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Simulate a v12 database whose checkpoints table lacks the ledger column.
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		"PRAGMA foreign_keys = OFF",
		"DROP TABLE checkpoints",
		"CREATE TABLE checkpoints (session TEXT PRIMARY KEY REFERENCES sessions(id), through_seq INTEGER NOT NULL, summary TEXT NOT NULL, focus TEXT NOT NULL)",
		"PRAGMA user_version = 12",
	} {
		if _, err := raw.Exec(stmt); err != nil {
			raw.Close()
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	raw.Close()

	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open v12 migration failed: %v", err)
	}
	defer reopened.Close()

	var version int
	if err := reopened.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 14 {
		t.Fatalf("user_version = %d (err=%v), want 14", version, err)
	}
	var cnt int
	if err := reopened.db.QueryRow("SELECT count(*) FROM pragma_table_info('checkpoints') WHERE name='ledger'").Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("ledger column missing after migration: cnt=%d err=%v", cnt, err)
	}
	var sessCols int
	if err := reopened.db.QueryRow("SELECT count(*) FROM pragma_table_info('sessions') WHERE name IN ('effort','goal','goal_verify')").Scan(&sessCols); err != nil || sessCols != 3 {
		t.Fatalf("session control columns missing after v14 migration: count=%d err=%v", sessCols, err)
	}
}
