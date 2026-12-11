package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
	"github.com/xcfyl/cobo/internal/config"
)

var ErrConflict = errors.New("a run is already active in this session")

// RunUsage tracks cumulative token consumption for a run together with the
// most recent turn's context footprint and model context window.
type RunUsage struct {
	agent.Usage
	LastInputTokens     int     `json:"lastInputTokens,omitempty"`
	LastCacheReadTokens int     `json:"lastCacheReadTokens,omitempty"`
	ContextWindow       int     `json:"contextWindow,omitempty"`
	EstimatedCostUSD    float64 `json:"estimatedCostUsd,omitempty"`
	CacheSavedUSD       float64 `json:"cacheSavedUsd,omitempty"`
}

type Run struct {
	ID        string    `json:"id"`
	SessionID string    `json:"sessionId"`
	State     string    `json:"state"`
	Error     string    `json:"error,omitempty"`
	Provider  string    `json:"provider"`
	Model     string    `json:"model"`
	Created   string    `json:"created"`
	Started   string    `json:"started,omitempty"`
	Finished  string    `json:"finished,omitempty"`
	Usage     *RunUsage `json:"usage,omitempty"`
}

type ToolRecord struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	RunID           string              `json:"runId"`
	State           string              `json:"state"`
	EffectiveArgs   json.RawMessage     `json:"effectiveArgs,omitempty"`
	Preview         []agent.OutputChunk `json:"preview,omitempty"`
	OutputTruncated bool                `json:"outputTruncated,omitempty"`
	Execution       *agent.Execution    `json:"execution,omitempty"`
}

type ToolOutput struct {
	CallID    string              `json:"callId"`
	Chunks    []agent.OutputChunk `json:"chunks"`
	Truncated bool                `json:"truncated"`
}

type ToolLog struct {
	Chunks    []agent.OutputChunk `json:"chunks"`
	After     int64               `json:"after"`
	Truncated bool                `json:"truncated"`
}

type Approval struct {
	ID            string          `json:"id"`
	RunID         string          `json:"runId"`
	CallID        string          `json:"callId"`
	Tool          string          `json:"tool"`
	Kind          string          `json:"kind,omitempty"` // ""/"approval" or "question"
	Args          json.RawMessage `json:"args,omitempty"`
	Reason        string          `json:"reason"`
	SuggestedRule string          `json:"suggestedRule,omitempty"`
	Approve       *bool           `json:"approve,omitempty"`
	Scope         string          `json:"scope,omitempty"`
	Rule          string          `json:"rule,omitempty"`
	Note          string          `json:"note,omitempty"`
	Answered      string          `json:"answered,omitempty"`
}

type TodoItem struct {
	ID      string `json:"id,omitempty"`
	Content string `json:"content"`
	Status  string `json:"status"` // pending | in_progress | completed | cancelled
}

type MessageHit struct {
	SessionID    string `json:"sessionId"`
	SessionTitle string `json:"sessionTitle"`
	Workspace    string `json:"workspace"`
	RunID        string `json:"runId"`
	Seq          int64  `json:"seq"`
	Role         string `json:"role"`
	Snippet      string `json:"snippet"`
}

type RewindCheckpoint struct {
	ID      int64  `json:"id"`
	RunID   string `json:"runId"`
	Turn    int    `json:"turn"`
	Seq     int64  `json:"seq"`
	Created string `json:"created"`
}

type RewindResult struct {
	Target          string   `json:"target"` // "files" | "conversation" | "both"
	CheckpointID    int64    `json:"checkpointId,omitempty"`
	RunID           string   `json:"runId,omitempty"`
	Scope           string   `json:"scope,omitempty"`
	ThroughSeq      int64    `json:"throughSeq,omitempty"`
	DeletedMessages int      `json:"deletedMessages,omitempty"`
	RestoredPrompt  string   `json:"restoredPrompt,omitempty"`
	Restored        []string `json:"restored"`
	Removed         []string `json:"removed"`
}

const (
	InputKindFollowup = "followup"
	InputKindSteering = "steering"
)

