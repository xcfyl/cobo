package sqlite

import (
	"cobo.local/agent/internal/app"
	"database/sql"
	"errors"
)

func readUndoCheckpoint(row scan) (app.UndoCheckpoint, error) {
	var c app.UndoCheckpoint
	err := row.Scan(&c.ID, &c.RunID, &c.Turn, &c.Seq, &c.Created)
	return c, err
}

func (s *Store) PutBlob(hash string, data []byte) error {
	_, err := s.db.Exec("INSERT OR IGNORE INTO undo_blobs(hash,data) VALUES(?,?)", hash, data)
	return err
}

func (s *Store) GetBlob(hash string) ([]byte, error) {
	var data []byte
	err := s.db.QueryRow("SELECT data FROM undo_blobs WHERE hash=?", hash).Scan(&data)
	return data, missing(err)
}

func (s *Store) LatestUndoManifest(sessionID string) (string, error) {
	var manifest string
	err := s.db.QueryRow("SELECT manifest FROM undo_checkpoints WHERE session=? ORDER BY id DESC LIMIT 1", sessionID).Scan(&manifest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return manifest, err
}

func (s *Store) SaveUndoCheckpoint(r app.Run, turn int, seq int64, manifest string) error {
	return s.tx(func(tx *transaction) error {
		var existing int
		if err := tx.QueryRow("SELECT count(*) FROM undo_checkpoints WHERE run=? AND seq=? AND undone=0", r.ID, seq).Scan(&existing); err != nil {
			return err
		}
		if existing > 0 {
			return nil
		}
		_, err := tx.Exec(
			"INSERT INTO undo_checkpoints(session,run,turn,seq,manifest) VALUES(?,?,?,?,?)",
			r.SessionID, r.ID, turn, seq, manifest,
		)
		return err
	})
}

func (s *Store) UndoCheckpoints(sessionID string) ([]app.UndoCheckpoint, error) {
	return list(s.db, "SELECT id,run,turn,seq,created FROM undo_checkpoints WHERE session=? AND undone=0 ORDER BY id", readUndoCheckpoint, sessionID)
}

func (s *Store) ResolveUndo(sessionID, scope, runID string) (int64, string, string, error) {
	var id int64
	var targetRunID, manifest string
	err := s.tx(func(tx *transaction) error {
		var active int
		if err := tx.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running','waiting')", sessionID).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return app.ErrConflict
		}
		var err error
		switch {
		case runID != "":
			err = tx.QueryRow(
				"SELECT id,run,manifest FROM undo_checkpoints WHERE session=? AND run=? AND undone=0 ORDER BY id ASC LIMIT 1",
				sessionID, runID,
			).Scan(&id, &targetRunID, &manifest)
			if errors.Is(err, sql.ErrNoRows) {
				return app.InputError("no undo checkpoint found for that run")
			}
		case scope == "turn":
			err = tx.QueryRow(
				"SELECT id,run,manifest FROM undo_checkpoints WHERE session=? AND undone=0 ORDER BY id DESC LIMIT 1",
				sessionID,
			).Scan(&id, &targetRunID, &manifest)
			if errors.Is(err, sql.ErrNoRows) {
				return app.InputError("no file changes available to undo")
			}
		default:
			var latestRun string
			err = tx.QueryRow(
				"SELECT run FROM undo_checkpoints WHERE session=? AND undone=0 ORDER BY id DESC LIMIT 1",
				sessionID,
			).Scan(&latestRun)
			if errors.Is(err, sql.ErrNoRows) {
				return app.InputError("no file changes available to undo")
			}
			if err != nil {
				return err
			}
			err = tx.QueryRow(
				"SELECT id,run,manifest FROM undo_checkpoints WHERE session=? AND run=? AND undone=0 ORDER BY id ASC LIMIT 1",
				sessionID, latestRun,
			).Scan(&id, &targetRunID, &manifest)
		}
		return err
	})
	return id, targetRunID, manifest, err
}

func (s *Store) CompleteUndo(sessionID, targetRunID string, checkpointID int64, scope string, restored, removed []string) (app.UndoResult, error) {
	if restored == nil {
		restored = []string{}
	}
	if removed == nil {
		removed = []string{}
	}
	res := app.UndoResult{
		CheckpointID: checkpointID,
		RunID:        targetRunID,
		Scope:        scope,
		Restored:     restored,
		Removed:      removed,
	}
	err := s.tx(func(tx *transaction) error {
		var active int
		if err := tx.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running','waiting')", sessionID).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return app.ErrConflict
		}
		if _, err := tx.Exec("UPDATE undo_checkpoints SET undone=1 WHERE session=? AND id>=? AND undone=0", sessionID, checkpointID); err != nil {
			return err
		}
		r := app.Run{ID: targetRunID, SessionID: sessionID}
		return event(tx, r, "workspace.undone", res)
	})
	return res, err
}
