package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

func TestMigrateRetainsHistoryAndReopensCommandOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`INSERT INTO sessions(id,title,workspace,profile) VALUES('s','existing',?,'p')`, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(`
		INSERT INTO runs(id,session,submission,state,provider,model,snapshot,credential) VALUES('old','s','a','completed','p','m','{}','');
		INSERT INTO tool_calls(id,run,name,state) VALUES('old-call','old','shell','completed');
		INSERT INTO messages(session,run,body) VALUES('s','old','{"role":"user","text":"old history"}');
	`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	oldSnap, err := store.Snapshot("s")
	if err != nil || len(oldSnap.Messages) != 1 || oldSnap.Messages[0].Text != "old history" ||
		len(oldSnap.Tools) != 1 || oldSnap.Tools[0].Execution != nil {
		t.Fatalf("migrated snapshot: %+v (%v)", oldSnap, err)
	}
	r, err := store.Submit("s", "b", "new", nil, app.Profile{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(nil); err != nil {
		t.Fatal(err)
	}
	c := agent.Call{ID: "new-call", Name: "shell", Args: json.RawMessage(`{"command":"echo hi"}`)}
	if _, err := store.Reply(r, agent.Message{Role: "assistant", Calls: []agent.Call{c}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(r, c); err != nil {
		t.Fatal(err)
	}
	first := strings.Repeat("中", 1600)
	has := app.ToolOutput{CallID: c.ID, Chunks: []agent.OutputChunk{
		{Stream: agent.Stdout, Text: first}, {Stream: agent.Stderr, Text: "warning\n"},
	}, Truncated: true}
	if err := store.Output(r, has); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot("s")
	if err != nil {
		t.Fatal(err)
	}
	tool := snapshot.Tools[len(snapshot.Tools)-1]
	n := 0
	for _, chunk := range tool.Preview {
		n += len(chunk.Text)
		if !utf8.ValidString(chunk.Text) {
			t.Fatal("preview split a rune")
		}
	}
	if n > previewBytes || !tool.OutputTruncated || tool.State != "running" {
		t.Fatalf("unexpected preview: bytes=%d state=%s truncated=%v", n, tool.State, tool.OutputTruncated)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	log, err := store.ToolLog("s", c.ID)
	if err != nil || len(log.Chunks) != 2 || log.Chunks[0].Text != first || !log.Truncated || log.After <= oldSnap.After {
		t.Fatal("reopened command log lost stored output")
	}
	if _, err := store.ToolLog("another-session", c.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("expected session-scoped tool lookup, got %v", err)
	}
	if err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	events, err := store.Events("s", snapshot.After)
	if err != nil || len(events) != 1 || events[0].Type != "run.resumed" {
		t.Fatalf("resume replay: %+v (%v)", events, err)
	}
}

func TestSnapshotIncludesCompactionEvents(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Create(app.Session{ID: "s", Workspace: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	r, err := store.Submit("s", "one", "compact", nil, app.Profile{Name: "model"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(nil); err != nil {
		t.Fatal(err)
	}
	stats := agent.CompactStats{Reason: "budget", Estimate: 9000, Budget: 8000}
	if err := store.Compact(r, agent.Checkpoint{Through: 0, Summary: "summary"}, stats); err != nil {
		t.Fatal(err)
	}
	snap, err := store.Snapshot("s")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Compactions) != 1 || snap.Compactions[0].Event == 0 || snap.Compactions[0].RunID != r.ID ||
		snap.Compactions[0].Stats == nil || snap.Compactions[0].Stats.Reason != "budget" || snap.Compactions[0].Stats.Estimate != 9000 {
		t.Fatalf("compaction snapshot: %+v", snap.Compactions)
	}
}
