package sqlite

import (
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"database/sql"
	"errors"
	"strings"
)

func (s *Store) CompactionState(sessionID string) (app.Run, agent.Checkpoint, []agent.Entry, error) {
	var latest app.Run
	var cp agent.Checkpoint
	var history []agent.Entry
	err := s.tx(func(tx *transaction) error {
		if _, err := readSession(tx.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", sessionID)); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running','waiting')", sessionID).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return app.ErrConflict
		}
		var err error
		latest, err = readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE session=? ORDER BY rowid DESC LIMIT 1", sessionID))
		if err != nil {
			if errors.Is(err, app.ErrNotFound) {
				return app.InputError("no conversation history to compact")
			}
			return err
		}
		var ledgerRaw string
		err = tx.QueryRow("SELECT through_seq,summary,focus,ledger FROM checkpoints WHERE session=?", sessionID).
			Scan(&cp.Through, &cp.Summary, &cp.Focus, &ledgerRaw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		cp.Ledger = decodeLedger(ledgerRaw)
		history, err = list(tx, "SELECT seq,body FROM messages WHERE session=? AND seq>? ORDER BY seq", readEntry, sessionID, cp.Through)
		return err
	})
	return latest, cp, history, err
}

func (s *Store) CompactSession(sessionID string, r app.Run, cp agent.Checkpoint, stats agent.CompactStats) (app.Compaction, error) {
	var out app.Compaction
	err := s.tx(func(tx *transaction) error {
		var active int
		if err := tx.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running','waiting')", sessionID).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return app.ErrConflict
		}
		var currentThrough int64
		err := tx.QueryRow("SELECT through_seq FROM checkpoints WHERE session=?", sessionID).Scan(&currentThrough)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if currentThrough >= cp.Through {
			return app.ErrConflict
		}
		if _, err := tx.Exec(
			"INSERT INTO checkpoints(session,through_seq,summary,focus,ledger) VALUES(?,?,?,?,?) ON CONFLICT(session) DO UPDATE SET through_seq=excluded.through_seq,summary=excluded.summary,focus=excluded.focus,ledger=excluded.ledger",
			sessionID, cp.Through, cp.Summary, cp.Focus, encodeLedger(cp.Ledger),
		); err != nil {
			return err
		}
		payload := map[string]any{"through": cp.Through}
		if stats.Reason != "" {
			payload["reason"] = stats.Reason
		}
		if stats.Estimate > 0 {
			payload["estimate"] = stats.Estimate
		}
		if stats.Budget > 0 {
			payload["budget"] = stats.Budget
		}
		res, err := appendEvent(tx, sessionID, r.ID, "context.compacted", payload)
		if err != nil {
			return err
		}
		eventID, err := res.LastInsertId()
		if err != nil {
			return err
		}
		st := stats
		out = app.Compaction{
			Event:   eventID,
			RunID:   r.ID,
			Through: cp.Through,
			Stats:   &st,
		}
		return nil
	})
	return out, err
}

func (s *Store) ForkSession(sourceSessionID string, throughSeq int64, title string) (app.Session, error) {
	return s.ForkSessionWithMeta(sourceSessionID, throughSeq, title, "", "", "")
}