type Input struct {
	ID          int64              `json:"id"`
	RunID       string             `json:"runId"`
	Submission  string             `json:"submissionId"`
	Text        string             `json:"text"`
	Kind        string             `json:"kind,omitempty"`
	Attachments []agent.Attachment `json:"attachments,omitempty"`
	Seq         int64              `json:"seq,omitempty"`
}

type Partial struct {
	RunID     string `json:"runId,omitempty"`
	Phase     string `json:"phase,omitempty"`
	Attempt   int    `json:"attempt,omitempty"`
	RetryAt   string `json:"retryAt,omitempty"`
	Text      string `json:"text"`
	Reasoning string `json:"reasoning,omitempty"`
	Revision  uint64 `json:"revision"`
}

type MCPConfig struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type MCPOAuth struct {
	AuthorizationURL string   `json:"authorizationUrl,omitempty"`
	TokenURL         string   `json:"tokenUrl,omitempty"`
	RegistrationURL  string   `json:"registrationUrl,omitempty"`
	Resource         string   `json:"resource,omitempty"`
	ClientID         string   `json:"clientId,omitempty"`
	ClientSecret     string   `json:"clientSecret,omitempty"`
	RefreshToken     string   `json:"refreshToken,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	AccessToken      string   `json:"accessToken,omitempty"`
	ExpiresAt        string   `json:"expiresAt,omitempty"`
}

type MCPServer struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"`
	Enabled   *bool             `json:"enabled,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	OAuth     *MCPOAuth         `json:"oauth,omitempty"`
	Source    string            `json:"source,omitempty"`
}

type MCPServerStatus struct {
	Name          string   `json:"name"`
	Transport     string   `json:"transport"`
	Source        string   `json:"source,omitempty"`
	Enabled       bool     `json:"enabled"`
	Healthy       bool     `json:"healthy"`
	Tools         []string `json:"tools,omitempty"`
	ResourceCount int      `json:"resourceCount,omitempty"`
	PromptCount   int      `json:"promptCount,omitempty"`
	Authenticated bool     `json:"authenticated,omitempty"`
	Error         string   `json:"error,omitempty"`
	LatencyMs     int64    `json:"latencyMs,omitempty"`
}

type MCPResource struct {
	Server      string `json:"server"`
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
	Size        int64  `json:"size,omitempty"`
}

type MCPResourceTemplate struct {
	Server      string `json:"server"`
	URITemplate string `json:"uriTemplate"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mimeType,omitempty"`
}

type MCPResourceList struct {
	Resources []MCPResource         `json:"resources"`
	Templates []MCPResourceTemplate `json:"templates,omitempty"`
	Warnings  []string              `json:"warnings,omitempty"`
}

type MCPResourceContent struct {
	Server   string `json:"server"`
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text"`
}

type MCPPromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

type MCPPrompt struct {
	Server      string              `json:"server"`
	Name        string              `json:"name"`
	Title       string              `json:"title,omitempty"`
	Description string              `json:"description,omitempty"`
	Arguments   []MCPPromptArgument `json:"arguments,omitempty"`
}

type MCPPromptList struct {
	Prompts  []MCPPrompt `json:"prompts"`
	Warnings []string    `json:"warnings,omitempty"`
}

