package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/app/run"
)

const subagentHistoryMigration = `
CREATE TABLE subagent_events (
 id INTEGER PRIMARY KEY, session TEXT NOT NULL REFERENCES sessions(id),
 run TEXT NOT NULL REFERENCES runs(id), subagent TEXT NOT NULL,
 type TEXT NOT NULL, data TEXT NOT NULL
);
CREATE INDEX subagent_history ON subagent_events(session,subagent,id);
CREATE INDEX subagent_status ON events(session,json_extract(data,'$.id'),id) WHERE type='subagent.updated';
PRAGMA user_version=8;`

func appendSubagentEvent(tx *transaction, r app.Run, id, kind string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO subagent_events(session,run,subagent,type,data) VALUES(?,?,?,?,?)", r.SessionID, r.ID, id, kind, string(raw))
	if err == nil {
		tx.markEvent(id)
	}
	return err
}

func recordSubagentStatus(tx *transaction, r app.Run, status app.SubagentEvent) error {
	if err := event(tx, r, "subagent.updated", status); err != nil {
		return err
	}
	return appendSubagentEvent(tx, r, status.ID, "subagent.updated", status)
}

func (s *Store) SubagentEvent(r app.Run, status app.SubagentEvent) error {
	return s.tx(func(tx *transaction) error { return recordSubagentStatus(tx, r, status) })
}

type subagentExtraConfig struct {
	Workspace    string   `json:"workspace,omitempty"`
	Branch       string   `json:"branch,omitempty"`
	RolePrompt   string   `json:"rolePrompt,omitempty"`
	AllowedTools []string `json:"allowedTools,omitempty"`
	DeniedTools  []string `json:"deniedTools,omitempty"`
}

func (s *Store) StartSubagent(r app.Run, status app.SubagentEvent, task agent.Entry, cfg run.SubagentConfig) error {
	profile, err := json.Marshal(cfg.Profile)
	if err != nil {
		return err
	}
	extraRaw := ""
	if cfg.Workspace != "" || cfg.Branch != "" || cfg.RolePrompt != "" || len(cfg.AllowedTools) > 0 || len(cfg.DeniedTools) > 0 {
		raw, err := json.Marshal(subagentExtraConfig{
			Workspace:    cfg.Workspace,
			Branch:       cfg.Branch,
			RolePrompt:   cfg.RolePrompt,
			AllowedTools: cfg.AllowedTools,
			DeniedTools:  cfg.DeniedTools,
		})
		if err != nil {
			return err
		}
		extraRaw = string(raw)
	}
	return s.tx(func(tx *transaction) error {
		if _, err := tx.Exec(`INSERT INTO subagent_runs(id,run,state,profile,credential,mode,max_turns,allow_network,extra)
			VALUES(?,?,'active',?,?,?,?,?,?)`, status.ID, r.ID, string(profile), cfg.Profile.Credential, cfg.Mode, cfg.MaxTurns, cfg.AllowNetwork, extraRaw); err != nil {
			return err
		}
		if err := recordSubagentStatus(tx, r, status); err != nil {
			return err
		}
		return appendSubagentEvent(tx, r, status.ID, "message.added", task)
	})
}

func (s *Store) RecordSubagentEvent(r app.Run, id, kind string, data any) error {
	return s.tx(func(tx *transaction) error { return appendSubagentEvent(tx, r, id, kind, data) })
}

func (s *Store) FinishSubagentCall(r app.Run, id string, entry agent.Entry, tool app.ToolRecord) error {
	return s.tx(func(tx *transaction) error {
		if err := appendSubagentEvent(tx, r, id, "message.added", entry); err != nil {
			return err
		}
		return appendSubagentEvent(tx, r, id, "tool.finished", tool)
	})
}

func readSubagentStatus(q querier, session, id string) (app.SubagentEvent, error) {
	var status app.SubagentEvent
	var raw string
	err := q.QueryRow(`SELECT data FROM events WHERE session=? AND type='subagent.updated'
		AND json_extract(data,'$.id')=? ORDER BY id DESC LIMIT 1`, session, id).Scan(&raw)
	if err != nil {
		return status, missing(err)
	}
	err = json.Unmarshal([]byte(raw), &status)
	return status, err
}

func (s *Store) SubagentStatus(session, id string) (app.SubagentEvent, error) {
	return readSubagentStatus(s.db, session, id)
}

