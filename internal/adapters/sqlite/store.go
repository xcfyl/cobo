package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	_ "modernc.org/sqlite"
)

type Store struct {
	db            *sql.DB
	priceMu       sync.RWMutex
	pricing       func() map[string]config.Price
	eventsMu      sync.Mutex
	eventWatchers map[string]map[chan struct{}]struct{}
}

// SetPricingProvider installs an optional callback returning per-model USD price overrides.
func (s *Store) SetPricingProvider(fn func() map[string]config.Price) {
	s.priceMu.Lock()
	s.pricing = fn
	s.priceMu.Unlock()
}

func (s *Store) pricingOverrides() map[string]config.Price {
	s.priceMu.RLock()
	fn := s.pricing
	s.priceMu.RUnlock()
	if fn == nil {
		return nil
	}
	return fn()
}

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

const usageMigration = `
ALTER TABLE runs ADD COLUMN usage TEXT NOT NULL DEFAULT '';
PRAGMA user_version=4;`

const safetyMigration = `
ALTER TABLE sessions ADD COLUMN mode TEXT NOT NULL DEFAULT 'workspace-write';
ALTER TABLE approvals ADD COLUMN scope TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN rule TEXT NOT NULL DEFAULT '';
CREATE TABLE undo_blobs (
 hash TEXT PRIMARY KEY,
 data BLOB NOT NULL
);
CREATE TABLE undo_checkpoints (
 id INTEGER PRIMARY KEY,
 session TEXT NOT NULL REFERENCES sessions(id),
 run TEXT NOT NULL REFERENCES runs(id),
 turn INTEGER NOT NULL,
 seq INTEGER NOT NULL,
 manifest TEXT NOT NULL,
 created TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
 undone INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX undo_session_active ON undo_checkpoints(session, id) WHERE undone = 0;
PRAGMA user_version=5;`

const m3Migration = `
ALTER TABLE sessions ADD COLUMN archived INTEGER NOT NULL DEFAULT 0;
ALTER TABLE run_inputs ADD COLUMN attachments TEXT NOT NULL DEFAULT '';
PRAGMA user_version=6;`

const m4Migration = `
ALTER TABLE sessions ADD COLUMN parent_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN fork_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN worktree_repo TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN worktree_branch TEXT NOT NULL DEFAULT '';
ALTER TABLE run_inputs ADD COLUMN kind TEXT NOT NULL DEFAULT 'followup';
PRAGMA user_version=7;`

