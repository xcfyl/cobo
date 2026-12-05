package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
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

func readApproval(row scan) (app.Approval, error) {
	var a app.Approval
	var args, ans string
	if err := row.Scan(&a.ID, &a.RunID, &a.CallID, &a.Tool, &args, &a.Reason, &ans, &a.Scope, &a.Rule, &a.Note, &a.Answered); err != nil {
		return a, missing(err)
	}
	if args != "" && args != "null" {
		a.Args = json.RawMessage(args)
	}
	a.SuggestedRule = run.SuggestedRule(a.Tool, a.Args)
	if ans != "" {
		v := ans == "approve"
		a.Approve = &v
	}
	return a, nil
}

func readUndoCheckpoint(row scan) (app.UndoCheckpoint, error) {
	var c app.UndoCheckpoint
	err := row.Scan(&c.ID, &c.RunID, &c.Turn, &c.Seq, &c.Created)
	return c, err
}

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

func (s *Store) HasSteering(r app.Run) (bool, error) {
	var count int
	err := s.db.QueryRow("SELECT count(*) FROM run_inputs WHERE run=? AND seq IS NULL AND kind='steering'", r.ID).Scan(&count)
	return count > 0, err
}

func (s *Store) SubagentEvent(r app.Run, ev app.SubagentEvent) error {
	return s.tx(func(tx *sql.Tx) error {
		return event(tx, r, "subagent.updated", ev)
	})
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
			var rawUsage, snapRaw string
			if err := tx.QueryRow("SELECT usage,snapshot FROM runs WHERE id=?", r.ID).Scan(&rawUsage, &snapRaw); err != nil {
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

func (s *Store) Await(r app.Run, c agent.Call, req agent.ApprovalRequest) (string, error) {
	var id string
	err := s.tx(func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE tool_calls SET state='awaiting' WHERE id=? AND run=? AND state='pending'", c.ID, r.ID)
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
		id = "appr_" + agent.ID()
		if _, err := tx.Exec("INSERT INTO approvals(id,run,call,reason) VALUES(?,?,?,?)", id, r.ID, c.ID, req.Reason); err != nil {
			return err
		}
		var args json.RawMessage
		if len(c.Args) > 0 && string(c.Args) != "null" {
			args = c.Args
		}
		return event(tx, r, "approval.requested", app.Approval{
			ID:            id,
			RunID:         r.ID,
			CallID:        c.ID,
			Tool:          c.Name,
			Args:          args,
			Reason:        req.Reason,
			SuggestedRule: run.SuggestedRule(c.Name, args),
		})
	})
	return id, err
}

func (s *Store) Pause(r app.Run, _ string) error {
	return s.tx(func(tx *sql.Tx) error {
		updated, err := readRun(tx.QueryRow("UPDATE runs SET state='waiting' WHERE id=? AND state='running' RETURNING "+runColumns, r.ID))
		if err != nil {
			if errors.Is(err, app.ErrNotFound) {
				return app.ErrConflict
			}
			return err
		}
		return event(tx, updated, "run.waiting", updated)
	})
}

func (s *Store) AnswerApproval(id string, ans app.ApprovalAnswer) (app.Approval, string, bool, error) {
	var out app.Approval
	var sessionID string
	var changed bool
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		out, err = readApproval(tx.QueryRow(
			"SELECT a.id,a.run,a.call,t.name,t.args,a.reason,a.answer,a.scope,a.rule,a.note,a.answered FROM approvals a JOIN tool_calls t ON t.id=a.call WHERE a.id=?",
			id,
		))
		if err != nil {
			return err
		}
		r, err := readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE id=?", out.RunID))
		if err != nil {
			return err
		}
		sessionID = r.SessionID
		if out.Approve != nil {
			// Idempotent: repeated answers return the original decision.
			return nil
		}
		if r.State != "waiting" {
			return app.ErrConflict
		}
		answerStr := "deny"
		if ans.Approve {
			answerStr = "approve"
		}
		rule := ans.Rule
		if rule == "" && (ans.Scope == run.ScopeAllowSession || ans.Scope == run.ScopeAllowAlways) {
			rule = out.SuggestedRule
		}
		if err := tx.QueryRow(
			"UPDATE approvals SET answer=?,scope=?,rule=?,note=?,answered=CURRENT_TIMESTAMP WHERE id=? RETURNING answered",
			answerStr, ans.Scope, rule, ans.Note, id,
		).Scan(&out.Answered); err != nil {
			return err
		}
		v := ans.Approve
		out.Approve, out.Scope, out.Rule, out.Note = &v, ans.Scope, rule, ans.Note
		changed = true
		if _, err := tx.Exec("UPDATE tool_calls SET state='answered' WHERE id=? AND run=? AND state='awaiting'", out.CallID, out.RunID); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE runs SET state='queued' WHERE id=? AND state='waiting'", r.ID); err != nil {
			return err
		}
		r.State = "queued"
		if err := event(tx, r, "approval.resolved", out); err != nil {
			return err
		}
		return event(tx, r, "run.resumed", r)
	})
	return out, sessionID, changed, err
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

