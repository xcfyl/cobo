package sqlite

import (
	"database/sql"
	"strings"

	"github.com/xcfyl/cobo/internal/app"
)

func migrateS3(tx *transaction) error {
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS triggers (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL,
 workspace TEXT NOT NULL,
 session_id TEXT NOT NULL DEFAULT '',
 profile_id TEXT NOT NULL DEFAULT '',
 mode TEXT NOT NULL DEFAULT 'workspace-write',
 schedule TEXT NOT NULL,
 preflight_cmd TEXT NOT NULL DEFAULT '',
 prompt TEXT NOT NULL,
 enabled INTEGER NOT NULL DEFAULT 1,
 last_checked TEXT NOT NULL DEFAULT '',
 last_fired TEXT NOT NULL DEFAULT '',
 last_status TEXT NOT NULL DEFAULT '',
 last_error TEXT NOT NULL DEFAULT '',
 last_run_id TEXT NOT NULL DEFAULT '',
 next_run TEXT NOT NULL DEFAULT '',
 skip_count INTEGER NOT NULL DEFAULT 0,
 fire_count INTEGER NOT NULL DEFAULT 0,
 created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS triggers_due ON triggers(enabled, next_run);
PRAGMA user_version=11;`)
	return err
}

// RunCostUSD returns the cumulative estimated USD cost recorded on a single run
// (including rolled-up subagent usage).
func (s *Store) RunCostUSD(runID string) (float64, error) {
	var cost float64
	err := s.db.QueryRow(
		`SELECT CASE WHEN usage != '' AND json_valid(usage)
		        THEN coalesce(CAST(json_extract(usage, '$.estimatedCostUsd') AS REAL), 0.0)
		        ELSE 0.0 END
		 FROM runs WHERE id=?`,
		runID,
	).Scan(&cost)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return cost, err
}

// DailyCostUSD sums estimated USD costs across all runs created on or after
// dayStartUTC ("YYYY-MM-DD 00:00:00", matching SQLite CURRENT_TIMESTAMP UTC).
func (s *Store) DailyCostUSD(dayStartUTC string) (float64, error) {
	var cost float64
	err := s.db.QueryRow(
		`SELECT coalesce(SUM(CASE WHEN usage != '' AND json_valid(usage)
		        THEN coalesce(CAST(json_extract(usage, '$.estimatedCostUsd') AS REAL), 0.0)
		        ELSE 0.0 END), 0.0)
		 FROM runs WHERE created >= ?`,
		strings.TrimSpace(dayStartUTC),
	).Scan(&cost)
	return cost, err
}

// SessionCostSummary aggregates token usage, cache hit savings, and estimated USD spend
// across all runs in a session.
func (s *Store) SessionCostSummary(sessionID string) (app.SessionCostSummary, error) {
	var out app.SessionCostSummary
	runs, err := list(s.db, "SELECT "+runColumns+" FROM runs WHERE session=? ORDER BY rowid", readRun, sessionID)
	if err != nil {
		return out, err
	}
	out.Runs = len(runs)
	for _, r := range runs {
		if r.Usage == nil {
			continue
		}
		out.InputTokens += r.Usage.InputTokens
		out.OutputTokens += r.Usage.OutputTokens
		out.CacheReadTokens += r.Usage.CacheReadTokens
		out.CacheWriteTokens += r.Usage.CacheWriteTokens
		out.EstimatedCostUSD += r.Usage.EstimatedCostUSD
		out.CacheSavedUSD += r.Usage.CacheSavedUSD
	}
	if out.InputTokens > 0 && out.CacheReadTokens > 0 {
		out.CacheHitPct = min(100, int(float64(out.CacheReadTokens)*100.0/float64(out.InputTokens)+0.5))
	}
	return out, nil
}

const triggerColumns = `id,name,workspace,session_id,profile_id,mode,schedule,preflight_cmd,prompt,enabled,last_checked,last_fired,last_status,last_error,last_run_id,next_run,skip_count,fire_count,created`

func readTrigger(row scan) (app.Trigger, error) {
	var tr app.Trigger
	var enabled int
	err := row.Scan(
		&tr.ID, &tr.Name, &tr.Workspace, &tr.SessionID, &tr.ProfileID, &tr.Mode,
		&tr.Schedule, &tr.PreflightCmd, &tr.Prompt, &enabled,
		&tr.LastChecked, &tr.LastFired, &tr.LastStatus, &tr.LastError, &tr.LastRunID,
		&tr.NextRun, &tr.SkipCount, &tr.FireCount, &tr.Created,
	)
	tr.Enabled = enabled != 0
	return tr, missing(err)
}

func (s *Store) ListTriggers() ([]app.Trigger, error) {
	var out []app.Trigger
	err := s.tx(func(tx *transaction) error {
		rows, err := list(tx, "SELECT "+triggerColumns+" FROM triggers ORDER BY created DESC, id DESC", readTrigger)
		out = rows
		return err
	})
	if out == nil {
		out = []app.Trigger{}
	}
	return out, err
}

func (s *Store) GetTrigger(id string) (app.Trigger, error) {
	return readTrigger(s.db.QueryRow("SELECT "+triggerColumns+" FROM triggers WHERE id=?", id))
}

func (s *Store) CreateTrigger(tr app.Trigger) (app.Trigger, error) {
	enabled := 0
	if tr.Enabled {
		enabled = 1
	}
	var saved app.Trigger
	err := s.tx(func(tx *transaction) error {
		if _, err := tx.Exec(
			`INSERT INTO triggers(id,name,workspace,session_id,profile_id,mode,schedule,preflight_cmd,prompt,enabled,last_checked,last_fired,last_status,last_error,last_run_id,next_run,skip_count,fire_count)
			 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			tr.ID, tr.Name, tr.Workspace, tr.SessionID, tr.ProfileID, tr.Mode,
			tr.Schedule, tr.PreflightCmd, tr.Prompt, enabled,
			tr.LastChecked, tr.LastFired, tr.LastStatus, tr.LastError, tr.LastRunID,
			tr.NextRun, tr.SkipCount, tr.FireCount,
		); err != nil {
			return err
		}
		var err error
		saved, err = readTrigger(tx.QueryRow("SELECT "+triggerColumns+" FROM triggers WHERE id=?", tr.ID))
		return err
	})
	return saved, err
}

