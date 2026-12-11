package sqlite

import (
	"database/sql"
	"encoding/json"
	"strings"
	"unicode"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/app/model"
)

func hasColumn(tx *transaction, table, col string) (bool, error) {
	var cnt int
	err := tx.QueryRow("SELECT count(*) FROM pragma_table_info('"+table+"') WHERE name=?", col).Scan(&cnt)
	return cnt > 0, err
}

func migrateM65(tx *transaction) error {
	if ok, err := hasColumn(tx, "approvals", "kind"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec("ALTER TABLE approvals ADD COLUMN kind TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	if ok, err := hasColumn(tx, "sessions", "token_ratio"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec("ALTER TABLE sessions ADD COLUMN token_ratio REAL NOT NULL DEFAULT 1.0"); err != nil {
			return err
		}
	}
	if ok, err := hasColumn(tx, "subagent_runs", "extra"); err != nil {
		return err
	} else if !ok {
		if _, err := tx.Exec("ALTER TABLE subagent_runs ADD COLUMN extra TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`
CREATE TABLE IF NOT EXISTS session_todos (
 session TEXT PRIMARY KEY REFERENCES sessions(id),
 body TEXT NOT NULL,
 updated TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE VIRTUAL TABLE IF NOT EXISTS message_fts USING fts5(
 session_id UNINDEXED,
 run_id UNINDEXED,
 seq UNINDEXED,
 role UNINDEXED,
 text,
 tokenize='unicode61'
);
CREATE TRIGGER IF NOT EXISTS message_fts_ai AFTER INSERT ON messages BEGIN
 INSERT INTO message_fts(rowid, session_id, run_id, seq, role, text)
 VALUES (new.seq, new.session, new.run, new.seq, coalesce(json_extract(new.body,'$.role'),''), coalesce(json_extract(new.body,'$.text'),''));
END;
CREATE TRIGGER IF NOT EXISTS message_fts_ad AFTER DELETE ON messages BEGIN
 DELETE FROM message_fts WHERE rowid = old.seq;
END;
DELETE FROM message_fts;
INSERT INTO message_fts(rowid, session_id, run_id, seq, role, text)
 SELECT seq, session, run, seq, coalesce(json_extract(body,'$.role'),''), coalesce(json_extract(body,'$.text'),'')
 FROM messages
 WHERE length(coalesce(json_extract(body,'$.text'),'')) > 0;
PRAGMA user_version=10;`)
	return err
}

func (s *Store) TokenRatio(sessionID string) (float64, error) {
	var r float64
	err := s.db.QueryRow("SELECT token_ratio FROM sessions WHERE id=?", sessionID).Scan(&r)
	if err != nil {
		return 1, missing(err)
	}
	if r < 0.5 || r > 2.0 {
		return 1, nil
	}
	return r, nil
}

func (s *Store) SaveTokenRatio(sessionID string, ratio float64) error {
	if ratio < 0.5 || ratio > 2.0 {
		return nil
	}
	_, err := s.db.Exec("UPDATE sessions SET token_ratio=? WHERE id=?", ratio, sessionID)
	return err
}

func (s *Store) Todos(sessionID string) ([]app.TodoItem, error) {
	var raw string
	err := s.db.QueryRow("SELECT body FROM session_todos WHERE session=?", sessionID).Scan(&raw)
	if err == sql.ErrNoRows || strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []app.TodoItem
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Store) SaveTodos(r app.Run, items []app.TodoItem) error {
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	return s.tx(func(tx *transaction) error {
		if _, err := tx.Exec(`INSERT INTO session_todos(session, body, updated) VALUES(?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(session) DO UPDATE SET body=excluded.body, updated=CURRENT_TIMESTAMP`, r.SessionID, string(raw)); err != nil {
			return err
		}
		return event(tx, r, "session.todos", items)
	})
}

// AddRunUsage rolls subagent or auxiliary token consumption into the parent run's
// cumulative RunUsage and emits an updated run.usage SSE event.
func (s *Store) AddRunUsage(r app.Run, delta agent.Usage) error {
	if delta.Empty() {
		return nil
	}
	return s.tx(func(tx *transaction) error {
		var raw, runModel string
		if err := tx.QueryRow("SELECT usage,model FROM runs WHERE id=?", r.ID).Scan(&raw, &runModel); err != nil {
			return missing(err)
		}
		var u app.RunUsage
		if strings.TrimSpace(raw) != "" {
			_ = json.Unmarshal([]byte(raw), &u)
		}
		u.Add(delta)
		modelName := r.Model
		if strings.TrimSpace(modelName) == "" {
			modelName = runModel
		}
		if cost, saved, ok := model.EstimateCost(modelName, delta, s.pricingOverrides()); ok {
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
		return event(tx, r, "run.usage", u)
	})
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return true
		}
	}
	return false
}

func buildFTSQuery(raw string) string {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.ReplaceAll(f, `"`, "")
		if clean != "" {
			quoted = append(quoted, `"`+clean+`"`)
		}
	}
	return strings.Join(quoted, " AND ")
}

func excerptAround(text, needle string, maxLen int) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) <= maxLen {
		return text
	}
	idx := strings.Index(strings.ToLower(text), strings.ToLower(needle))
	if idx < 0 {
		return strings.ToValidUTF8(text[:maxLen], "") + "…"
	}
	start := max(0, idx-maxLen/3)
	end := min(len(text), start+maxLen)
	prefix, suffix := "", ""
	if start > 0 {
		prefix = "…"
	}
	if end < len(text) {
		suffix = "…"
	}
	return prefix + strings.ToValidUTF8(text[start:end], "") + suffix
}

// SearchMessages searches past session transcripts using SQLite FTS5 BM25,
// falling back to parameterized LIKE for CJK/non-ASCII substrings or zero-hit symbols.
func (s *Store) SearchMessages(query, workspace string, limit int) ([]app.MessageHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	limit = min(limit, 50)
	ws := strings.TrimSpace(workspace)

	var hits []app.MessageHit
	seen := map[int64]bool{}

	if ftsQ := buildFTSQuery(query); ftsQ != "" && !hasNonASCII(query) {
		var (
			rows *sql.Rows
			err  error
		)
		if ws != "" {
			rows, err = s.db.Query(`
				SELECT f.session_id, s.title, s.workspace, f.run_id, f.seq, f.role,
				       snippet(message_fts, 4, '[', ']', '…', 28)
				FROM message_fts f
				JOIN sessions s ON s.id = f.session_id
				WHERE message_fts MATCH ? AND s.workspace = ?
				ORDER BY bm25(message_fts), f.seq DESC
				LIMIT ?`, ftsQ, ws, limit)
		} else {
			rows, err = s.db.Query(`
				SELECT f.session_id, s.title, s.workspace, f.run_id, f.seq, f.role,
				       snippet(message_fts, 4, '[', ']', '…', 28)
				FROM message_fts f
				JOIN sessions s ON s.id = f.session_id
				WHERE message_fts MATCH ?
				ORDER BY bm25(message_fts), f.seq DESC
				LIMIT ?`, ftsQ, limit)
		}
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var h app.MessageHit
				if scanErr := rows.Scan(&h.SessionID, &h.SessionTitle, &h.Workspace, &h.RunID, &h.Seq, &h.Role, &h.Snippet); scanErr == nil {
					seen[h.Seq] = true
					hits = append(hits, h)
				}
			}
		}
	}

	if len(hits) < limit && (hasNonASCII(query) || len(hits) == 0) {
		rem := limit - len(hits)
		pattern := "%" + query + "%"
		var (
			rows *sql.Rows
			err  error
		)
		if ws != "" {
			rows, err = s.db.Query(`
				SELECT m.session, s.title, s.workspace, m.run, m.seq,
				       coalesce(json_extract(m.body,'$.role'),''),
				       coalesce(json_extract(m.body,'$.text'),'')
				FROM messages m
				JOIN sessions s ON s.id = m.session
				WHERE s.workspace = ? AND coalesce(json_extract(m.body,'$.text'),'') LIKE ?
				ORDER BY m.seq DESC
				LIMIT ?`, ws, pattern, rem+len(seen))
		} else {
			rows, err = s.db.Query(`
				SELECT m.session, s.title, s.workspace, m.run, m.seq,
				       coalesce(json_extract(m.body,'$.role'),''),
				       coalesce(json_extract(m.body,'$.text'),'')
				FROM messages m
				JOIN sessions s ON s.id = m.session
				WHERE coalesce(json_extract(m.body,'$.text'),'') LIKE ?
				ORDER BY m.seq DESC
				LIMIT ?`, pattern, rem+len(seen))
		}
		if err != nil {
			return hits, err
		}
		defer rows.Close()
		firstTerm := strings.Fields(query)[0]
		for rows.Next() && len(hits) < limit {
			var h app.MessageHit
			var fullText string
			if scanErr := rows.Scan(&h.SessionID, &h.SessionTitle, &h.Workspace, &h.RunID, &h.Seq, &h.Role, &fullText); scanErr == nil && !seen[h.Seq] {
				seen[h.Seq] = true
				h.Snippet = excerptAround(fullText, firstTerm, 260)
				hits = append(hits, h)
			}
		}
	}
	return hits, nil
}