func Open(path string) (*Store, error) {
	uri := (&url.URL{
		Scheme:   "file",
		Path:     path,
		RawQuery: "_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)",
	}).String()
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA journal_mode = WAL",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA synchronous = FULL",
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", pragma, err)
		}
	}
	var fk int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil || fk != 1 {
		db.Close()
		return nil, fmt.Errorf("failed to enable SQLite foreign_keys (got %d, err=%v)", fk, err)
	}
	var ftsOK int
	if err := db.QueryRow("SELECT sqlite_compileoption_used('ENABLE_FTS5')").Scan(&ftsOK); err != nil || ftsOK != 1 {
		db.Close()
		return nil, fmt.Errorf("SQLite driver missing FTS5 support (err=%v)", err)
	}
	s := &Store{db: db}
	err = s.tx(func(tx *transaction) error {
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
			if _, err := tx.Exec(outputMigration); err != nil {
				return err
			}
			fallthrough
		case 2:
			if _, err := tx.Exec(loopMigration); err != nil {
				return err
			}
			fallthrough
		case 3:
			if _, err := tx.Exec(usageMigration); err != nil {
				return err
			}
			fallthrough
		case 4:
			if _, err := tx.Exec(safetyMigration); err != nil {
				return err
			}
			fallthrough
		case 5:
			if _, err := tx.Exec(m3Migration); err != nil {
				return err
			}
			fallthrough
		case 6:
			if _, err := tx.Exec(m4Migration); err != nil {
				return err
			}
			fallthrough
		case 7:
			if _, err := tx.Exec(subagentHistoryMigration); err != nil {
				return err
			}
			fallthrough
		case 8:
			if _, err := tx.Exec(subagentInputMigration); err != nil {
				return err
			}
			fallthrough
		case 9:
			if err := migrateM65(tx); err != nil {
				return err
			}
			fallthrough
		case 10:
			if err := migrateS3(tx); err != nil {
				return err
			}
			fallthrough
		case 11:
			if _, err := tx.Exec(callArgumentsMigration); err != nil {
				return err
			}
			fallthrough
		case 12:
			if err := migrateCheckpointLedger(tx); err != nil {
				return err
			}
			fallthrough
		case 13:
			return migrateSessionControls(tx)
		case 14:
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

type transaction struct {
	*sql.Tx
	streams []string
}

func (tx *transaction) markEvent(streamID string) {
	if !slices.Contains(tx.streams, streamID) {
		tx.streams = append(tx.streams, streamID)
	}
}

func (s *Store) tx(f func(*transaction) error) error {
	raw, err := s.db.Begin()
	if err != nil {
		return err
	}
	tx := &transaction{Tx: raw}
	defer tx.Rollback()
	if err = f(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, streamID := range tx.streams {
		s.NotifyEvents(streamID)
	}
	return nil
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

const sessionColumns = "id,title,workspace,profile,mode,effort,goal,goal_verify,archived,parent_id,fork_seq,worktree_repo,worktree_branch,created"

func readSession(row scan) (app.Session, error) {
	var x app.Session
	var archived int
	err := row.Scan(&x.ID, &x.Title, &x.Workspace, &x.ProfileID, &x.Mode, &x.Effort, &x.Goal, &x.GoalVerify, &archived, &x.ParentID, &x.ForkSeq, &x.WorktreeRepo, &x.WorktreeBranch, &x.Created)
	if err == nil {
		if x.Mode == "" {
			x.Mode = "workspace-write"
		}
		x.Archived = archived != 0
	}
	return x, missing(err)
}
func (s *Store) Sessions(filter app.SessionListFilter) ([]app.Session, error) {
	var where []string
	var args []any
	switch filter.Archived {
	case "", "false":
		where = append(where, "archived=0")
	case "true":
		where = append(where, "archived=1")
	case "all":
	}
	if filter.Query != "" {
		like := "%" + strings.ToLower(filter.Query) + "%"
		where = append(where, "(lower(title) LIKE ? OR lower(workspace) LIKE ?)")
		args = append(args, like, like)
	}
	query := "SELECT " + sessionColumns + " FROM sessions"
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY rowid DESC"
	return list(s.db, query, readSession, args...)
}
func (s *Store) Create(x app.Session) error {
	if x.Mode == "" {
		x.Mode = "workspace-write"
	}
	archived := 0
	if x.Archived {
		archived = 1
	}
	_, err := s.db.Exec(
		"INSERT INTO sessions(id,title,workspace,profile,mode,effort,goal,goal_verify,archived,parent_id,fork_seq,worktree_repo,worktree_branch) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)",
		x.ID, x.Title, x.Workspace, x.ProfileID, x.Mode, x.Effort, x.Goal, x.GoalVerify, archived, x.ParentID, x.ForkSeq, x.WorktreeRepo, x.WorktreeBranch,
	)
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
func (s *Store) SelectPermission(id, permission string) error {
	res, err := s.db.Exec("UPDATE sessions SET mode=? WHERE id=?", permission, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return app.ErrNotFound
	}
	return err
}
func (s *Store) SelectEffort(id, effort string) error {
	res, err := s.db.Exec("UPDATE sessions SET effort=? WHERE id=?", effort, id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return app.ErrNotFound
	}
	return err
}
func (s *Store) SetGoal(id, text, verifyCmd string) (app.Session, error) {
	return readSession(s.db.QueryRow("UPDATE sessions SET goal=?,goal_verify=? WHERE id=? RETURNING "+sessionColumns, text, verifyCmd, id))
}
func (s *Store) ClearGoal(id string) (app.Session, error) {
	return readSession(s.db.QueryRow("UPDATE sessions SET goal='',goal_verify='' WHERE id=? RETURNING "+sessionColumns, id))
}
func (s *Store) UpdateSession(id string, title *string, archived *bool) (app.Session, error) {
	var sets []string
	var args []any
	if title != nil {
		sets = append(sets, "title=?")
		args = append(args, *title)
	}
	if archived != nil {
		val := 0
		if *archived {
			val = 1
		}
		sets = append(sets, "archived=?")
		args = append(args, val)
	}
	args = append(args, id)
	return readSession(s.db.QueryRow("UPDATE sessions SET "+strings.Join(sets, ",")+" WHERE id=? RETURNING "+sessionColumns, args...))
}

const runColumns = "id,session,state,error,provider,model,created,started,finished,usage"

func scanRun(row scan, extra ...any) (app.Run, error) {
	var r app.Run
	var usageRaw string
	dest := append([]any{&r.ID, &r.SessionID, &r.State, &r.Error, &r.Provider, &r.Model, &r.Created, &r.Started, &r.Finished, &usageRaw}, extra...)
	if err := row.Scan(dest...); err != nil {
		return r, missing(err)
	}
	if usageRaw != "" {
		var u app.RunUsage
		if err := json.Unmarshal([]byte(usageRaw), &u); err != nil {
			return r, err
		}
		r.Usage = &u
	}
	return r, nil
}
func readRun(row scan) (app.Run, error) {
	return scanRun(row)
}
func (s *Store) Run(id string) (app.Run, error) {
	return readRun(s.db.QueryRow("SELECT "+runColumns+" FROM runs WHERE id=?", id))
}
func (s *Store) Submit(session, submission, input string, attachments []agent.Attachment, p app.Profile) (app.Run, error) {
	var r app.Run
	err := s.tx(func(tx *transaction) error {
		var err error
		r, err = readRun(tx.QueryRow("SELECT "+runColumns+" FROM runs WHERE session=? AND submission=?", session, submission))
		if err == nil {
			return nil
		}
		if !errors.Is(err, app.ErrNotFound) {
			return err
		}
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM runs WHERE session=? AND state IN ('queued','running','waiting')", session).Scan(&count); err != nil {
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
		if _, err = appendMessage(tx, r, agent.Message{Role: "user", Text: input, Attachments: attachments}); err != nil {
			return err
		}
		return event(tx, r, "run.queued", r)
	})
	return r, err
}
func canonicalPath(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir)
}

func (s *Store) Claim(excludeWorkspaces []string) (app.Job, error) {
	var job app.Job
	err := s.tx(func(tx *transaction) error {
		busy := make(map[string]bool, len(excludeWorkspaces)*2)
		for _, ws := range excludeWorkspaces {
			if ws == "" {
				continue
			}
			busy[ws] = true
			if c := canonicalPath(ws); c != "" {
				busy[c] = true
			}
		}
		runningWS, err := list(tx, "SELECT DISTINCT s.workspace FROM runs r JOIN sessions s ON s.id=r.session WHERE r.state='running'", func(row scan) (string, error) {
			var ws string
			return ws, row.Scan(&ws)
		})
		if err != nil {
			return err
		}
		for _, ws := range runningWS {
			if ws == "" {
				continue
			}
			busy[ws] = true
			if c := canonicalPath(ws); c != "" {
				busy[c] = true
			}
		}
		type candidate struct {
			run        app.Run
			encoded    string
			credential string
			toolsRaw   string
			workspace  string
			mode       string
			effort     string
			goal       string
			goalVerify string
		}
		candidates, err := list(tx,
			"SELECT r.id,r.session,r.state,r.error,r.provider,r.model,r.created,r.started,r.finished,r.usage,r.snapshot,r.credential,r.tools,s.workspace,s.mode,s.effort,s.goal,s.goal_verify FROM runs r JOIN sessions s ON s.id=r.session WHERE r.state='queued' ORDER BY r.rowid",
			func(row scan) (candidate, error) {
				var c candidate
				var err error
				c.run, err = scanRun(row, &c.encoded, &c.credential, &c.toolsRaw, &c.workspace, &c.mode, &c.effort, &c.goal, &c.goalVerify)
				return c, err
			})
		if err != nil {
			return err
		}
		var picked *candidate
		for i := range candidates {
			ws := candidates[i].workspace
			if busy[ws] || (ws != "" && busy[canonicalPath(ws)]) {
				continue
			}
			picked = &candidates[i]
			break
		}
		if picked == nil {
			return app.ErrNotFound
		}
		job.Run = picked.run
		job.Profile.Credential = picked.credential
		if err := json.Unmarshal([]byte(picked.encoded), &job.Profile); err != nil {
			return err
		}
		if picked.toolsRaw != "" {
			snap, err := parseToolSnapshot(picked.toolsRaw)
			if err != nil {
				return err
			}
			job.Tools = snap
		}
		job.Workspace = picked.workspace
		job.Mode = picked.mode
		job.Effort = picked.effort
		job.Goal = picked.goal
		job.GoalVerify = picked.goalVerify
		if err := tx.QueryRow("UPDATE runs SET state='running',started=CASE WHEN started='' THEN CURRENT_TIMESTAMP ELSE started END WHERE id=? RETURNING started", job.ID).Scan(&job.Started); err != nil {
			return err
		}
		job.State = "running"
		return event(tx, job.Run, "run.started", job.Run)
	})
	return job, err
}

func terminal(tx *transaction, r app.Run, state, detail string) error {
	updated, err := readRun(tx.QueryRow("UPDATE runs SET state=?,error=?,finished=CURRENT_TIMESTAMP WHERE id=? RETURNING "+runColumns, state, detail, r.ID))
	if err != nil {
		return err
	}
	return event(tx, updated, "run."+state, updated)
}
func (s *Store) Finish(r app.Run, state, detail string) error {
	return s.tx(func(tx *transaction) error {
		if state == "completed" {
			var pending int
			if err := tx.QueryRow("SELECT count(*) FROM run_inputs WHERE run=? AND seq IS NULL", r.ID).Scan(&pending); err != nil {
				return err
			}
			if pending > 0 {
				updated, err := readRun(tx.QueryRow("UPDATE runs SET state='queued' WHERE id=? AND state='running' RETURNING "+runColumns, r.ID))
				if err != nil {
					return err
				}
				return event(tx, updated, "run.resumed", updated)
			}
		}
		if err := markUnknown(tx, r); err != nil {
			return err
		}
		return terminal(tx, r, state, detail)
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
func (s *Store) Snapshot(id string) (app.Snapshot, error) {
	var snap app.Snapshot
	err := s.tx(func(tx *transaction) error {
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
		snap.Tools, err = list(tx, "SELECT "+toolColumns+" FROM tool_calls WHERE run IN (SELECT id FROM runs WHERE session=?) ORDER BY rowid", readTool, id)
		if err != nil {
			return err
		}
		snap.Approvals, err = list(tx, "SELECT "+approvalColumns+" FROM approvals a JOIN tool_calls t ON t.id=a.call JOIN runs r ON r.id=a.run WHERE r.session=? ORDER BY a.rowid", readApproval, id)
		if err != nil {
			return err
		}
		var todoRaw string
		if todoErr := tx.QueryRow("SELECT body FROM session_todos WHERE session=?", id).Scan(&todoRaw); todoErr == nil && strings.TrimSpace(todoRaw) != "" {
			_ = json.Unmarshal([]byte(todoRaw), &snap.Todos)
		}
		snap.Checkpoints, err = list(tx, "SELECT id,run,turn,seq,created FROM undo_checkpoints WHERE session=? AND undone=0 ORDER BY id", readRewindCheckpoint, id)
		if err != nil {
			return err
		}
		var clearRaw string
		if cErr := tx.QueryRow("SELECT data FROM events WHERE session=? AND type='context.cleared' ORDER BY id DESC LIMIT 1", id).Scan(&clearRaw); cErr == nil && clearRaw != "" {
			var payload struct {
				Through int64 `json:"through"`
			}
			if json.Unmarshal([]byte(clearRaw), &payload) == nil {
				snap.ClearedThrough = payload.Through
			}
		}
		snap.Compactions, err = list(tx, "SELECT id,run,data FROM events WHERE session=? AND type='context.compacted' ORDER BY id",
			func(row scan) (app.Compaction, error) {
				var c app.Compaction
				var raw string
				if err := row.Scan(&c.Event, &c.RunID, &raw); err != nil {
					return c, err
				}
				var payload struct {
					Through  int64  `json:"through"`
					Reason   string `json:"reason"`
					Estimate int    `json:"estimate"`
					Budget   int    `json:"budget"`
				}
				if err := json.Unmarshal([]byte(raw), &payload); err != nil {
					return c, err
				}
				c.Through = payload.Through
				if payload.Reason != "" || payload.Estimate != 0 || payload.Budget != 0 {
					c.Stats = &agent.CompactStats{Reason: payload.Reason, Estimate: payload.Estimate, Budget: payload.Budget}
				}
				return c, nil
			}, id)
		if err != nil {
			return err
		}
		subEvents, err := list(tx, "SELECT data FROM events WHERE session=? AND type='subagent.updated' ORDER BY id",
			func(row scan) (app.SubagentEvent, error) {
				var ev app.SubagentEvent
				var raw string
				if err := row.Scan(&raw); err != nil {
					return ev, err
				}
				return ev, json.Unmarshal([]byte(raw), &ev)
			}, id)
		if err != nil {
			return err
		}
		if len(subEvents) > 0 {
			idx := make(map[string]int, len(subEvents))
			for _, ev := range subEvents {
				if pos, ok := idx[ev.ID]; ok {
					snap.Agents[pos] = ev
				} else {
					idx[ev.ID] = len(snap.Agents)
					snap.Agents = append(snap.Agents, ev)
				}
			}
		}
		if len(snap.Runs) > 0 {
			lastRun := snap.Runs[len(snap.Runs)-1]
			if lastRun.State == "queued" || lastRun.State == "running" || lastRun.State == "waiting" {
				pending, pErr := list(tx,
					"SELECT id,run,submission,text,kind,attachments FROM run_inputs WHERE run=? AND seq IS NULL ORDER BY CASE WHEN kind='steering' THEN 0 ELSE 1 END, id",
					func(row scan) (app.RunInput, error) {
						var inp app.RunInput
						var attRaw string
						if err := row.Scan(&inp.ID, &inp.RunID, &inp.Submission, &inp.Text, &inp.Kind, &attRaw); err != nil {
							return inp, err
						}
						if attRaw != "" {
							_ = json.Unmarshal([]byte(attRaw), &inp.Attachments)
						}
						return inp, nil
					}, lastRun.ID)
				if pErr != nil {
					return pErr
				}
				if len(pending) > 0 {
					snap.PendingInputs = pending
				}
			}
		}
		return tx.QueryRow("SELECT coalesce(max(id),0) FROM events WHERE session=?", id).Scan(&snap.After)
	})
	return snap, err
}
func event(tx *transaction, r app.Run, kind string, v any) error {
	_, err := appendEvent(tx, r.SessionID, r.ID, kind, v)
	return err
}

func appendEvent(tx *transaction, sessionID, runID, kind string, v any) (sql.Result, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	result, err := tx.Exec("INSERT INTO events(session,run,type,data) VALUES(?,?,?,?)", sessionID, runID, kind, string(data))
	if err == nil {
		tx.markEvent(sessionID)
	}
	return result, err
}
func appendMessage(tx *transaction, r app.Run, m agent.Message) (int64, error) {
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
func migrateCheckpointLedger(tx *transaction) error {
	if ok, err := hasColumn(tx, "checkpoints", "ledger"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec("ALTER TABLE checkpoints ADD COLUMN ledger TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	_, err := tx.Exec("PRAGMA user_version=13")
	return err
}

func migrateSessionControls(tx *transaction) error {
	cols := []struct {
		name string
		sql  string
	}{
		{"effort", "ALTER TABLE sessions ADD COLUMN effort TEXT NOT NULL DEFAULT ''"},
		{"goal", "ALTER TABLE sessions ADD COLUMN goal TEXT NOT NULL DEFAULT ''"},
		{"goal_verify", "ALTER TABLE sessions ADD COLUMN goal_verify TEXT NOT NULL DEFAULT ''"},
	}
	for _, col := range cols {
		if ok, err := hasColumn(tx, "sessions", col.name); err != nil {
			return err
		} else if !ok {
			if _, err := tx.Exec(col.sql); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec("PRAGMA user_version=14")
	return err
}

func encodeLedger(l *agent.WorkLedger) string {
	if l.IsEmpty() {
		return ""
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return ""
	}
	return string(raw)
}

func decodeLedger(raw string) *agent.WorkLedger {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var l agent.WorkLedger
	if err := json.Unmarshal([]byte(raw), &l); err != nil || l.IsEmpty() {
		return nil
	}
	return &l
}

func (s *Store) Compact(r app.Run, cp agent.Checkpoint, stats agent.CompactStats) error {
	return s.tx(func(tx *transaction) error {
		_, err := tx.Exec(
			"INSERT INTO checkpoints(session,through_seq,summary,focus,ledger) VALUES(?,?,?,?,?) ON CONFLICT(session) DO UPDATE SET through_seq=excluded.through_seq,summary=excluded.summary,focus=excluded.focus,ledger=excluded.ledger",
			r.SessionID, cp.Through, cp.Summary, cp.Focus, encodeLedger(cp.Ledger),
		)
		if err != nil {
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
		return event(tx, r, "context.compacted", payload)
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
