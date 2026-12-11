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
	RewindCheckpoint = run.RewindCheckpoint
	RewindResult     = run.RewindResult
	AgentRoleInfo    = run.AgentRoleInfo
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
	Session        Session            `json:"session"`
	Messages       []agent.Entry      `json:"messages"`
	Runs           []Run              `json:"runs"`
	Tools          []ToolRecord       `json:"tools"`
	Approvals      []Approval         `json:"approvals,omitempty"`
	Compactions    []Compaction       `json:"compactions"`
	ClearedThrough int64              `json:"clearedThrough,omitempty"`
	Checkpoints    []RewindCheckpoint `json:"checkpoints,omitempty"`
	Agents         []SubagentEvent    `json:"agents,omitempty"`
	Todos          []TodoItem         `json:"todos,omitempty"`
	PendingInputs  []RunInput         `json:"pendingInputs,omitempty"`
	After          int64              `json:"after"`
	Partial        Partial            `json:"partial"`
}

type ClearResult struct {
	SessionID      string `json:"sessionId"`
	ClearedThrough int64  `json:"clearedThrough"`
	Event          int64  `json:"event"`
}

type RewindStatus struct {
	Checkpoints []RewindCheckpoint `json:"checkpoints"`
	State       string             `json:"state"`
}

type RewindRequest struct {
	Target     string `json:"target,omitempty"` // "files" | "conversation" | "both"
	Scope      string `json:"scope,omitempty"`  // "run" | "turn"
	RunID      string `json:"runId,omitempty"`
	ThroughSeq int64  `json:"throughSeq,omitempty"`
}

type ContextSegment struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Tokens int    `json:"tokens"`
	Bytes  int    `json:"bytes"`
}

type ContextBreakdown struct {
	Window          int              `json:"window"`
	OutputReserve   int              `json:"outputReserve"`
	Used            int              `json:"used"`
	Free            int              `json:"free"`
	LastInputTokens int              `json:"lastInputTokens,omitempty"`
	Compacted       bool             `json:"compacted,omitempty"`
	ClearedThrough  int64            `json:"clearedThrough,omitempty"`
	Segments        []ContextSegment `json:"segments"`
}

type SessionCostSummary struct {
	Runs             int     `json:"runs"`
	InputTokens      int     `json:"inputTokens"`
	OutputTokens     int     `json:"outputTokens"`
	CacheReadTokens  int     `json:"cacheReadTokens"`
	CacheWriteTokens int     `json:"cacheWriteTokens"`
	CacheHitPct      int     `json:"cacheHitPct"`
	EstimatedCostUSD float64 `json:"estimatedCostUsd"`
	CacheSavedUSD    float64 `json:"cacheSavedUsd"`
}

type CostReport struct {
	Session         *SessionCostSummary `json:"session,omitempty"`
	DailyCostUSD    float64             `json:"dailyCostUsd"`
	MaxRunCostUSD   *float64            `json:"maxRunCostUsd,omitempty"`
	MaxDailyCostUSD *float64            `json:"maxDailyCostUsd,omitempty"`
}

type SideAnswer struct {
	Question string       `json:"question"`
	Answer   string       `json:"answer"`
	Model    string       `json:"model,omitempty"`
	Usage    *agent.Usage `json:"usage,omitempty"`
}

type MemoryEntry struct {
	Kind    string `json:"kind"`  // "memory" | "instruction"
	Scope   string `json:"scope"` // "global" | "project"
	Name    string `json:"name"`
	Path    string `json:"path"`
	Bytes   int64  `json:"bytes"`
	Exists  bool   `json:"exists"`
	Preview string `json:"preview,omitempty"`
}

type MemoryOverview struct {
	Enabled       bool          `json:"enabled"`
	MaxIndexBytes int           `json:"maxIndexBytes"`
	GlobalDir     string        `json:"globalDir,omitempty"`
	ProjectDir    string        `json:"projectDir,omitempty"`
	Entries       []MemoryEntry `json:"entries"`
}

type MemorySaveInput struct {
	Workspace string `json:"workspace,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Scope     string `json:"scope,omitempty"` // "global" | "project"
	File      string `json:"file,omitempty"`
	Content   string `json:"content"`
	Append    bool   `json:"append,omitempty"`
}

type DoctorCheck struct {
	ID         string `json:"id"`
	Category   string `json:"category"`
	Label      string `json:"label"`
	Status     string `json:"status"` // "ok" | "warn" | "error"
	Summary    string `json:"summary"`
	Detail     string `json:"detail,omitempty"`
	FixCommand string `json:"fixCommand,omitempty"`
}

type DoctorReport struct {
	Workspace string        `json:"workspace,omitempty"`
	Trusted   bool          `json:"trusted"`
	Checks    []DoctorCheck `json:"checks"`
}

type TriggerPatch struct {
	Name         *string `json:"name,omitempty"`
	Schedule     *string `json:"schedule,omitempty"`
	PreflightCmd *string `json:"preflightCmd,omitempty"`
	Prompt       *string `json:"prompt,omitempty"`
	Mode         *string `json:"mode,omitempty"`
	Enabled      *bool   `json:"enabled,omitempty"`
}

type ContextStaticInfo struct {
	SystemBytes       int
	InstructionsBytes int
	MemoryBytes       int
	BuiltinToolsBytes int
	MCPToolsBytes     int
	MCPToolCount      int
}

type EnvProbe struct {
	SandboxAvailable bool
	SandboxEngine    string
	RipgrepPath      string
	AvailableLSPs    []string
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
