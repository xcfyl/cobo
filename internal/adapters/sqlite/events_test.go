package sqlite

import (
	"errors"
	"testing"

	"github.com/xcfyl/cobo/internal/app"
)

func TestEventWakeupsOnlyAfterCommit(t *testing.T) {
	store, _, _ := openTestStore(t)
	const session = "s1"
	run, err := store.Submit(session, "watch", "hello", nil, app.Profile{Name: "model"})
	if err != nil {
		t.Fatal(err)
	}
	initial, err := store.Snapshot(session)
	if err != nil {
		t.Fatal(err)
	}
	first, stopFirst := store.WatchEvents(session)
	defer stopFirst()
	second, stopSecond := store.WatchEvents(session)
	defer stopSecond()
	other, stopOther := store.WatchEvents("other-session")
	defer stopOther()

	rolledBack := errors.New("rollback")
	if err := store.tx(func(tx *transaction) error {
		if err := event(tx, run, "rolled-back", nil); err != nil {
			return err
		}
		return rolledBack
	}); !errors.Is(err, rolledBack) {
		t.Fatalf("transaction returned %v", err)
	}
	if len(first) != 0 || len(second) != 0 {
		t.Fatal("rollback woke a subscriber")
	}
	for range 2 {
		if err := store.tx(func(tx *transaction) error { return event(tx, run, "committed", nil) }); err != nil {
			t.Fatal(err)
		}
	}
	if len(first) != 1 || len(second) != 1 || len(other) != 0 {
		t.Fatalf("unexpected queued wakeups: %d, %d, unrelated %d", len(first), len(second), len(other))
	}
	events, err := store.Events(session, initial.After)
	if err != nil || len(events) != 2 || events[0].Type != "committed" || events[1].ID <= events[0].ID {
		t.Fatalf("replay after commit: %+v (%v)", events, err)
	}
	<-first
	stopFirst()
	store.NotifyEvents(session)
	if len(first) != 0 {
		t.Fatal("closed subscription received a wakeup")
	}
}
