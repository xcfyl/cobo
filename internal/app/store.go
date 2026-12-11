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
	ClearSession(sessionID string) (ClearResult, error)
	ActiveContextState(sessionID string) (agent.Checkpoint, []agent.Entry, int64, error)
	SessionCostSummary(sessionID string) (SessionCostSummary, error)
	RewindCheckpoints(sessionID string) ([]RewindCheckpoint, error)
	ResolveRewind(sessionID, scope, runID string) (checkpointID int64, targetRunID string, checkpointSeq int64, manifests []string, err error)
	CompleteRewind(sessionID, targetRunID string, checkpointID int64, target, scope string, throughSeq int64, truncateConversation bool, restored, removed []string) (RewindResult, error)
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
