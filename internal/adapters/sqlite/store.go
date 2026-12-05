package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	_ "github.com/mattn/go-sqlite3"
)

type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE sessions (
 id TEXT PRIMARY KEY, title TEXT NOT NULL, workspace TEXT NOT NULL, profile TEXT NOT NULL,
 created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE profiles (id TEXT PRIMARY KEY, body TEXT NOT NULL, credential TEXT NOT NULL);
CREATE TABLE settings (name TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE runs (
 id TEXT PRIMARY KEY, session TEXT NOT NULL REFERENCES sessions(id),
 submission TEXT NOT NULL, state TEXT NOT NULL, error TEXT NOT NULL DEFAULT '',
 provider TEXT NOT NULL, model TEXT NOT NULL, snapshot TEXT NOT NULL, credential TEXT NOT NULL,
 created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, started TEXT NOT NULL DEFAULT '',
 finished TEXT NOT NULL DEFAULT '', UNIQUE(session,submission)
);
CREATE UNIQUE INDEX active_run ON runs(session) WHERE state IN ('queued','running');
CREATE TABLE messages (
 seq INTEGER PRIMARY KEY, session TEXT NOT NULL REFERENCES sessions(id),
 run TEXT NOT NULL REFERENCES runs(id), body TEXT NOT NULL
);
CREATE INDEX message_session ON messages(session,seq);
CREATE TABLE tool_calls (
 id TEXT PRIMARY KEY, run TEXT NOT NULL REFERENCES runs(id), name TEXT NOT NULL, state TEXT NOT NULL
);
CREATE TABLE checkpoints (
 session TEXT PRIMARY KEY REFERENCES sessions(id), through_seq INTEGER NOT NULL, summary TEXT NOT NULL, focus TEXT NOT NULL
);
CREATE TABLE events (
 id INTEGER PRIMARY KEY, session TEXT NOT NULL REFERENCES sessions(id),
 run TEXT NOT NULL REFERENCES runs(id), type TEXT NOT NULL, data TEXT NOT NULL
);
CREATE INDEX event_session ON events(session,id);
PRAGMA user_version=1;`

const outputMigration = `
ALTER TABLE tool_calls ADD COLUMN preview TEXT NOT NULL DEFAULT '[]';
ALTER TABLE tool_calls ADD COLUMN output_truncated INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tool_calls ADD COLUMN execution TEXT;
CREATE INDEX tool_output_events ON events(session,json_extract(data,'$.callId'),id) WHERE type='tool.output';
PRAGMA user_version=2;`

func Open(path string) (*Store, error) {
	uri := (&url.URL{Scheme: "file", Path: path, RawQuery: "_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000&_synchronous=FULL"}).String()
	db, err := sql.Open("sqlite3", uri)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db}
	err = s.tx(func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			if _, err := tx.Exec(schema); err != nil {
				return err
			}
			fallthrough
		case 1:
			_, err := tx.Exec(outputMigration)
			return err
		case 2:
			return nil
		default:
			return fmt.Errorf("unsupported database version %d", version)
		}
	})
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) tx(f func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

type querier interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}
type scan interface{ Scan(...any) error }

func missing(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return app.ErrNotFound
	}
	return err
}
func list[T any](q querier, query string, f func(scan) (T, error), args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		x, err := f(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

const sessionColumns = "id,title,workspace,profile,created"

func readSession(row scan) (app.Session, error) {
	var x app.Session
	err := row.Scan(&x.ID, &x.Title, &x.Workspace, &x.ProfileID, &x.Created)
	return x, missing(err)
}
func (s *Store) Sessions() ([]app.Session, error) {
	return list(s.db, "SELECT "+sessionColumns+" FROM sessions ORDER BY rowid DESC", readSession)
}
func (s *Store) Create(x app.Session) error {
	_, err := s.db.Exec("INSERT INTO sessions(id,title,workspace,profile) VALUES(?,?,?,?)", x.ID, x.Title, x.Workspace, x.ProfileID)
	return err
}
func (s *Store) Session(id string) (app.Session, error) {
	return readSession(s.db.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", id))
}
func (s *Store) SelectProfile(id, profile string) error {
	res, err := s.db.Exec("UPDATE sessions SET profile=? WHERE id=?", profile, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return app.ErrNotFound
	}
	return err
}

const runColumns = "id,session,state,error,provider,model,created,started,finished"

func runDest(x *app.Run) []any {
	return []any{&x.ID, &x.SessionID, &x.State, &x.Error, &x.Provider, &x.Model, &x.Created, &x.Started, &x.Finished}
}
func readRun(row scan) (app.Run, error) {
	var r app.Run
	err := row.Scan(runDest(&r)...)
	return r, missing(err)
}
func (s *Store) Run(id string) (app.Run, error) {
	return readRun(s.db.QueryRow("SELECT "+runColumns+" FROM runs WHERE id=?", id))
}
func (s *Store) Submit(session, submission, input string, p app.Profile) (app.Run, error) {
	var r app.Run
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		r, err = readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE session=? AND submission=?", session, submission))
		if err == nil {
			return nil
		}
		if !errors.Is(err, app.ErrNotFound) {
			return err
		}
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running')", session).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return app.ErrConflict
		}
		data, err := json.Marshal(p)
		if err != nil {
			return err
		}
		r = app.Run{ID: agent.ID(), SessionID: session, State: "queued", Provider: p.Name, Model: p.Model}
		_, err = tx.Exec("INSERT INTO runs(id,session,submission,state,provider,model,snapshot,credential) VALUES(?,?,?,?,?,?,?,?)", r.ID, session, submission, r.State, r.Provider, r.Model, string(data), p.Credential)
		if err != nil {
			return err
		}
		if err := tx.QueryRow("SELECT created FROM runs WHERE id=?", r.ID).Scan(&r.Created); err != nil {
			return err
		}
		if _, err = appendMessage(tx, r, agent.Message{Role: "user", Text: input}); err != nil {
			return err
		}
		return event(tx, r, "run.queued", r)
	})
	return r, err
}
func (s *Store) Claim() (app.Job, error) {
	var job app.Job
	err := s.tx(func(tx *sql.Tx) error {
		var encoded string
		row := tx.QueryRow("SELECT " + runColumns + ",snapshot,credential FROM runs WHERE state='queued' ORDER BY rowid LIMIT 1")
		if err := row.Scan(append(runDest(&job.Run), &encoded, &job.Profile.Credential)...); err != nil {
			return missing(err)
		}
		if err := json.Unmarshal([]byte(encoded), &job.Profile); err != nil {
			return err
		}
		if err := tx.QueryRow("SELECT workspace FROM sessions WHERE id=?", job.SessionID).Scan(&job.Workspace); err != nil {
			return err
		}
		if err := tx.QueryRow("UPDATE runs SET state='running',started=CURRENT_TIMESTAMP WHERE id=? RETURNING started", job.ID).Scan(&job.Started); err != nil {
			return err
		}
		job.State = "running"
		return event(tx, job.Run, "run.started", job.Run)
	})
	return job, err
}

func terminal(tx *sql.Tx, r app.Run, state, detail string) error {
	if err := tx.QueryRow("UPDATE runs SET state=?,error=?,finished=CURRENT_TIMESTAMP WHERE id=? RETURNING finished", state, detail, r.ID).Scan(&r.Finished); err != nil {
		return err
	}
	r.State, r.Error = state, detail
	return event(tx, r, "run."+state, r)
}
func (s *Store) Finish(r app.Run, state, detail string) error {
	return s.tx(func(tx *sql.Tx) error {
		if err := markUnknown(tx, r); err != nil {
			return err
		}
		return terminal(tx, r, state, detail)
	})
}
func (s *Store) CancelQueued(id string) (bool, error) {
	var cancelled bool
	err := s.tx(func(tx *sql.Tx) error {
		r, err := readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE id=?", id))
		if err != nil {
			return err
		}
		if r.State != "queued" {
			return nil
		}
		cancelled = true
		return terminal(tx, r, "cancelled", "")
	})
	return cancelled, err
}
func (s *Store) Recover() error {
	return s.tx(func(tx *sql.Tx) error {
		runs, err := list(tx, "SELECT "+runColumns+" FROM runs WHERE state='running'", readRun)
		if err != nil {
			return err
		}
		for _, r := range runs {
			if err := markUnknown(tx, r); err != nil {
				return err
			}
			if err := terminal(tx, r, "interrupted", "Backend stopped during the run. Inspect the workspace before repeating a change."); err != nil {
				return err
			}
		}
		return nil
	})
}

func readEntry(row scan) (agent.Entry, error) {
	var e agent.Entry
	var body string
	if err := row.Scan(&e.Seq, &body); err != nil {
		return e, err
	}
	return e, json.Unmarshal([]byte(body), &e.Message)
}
func (s *Store) Context(id string) ([]agent.Entry, agent.Checkpoint, error) {
	var cp agent.Checkpoint
	err := s.db.QueryRow("SELECT through_seq,summary,focus FROM checkpoints WHERE session=?", id).Scan(&cp.Through, &cp.Summary, &cp.Focus)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, cp, err
	}
	entries, err := list(s.db, "SELECT seq,body FROM messages WHERE session=? AND seq>? ORDER BY seq", readEntry, id, cp.Through)
	return entries, cp, err
}
func (s *Store) Snapshot(id string) (app.Snapshot, error) {
	var snap app.Snapshot
	err := s.tx(func(tx *sql.Tx) error {
		var err error
		snap.Session, err = readSession(tx.QueryRow("SELECT "+sessionColumns+" FROM sessions WHERE id=?", id))
		if err != nil {
			return err
		}
		snap.Messages, err = list(tx, "SELECT seq,body FROM messages WHERE session=? ORDER BY seq", readEntry, id)
		if err != nil {
			return err
		}
		snap.Runs, err = list(tx, "SELECT "+runColumns+" FROM runs WHERE session=? ORDER BY rowid", readRun, id)
		if err != nil {
			return err
		}
		snap.Tools, err = list(tx, "SELECT t.id,t.name,t.run,t.state,t.preview,t.output_truncated,t.execution FROM tool_calls t JOIN runs r ON t.run=r.id WHERE r.session=? ORDER BY t.rowid", readTool, id)
		if err != nil {
			return err
		}
		return tx.QueryRow("SELECT coalesce(max(id),0) FROM events WHERE session=?", id).Scan(&snap.After)
	})
	return snap, err
}
func event(tx *sql.Tx, r app.Run, kind string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO events(session,run,type,data) VALUES(?,?,?,?)", r.SessionID, r.ID, kind, string(data))
	return err
}
func appendMessage(tx *sql.Tx, r app.Run, m agent.Message) (int64, error) {
	data, err := json.Marshal(m)
	if err != nil {
		return 0, err
	}
	res, err := tx.Exec("INSERT INTO messages(session,run,body) VALUES(?,?,?)", r.SessionID, r.ID, string(data))
	if err != nil {
		return 0, err
	}
	n, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	return n, event(tx, r, "message.added", agent.Entry{Seq: n, Message: m})
}
func (s *Store) Append(r app.Run, m agent.Message) (int64, error) {
	var n int64
	err := s.tx(func(tx *sql.Tx) error { var err error; n, err = appendMessage(tx, r, m); return err })
	return n, err
}
func (s *Store) Start(r app.Run, c agent.Call) error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO tool_calls(id,run,name,state) VALUES(?,?,?,'running')", c.ID, r.ID, c.Name)
		if err != nil {
			return err
		}
		return event(tx, r, "tool.started", app.ToolRecord{ID: c.ID, Name: c.Name, RunID: r.ID, State: "running"})
	})
}
func (s *Store) Result(r app.Run, c agent.Call, m agent.Message, execution *agent.Execution) (int64, error) {
	var n int64
	err := s.tx(func(tx *sql.Tx) error {
		state := "completed"
		if m.Failed {
			state = "failed"
		}
		var details any
		if execution != nil {
			if execution.Outcome == "cancelled" {
				state = "cancelled"
			}
			data, err := json.Marshal(execution)
			if err != nil {
				return err
			}
			details = string(data)
		}
		record, err := readTool(tx.QueryRow("UPDATE tool_calls SET state=?,execution=? WHERE id=? AND run=? RETURNING "+toolColumns, state, details, c.ID, r.ID))
		exists := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if n, err = appendMessage(tx, r, m); err != nil {
			return err
		}
		if exists {
			return event(tx, r, "tool.finished", record)
		}
		return nil
	})
	return n, err
}
func (s *Store) Compact(r app.Run, cp agent.Checkpoint) error {
	return s.tx(func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO checkpoints(session,through_seq,summary,focus) VALUES(?,?,?,?) ON CONFLICT(session) DO UPDATE SET through_seq=excluded.through_seq,summary=excluded.summary,focus=excluded.focus", r.SessionID, cp.Through, cp.Summary, cp.Focus)
		if err != nil {
			return err
		}
		return event(tx, r, "context.compacted", map[string]int64{"through": cp.Through})
	})
}
func (s *Store) Events(id string, after int64) ([]app.Event, error) {
	return list(s.db, "SELECT id,run,type,data FROM events WHERE session=? AND id>? ORDER BY id LIMIT 128",
		func(row scan) (app.Event, error) {
			var x app.Event
			var data string
			err := row.Scan(&x.ID, &x.RunID, &x.Type, &data)
			x.Data = json.RawMessage(data)
			return x, err
		}, id, after)
}

func readProfile(row scan) (app.Profile, error) {
	var p app.Profile
	var data string
	if err := row.Scan(&data, &p.Credential); err != nil {
		return p, missing(err)
	}
	return p, json.Unmarshal([]byte(data), &p)
}
func (s *Store) Profiles() ([]app.Profile, error) {
	return list(s.db, "SELECT body,credential FROM profiles ORDER BY rowid", readProfile)
}
func (s *Store) Profile(id string) (app.Profile, error) {
	return readProfile(s.db.QueryRow("SELECT body,credential FROM profiles WHERE id=?", id))
}
func (s *Store) SaveProfile(p app.Profile) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO profiles(id,body,credential) VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body,credential=excluded.credential", p.ID, string(data), p.Credential)
	return err
}
func (s *Store) Setting(key string) (string, error) {
	var val string
	err := s.db.QueryRow("SELECT value FROM settings WHERE name=?", key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return strings.TrimSpace(val), err
}
func (s *Store) SetSetting(key, val string) error {
	_, err := s.db.Exec("INSERT INTO settings(name,value) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value", key, val)
	return err
}
