package sqlite

import (
	"encoding/json"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/app/run"
)

const subagentInputMigration = `
CREATE TABLE subagent_runs (
 id TEXT PRIMARY KEY, run TEXT NOT NULL REFERENCES runs(id),
 state TEXT NOT NULL, profile TEXT NOT NULL, credential TEXT NOT NULL,
 mode TEXT NOT NULL, max_turns INTEGER NOT NULL, allow_network INTEGER NOT NULL,
 checkpoint TEXT NOT NULL DEFAULT ''
);
CREATE TABLE subagent_inputs (
 id INTEGER PRIMARY KEY, subagent TEXT NOT NULL REFERENCES subagent_runs(id),
 submission TEXT NOT NULL, text TEXT NOT NULL, kind TEXT NOT NULL,
 consumed INTEGER NOT NULL DEFAULT 0, UNIQUE(subagent,submission)
);
CREATE INDEX subagent_pending_inputs ON subagent_inputs(subagent,id) WHERE consumed=0;
-- Recover runnable settings for journaled children whose profile matches the persisted parent profile.
INSERT INTO subagent_runs(id,run,state,profile,credential,mode,max_turns,allow_network)
SELECT json_extract(e.data,'$.id'),r.id,
 CASE WHEN json_extract(e.data,'$.phase') IN ('started','running') THEN 'active' ELSE 'idle' END,
 r.snapshot,r.credential,
 CASE WHEN json_extract(e.data,'$.role')='task' THEN coalesce(nullif(json_extract(nullif(r.tools,''),'$.mode'),''),'read-only')
 ELSE 'read-only' END,
 CASE WHEN json_extract(t.args,'$.maxTurns')>0 THEN min(json_extract(t.args,'$.maxTurns'),25) ELSE 12 END,
 coalesce(json_extract(nullif(r.tools,''),'$.policy.allowNetwork'),0)
FROM events e JOIN runs r ON r.id=e.run
JOIN tool_calls t ON t.id=json_extract(e.data,'$.callId') AND t.run=r.id
WHERE e.type='subagent.updated' AND t.name='run_subagent'
 AND json_extract(e.data,'$.model')=r.model
 AND coalesce(json_extract(t.args,'$.profileId'),'') IN ('',json_extract(r.snapshot,'$.id'),json_extract(r.snapshot,'$.name'))
 AND e.id=(SELECT max(last.id) FROM events last WHERE last.session=e.session
   AND last.type='subagent.updated' AND json_extract(last.data,'$.id')=json_extract(e.data,'$.id'))
 AND EXISTS(SELECT 1 FROM subagent_events h WHERE h.session=e.session
   AND h.subagent=json_extract(e.data,'$.id') AND h.type='message.added');
PRAGMA user_version=9;
`

func queueSubagent(tx *transaction, parent app.Run, status app.SubagentEvent) error {
	if _, err := tx.Exec("UPDATE subagent_runs SET state='queued' WHERE id=?", status.ID); err != nil {
		return err
	}
	status.Phase, status.Detail, status.Turn = "queued", "", 0
	return recordSubagentStatus(tx, parent, status)
}

func (s *Store) QueueSubagentInput(session, id, submission, text, kind string) error {
	return s.tx(func(tx *transaction) error {
		parent := app.Run{SessionID: session}
		var state string
		var archived bool
		err := tx.QueryRow(`SELECT r.id,a.state,s.archived FROM subagent_runs a
			JOIN runs r ON r.id=a.run JOIN sessions s ON s.id=r.session WHERE s.id=? AND a.id=?`,
			session, id).Scan(&parent.ID, &state, &archived)
		if err != nil {
			return missing(err)
		}
		if archived {
			return app.InputError("reopen the archived session before messaging its subagent")
		}
		res, err := tx.Exec(`INSERT INTO subagent_inputs(subagent,submission,text,kind)
			VALUES(?,?,?,?) ON CONFLICT(subagent,submission) DO NOTHING`, id, submission, text, kind)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 || state != "idle" {
			return err
		}
		status, err := readSubagentStatus(tx, session, id)
		if err != nil {
			return err
		}
		return queueSubagent(tx, parent, status)
	})
}

