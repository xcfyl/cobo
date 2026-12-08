package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/app/model"
	"cobo.local/agent/internal/app/run"
)

const loopMigration = `
ALTER TABLE tool_calls ADD COLUMN args TEXT NOT NULL DEFAULT 'null';
ALTER TABLE tool_calls ADD COLUMN seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tool_calls ADD COLUMN position INTEGER NOT NULL DEFAULT 0;
ALTER TABLE runs ADD COLUMN tools TEXT NOT NULL DEFAULT '';
DROP INDEX IF EXISTS active_run;
CREATE UNIQUE INDEX active_run ON runs(session) WHERE state IN ('queued','running','waiting');
CREATE TABLE approvals (
 id TEXT PRIMARY KEY, run TEXT NOT NULL REFERENCES runs(id),
 call TEXT NOT NULL REFERENCES tool_calls(id), reason TEXT NOT NULL,
 answer TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '',
 answered TEXT NOT NULL DEFAULT ''
);
CREATE INDEX approval_run ON approvals(run);
CREATE TABLE run_inputs (
 id INTEGER PRIMARY KEY, run TEXT NOT NULL REFERENCES runs(id),
 submission TEXT NOT NULL, text TEXT NOT NULL, seq INTEGER,
 UNIQUE(run,submission)
);
CREATE INDEX run_input_pending ON run_inputs(run,id) WHERE seq IS NULL;
PRAGMA user_version=3;`

func parseToolSnapshot(raw string) (*app.ToolSnapshot, error) {
	if raw == "" {
		return nil, nil
	}
	var snap app.ToolSnapshot
	if err := json.Unmarshal([]byte(raw), &snap); err == nil && len(snap.Digests) > 0 {
		return &snap, nil
	}
	var legacy map[string]string
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		return nil, err
	}
	return &app.ToolSnapshot{Digests: legacy}, nil
}

func (s *Store) SaveTools(runID string, snapshot app.ToolSnapshot) error {
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("UPDATE runs SET tools=? WHERE id=? AND tools=''", string(data), runID)
	return err
}

func (s *Store) AddInput(runID, submission, text, kind string, attachments []agent.Attachment) (app.RunInput, error) {
	if kind == "" {
		kind = run.InputKindFollowup
	}
	var out app.RunInput
	err := s.tx(func(tx *sql.Tx) error {
		r, err := readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE id=?", runID))
		if err != nil {
			return err
		}
		var existing app.RunInput
		var attRaw string
		err = tx.QueryRow("SELECT id,text,kind,attachments,coalesce(seq,0) FROM run_inputs WHERE run=? AND submission=?", runID, submission).
			Scan(&existing.ID, &existing.Text, &existing.Kind, &attRaw, &existing.Seq)
		if err == nil {
			if attRaw != "" {
				_ = json.Unmarshal([]byte(attRaw), &existing.Attachments)
			}
			existing.RunID, existing.Submission = runID, submission
			out = existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if r.State != "queued" && r.State != "running" && r.State != "waiting" {
			return app.ErrConflict
		}
		encodedAtt := ""
		if len(attachments) > 0 {
			raw, err := json.Marshal(attachments)
			if err != nil {
				return err
			}
			encodedAtt = string(raw)
		}
		res, err := tx.Exec("INSERT INTO run_inputs(run,submission,text,kind,attachments) VALUES(?,?,?,?,?)", runID, submission, text, kind, encodedAtt)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return err
		}
		out = app.RunInput{ID: id, RunID: runID, Submission: submission, Text: text, Kind: kind, Attachments: attachments}
		return event(tx, r, "input.accepted", out)
	})
	return out, err
}