func (s *Store) UpdateTrigger(tr app.Trigger) (app.Trigger, error) {
	enabled := 0
	if tr.Enabled {
		enabled = 1
	}
	var saved app.Trigger
	err := s.tx(func(tx *transaction) error {
		res, err := tx.Exec(
			`UPDATE triggers SET name=?,workspace=?,session_id=?,profile_id=?,mode=?,schedule=?,preflight_cmd=?,prompt=?,enabled=?,
			 last_checked=?,last_fired=?,last_status=?,last_error=?,last_run_id=?,next_run=?,skip_count=?,fire_count=?
			 WHERE id=?`,
			tr.Name, tr.Workspace, tr.SessionID, tr.ProfileID, tr.Mode,
			tr.Schedule, tr.PreflightCmd, tr.Prompt, enabled,
			tr.LastChecked, tr.LastFired, tr.LastStatus, tr.LastError, tr.LastRunID,
			tr.NextRun, tr.SkipCount, tr.FireCount, tr.ID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return app.ErrNotFound
		}
		saved, err = readTrigger(tx.QueryRow("SELECT "+triggerColumns+" FROM triggers WHERE id=?", tr.ID))
		return err
	})
	return saved, err
}

func (s *Store) DeleteTrigger(id string) error {
	return s.tx(func(tx *transaction) error {
		res, err := tx.Exec("DELETE FROM triggers WHERE id=?", id)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return app.ErrNotFound
		}
		return nil
	})
}

func (s *Store) DueTriggers(nowRFC3339 string) ([]app.Trigger, error) {
	var out []app.Trigger
	err := s.tx(func(tx *transaction) error {
		rows, err := list(tx,
			"SELECT "+triggerColumns+" FROM triggers WHERE enabled=1 AND next_run != '' AND next_run <= ? ORDER BY next_run ASC",
			readTrigger, nowRFC3339,
		)
		out = rows
		return err
	})
	return out, err
}
