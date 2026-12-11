package sqlite

import (
	"database/sql"
	"errors"

	"github.com/xcfyl/cobo/internal/app"
)

func readRewindCheckpoint(row scan) (app.RewindCheckpoint, error) {
	var c app.RewindCheckpoint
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

func (s *Store) BeginUndoCheckpoint(r app.Run, turn int, seq int64) (int64, error) {
	var id int64
	err := s.db.QueryRow("INSERT INTO undo_checkpoints(session,run,turn,seq,manifest) VALUES(?,?,?,?, '') RETURNING id", r.SessionID, r.ID, turn, seq).Scan(&id)
	return id, err
}

func (s *Store) FinishUndoCheckpoint(id int64, manifest string) error {
	if manifest == "" {
		_, err := s.db.Exec("DELETE FROM undo_checkpoints WHERE id=? AND manifest='' AND undone=0", id)
		return err
	}
	_, err := s.db.Exec("UPDATE undo_checkpoints SET manifest=? WHERE id=? AND manifest='' AND undone=0", manifest, id)
	return err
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

func (s *Store) RewindCheckpoints(sessionID string) ([]app.RewindCheckpoint, error) {
	return list(s.db, "SELECT id,run,turn,seq,created FROM undo_checkpoints WHERE session=? AND undone=0 AND manifest!='' ORDER BY id", readRewindCheckpoint, sessionID)
}

func (s *Store) ResolveRewind(sessionID, scope, runID string) (int64, string, int64, []string, error) {
	var id int64
	var targetRunID string
	var seq int64
	var manifests []string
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
				"SELECT id,run,seq FROM undo_checkpoints WHERE session=? AND run=? AND undone=0 AND manifest!='' ORDER BY id ASC LIMIT 1",
				sessionID, runID,
			).Scan(&id, &targetRunID, &seq)
			if errors.Is(err, sql.ErrNoRows) {
				return app.InputError("no rewind checkpoint found for that run")
			}
		case scope == "turn":
			err = tx.QueryRow(
				"SELECT id,run,seq FROM undo_checkpoints WHERE session=? AND undone=0 AND manifest!='' ORDER BY id DESC LIMIT 1",
				sessionID,
			).Scan(&id, &targetRunID, &seq)
			if errors.Is(err, sql.ErrNoRows) {
				return app.InputError("no file changes available to rewind")
			}
		default:
			var latestRun string
			err = tx.QueryRow(
				"SELECT run FROM undo_checkpoints WHERE session=? AND undone=0 AND manifest!='' ORDER BY id DESC LIMIT 1",
				sessionID,
			).Scan(&latestRun)
			if errors.Is(err, sql.ErrNoRows) {
				return app.InputError("no file changes available to rewind")
			}
			if err != nil {
				return err
			}
			err = tx.QueryRow(
				"SELECT id,run,seq FROM undo_checkpoints WHERE session=? AND run=? AND undone=0 AND manifest!='' ORDER BY id ASC LIMIT 1",
				sessionID, latestRun,
			).Scan(&id, &targetRunID, &seq)
		}
		if err != nil {
			return err
		}
		manifests, err = list(tx, "SELECT manifest FROM undo_checkpoints WHERE session=? AND id>=? AND undone=0 AND manifest!='' ORDER BY id", func(row scan) (string, error) {
			var manifest string
			err := row.Scan(&manifest)
			return manifest, err
		}, sessionID, id)
		return err
	})
	return id, targetRunID, seq, manifests, err
}

func (s *Store) CompleteRewind(sessionID, targetRunID string, checkpointID int64, target, scope string, throughSeq int64, truncateConversation bool, restored, removed []string) (app.RewindResult, error) {
	if restored == nil {
		restored = []string{}
	}
	if removed == nil {
		removed = []string{}
	}
	res := app.RewindResult{
		Target:       target,
		CheckpointID: checkpointID,
		RunID:        targetRunID,
		Scope:        scope,
		ThroughSeq:   throughSeq,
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
		if checkpointID > 0 {
			if _, err := tx.Exec("UPDATE undo_checkpoints SET undone=1 WHERE session=? AND id>=? AND undone=0", sessionID, checkpointID); err != nil {
				return err
			}
		}
		if truncateConversation {
			if throughSeq < 0 {
				throughSeq = 0
			}
			allMsgs, err := list(tx, "SELECT seq,body FROM messages WHERE session=? ORDER BY seq", readEntry, sessionID)
			if err != nil {
				return err
			}
			// Keep assistant(tool_calls) paired with immediately following tool responses if cutting mid-turn.
			effectiveThrough := throughSeq
			if effectiveThrough > 0 {
				cutIdx := -1
				for i, entry := range allMsgs {
					if entry.Seq <= effectiveThrough {
						cutIdx = i
					}
				}
				if cutIdx >= 0 && (len(allMsgs[cutIdx].Calls) > 0 || allMsgs[cutIdx].Role == "tool") {
					for cutIdx+1 < len(allMsgs) && allMsgs[cutIdx+1].Role == "tool" {
						cutIdx++
					}
					effectiveThrough = allMsgs[cutIdx].Seq
				}
			}
			res.ThroughSeq = effectiveThrough
			for _, entry := range allMsgs {
				if entry.Seq > effectiveThrough {
					res.DeletedMessages++
					if res.RestoredPrompt == "" && entry.Role == "user" {
						res.RestoredPrompt = entry.Text
					}
				}
			}
			if _, err := tx.Exec("DELETE FROM messages WHERE session=? AND seq>?", sessionID, effectiveThrough); err != nil {
				return err
			}
			// Keep checkpoint consistent if it pointed past the rewind boundary.
			var cpThrough int64
			if cErr := tx.QueryRow("SELECT through_seq FROM checkpoints WHERE session=?", sessionID).Scan(&cpThrough); cErr == nil && cpThrough > effectiveThrough {
				if _, err := tx.Exec("DELETE FROM checkpoints WHERE session=?", sessionID); err != nil {
					return err
				}
			}
			if effectiveThrough == 0 {
				_, _ = tx.Exec("DELETE FROM session_todos WHERE session=?", sessionID)
			}
		}
		eventRunID := targetRunID
		if eventRunID == "" {
			_ = tx.QueryRow("SELECT id FROM runs WHERE session=? ORDER BY rowid DESC LIMIT 1", sessionID).Scan(&eventRunID)
		}
		if eventRunID != "" {
			r := app.Run{ID: eventRunID, SessionID: sessionID}
			return event(tx, r, "session.rewound", res)
		}
		return nil
	})
	return res, err
}