// WithdrawInput deletes an unconsumed queued followup/steering input before the
// model consumes it and records an `input.withdrawn` event so clients sync live.
func (s *Store) WithdrawInput(runID string, inputID int64) (app.RunInput, error) {
	var out app.RunInput
	err := s.tx(func(tx *sql.Tx) error {
		r, err := readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE id=?", runID))
		if err != nil {
			return err
		}
		var attRaw string
		var seq sql.NullInt64
		err = tx.QueryRow("SELECT id,submission,text,kind,attachments,seq FROM run_inputs WHERE run=? AND id=?", runID, inputID).
			Scan(&out.ID, &out.Submission, &out.Text, &out.Kind, &attRaw, &seq)
		if err != nil {
			return missing(err)
		}
		if seq.Valid {
			return app.ErrConflict
		}
		res, err := tx.Exec("DELETE FROM run_inputs WHERE run=? AND id=? AND seq IS NULL", runID, inputID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return app.ErrConflict
		}
		out.RunID = runID
		if attRaw != "" {
			_ = json.Unmarshal([]byte(attRaw), &out.Attachments)
		}
		return event(tx, r, "input.withdrawn", out)
	})
	return out, err
}

func (s *Store) HasSteering(r app.Run) (bool, error) {
	var count int
	err := s.db.QueryRow("SELECT count(*) FROM run_inputs WHERE run=? AND seq IS NULL AND kind='steering'", r.ID).Scan(&count)
	return count > 0, err
}

func (s *Store) HasActiveRun(sessionID string) (bool, error) {
	var count int
	err := s.db.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running','waiting')", sessionID).Scan(&count)
	return count > 0, err
}

func (s *Store) TakeInputs(r app.Run) ([]agent.Entry, error) {
	var entries []agent.Entry
	err := s.tx(func(tx *sql.Tx) error {
		type pending struct {
			id          int64
			text        string
			attachments string
		}
		items, err := list(tx, "SELECT id,text,attachments FROM run_inputs WHERE run=? AND seq IS NULL ORDER BY CASE WHEN kind='steering' THEN 0 ELSE 1 END, id", func(row scan) (pending, error) {
			var p pending
			return p, row.Scan(&p.id, &p.text, &p.attachments)
		}, r.ID)
		if err != nil || len(items) == 0 {
			return err
		}
		entries = make([]agent.Entry, 0, len(items))
		for _, item := range items {
			msg := agent.Message{Role: "user", Text: item.text}
			if item.attachments != "" {
				if err := json.Unmarshal([]byte(item.attachments), &msg.Attachments); err != nil {
					return err
				}
			}
			seq, err := appendMessage(tx, r, msg)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE run_inputs SET seq=? WHERE id=?", seq, item.id); err != nil {
				return err
			}
			entries = append(entries, agent.Entry{Seq: seq, Message: msg})
		}
		return nil
	})
	return entries, err
}

func (s *Store) Reply(r app.Run, m agent.Message) (int64, error) {
	var seq int64
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		seq, err = appendMessage(tx, r, m)
		if err != nil {
			return err
		}
		if m.Usage != nil && !m.Usage.Empty() {
			var rawUsage, snapRaw, runModel string
			if err := tx.QueryRow("SELECT usage,snapshot,model FROM runs WHERE id=?", r.ID).Scan(&rawUsage, &snapRaw, &runModel); err != nil {
				return err
			}
			var u app.RunUsage
			if rawUsage != "" {
				if err := json.Unmarshal([]byte(rawUsage), &u); err != nil {
					return err
				}
			}
			if u.ContextWindow == 0 && snapRaw != "" {
				var p app.Profile
				if json.Unmarshal([]byte(snapRaw), &p) == nil {
					u.ContextWindow = p.Context
				}
			}
			u.Add(*m.Usage)
			if m.Usage.InputTokens > 0 {
				u.LastInputTokens = m.Usage.InputTokens
				u.LastCacheReadTokens = m.Usage.CacheReadTokens
			}
			modelName := r.Model
			if modelName == "" {
				modelName = runModel
			}
			if cost, saved, ok := model.EstimateCost(modelName, *m.Usage, s.pricingOverrides()); ok {
				u.EstimatedCostUSD += cost
				u.CacheSavedUSD += saved
			}
			encoded, err := json.Marshal(u)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE runs SET usage=? WHERE id=?", string(encoded), r.ID); err != nil {
				return err
			}
			if err := event(tx, r, "run.usage", u); err != nil {
				return err
			}
		}
		for pos, c := range m.Calls {
			args := string(c.Args)
			if args == "" {
				args = "null"
			}
			if _, err := tx.Exec(
				"INSERT INTO tool_calls(id,run,name,state,args,seq,position) VALUES(?,?,?,'pending',?,?,?)",
				c.ID, r.ID, c.Name, args, seq, pos,
			); err != nil {
				return err
			}
			if err := event(tx, r, "tool.pending", app.ToolRecord{ID: c.ID, Name: c.Name, RunID: r.ID, State: "pending"}); err != nil {
				return err
			}
		}
		return nil
	})
	return seq, err
}

