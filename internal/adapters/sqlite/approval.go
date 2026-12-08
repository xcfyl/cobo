package sqlite

import (
	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/app/run"
	"database/sql"
	"encoding/json"
	"errors"
)

func readApproval(row scan) (app.Approval, error) {
	var a app.Approval
	var args, ans string
	if err := row.Scan(&a.ID, &a.RunID, &a.CallID, &a.Tool, &a.Kind, &args, &a.Reason, &ans, &a.Scope, &a.Rule, &a.Note, &a.Answered); err != nil {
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
		if _, err := tx.Exec("INSERT INTO approvals(id,run,call,kind,reason) VALUES(?,?,?,?,?)", id, r.ID, c.ID, req.Kind, req.Reason); err != nil {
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
			Kind:          req.Kind,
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
			"SELECT a.id,a.run,a.call,t.name,a.kind,t.args,a.reason,a.answer,a.scope,a.rule,a.note,a.answered FROM approvals a JOIN tool_calls t ON t.id=a.call WHERE a.id=?",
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
