package app_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/app"
)

type pausedRestore struct {
	app.ToolFactory
	started chan struct{}
	resume  chan struct{}
}

func (f pausedRestore) RestoreCheckpoints(_ context.Context, dir string, manifests []string, blobs app.BlobStore) ([]string, []string, error) {
	close(f.started)
	<-f.resume
	return workspace.RestoreSnapshot(dir, manifests[0], blobs, "")
}

func TestUndoReservesOnlyItsWorkspace(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profile := app.Profile{ID: "test-model", Name: "Test", Model: "test"}
	if err := db.SaveProfile(profile); err != nil {
		t.Fatal(err)
	}

	factory := pausedRestore{started: make(chan struct{}), resume: make(chan struct{})}
	service := app.New(db, nil, nil, factory)
	newSession := func(dir string) app.Session {
		t.Helper()
		session, err := service.NewSession(context.Background(), dir, "", profile.ID, "", false)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	dir := t.TempDir()
	session, sameWorkspace := newSession(dir), newSession(dir)
	otherWorkspace := newSession(t.TempDir())
	old, err := service.Submit(session.ID, "first", "Task", nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest, err := workspace.CaptureSnapshot(t.Context(), dir, "", db, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveUndoCheckpoint(old, 1, 1, manifest); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(old, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}

	result := make(chan error, 1)
	go func() {
		_, err := service.Rewind(t.Context(), session.ID, app.RewindRequest{Target: "files", Scope: "run"})
		result <- err
	}()
	select {
	case <-factory.started:
	case err := <-result:
		t.Fatalf("undo returned before reaching restore: %v", err)
	case <-time.After(5 * time.Second):
		close(factory.resume)
		t.Fatal("undo did not start restoring")
	}
	for _, id := range []string{session.ID, sameWorkspace.ID} {
		if _, err := service.Submit(id, "concurrent", "Concurrent task", nil); !errors.Is(err, app.ErrConflict) {
			t.Errorf("submit in reserved workspace: got %v, want conflict", err)
		}
	}
	if _, err := service.Rewind(t.Context(), sameWorkspace.ID, app.RewindRequest{Target: "files", Scope: "run"}); !errors.Is(err, app.ErrConflict) {
		t.Errorf("concurrent rewind in reserved workspace: got %v, want conflict", err)
	}
	if _, err := service.Submit(otherWorkspace.ID, "independent", "Independent task", nil); err != nil {
		t.Errorf("submit in separate workspace: %v", err)
	}
	close(factory.resume)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "before" {
		t.Fatalf("file after undo: %q, %v", data, err)
	}
	if _, err := service.Submit(session.ID, "concurrent", "Retry after undo", nil); err != nil {
		t.Fatalf("submit after reservation release: %v", err)
	}
}