const selectSubagentEvents = `SELECT id,run,type,
	CASE WHEN type='message.added' THEN json_remove(data,'$.reasoningSignature','$.reasoningEncrypted') ELSE data END
	FROM subagent_events WHERE session=? AND subagent=?`

func scanSubagentEvent(row scan) (app.Event, error) {
	var e app.Event
	var data string
	err := row.Scan(&e.ID, &e.RunID, &e.Type, &data)
	e.Data = json.RawMessage(data)
	return e, err
}

func (s *Store) SubagentSnapshot(session, id string) (app.SubagentSnapshot, error) {
	var snapshot app.SubagentSnapshot
	err := s.tx(func(tx *transaction) error {
		status, err := readSubagentStatus(tx, session, id)
		if err != nil {
			return err
		}
		snapshot.Agent = status
		snapshot.Events, err = list(tx, selectSubagentEvents+" ORDER BY id", scanSubagentEvent, session, id)
		if err != nil {
			return err
		}
		if len(snapshot.Events) > 0 {
			snapshot.After = snapshot.Events[len(snapshot.Events)-1].ID
		}
		// A child with its own journal always starts with the delegated user message.
		snapshot.Legacy = !slices.ContainsFunc(snapshot.Events, func(e app.Event) bool { return e.Type == "message.added" })
		if snapshot.Legacy {
			return loadLegacySubagent(tx, session, &snapshot)
		}
		return tx.QueryRow(`SELECT EXISTS(
			SELECT 1 FROM subagent_runs a JOIN runs r ON r.id=a.run JOIN sessions s ON s.id=r.session
			WHERE a.id=? AND s.id=? AND s.archived=0)`, id, session).Scan(&snapshot.CanSend)
	})
	return snapshot, err
}

func loadLegacySubagent(tx *transaction, session string, snapshot *app.SubagentSnapshot) error {
	var task, result string
	err := tx.QueryRow(`
		SELECT coalesce(json_extract(t.args,'$.task'),''),
			coalesce((SELECT json_extract(m.body,'$.text') FROM messages m
				WHERE m.session=r.session AND m.run=t.run AND m.seq>t.seq
				AND json_extract(m.body,'$.role')='tool' AND json_extract(m.body,'$.callId')=t.id
				ORDER BY m.seq LIMIT 1),'')
		FROM tool_calls t JOIN runs r ON r.id=t.run
		WHERE r.session=? AND t.run=? AND t.id=? AND t.name='run_subagent'`,
		session, snapshot.Agent.RunID, snapshot.Agent.CallID).Scan(&task, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if task != "" {
		snapshot.Agent.Task = task
	}
	header, report, ok := strings.Cut(result, "\n")
	if ok && strings.HasPrefix(header, "[subagent:") && strings.HasSuffix(header, "]") {
		snapshot.Report = report
	}
	return nil
}

func (s *Store) SubagentEvents(session, id string, after int64) ([]app.Event, error) {
	return list(s.db, selectSubagentEvents+" AND id>? ORDER BY id LIMIT 128", scanSubagentEvent, session, id, after)
}

func interruptSubagents(tx *transaction) error {
	type activeSubagent struct {
		run    app.Run
		status app.SubagentEvent
	}
	active, err := list(tx, `
		SELECT e.session,e.run,e.data FROM events e
		WHERE e.type='subagent.updated' AND json_extract(e.data,'$.phase') IN ('started','running')
		AND e.id=(SELECT max(latest.id) FROM events latest WHERE latest.session=e.session
			AND latest.type='subagent.updated' AND json_extract(latest.data,'$.id')=json_extract(e.data,'$.id'))
	`, func(row scan) (activeSubagent, error) {
		var item activeSubagent
		var raw string
		if err := row.Scan(&item.run.SessionID, &item.run.ID, &raw); err != nil {
			return item, err
		}
		err := json.Unmarshal([]byte(raw), &item.status)
		return item, err
	})
	if err != nil {
		return err
	}
	for _, item := range active {
		item.status.Phase = "interrupted"
		item.status.Detail = "Daemon restarted before this subagent finished."
		if err := recordSubagentStatus(tx, item.run, item.status); err != nil {
			return err
		}
	}
	_, err = tx.Exec("UPDATE subagent_runs SET state='idle' WHERE state='active'")
	return err
}
