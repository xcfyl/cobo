package app

import (
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
	"github.com/xcfyl/cobo/internal/app/run"
	"github.com/xcfyl/cobo/internal/app/session"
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
	SubagentStatus(session, id string) (SubagentEvent, error)
	SubagentSnapshot(session, id string) (SubagentSnapshot, error)
	SubagentEvents(session, id string, after int64) ([]Event, error)
	ToolLog(sessionID, callID string) (ToolLog, error)
	CompactionState(sessionID string) (Run, agent.Checkpoint, []agent.Entry, error)
	CompactSession(sessionID string, r Run, cp agent.Checkpoint, stats agent.CompactStats) (Compaction, error)
	UndoCheckpoints(sessionID string) ([]UndoCheckpoint, error)
	ResolveUndo(sessionID, scope, runID string) (checkpointID int64, targetRunID string, manifests []string, err error)
	CompleteUndo(sessionID, targetRunID string, checkpointID int64, scope string, restored, removed []string) (UndoResult, error)
	HasActiveRun(sessionID string) (bool, error)
	ForkSession(sourceSessionID string, throughSeq int64, title string) (Session, error)
	ForkSessionWithMeta(sourceSessionID string, throughSeq int64, title, workspace, wtRepo, wtBranch string) (Session, error)
	ListTriggers() ([]Trigger, error)
	GetTrigger(id string) (Trigger, error)
	CreateTrigger(tr Trigger) (Trigger, error)
	UpdateTrigger(tr Trigger) (Trigger, error)
	DeleteTrigger(id string) error
	DueTriggers(nowRFC3339 string) ([]Trigger, error)
}