type ExpandedMCPPrompt struct {
	Server      string `json:"server"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Text        string `json:"text"`
}

type MCPOAuthStart struct {
	Server      string `json:"server"`
	AuthURL     string `json:"authUrl"`
	RedirectURI string `json:"redirectUri"`
	State       string `json:"state"`
	ExpiresAt   string `json:"expiresAt"`
}

type MCPOAuthStatus struct {
	Server string `json:"server"`
	State  string `json:"state"`
	Status string `json:"status"` // "pending", "completed", "failed", "expired"
	Error  string `json:"error,omitempty"`
}

type ExtensionCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
}

type ExtensionInfo struct {
	Name        string             `json:"name"`
	Version     string             `json:"version,omitempty"`
	Description string             `json:"description,omitempty"`
	Source      string             `json:"source"`
	Enabled     bool               `json:"enabled"`
	Tools       []string           `json:"tools,omitempty"`
	Commands    []ExtensionCommand `json:"commands,omitempty"`
	Hooks       []string           `json:"hooks,omitempty"`
}

type SkillInfo struct {
	Name                   string   `json:"name"`
	Description            string   `json:"description"`
	Source                 string   `json:"source"`
	Context                string   `json:"context,omitempty"`
	Model                  string   `json:"model,omitempty"`
	AllowedTools           []string `json:"allowedTools,omitempty"`
	ArgumentHint           string   `json:"argumentHint,omitempty"`
	UserInvocable          bool     `json:"userInvocable"`
	DisableModelInvocation bool     `json:"disableModelInvocation,omitempty"`
}

type ExpandedSkill struct {
	Name         string   `json:"name"`
	Prompt       string   `json:"prompt"`
	Context      string   `json:"context,omitempty"`
	Model        string   `json:"model,omitempty"`
	AllowedTools []string `json:"allowedTools,omitempty"`
}

// SkillSpec describes the runtime-enforced metadata of a discovered skill.
type SkillSpec struct {
	Name               string
	Context            string // "" or "fork"
	Model              string
	AllowedTools       []string
	UserInvocable      bool
	HasSupportingFiles bool
}

// SkillGrant persists an activated inline skill's runtime constraints on a run's
// ToolSnapshot so allowed-tools narrowing and model overrides survive approval
// pauses, compaction, and daemon restarts.
type SkillGrant struct {
	Name               string   `json:"name"`
	AllowedTools       []string `json:"allowedTools,omitempty"`
	Model              string   `json:"model,omitempty"`
	HasSupportingFiles bool     `json:"hasSupportingFiles,omitempty"`
}

// SkillActivation captures a single read_skill or /skill:<name> invocation.
type SkillActivation struct {
	CallID    string
	Spec      SkillSpec
	Body      string
	Arguments string
}

// SkillController enforces context:fork isolation, model overrides, and monotonic
// allowed-tools narrowing for skills loaded during a run.
type SkillController interface {
	RunFork(ctx context.Context, act SkillActivation) (agent.Result, error)
	ActivateInline(act SkillActivation) (resolvedModel string, err error)
	IsActive(name string) bool
}

// SkillCatalog exposes trusted run-scoped skill inspection, expansion, and controller binding.
type SkillCatalog interface {
	Lookup(name string) (SkillSpec, bool)
	Expand(name, args string) (string, SkillSpec, error)
	Bind(ctrl SkillController)
}

// LifecycleHooks are optional per-run hooks contributed by loaded extensions.
type LifecycleHooks interface {
	BeforeToolCall(ctx context.Context, sessionID, runID string, ch agent.Check) (agent.Decision, error)
	AfterToolCall(ctx context.Context, sessionID, runID string, c agent.Call, res agent.Result) string
	OnCompaction(ctx context.Context, sessionID, runID string, cp agent.Checkpoint, stats agent.CompactStats)
	OnRunFinish(ctx context.Context, sessionID, runID, state, detail string)
	Stop(ctx context.Context, sessionID, runID string, turns int, replyText string) string
	UserPromptSubmit(ctx context.Context, sessionID, runID, prompt string)
	SessionStart(ctx context.Context, sessionID, runID string)
	ContextTransform(ctx context.Context, sessionID, runID, instructions string, messages []agent.Message) (string, []agent.Message)
}

func EffectiveMCPServers(legacy MCPConfig, list []MCPServer) []MCPServer {
	if len(list) > 0 {
		out := make([]MCPServer, len(list))
		copy(out, list)
		return out
	}
	if strings.TrimSpace(legacy.Command) != "" {
		return []MCPServer{{
			Name:      legacy.Name,
			Transport: "stdio",
			Command:   legacy.Command,
			Args:      legacy.Args,
		}}
	}
	return nil
}

// ToolPolicy controls which tools are hidden from the model, which require
// user approval before running, permanent allow rules, and optional sandbox
// network access.
type ToolPolicy struct {
	Disabled        []string `json:"disabled,omitempty"`
	Deny            []string `json:"deny,omitempty"`
	RequireApproval []string `json:"requireApproval,omitempty"`
	Allow           []string `json:"allow,omitempty"`
	AllowNetwork    bool     `json:"allowNetwork,omitempty"`
}

// ToolSnapshot captures the exact tool definitions, MCP config, policy, and
// execution mode bound to a run on its first execution so resumes preserve them.
type ToolSnapshot struct {
	Digests      map[string]string `json:"digests"`
	MCP          MCPConfig         `json:"mcp,omitempty"`
	MCPServers   []MCPServer       `json:"mcpServers,omitempty"`
	Policy       ToolPolicy        `json:"policy,omitempty"`
	Mode         string            `json:"mode,omitempty"`
	StartSeq     int64             `json:"startSeq,omitempty"`
	ActiveSkills []SkillGrant      `json:"activeSkills,omitempty"`
}

type BuildOptions struct {
	RunID               string
	MCP                 MCPConfig
	MCPServers          []MCPServer
	Disabled            []string
	Mode                string
	ModeFunc            func() string `json:"-"` // optional live session-mode resolver for mid-run mode changes
	AllowNetwork        bool
	Protocol            string
	ModelName           string
	ToolStyle           string // "edit", "patch", "all", or "" (resolved from Protocol/ModelName)
	Profiles            []string
	TrustProject        bool
	HasProjectConfig    bool
	IgnoredUntrusted    []string
	WritablePaths       []string
	ExtraReadDirs       []string
	SpillDir            string
	WebSearch           *config.WebSearchConfig
	WebFetch            *config.WebFetchConfig
	MemoryEnabled       bool
	MemoryMaxIndexBytes int
	IncludeUserSkills   bool
	RequireReadBefore   bool
	PreReadPaths        []string
	DeferBuiltinTools   bool
	LSP                 *config.LSPConfig
}

type BlobStore interface {
	PutBlob(hash string, data []byte) error
	GetBlob(hash string) ([]byte, error)
}

// Environment is the per-run execution context prepared by ToolFactory.
type Environment struct {
	Tools            *agent.Toolset
	Skills           SkillCatalog
	Instructions     string
	ToolInstructions func([]agent.Spec) string
	Hooks            LifecycleHooks
	Cleanup          func()
}

type ToolFactory interface {
	Build(ctx context.Context, workspace string, opts BuildOptions) (Environment, error)
	UndoSnapshots(ctx context.Context, workspace string) (UndoSnapshots, error)
	CreateWorktree(ctx context.Context, repoDir, label string) (worktreePath, repoRoot, branch string, err error)
	Diff(ctx context.Context, workspace string) (string, error)
}

type UndoSnapshots interface {
	Capture(context.Context) (string, error)
	Checkpoint(before, after string) (string, error)
}

type Job struct {
	Run
	Workspace  string
	Mode       string
	Effort     string
	Goal       string
	GoalVerify string
	Profile    model.Profile
	Tools      *ToolSnapshot
	Subagent   *SubagentJob
}

type Store interface {
	runLifecycleStore
	workspaceCheckpointStore
	runAccountingStore
	sessionToolStore
}

type JournalStore interface {
	callJournalStore
	subagentStore
}

type runLifecycleStore interface {
	Submit(session, submission string, input string, attachments []agent.Attachment, profile model.Profile) (Run, error)
	AddInput(runID, submission, text, kind string, attachments []agent.Attachment) (Input, error)
	WithdrawInput(runID string, inputID int64) (Input, error)
	Run(string) (Run, error)
	Claim(excludeWorkspaces []string) (Job, error)
	SaveTools(runID string, snapshot ToolSnapshot) error
	SaveActiveSkills(runID string, skills []SkillGrant) error
	AnswerApproval(id string, ans ApprovalAnswer) (approval Approval, sessionID string, changed bool, err error)
	Finish(Run, string, string) error
	CancelQueuedOrWaiting(string) (bool, error)
	LoadState(runID, sessionID string) (agent.State, error)
}

type workspaceCheckpointStore interface {
	BlobStore
	BeginUndoCheckpoint(r Run, turn int, seq int64) (int64, error)
	FinishUndoCheckpoint(id int64, manifest string) error
}

type runAccountingStore interface {
	TokenRatio(sessionID string) (float64, error)
	SaveTokenRatio(sessionID string, ratio float64) error
	AddRunUsage(r Run, delta agent.Usage) error
	RunCostUSD(runID string) (float64, error)
	DailyCostUSD(dayStartUTC string) (float64, error)
}

type sessionToolStore interface {
	Todos(sessionID string) ([]TodoItem, error)
	SaveTodos(r Run, items []TodoItem) error
	SearchMessages(query, workspace string, limit int) ([]MessageHit, error)
}

type callJournalStore interface {
	TakeInputs(Run) ([]agent.Entry, error)
	HasSteering(Run) (bool, error)
	Reply(Run, agent.Message) (int64, error)
	Begin(Run, agent.Call) error
	Output(Run, ToolOutput) error
	FinishCall(Run, agent.Call, agent.Result) (int64, error)
	Await(Run, agent.Call, agent.ApprovalRequest) (string, error)
	Compact(Run, agent.Checkpoint, agent.CompactStats) error
}

type subagentStore interface {
	StartSubagent(Run, SubagentEvent, agent.Entry, SubagentConfig) error
	SubagentEvent(Run, SubagentEvent) error
	EndSubagent(Run, SubagentEvent) error
	RecordSubagentEvent(r Run, id, kind string, data any) error
	FinishSubagentCall(r Run, id string, entry agent.Entry, tool ToolRecord) error
	QueueSubagentInput(session, id, submission, text, kind string) error
	TakeSubagentInputs(r Run, id string, seq int64) ([]agent.Entry, error)
	HasSubagentSteering(id string) (bool, error)
	ClaimSubagent(excludeWorkspaces []string) (Job, error)
	ClaimSubagentByID(session, id string) (Job, error)
	LoadSubagentState(session, id string) (agent.State, error)
	SubagentStatus(session, id string) (SubagentEvent, error)
	SaveSubagentCheckpoint(r Run, id string, cp agent.Checkpoint, stats agent.CompactStats) error
}

type ModelOpener interface {
	Open(model.Profile) (agent.Model, error)
	ResolveProfile(string) (model.Profile, error)
	Profiles() ([]model.Profile, string, error)
}

type WorkspaceConfig struct {
	HomeDir          string
	Resolved         config.Resolved
	Trusted          bool
	HasProjectConfig bool
}

type WorkspaceConfigProvider func(workspace string) WorkspaceConfig
type SessionModeProvider func(sessionID string) string
type SessionEffortProvider func(sessionID string) string
type SessionGoalProvider func(sessionID string) (goal, verifyCmd string)

type OptionsProvider func() ([]MCPServer, ToolPolicy, error)
type AllowPersister func(rule string) error

type activeRun struct {
	sessionID string
	workspace string
	cancel    context.CancelCauseFunc
}

type Service struct {
	runs         runLifecycleStore
	records      callJournalStore
	subagents    subagentStore
	checkpoints  workspaceCheckpointStore
	accounting   runAccountingStore
	sessionTools sessionToolStore
	models       ModelOpener
	tools        ToolFactory
	options      OptionsProvider
	persistAllow AllowPersister
	wsConfig       WorkspaceConfigProvider
	modeProvider   SessionModeProvider
	effortProvider SessionEffortProvider
	goalProvider   SessionGoalProvider
	wake           chan struct{}

	gate           sync.Mutex
	maxWorkers     int
	active         map[string]activeRun
	busyWorkspaces map[string]string
	reservations   map[string]struct{}
	before         agent.BeforeToolCall
	sessionAllow   map[string][]string
	sessionModes   map[string]string
	sessionEfforts map[string]string
	sessionGoals   map[string][2]string

	progress       sync.Mutex
	partials       map[string]*streamProgress
	progressEvents interface{ NotifyEvents(string) }
}

func New(runs Store, records JournalStore, models ModelOpener, tools ToolFactory, options OptionsProvider, persistAllow AllowPersister) *Service {
	progressEvents, _ := records.(interface{ NotifyEvents(string) })
	return &Service{
		runs:           runs,
		records:        records,
		subagents:      records,
		checkpoints:    runs,
		accounting:     runs,
		sessionTools:   runs,
		models:         models,
		tools:          tools,
		options:        options,
		persistAllow:   persistAllow,
		wake:           make(chan struct{}, 1),
		maxWorkers:     4,
		active:         make(map[string]activeRun),
		busyWorkspaces: make(map[string]string),
		reservations:   make(map[string]struct{}),
		sessionAllow:   make(map[string][]string),
		sessionModes:   make(map[string]string),
		sessionEfforts: make(map[string]string),
		sessionGoals:   make(map[string][2]string),
		partials:       make(map[string]*streamProgress),
		progressEvents: progressEvents,
	}
}

// ActiveCount returns the number of runs currently executing in-flight.
func (s *Service) ActiveCount() int {
	s.gate.Lock()
	defer s.gate.Unlock()
	return len(s.active)
}

func (s *Service) SetBeforeToolCall(hook agent.BeforeToolCall) {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.before = hook
}

func (s *Service) SetWorkspaceConfigProvider(fn WorkspaceConfigProvider) {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.wsConfig = fn
}

func (s *Service) SetSessionPermissionProvider(fn SessionModeProvider) {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.modeProvider = fn
}

func (s *Service) SetSessionEffortProvider(fn SessionEffortProvider) {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.effortProvider = fn
}

func (s *Service) SetSessionGoalProvider(fn SessionGoalProvider) {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.goalProvider = fn
}

// NotifySessionPermission updates the live in-memory mode cache so active runs,
// resumed runs, and newly spawned subagents pick up /permission switches immediately.
func (s *Service) NotifySessionPermission(sessionID, mode string) {
	sessionID = strings.TrimSpace(sessionID)
	mode = strings.TrimSpace(mode)
	if sessionID == "" || mode == "" {
		return
	}
	s.gate.Lock()
	if s.sessionModes == nil {
		s.sessionModes = make(map[string]string)
	}
	s.sessionModes[sessionID] = mode
	s.gate.Unlock()
}

// NotifySessionEffort updates the live per-session reasoningEffort cache.
func (s *Service) NotifySessionEffort(sessionID, effort string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	s.gate.Lock()
	if s.sessionEfforts == nil {
		s.sessionEfforts = make(map[string]string)
	}
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "" {
		delete(s.sessionEfforts, sessionID)
	} else {
		s.sessionEfforts[sessionID] = effort
	}
	s.gate.Unlock()
}

// NotifySessionGoal updates the live per-session goal cache.
func (s *Service) NotifySessionGoal(sessionID, goal, verifyCmd string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	s.gate.Lock()
	if s.sessionGoals == nil {
		s.sessionGoals = make(map[string][2]string)
	}
	goal = strings.TrimSpace(goal)
	verifyCmd = strings.TrimSpace(verifyCmd)
	if goal == "" {
		delete(s.sessionGoals, sessionID)
	} else {
		s.sessionGoals[sessionID] = [2]string{goal, verifyCmd}
	}
	s.gate.Unlock()
}

// SessionMode returns the latest live execution mode for sessionID, falling
// back to fallback when unavailable.
func (s *Service) SessionMode(sessionID, fallback string) string {
	s.gate.Lock()
	cached := s.sessionModes[sessionID]
	provider := s.modeProvider
	s.gate.Unlock()
	if cached != "" {
		return cached
	}
	if provider != nil && sessionID != "" {
		if live := strings.TrimSpace(provider(sessionID)); live != "" {
			return live
		}
	}
	return fallback
}

// SessionEffort returns the latest per-session reasoning effort override.
func (s *Service) SessionEffort(sessionID, fallback string) string {
	s.gate.Lock()
	cached, ok := s.sessionEfforts[sessionID]
	provider := s.effortProvider
	s.gate.Unlock()
	if ok {
		return cached
	}
	if provider != nil && sessionID != "" {
		if live := strings.TrimSpace(provider(sessionID)); live != "" {
			return live
		}
	}
	return strings.TrimSpace(fallback)
}

// SessionGoal returns the active persistent goal and optional verification command for sessionID.
func (s *Service) SessionGoal(sessionID, fallbackGoal, fallbackVerify string) (string, string) {
	s.gate.Lock()
	cached, ok := s.sessionGoals[sessionID]
	provider := s.goalProvider
	s.gate.Unlock()
	if ok {
		return cached[0], cached[1]
	}
	if provider != nil && sessionID != "" {
		g, v := provider(sessionID)
		if strings.TrimSpace(g) != "" {
			return strings.TrimSpace(g), strings.TrimSpace(v)
		}
	}
	return strings.TrimSpace(fallbackGoal), strings.TrimSpace(fallbackVerify)
}

func (s *Service) workspaceConfig(workspace string) WorkspaceConfig {
	s.gate.Lock()
	fn := s.wsConfig
	s.gate.Unlock()
	if fn == nil {
		return WorkspaceConfig{Resolved: config.Resolved{Effective: config.Defaults()}, Trusted: false}
	}
	return fn(workspace)
}

func (s *Service) budgetChecker(runID string, eff config.Config, pendingCost func() float64) agent.BudgetChecker {
	var maxRun, maxDaily float64
	if eff.MaxRunCostUSD != nil && *eff.MaxRunCostUSD > 0 {
		maxRun = *eff.MaxRunCostUSD
	}
	if eff.MaxDailyCostUSD != nil && *eff.MaxDailyCostUSD > 0 {
		maxDaily = *eff.MaxDailyCostUSD
	}
	if maxRun <= 0 && maxDaily <= 0 {
		return nil
	}
	return func(context.Context) error {
		extra := 0.0
		if pendingCost != nil {
			extra = pendingCost()
		}
		if maxRun > 0 {
			spent, err := s.accounting.RunCostUSD(runID)
			if err != nil {
				return err
			}
			if spent+extra >= maxRun {
				return fmt.Errorf("%w: run estimated cost $%.4f reached maxRunCostUSD limit $%.4f", agent.ErrCostLimit, spent+extra, maxRun)
			}
		}
		if maxDaily > 0 {
			dayStart := time.Now().UTC().Format("2006-01-02") + " 00:00:00"
			spent, err := s.accounting.DailyCostUSD(dayStart)
			if err != nil {
				return err
			}
			if spent+extra >= maxDaily {
				return fmt.Errorf("%w: daily estimated cost $%.4f reached maxDailyCostUSD limit $%.4f (UTC day)", agent.ErrCostLimit, spent+extra, maxDaily)
			}
		}
		return nil
	}
}

func (s *Service) isAllowed(sessionID string, snapshotPolicy ToolPolicy, ch agent.Check) bool {
	if matchesAllow(snapshotPolicy.Allow, ch) {
		return true
	}
	s.gate.Lock()
	sessionRules := append([]string(nil), s.sessionAllow[sessionID]...)
	s.gate.Unlock()
	if matchesAllow(sessionRules, ch) {
		return true
	}
	if s.options != nil {
		if _, live, err := s.options(); err == nil && matchesAllow(live.Allow, ch) {
			return true
		}
	}
	return false
}

func (s *Service) addSessionAllow(sessionID, rule string) {
	rule = strings.TrimSpace(rule)
	if sessionID == "" || rule == "" {
		return
	}
	s.gate.Lock()
	defer s.gate.Unlock()
	for _, existing := range s.sessionAllow[sessionID] {
		if existing == rule {
			return
		}
	}
	s.sessionAllow[sessionID] = append(s.sessionAllow[sessionID], rule)
}

func (s *Service) Submit(workspace, sessionID, submission, input string, attachments []agent.Attachment, p model.Profile) (Run, error) {
	input = strings.TrimSpace(input)
	if (input == "" && len(attachments) == 0) || len(input) > 100000 || submission == "" || len(submission) > 128 {
		return Run{}, model.InputError("provide a non-empty task and submission ID")
	}
	key := canonicalWorkspace(workspace)
	s.gate.Lock()
	if _, reserved := s.reservations[key]; reserved {
		s.gate.Unlock()
		return Run{}, ErrConflict
	}
	r, err := s.runs.Submit(sessionID, submission, input, attachments, p)
	s.gate.Unlock()
	if err == nil {
		s.wakeWorker()
	}
	return r, err
}

func (s *Service) AddInput(runID, submission, input, kind string, attachments []agent.Attachment) (Input, error) {
	input = strings.TrimSpace(input)
	if (input == "" && len(attachments) == 0) || len(input) > 100000 || submission == "" || len(submission) > 128 {
		return Input{}, model.InputError("provide a non-empty follow-up instruction and submission ID")
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	if kind == "" {
		kind = InputKindFollowup
	}
	if kind != InputKindFollowup && kind != InputKindSteering {
		return Input{}, model.InputError("select a supported input kind (followup or steering)")
	}
	return s.runs.AddInput(runID, submission, input, kind, attachments)
}

func (s *Service) WithdrawInput(runID string, inputID int64) (Input, error) {
	if strings.TrimSpace(runID) == "" || inputID <= 0 {
		return Input{}, model.InputError("provide a valid run ID and queued input ID")
	}
	return s.runs.WithdrawInput(runID, inputID)
}

func (s *Service) Run(id string) (Run, error) {
	return s.runs.Run(id)
}

func (s *Service) DailyCostUSD(dayStartUTC string) (float64, error) {
	return s.accounting.DailyCostUSD(dayStartUTC)
}

func (s *Service) AnswerApproval(id string, ans ApprovalAnswer) (Approval, error) {
	norm, err := NormalizeApprovalAnswer(ans)
	if err != nil {
		return Approval{}, err
	}
	approval, sessionID, changed, err := s.runs.AnswerApproval(id, norm)
	if err != nil {
		return Approval{}, err
	}
	if changed {
		switch approval.Scope {
		case ScopeAllowSession:
			s.addSessionAllow(sessionID, approval.Rule)
		case ScopeAllowAlways:
			if s.persistAllow != nil && approval.Rule != "" {
				if err := s.persistAllow(approval.Rule); err != nil {
					slog.Error("persist allow rule", "rule", approval.Rule, "error", err)
				}
			}
		}
	}
	s.wakeWorker()
	return approval, nil
}

func (s *Service) Cancel(id string) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	if act, ok := s.active[id]; ok {
		act.cancel(context.Canceled)
		return nil
	}
	_, err := s.runs.CancelQueuedOrWaiting(id)
	return err
}

func containsGitSegment(path string) bool {
	if path == "" {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(path)), "/") {
		if part == ".git" {
			return true
		}
	}
	return false
}

func defaultBeforeToolCall(_ context.Context, ch agent.Check) (agent.Decision, error) {
	switch ch.Call.Name {
	case "edit_file", "write_file":
		var args struct{ Path string }
		if err := json.Unmarshal(ch.Call.Args, &args); err == nil && containsGitSegment(args.Path) {
			return agent.Decision{Verdict: agent.Deny, Reason: "Editing Git metadata (.git) is not permitted."}, nil
		}
	case "apply_patch":
		paths, _ := extractApplyPatchPaths(ch.Call.Args, true)
		for _, p := range paths {
			if containsGitSegment(p) {
				return agent.Decision{Verdict: agent.Deny, Reason: "Editing Git metadata (.git) is not permitted."}, nil
			}
		}
	}
	return agent.Decision{Verdict: agent.Allow}, nil
}

// Providers require every past tool call to have a paired result. Calls from
// an earlier interrupted run that were never settled receive a synthetic
// result for model context only. Open calls belonging to the current run are
// left for Loop.Run to settle.
