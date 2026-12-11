package sqlite

import (
	"database/sql"
	"encoding/json"
	"unicode/utf8"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

const (
	toolColumns  = "id,name,run,state,preview,output_truncated,execution,NULLIF(effective_args,'')"
	previewBytes = 4096
)

func readTool(row scan) (app.ToolRecord, error) {
	var tool app.ToolRecord
	var preview string
	var execution, effectiveArgs sql.NullString
	if err := row.Scan(&tool.ID, &tool.Name, &tool.RunID, &tool.State, &preview, &tool.OutputTruncated, &execution, &effectiveArgs); err != nil {
		return tool, err
	}
	if err := json.Unmarshal([]byte(preview), &tool.Preview); err != nil {
		return tool, err
	}
	if execution.Valid {
		if err := json.Unmarshal([]byte(execution.String), &tool.Execution); err != nil {
			return tool, err
		}
	}
	tool.EffectiveArgs = json.RawMessage(effectiveArgs.String)
	return tool, nil
}

func markUnknown(tx *transaction, r app.Run) error {
	tools, err := list(tx, "UPDATE tool_calls SET state='unknown' WHERE run=? AND state='running' RETURNING "+toolColumns, readTool, r.ID)
	if err != nil {
		return err
	}
	for _, tool := range tools {
		if err := event(tx, r, "tool.finished", tool); err != nil {
			return err
		}
	}
	return nil
}

// A snapshot carries a bounded tail for every call. The output events are the
// authoritative log, read on demand and replayed with the normal SSE cursor.
func tail(chunks []agent.OutputChunk) []agent.OutputChunk {
	remaining := previewBytes
	for i := len(chunks) - 1; i >= 0; i-- {
		if len(chunks[i].Text) > remaining {
			cut := len(chunks[i].Text) - remaining
			for cut < len(chunks[i].Text) && !utf8.RuneStart(chunks[i].Text[cut]) {
				cut++
			}
			if cut == len(chunks[i].Text) {
				return chunks[i+1:]
			}
			chunks[i].Text = chunks[i].Text[cut:]
			return chunks[i:]
		}
		remaining -= len(chunks[i].Text)
		if remaining == 0 {
			return chunks[i:]
		}
	}
	return chunks
}

func (s *Store) Output(r app.Run, output app.ToolOutput) error {
	return s.tx(func(tx *transaction) error {
		var data string
		var truncated bool
		if err := tx.QueryRow("SELECT preview,output_truncated FROM tool_calls WHERE id=? AND run=? AND state='running'", output.CallID, r.ID).Scan(&data, &truncated); err != nil {
			return missing(err)
		}
		var preview []agent.OutputChunk
		if err := json.Unmarshal([]byte(data), &preview); err != nil {
			return err
		}
		pending := tail(append(preview, output.Chunks...))
		dataPreview, err := json.Marshal(pending)
		if err != nil {
			return err
		}
		output.Truncated = output.Truncated || truncated
		if _, err := tx.Exec("UPDATE tool_calls SET preview=?,output_truncated=? WHERE id=?", string(dataPreview), output.Truncated, output.CallID); err != nil {
			return err
		}
		return event(tx, r, "tool.output", output)
	})
}

func (s *Store) ToolLog(sessionID, callID string) (app.ToolLog, error) {
	log := app.ToolLog{Chunks: []agent.OutputChunk{}}
	err := s.tx(func(tx *transaction) error {
		if err := tx.QueryRow("SELECT t.output_truncated FROM tool_calls t JOIN runs r ON r.id=t.run WHERE r.session=? AND t.id=?", sessionID, callID).Scan(&log.Truncated); err != nil {
			return missing(err)
		}
		rows, err := tx.Query("SELECT id,data FROM events WHERE session=? AND type='tool.output' AND json_extract(data,'$.callId')=? ORDER BY id", sessionID, callID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var data string
			var output app.ToolOutput
			if err := rows.Scan(&log.After, &data); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(data), &output); err != nil {
				return err
			}
			log.Chunks = append(log.Chunks, output.Chunks...)
		}
		return rows.Err()
	})
	return log, err
}