func (s *Store) CompactionState(sessionID string) (app.Run, agent.Checkpoint, []agent.Entry, error) {
	var latest app.Run
	var cp agent.Checkpoint
	var history []agent.Entry
	err := s.tx(func(tx *sql.Tx) error {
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
		err = tx.QueryRow("SELECT through_seq,summary,focus FROM checkpoints WHERE session=?", sessionID).
			Scan(&cp.Through, &cp.Summary, &cp.Focus)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		history, err = list(tx, "SELECT seq,body FROM messages WHERE session=? AND seq>? ORDER BY seq", readEntry, sessionID, cp.Through)
		return err
	})
	return latest, cp, history, err
}

func (s *Store) CompactSession(sessionID string, r app.Run, cp agent.Checkpoint, stats agent.CompactStats) (app.Compaction, error) {
	var out app.Compaction
	err := s.tx(func(tx *sql.Tx) error {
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
			"INSERT INTO checkpoints(session,through_seq,summary,focus) VALUES(?,?,?,?) ON CONFLICT(session) DO UPDATE SET through_seq=excluded.through_seq,summary=excluded.summary,focus=excluded.focus",
			sessionID, cp.Through, cp.Summary, cp.Focus,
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
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		res, err := tx.Exec("INSERT INTO events(session,run,type,data) VALUES(?,?,?,?)", sessionID, r.ID, "context.compacted", string(data))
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
	return s.tx(func(tx *sql.Tx) error {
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
	err := s.tx(func(tx *sql.Tx) error {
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
	err := s.tx(func(tx *sql.Tx) error {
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

func (s *Store) ForkSession(sourceSessionID string, throughSeq int64, title string) (app.Session, error) {
	var forked app.Session
	err := s.tx(func(tx *sql.Tx) error {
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
		newID := agent.ID()
		if _, err := tx.Exec(
			"INSERT INTO sessions(id,title,workspace,profile,mode,archived,parent_id,fork_seq,worktree_repo,worktree_branch) VALUES(?,?,?,?,?,0,?,?,'','')",
			newID, title, source.Workspace, source.ProfileID, source.Mode, source.ID, effectiveThrough,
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
		cpErr := tx.QueryRow("SELECT through_seq,summary,focus FROM checkpoints WHERE session=?", sourceSessionID).
			Scan(&cp.Through, &cp.Summary, &cp.Focus)
		if cpErr != nil && !errors.Is(cpErr, sql.ErrNoRows) {
			return cpErr
		}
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
				"INSERT INTO checkpoints(session,through_seq,summary,focus) VALUES(?,?,?,?)",
				newID, mappedCPThrough, cp.Summary, cp.Focus,
			); err != nil {
				return err
			}
		}
		forked, err = readSession(tx.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", newID))
		return err
	})
	return forked, err
}