func (s *Store) EndSubagent(parent app.Run, status app.SubagentEvent) error {
	return s.tx(func(tx *transaction) error {
		if err := recordSubagentStatus(tx, parent, status); err != nil {
			return err
		}
		if status.Phase == "completed" {
			var pending bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM subagent_inputs WHERE subagent=? AND consumed=0)", status.ID).Scan(&pending); err != nil {
				return err
			}
			if pending {
				return queueSubagent(tx, parent, status)
			}
		}
		_, err := tx.Exec("UPDATE subagent_runs SET state='idle' WHERE id=?", status.ID)
		return err
	})
}

func (s *Store) TakeSubagentInputs(parent app.Run, id string, seq int64) ([]agent.Entry, error) {
	var entries []agent.Entry
	err := s.tx(func(tx *transaction) error {
		rows, err := list(tx, "SELECT id,text FROM subagent_inputs WHERE subagent=? AND consumed=0 ORDER BY id",
			func(row scan) (run.Input, error) {
				var input run.Input
				err := row.Scan(&input.ID, &input.Text)
				return input, err
			}, id)
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, input := range rows {
			seq++
			entry := agent.Entry{Seq: seq, Message: agent.Message{Role: "user", Text: input.Text}}
			if err := appendSubagentEvent(tx, parent, id, "message.added", entry); err != nil {
				return err
			}
			entries = append(entries, entry)
		}
		_, err = tx.Exec("UPDATE subagent_inputs SET consumed=1 WHERE subagent=? AND consumed=0", id)
		return err
	})
	return entries, err
}

func (s *Store) HasSubagentSteering(id string) (bool, error) {
	var pending bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM subagent_inputs WHERE subagent=? AND consumed=0 AND kind='steering')", id).Scan(&pending)
	return pending, err
}

type subagentCandidate struct {
	app.Job
	profile, credential, extra string
}

func scanSubagentCandidate(row scan) (subagentCandidate, error) {
	c := subagentCandidate{Job: app.Job{Subagent: &run.SubagentJob{}}}
	cfg := &c.Subagent.Config
	err := row.Scan(&c.ID, &c.SessionID, &c.Subagent.Parent.ID, &c.Workspace, &c.Mode,
		&c.profile, &c.credential, &cfg.Mode, &cfg.MaxTurns, &cfg.AllowNetwork, &c.extra)
	return c, err
}

func activateSubagentCandidate(tx *transaction, c subagentCandidate) (app.Job, error) {
	job := c.Job
	child := job.Subagent
	child.Parent.SessionID = job.SessionID
	var err error
	child.Status, err = readSubagentStatus(tx, job.SessionID, job.ID)
	if err != nil {
		return app.Job{}, err
	}
	if err := json.Unmarshal([]byte(c.profile), &child.Config.Profile); err != nil {
		return app.Job{}, err
	}
	child.Config.Profile.Credential = c.credential
	if c.extra != "" {
		var ex subagentExtraConfig
		if json.Unmarshal([]byte(c.extra), &ex) == nil {
			child.Config.Workspace = ex.Workspace
			child.Config.Branch = ex.Branch
			child.Config.RolePrompt = ex.RolePrompt
			child.Config.AllowedTools = ex.AllowedTools
			child.Config.DeniedTools = ex.DeniedTools
		}
	}
	res, err := tx.Exec("UPDATE subagent_runs SET state='active' WHERE id=? AND state='queued'", job.ID)
	if err != nil {
		return app.Job{}, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return app.Job{}, err
		}
		return app.Job{}, app.ErrNotFound
	}
	child.Status.Phase = "started"
	if err := recordSubagentStatus(tx, child.Parent, child.Status); err != nil {
		return app.Job{}, err
	}
	return job, nil
}

