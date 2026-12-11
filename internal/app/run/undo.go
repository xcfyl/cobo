package run

import (
	"context"
	"log/slog"
)

// undoRecorder holds a single baseline for all writes in an assistant turn.
// An unfinished checkpoint stays hidden if the daemon stops during the turn.
type undoRecorder struct {
	open      func(context.Context) (UndoSnapshots, error)
	modeFn    func() string
	snapshots UndoSnapshots
	store     workspaceCheckpointStore
	run       Run
	id        int64
	before    string
	attempted bool
}

func (s *Service) newUndoRecorder(r Run, workspace string, modeFn func() string, enabled *bool) undoRecorder {
	undo := undoRecorder{store: s.checkpoints, run: r, modeFn: modeFn}
	if workspace == "" || enabled != nil && !*enabled {
		return undo
	}
	undo.open = func(ctx context.Context) (UndoSnapshots, error) {
		return s.tools.UndoSnapshots(ctx, workspace)
	}
	return undo
}

func (u *undoRecorder) begin(ctx context.Context, turn int, seq int64) {
	if u.attempted {
		return
	}
	if u.modeFn != nil && u.modeFn() == "read-only" {
		return
	}
	u.attempted = true
	if u.open != nil {
		snapshots, err := u.open(ctx)
		if err != nil {
			slog.Warn("open undo snapshots", "run", u.run.ID, "error", err)
			return
		}
		u.open, u.snapshots = nil, snapshots
	}
	if u.snapshots == nil {
		return
	}
	before, err := u.snapshots.Capture(ctx)
	if err == nil {
		u.id, err = u.store.BeginUndoCheckpoint(u.run, turn, seq)
		u.before = before
	}
	if err != nil {
		slog.Warn("capture undo baseline", "run", u.run.ID, "error", err)
	}
}

func (u *undoRecorder) finish(ctx context.Context) {
	u.attempted = false
	if u.id == 0 {
		return
	}
	id := u.id
	u.id = 0
	after, err := u.snapshots.Capture(context.WithoutCancel(ctx))
	var manifest string
	if err == nil {
		manifest, err = u.snapshots.Checkpoint(u.before, after)
	}
	if err != nil {
		slog.Warn("capture undo changes", "run", u.run.ID, "error", err)
	}
	if err := u.store.FinishUndoCheckpoint(id, manifest); err != nil {
		slog.Warn("finish undo checkpoint", "run", u.run.ID, "error", err)
	}
}