func (s *Store) Begin(r app.Run, c agent.Call) error {
	return s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE tool_calls SET state='running' WHERE id=? AND run=? AND state IN ('pending','answered')", c.ID, r.ID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return app.ErrNotFound
		}
		return event(tx, r, "tool.started", app.ToolRecord{ID: c.ID, Name: c.Name, RunID: r.ID, State: "running"})
	})
}

func (s *Store) FinishCall(r app.Run, c agent.Call, res agent.Result) (int64, error) {
	var n int64
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		n, err = finishCallTx(tx, r, c, res)
		return err
	})
	return n, err
}

func finishCallTx(tx *sql.Tx, r app.Run, c agent.Call, res agent.Result) (int64, error) {
	state := string(res.Status)
	if state == "" {
		state = string(agent.Completed)
	}
	var details any
	if res.Execution != nil {
		data, err := json.Marshal(res.Execution)
		if err != nil {
			return 0, err
		}
		details = string(data)
	}
	record, err := readTool(tx.QueryRow("UPDATE tool_calls SET state=?,execution=? WHERE id=? AND run=? RETURNING "+toolColumns, state, details, c.ID, r.ID))
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	n, err := appendMessage(tx, r, res.Message(c.ID))
	if err != nil {
		return 0, err
	}
	if exists {
		return n, event(tx, r, "tool.finished", record)
	}
	return n, nil
}

func (s *Store) CancelQueuedOrWaiting(id string) (bool, error) {
	var cancelled bool
	err := s.tx(func(tx *sql.Tx) error {
		r, err := readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE id=?", id))
		if err != nil {
			return err
		}
		if r.State != "queued" && r.State != "waiting" {
			return nil
		}
		type openRow struct {
			call  agent.Call
			state string
		}
		open, err := list(tx,
			"SELECT id,name,args,state FROM tool_calls WHERE run=? AND state IN ('pending','running','awaiting','answered') ORDER BY seq,position,rowid",
			func(row scan) (openRow, error) {
				var o openRow
				var args string
				err := row.Scan(&o.call.ID, &o.call.Name, &args, &o.state)
				o.call.Args = json.RawMessage(args)
				return o, err
			}, r.ID)
		if err != nil {
			return err
		}
		for _, o := range open {
			var res agent.Result
			switch o.state {
			case "running":
				res = agent.Result{Status: agent.Unknown, Text: "Run was cancelled before a result was recorded. Execution outcome is unknown."}
			case "awaiting":
				res = agent.Result{Status: agent.Cancelled, Text: "Tool did not run because the waiting run was cancelled."}
			default:
				res = agent.Result{Status: agent.NotStarted, Text: "Tool did not start because the run was cancelled."}
			}
			if _, err := finishCallTx(tx, r, o.call, res); err != nil {
				return err
			}
		}
		cancelled = true
		return terminal(tx, r, "cancelled", "")
	})
	return cancelled, err
}