func (s *Store) ClaimSubagent(excludeWorkspaces []string) (app.Job, error) {
	var job app.Job
	err := s.tx(func(tx *transaction) error {
		candidates, err := list(tx, `
			SELECT a.id,r.session,r.id,s.workspace,s.mode,a.profile,a.credential,a.mode,a.max_turns,a.allow_network,a.extra
			FROM subagent_runs a JOIN runs r ON r.id=a.run JOIN sessions s ON s.id=r.session
			WHERE a.state='queued' AND s.archived=0
			ORDER BY (SELECT min(i.id) FROM subagent_inputs i WHERE i.subagent=a.id AND i.consumed=0)`,
			scanSubagentCandidate)
		if err != nil {
			return err
		}
		busy := make(map[string]bool, len(excludeWorkspaces))
		for _, ws := range excludeWorkspaces {
			busy[canonicalPath(ws)] = true
		}
		for _, c := range candidates {
			if busy[canonicalPath(c.Workspace)] {
				continue
			}
			job, err = activateSubagentCandidate(tx, c)
			return err
		}
		return app.ErrNotFound
	})
	return job, err
}

// ClaimSubagentByID atomically claims a specific queued subagent belonging to
// session, allowing a parent run that already owns the workspace lock to resume
// its child without deadlocking on busyWorkspaces.
func (s *Store) ClaimSubagentByID(session, id string) (app.Job, error) {
	var job app.Job
	err := s.tx(func(tx *transaction) error {
		row := tx.QueryRow(`
			SELECT a.id,r.session,r.id,s.workspace,s.mode,a.profile,a.credential,a.mode,a.max_turns,a.allow_network,a.extra
			FROM subagent_runs a JOIN runs r ON r.id=a.run JOIN sessions s ON s.id=r.session
			WHERE s.id=? AND a.id=? AND a.state='queued' AND s.archived=0`, session, id)
		c, err := scanSubagentCandidate(row)
		if err != nil {
			return missing(err)
		}
		job, err = activateSubagentCandidate(tx, c)
		return err
	})
	return job, err
}

func (s *Store) LoadSubagentState(session, id string) (agent.State, error) {
	var state agent.State
	err := s.tx(func(tx *transaction) error {
		var checkpoint string
		if err := tx.QueryRow(`SELECT a.checkpoint FROM subagent_runs a JOIN runs r ON r.id=a.run
			WHERE r.session=? AND a.id=?`, session, id).Scan(&checkpoint); err != nil {
			return missing(err)
		}
		if checkpoint != "" {
			if err := json.Unmarshal([]byte(checkpoint), &state.Checkpoint); err != nil {
				return err
			}
		}
		var err error
		state.History, err = list(tx, `SELECT data FROM subagent_events WHERE session=? AND subagent=? AND type='message.added' ORDER BY id`,
			func(row scan) (agent.Entry, error) {
				var entry agent.Entry
				var raw string
				if err := row.Scan(&raw); err != nil {
					return entry, err
				}
				err := json.Unmarshal([]byte(raw), &entry)
				return entry, err
			}, session, id)
		if err != nil {
			return err
		}
		state.RewrittenArgs, err = loadRewrittenArgs(tx, `SELECT json_extract(data,'$.id'),json_extract(data,'$.effectiveArgs')
			FROM subagent_events WHERE session=? AND subagent=? AND type='tool.finished'
			AND json_extract(data,'$.state')='completed' AND json_type(data,'$.effectiveArgs')='object'`, session, id)
		return err
	})
	return state, err
}

func (s *Store) SaveSubagentCheckpoint(parent app.Run, id string, cp agent.Checkpoint, stats agent.CompactStats) error {
	raw, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	return s.tx(func(tx *transaction) error {
		if _, err := tx.Exec("UPDATE subagent_runs SET checkpoint=? WHERE id=?", string(raw), id); err != nil {
			return err
		}
		return appendSubagentEvent(tx, parent, id, "context.compacted", map[string]any{
			"through": cp.Through, "stats": stats,
		})
	})
}
