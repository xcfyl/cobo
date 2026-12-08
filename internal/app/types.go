package app

import (
	"encoding/json"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app/model"
	"cobo.local/agent/internal/app/run"
	"cobo.local/agent/internal/app/session"
)

type (
	InputError   = model.InputError
	Profile      = model.Profile
	Probe        = model.Probe
	ModelFactory = model.Factory
	Credentials  = model.Credentials

	Session           = session.Session
	SessionListFilter = session.ListFilter

	Run              = run.Run
	RunUsage         = run.RunUsage
	ToolRecord       = run.ToolRecord
	ToolOutput       = run.ToolOutput
	ToolLog          = run.ToolLog
	Approval         = run.Approval
	ApprovalAnswer   = run.ApprovalAnswer
	TodoItem         = run.TodoItem
	MessageHit       = run.MessageHit
	UndoCheckpoint   = run.UndoCheckpoint
	UndoResult       = run.UndoResult
	RunInput         = run.Input
	SubagentEvent    = run.SubagentEvent
	Partial          = run.Partial
	MCPConfig        = run.MCPConfig
	MCPOAuth         = run.MCPOAuth
	MCPServer        = run.MCPServer
	MCPServerStatus  = run.MCPServerStatus
	ExtensionCommand = run.ExtensionCommand
	ExtensionInfo    = run.ExtensionInfo
	SkillInfo        = run.SkillInfo
	ExpandedSkill    = run.ExpandedSkill
	LifecycleHooks   = run.LifecycleHooks
	ToolPolicy       = run.ToolPolicy
	ToolSnapshot     = run.ToolSnapshot
	BuildOptions     = run.BuildOptions
	BlobStore        = run.BlobStore
	Environment      = run.Environment
	Job              = run.Job
)

var (
	ErrNotFound         = model.ErrNotFound
	ErrConflict         = run.ErrConflict
	MatchesRule         = run.MatchesRule
	EffectiveMCPServers = run.EffectiveMCPServers
)

type Event struct {
	ID    int64           `json:"id"`
	RunID string          `json:"runId,omitempty"`
	Type  string          `json:"type"`
	Data  json.RawMessage `json:"data"`
}

type Compaction struct {
	Event   int64               `json:"event"`
	RunID   string              `json:"runId"`
	Through int64               `json:"through"`
	Stats   *agent.CompactStats `json:"stats,omitempty"`
}

type Snapshot struct {
	Session     Session          `json:"session"`
	Messages    []agent.Entry    `json:"messages"`
	Runs        []Run            `json:"runs"`
	Tools       []ToolRecord     `json:"tools"`
	Approvals   []Approval       `json:"approvals,omitempty"`
	Compactions []Compaction     `json:"compactions"`
	Undo        []UndoCheckpoint `json:"undo,omitempty"`
	Subagents     []SubagentEvent  `json:"subagents,omitempty"`
	Todos         []TodoItem       `json:"todos,omitempty"`
	PendingInputs []RunInput       `json:"pendingInputs,omitempty"`
	After         int64            `json:"after"`
	Partial     Partial          `json:"partial"`
}

type SubagentSnapshot struct {
	Agent   SubagentEvent `json:"agent"`
	Events  []Event       `json:"events"`
	After   int64         `json:"after"`
	Partial Partial       `json:"partial"`
	Legacy  bool          `json:"legacy,omitempty"`
	Report  string        `json:"report,omitempty"`
	CanSend bool          `json:"canSend,omitempty"`
}
