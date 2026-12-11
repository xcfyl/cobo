package app

import (
	"encoding/json"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
	"github.com/xcfyl/cobo/internal/app/run"
	"github.com/xcfyl/cobo/internal/app/session"
)

type (
	InputError     = model.InputError
	ProviderCompat = model.ProviderCompat
	Profile        = model.Profile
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
	MCPServerStatus     = run.MCPServerStatus
	MCPResource         = run.MCPResource
	MCPResourceTemplate = run.MCPResourceTemplate
	MCPResourceList     = run.MCPResourceList
	MCPResourceContent  = run.MCPResourceContent
	MCPPromptArgument   = run.MCPPromptArgument
	MCPPrompt           = run.MCPPrompt
	MCPPromptList       = run.MCPPromptList
	ExpandedMCPPrompt   = run.ExpandedMCPPrompt
	MCPOAuthStart       = run.MCPOAuthStart
	MCPOAuthStatus      = run.MCPOAuthStatus
	ExtensionCommand = run.ExtensionCommand
	ExtensionInfo    = run.ExtensionInfo
	SkillInfo        = run.SkillInfo
	ExpandedSkill    = run.ExpandedSkill
	SkillSpec        = run.SkillSpec
	SkillGrant       = run.SkillGrant
	SkillActivation  = run.SkillActivation
	SkillController  = run.SkillController
	SkillCatalog     = run.SkillCatalog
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
	Session       Session          `json:"session"`
	Messages      []agent.Entry    `json:"messages"`
	Runs          []Run            `json:"runs"`
	Tools         []ToolRecord     `json:"tools"`
	Approvals     []Approval       `json:"approvals,omitempty"`
	Compactions   []Compaction     `json:"compactions"`
	Undo          []UndoCheckpoint `json:"undo,omitempty"`
	Subagents     []SubagentEvent  `json:"subagents,omitempty"`
	Todos         []TodoItem       `json:"todos,omitempty"`
	PendingInputs []RunInput       `json:"pendingInputs,omitempty"`
	After         int64            `json:"after"`
	Partial       Partial          `json:"partial"`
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

// ReloadResult summarizes the runtime resources refreshed by POST /v1/reload.
type ReloadResult struct {
	Workspace        string   `json:"workspace,omitempty"`
	Trusted          bool     `json:"trusted"`
	Workers          int      `json:"workers"`
	Skills           int      `json:"skills"`
	Extensions       int      `json:"extensions"`
	CustomAgents     int      `json:"customAgents"`
	MCPServers       int      `json:"mcpServers"`
	Triggers         int      `json:"triggers"`
	IgnoredUntrusted []string `json:"ignoredUntrusted,omitempty"`
	Warnings         []string `json:"warnings,omitempty"`
}

// Trigger defines a scheduled automation with an optional zero-token local
// preflight command. When PreflightCmd is set and exits non-zero or produces
// empty trimmed stdout, the tick is skipped with zero LLM tokens spent.
type Trigger struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Workspace    string `json:"workspace"`
	SessionID    string `json:"sessionId,omitempty"`
	ProfileID    string `json:"profileId,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Schedule     string `json:"schedule"`
	PreflightCmd string `json:"preflightCmd,omitempty"`
	Prompt       string `json:"prompt"`
	Enabled      bool   `json:"enabled"`
	LastChecked  string `json:"lastChecked,omitempty"`
	LastFired    string `json:"lastFired,omitempty"`
	LastStatus   string `json:"lastStatus,omitempty"` // "skipped" | "fired" | "error" | "budget_blocked"
	LastError    string `json:"lastError,omitempty"`
	LastRunID    string `json:"lastRunId,omitempty"`
	NextRun      string `json:"nextRun,omitempty"`
	SkipCount    int64  `json:"skipCount"`
	FireCount    int64  `json:"fireCount"`
	Created      string `json:"created,omitempty"`
}

// TriggerInput specifies fields for creating a scheduled trigger.
type TriggerInput struct {
	Name         string `json:"name"`
	Workspace    string `json:"workspace"`
	SessionID    string `json:"sessionId,omitempty"`
	ProfileID    string `json:"profileId,omitempty"`
	Mode         string `json:"mode,omitempty"`
	Schedule     string `json:"schedule"`
	PreflightCmd string `json:"preflightCmd,omitempty"`
	Prompt       string `json:"prompt"`
	Enabled      *bool  `json:"enabled,omitempty"`
}

// TriggerRunResult reports the outcome of one trigger evaluation cycle.
type TriggerRunResult struct {
	Trigger   Trigger `json:"trigger"`
	Status    string  `json:"status"` // "skipped" | "fired" | "error" | "budget_blocked"
	Output    string  `json:"output,omitempty"`
	SessionID string  `json:"sessionId,omitempty"`
	RunID     string  `json:"runId,omitempty"`
	Error     string  `json:"error,omitempty"`
}

func ClassifyShellCommand(cmd string) agent.StepInfo { return run.ClassifyShellCommand(cmd) }
func ClassifyStep(call agent.Call, res agent.Result) agent.StepInfo {
	return run.ClassifyStep(call, res)
}
func UpdateWorkLedger(prev *agent.WorkLedger, compacted []agent.Entry) *agent.WorkLedger {
	return run.UpdateWorkLedger(prev, compacted)
}