func (s *Store) LoadState(runID, sessionID string) (agent.State, error) {
	var state agent.State
	err := s.tx(func(tx *sql.Tx) error {
		err := tx.QueryRow("SELECT through_seq,summary,focus FROM checkpoints WHERE session=?", sessionID).
			Scan(&state.Checkpoint.Through, &state.Checkpoint.Summary, &state.Checkpoint.Focus)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		state.History, err = list(tx, "SELECT seq,body FROM messages WHERE session=? AND seq>? ORDER BY seq", readEntry, sessionID, state.Checkpoint.Through)
		if err != nil {
			return err
		}
		var toolsRaw string
		if err := tx.QueryRow("SELECT tools FROM runs WHERE id=?", runID).Scan(&toolsRaw); err != nil {
			return missing(err)
		}
		var digests map[string]string
		if snap, err := parseToolSnapshot(toolsRaw); err != nil {
			return err
		} else if snap != nil {
			digests = snap.Digests
		}
		if err := tx.QueryRow("SELECT count(*) FROM messages WHERE run=? AND json_extract(body,'$.role')='assistant'", runID).Scan(&state.Turns); err != nil {
			return err
		}
		state.Open, err = list(tx, `
			SELECT t.id, t.name, t.args, t.state,
			       coalesce(a.id,''), coalesce(a.answer,''), coalesce(a.note,'')
			FROM tool_calls t
			LEFT JOIN approvals a ON a.id = (
				SELECT id FROM approvals WHERE call=t.id ORDER BY rowid DESC LIMIT 1
			)
			WHERE t.run=? AND t.state IN ('pending','running','awaiting','answered')
			ORDER BY t.seq, t.position, t.rowid`,
			func(row scan) (agent.CallState, error) {
				var cs agent.CallState
				var args, status, apprID, ans, note string
				if err := row.Scan(&cs.Call.ID, &cs.Call.Name, &args, &status, &apprID, &ans, &note); err != nil {
					return cs, err
				}
				cs.Call.Args = json.RawMessage(args)
				cs.Approval = apprID
				if digests != nil {
					cs.SpecDigest = digests[cs.Call.Name]
				}
				switch status {
				case "pending":
					cs.Status = agent.Pending
				case "running":
					cs.Status = agent.Running
				case "awaiting":
					cs.Status = agent.Awaiting
				case "answered":
					cs.Status = agent.Answered
					cs.Answer = &agent.Answer{Approve: ans == "approve", Note: note}
				}
				return cs, nil
			}, runID)
		return err
	})
	return state, err
}

func (s *Store) Recover() error {
	return s.tx(func(tx *sql.Tx) error {
		if err := interruptSubagents(tx); err != nil {
			return err
		}
		type runningRow struct {
			run       app.Run
			snapshot  string
			workspace string
		}
		items, err := list(tx,
			"SELECT r.id,r.session,r.state,r.error,r.provider,r.model,r.created,r.started,r.finished,r.usage,r.snapshot,s.workspace FROM runs r JOIN sessions s ON s.id=r.session WHERE r.state='running' ORDER BY r.rowid",
			func(row scan) (runningRow, error) {
				var item runningRow
				var err error
				item.run, err = scanRun(row, &item.snapshot, &item.workspace)
				return item, err
			})
		if err != nil {
			return err
		}
		for _, item := range items {
			var p app.Profile
			if err := json.Unmarshal([]byte(item.snapshot), &p); err != nil {
				if err := markUnknown(tx, item.run); err != nil {
					return err
				}
				if err := terminal(tx, item.run, "interrupted", "Saved model snapshot could not be read."); err != nil {
					return err
				}
				continue
			}
			if info, err := os.Stat(item.workspace); err != nil || !info.IsDir() {
				if err := markUnknown(tx, item.run); err != nil {
					return err
				}
				if err := terminal(tx, item.run, "interrupted", "Workspace directory is no longer available."); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.Exec("UPDATE runs SET state='queued' WHERE id=?", item.run.ID); err != nil {
				return err
			}
			item.run.State = "queued"
			if err := event(tx, item.run, "run.resumed", item.run); err != nil {
				return err
			}
		}
		return nil
	})
}