func (s *Store) ForkSessionWithMeta(sourceSessionID string, throughSeq int64, title, workspace, wtRepo, wtBranch string) (app.Session, error) {
	var forked app.Session
	err := s.tx(func(tx *transaction) error {
		source, err := readSession(tx.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", sourceSessionID))
		if err != nil {
			return err
		}
		allMsgs, err := list(tx, "SELECT seq,body FROM messages WHERE session=? ORDER BY seq", readEntry, sourceSessionID)
		if err != nil {
			return err
		}
		if len(allMsgs) == 0 {
			return app.InputError("cannot fork a session with no messages")
		}
		cutIdx := len(allMsgs) - 1
		if throughSeq > 0 {
			cutIdx = -1
			for i, entry := range allMsgs {
				if entry.Seq == throughSeq {
					cutIdx = i
					break
				}
			}
			if cutIdx < 0 {
				return app.InputError("message sequence not found in session")
			}
		}
		// Keep assistant(tool_calls) paired with all immediately following tool messages.
		endIdx := cutIdx
		if allMsgs[endIdx].Role == "assistant" && len(allMsgs[endIdx].Calls) > 0 {
			for endIdx+1 < len(allMsgs) && allMsgs[endIdx+1].Role == "tool" {
				endIdx++
			}
		} else if allMsgs[endIdx].Role == "tool" {
			for endIdx+1 < len(allMsgs) && allMsgs[endIdx+1].Role == "tool" {
				endIdx++
			}
		}
		copied := allMsgs[:endIdx+1]
		effectiveThrough := copied[len(copied)-1].Seq

		if title == "" {
			title = source.Title + " (fork)"
			if len(title) > 200 {
				title = title[:200]
			}
		}
		targetWS := source.Workspace
		if strings.TrimSpace(workspace) != "" {
			targetWS = strings.TrimSpace(workspace)
		}
		newID := agent.ID()
		if _, err := tx.Exec(
			"INSERT INTO sessions(id,title,workspace,profile,mode,effort,goal,goal_verify,archived,parent_id,fork_seq,worktree_repo,worktree_branch) VALUES(?,?,?,?,?,?,?,?,0,?,?,?,?)",
			newID, title, targetWS, source.ProfileID, source.Mode, source.Effort, source.Goal, source.GoalVerify, source.ID, effectiveThrough, strings.TrimSpace(wtRepo), strings.TrimSpace(wtBranch),
		); err != nil {
			return err
		}
		seedRun := app.Run{
			ID:        "fork_" + agent.ID(),
			SessionID: newID,
			State:     "completed",
			Provider:  "fork",
			Model:     "fork",
		}
		if _, err := tx.Exec(
			"INSERT INTO runs(id,session,submission,state,provider,model,snapshot,credential,started,finished) VALUES(?,?,?,?,?,?,'{}','',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)",
			seedRun.ID, newID, "fork", seedRun.State, seedRun.Provider, seedRun.Model,
		); err != nil {
			return err
		}
		var cp agent.Checkpoint
		var cpLedgerRaw string
		cpErr := tx.QueryRow("SELECT through_seq,summary,focus,ledger FROM checkpoints WHERE session=?", sourceSessionID).
			Scan(&cp.Through, &cp.Summary, &cp.Focus, &cpLedgerRaw)
		if cpErr != nil && !errors.Is(cpErr, sql.ErrNoRows) {
			return cpErr
		}
		cp.Ledger = decodeLedger(cpLedgerRaw)
		hasCP := cpErr == nil && cp.Through > 0 && cp.Through <= effectiveThrough

		var mappedCPThrough int64
		for _, entry := range copied {
			newSeq, err := appendMessage(tx, seedRun, entry.Message)
			if err != nil {
				return err
			}
			if hasCP && entry.Seq <= cp.Through {
				mappedCPThrough = newSeq
			}
		}
		if hasCP && mappedCPThrough > 0 {
			if _, err := tx.Exec(
				"INSERT INTO checkpoints(session,through_seq,summary,focus,ledger) VALUES(?,?,?,?,?)",
				newID, mappedCPThrough, cp.Summary, cp.Focus, encodeLedger(cp.Ledger),
			); err != nil {
				return err
			}
		}
		forked, err = readSession(tx.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", newID))
		return err
	})
	return forked, err
}

// ClearSession resets the session's active context window in-place by advancing the
// checkpoint boundary to the latest message sequence with an empty summary/ledger.
func (s *Store) ClearSession(sessionID string) (app.ClearResult, error) {
	var out app.ClearResult
	out.SessionID = sessionID
	err := s.tx(func(tx *transaction) error {
		if _, err := readSession(tx.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", sessionID)); err != nil {
			return err
		}
		var active int
		if err := tx.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running','waiting')", sessionID).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return app.ErrConflict
		}
		var maxSeq int64
		if err := tx.QueryRow("SELECT coalesce(max(seq),0) FROM messages WHERE session=?", sessionID).Scan(&maxSeq); err != nil {
			return err
		}
		if _, err := tx.Exec(
			"INSERT INTO checkpoints(session,through_seq,summary,focus,ledger) VALUES(?,?,'','','') ON CONFLICT(session) DO UPDATE SET through_seq=excluded.through_seq,summary='',focus='',ledger=''",
			sessionID, maxSeq,
		); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM session_todos WHERE session=?", sessionID); err != nil {
			return err
		}
		out.ClearedThrough = maxSeq
		var latestRunID string
		if rErr := tx.QueryRow("SELECT id FROM runs WHERE session=? ORDER BY rowid DESC LIMIT 1", sessionID).Scan(&latestRunID); rErr == nil && latestRunID != "" {
			res, err := appendEvent(tx, sessionID, latestRunID, "context.cleared", map[string]any{"through": maxSeq})
			if err != nil {
				return err
			}
			if eid, err := res.LastInsertId(); err == nil {
				out.Event = eid
			}
		}
		return nil
	})
	return out, err
}

// ActiveContextState returns the current active checkpoint, post-checkpoint messages,
// and latest context.cleared boundary for /context and /btw.
func (s *Store) ActiveContextState(sessionID string) (agent.Checkpoint, []agent.Entry, int64, error) {
	var cp agent.Checkpoint
	var history []agent.Entry
	var clearedThrough int64
	err := s.tx(func(tx *transaction) error {
		if _, err := readSession(tx.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", sessionID)); err != nil {
			return err
		}
		var ledgerRaw string
		err := tx.QueryRow("SELECT through_seq,summary,focus,ledger FROM checkpoints WHERE session=?", sessionID).
			Scan(&cp.Through, &cp.Summary, &cp.Focus, &ledgerRaw)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		cp.Ledger = decodeLedger(ledgerRaw)
		history, err = list(tx, "SELECT seq,body FROM messages WHERE session=? AND seq>? ORDER BY seq", readEntry, sessionID, cp.Through)
		if err != nil {
			return err
		}
		var clearRaw string
		if cErr := tx.QueryRow("SELECT data FROM events WHERE session=? AND type='context.cleared' ORDER BY id DESC LIMIT 1", sessionID).Scan(&clearRaw); cErr == nil && clearRaw != "" {
			// Minimal JSON parse without extra import by looking up through_seq when summary/ledger are empty.
			if cp.Summary == "" && cp.Ledger.IsEmpty() && cp.Through > 0 {
				clearedThrough = cp.Through
			}
		}
		return nil
	})
	return cp, history, clearedThrough, err
}
