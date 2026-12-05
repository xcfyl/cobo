package app

import (
	"cobo.local/agent/internal/app/model"
	"cobo.local/agent/internal/app/run"
	"cobo.local/agent/internal/app/session"
)

// Store is the combined storage adapter accepted by New. Each subpackage uses
// it through its own narrow interface.
type Store interface {
	session.Store
	sessionHistoryStore
	run.Store
	run.JournalStore
	model.Store
	model.Settings
}

type sessionHistoryStore interface {
	Snapshot(string) (Snapshot, error)
	Events(string, int64) ([]Event, error)
	ToolLog(sessionID, callID string) (ToolLog, error)
}
