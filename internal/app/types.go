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

	Session = session.Session

	Run          = run.Run
	RunUsage     = run.RunUsage
	ToolRecord   = run.ToolRecord
	ToolOutput   = run.ToolOutput
	ToolLog      = run.ToolLog
	Approval     = run.Approval
	RunInput     = run.Input
	Partial      = run.Partial
	MCPConfig    = run.MCPConfig
	ToolPolicy   = run.ToolPolicy
	ToolSnapshot = run.ToolSnapshot
	Environment  = run.Environment
	ToolFactory  = run.ToolFactory
	Job          = run.Job
)

var (
	ErrNotFound = model.ErrNotFound
	ErrConflict = run.ErrConflict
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
	Session     Session       `json:"session"`
	Messages    []agent.Entry `json:"messages"`
	Runs        []Run         `json:"runs"`
	Tools       []ToolRecord  `json:"tools"`
	Approvals   []Approval    `json:"approvals,omitempty"`
	Compactions []Compaction  `json:"compactions"`
	After       int64         `json:"after"`
	Partial     Partial       `json:"partial"`
}
