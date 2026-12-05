package run

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app/model"
)

var ErrConflict = errors.New("a run is already active in this session")

// RunUsage tracks cumulative token consumption for a run together with the
// most recent turn's context footprint and model context window.
type RunUsage struct {
	agent.Usage
	LastInputTokens     int `json:"lastInputTokens,omitempty"`
	LastCacheReadTokens int `json:"lastCacheReadTokens,omitempty"`
	ContextWindow       int `json:"contextWindow,omitempty"`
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
	Args          json.RawMessage `json:"args,omitempty"`
	Reason        string          `json:"reason"`
	SuggestedRule string          `json:"suggestedRule,omitempty"`
	Approve       *bool           `json:"approve,omitempty"`
	Scope         string          `json:"scope,omitempty"`
	Rule          string          `json:"rule,omitempty"`
	Note          string          `json:"note,omitempty"`
	Answered      string          `json:"answered,omitempty"`
}

type UndoCheckpoint struct {
	ID      int64  `json:"id"`
	RunID   string `json:"runId"`
	Turn    int    `json:"turn"`
	Seq     int64  `json:"seq"`
	Created string `json:"created"`
}

type UndoResult struct {
	CheckpointID int64    `json:"checkpointId"`
	RunID        string   `json:"runId"`
	Scope        string   `json:"scope"`
	Restored     []string `json:"restored"`
	Removed      []string `json:"removed"`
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
	TokenURL     string   `json:"tokenUrl"`
	ClientID     string   `json:"clientId"`
	ClientSecret string   `json:"clientSecret,omitempty"`
	RefreshToken string   `json:"refreshToken,omitempty"`
	Scopes       []string `json:"scopes,omitempty"`
	AccessToken  string   `json:"accessToken,omitempty"`
	ExpiresAt    string   `json:"expiresAt,omitempty"`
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
	Name      string   `json:"name"`
	Transport string   `json:"transport"`
	Source    string   `json:"source,omitempty"`
	Enabled   bool     `json:"enabled"`
	Healthy   bool     `json:"healthy"`
	Tools     []string `json:"tools,omitempty"`
	Error     string   `json:"error,omitempty"`
	LatencyMs int64    `json:"latencyMs,omitempty"`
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

// LifecycleHooks are optional per-run hooks contributed by loaded extensions.
type LifecycleHooks interface {
	BeforeToolCall(ctx context.Context, sessionID, runID string, ch agent.Check) (agent.Decision, error)
	AfterToolCall(ctx context.Context, sessionID, runID string, c agent.Call, res agent.Result)
	OnCompaction(ctx context.Context, sessionID, runID string, cp agent.Checkpoint, stats agent.CompactStats)
	OnRunFinish(ctx context.Context, sessionID, runID, state, detail string)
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
	RequireApproval []string `json:"requireApproval,omitempty"`
	Allow           []string `json:"allow,omitempty"`
	AllowNetwork    bool     `json:"allowNetwork,omitempty"`
}

// ToolSnapshot captures the exact tool definitions, MCP config, policy, and
// execution mode bound to a run on its first execution so resumes preserve them.
type ToolSnapshot struct {
	Digests    map[string]string `json:"digests"`
	MCP        MCPConfig         `json:"mcp,omitempty"`
	MCPServers []MCPServer       `json:"mcpServers,omitempty"`
	Policy     ToolPolicy        `json:"policy,omitempty"`
	Mode       string            `json:"mode,omitempty"`
}

type BuildOptions struct {
	MCP          MCPConfig
	MCPServers   []MCPServer
	Disabled     []string
	Mode         string
	AllowNetwork bool
}

type BlobStore interface {
	PutBlob(hash string, data []byte) error
	GetBlob(hash string) ([]byte, error)
}

// Environment is the per-run execution context prepared by ToolFactory.
type Environment struct {
	Tools        *agent.Toolset
	Instructions string
	Hooks        LifecycleHooks
	Cleanup      func()
}

type ToolFactory interface {
	Build(ctx context.Context, workspace string, opts BuildOptions) (Environment, error)
	Diff(ctx context.Context, workspace string) (string, error)
	ListFiles(ctx context.Context, workspace, query string, limit int) ([]string, error)
	CaptureSnapshot(workspace, prevManifest string, blobs BlobStore) (string, error)
	RestoreSnapshot(workspace, manifest string, blobs BlobStore) (restored []string, removed []string, err error)
	CreateWorktree(ctx context.Context, repoDir, label string) (worktreePath, repoRoot, branch string, err error)
	MergeWorktree(ctx context.Context, repoRoot, worktreePath, branch string) (string, error)
	RemoveWorktree(ctx context.Context, repoRoot, worktreePath, branch string) error
	MCPHealth(ctx context.Context, workspace string, global []MCPServer) ([]MCPServerStatus, error)
	ListMCPServers(workspace string, global []MCPServer) ([]MCPServer, error)
	ListExtensions(workspace string) ([]ExtensionInfo, error)
}

type Job struct {
	Run
	Workspace string
	Mode      string
	Profile   model.Profile
	Tools     *ToolSnapshot
}

type Store interface {
	BlobStore
	Submit(session, submission string, input string, attachments []agent.Attachment, profile model.Profile) (Run, error)
	AddInput(runID, submission, text, kind string, attachments []agent.Attachment) (Input, error)
	Run(string) (Run, error)
	Claim(excludeWorkspaces []string) (Job, error)
	SaveTools(runID string, snapshot ToolSnapshot) error
	Pause(Run, string) error
	AnswerApproval(id string, ans ApprovalAnswer) (approval Approval, sessionID string, changed bool, err error)
	Finish(Run, string, string) error
	CancelQueuedOrWaiting(string) (bool, error)
	Recover() error
	LoadState(runID, sessionID string) (agent.State, error)
	LatestUndoManifest(sessionID string) (string, error)
	SaveUndoCheckpoint(r Run, turn int, seq int64, manifest string) error
}

type JournalStore interface {
	TakeInputs(Run) ([]agent.Entry, error)
	HasSteering(Run) (bool, error)
	Reply(Run, agent.Message) (int64, error)
	Begin(Run, agent.Call) error
	Output(Run, ToolOutput) error
	FinishCall(Run, agent.Call, agent.Result) (int64, error)
	Await(Run, agent.Call, agent.ApprovalRequest) (string, error)
	Compact(Run, agent.Checkpoint, agent.CompactStats) error
	SubagentEvent(Run, SubagentEvent) error
}

type ModelOpener interface {
	Open(model.Profile) (agent.Model, error)
	ResolveProfile(string) (model.Profile, error)
}

type OptionsProvider func() ([]MCPServer, ToolPolicy, error)
type AllowPersister func(rule string) error

type activeRun struct {
	sessionID string
	workspace string
	cancel    context.CancelCauseFunc
}

type Service struct {
	runs         Store
	records      JournalStore
	models       ModelOpener
	tools        ToolFactory
	options      OptionsProvider
	persistAllow AllowPersister
	wake         chan struct{}

	gate           sync.Mutex
	maxWorkers     int
	active         map[string]activeRun
	busyWorkspaces map[string]string
	before         agent.BeforeToolCall
	sessionAllow   map[string][]string

	progress sync.RWMutex
	partials map[string]Partial
}

func New(runs Store, records JournalStore, models ModelOpener, tools ToolFactory, options OptionsProvider, persistAllow AllowPersister) *Service {
	return &Service{
		runs:           runs,
		records:        records,
		models:         models,
		tools:          tools,
		options:        options,
		persistAllow:   persistAllow,
		wake:           make(chan struct{}, 1),
		maxWorkers:     4,
		active:         make(map[string]activeRun),
		busyWorkspaces: make(map[string]string),
		sessionAllow:   make(map[string][]string),
		partials:       make(map[string]Partial),
	}
}

func (s *Service) SetMaxWorkers(n int) {
	if n < 1 {
		n = 1
	}
	if n > 32 {
		n = 32
	}
	s.gate.Lock()
	s.maxWorkers = n
	s.gate.Unlock()
	s.wakeWorker()
}

func (s *Service) wakeWorker() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) SetBeforeToolCall(hook agent.BeforeToolCall) {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.before = hook
}

func (s *Service) beforeHook(sessionID, runID, mode string, policy ToolPolicy, hooks LifecycleHooks) agent.BeforeToolCall {
	s.gate.Lock()
	custom := s.before
	s.gate.Unlock()
	return func(ctx context.Context, ch agent.Check) (agent.Decision, error) {
		decision, err := defaultBeforeToolCall(ctx, ch)
		if err != nil || decision.Verdict != agent.Allow {
			return decision, err
		}
		if mode == "read-only" && ch.Spec.Effect == agent.Writes {
			return agent.Decision{
				Verdict: agent.Deny,
				Reason:  "Session is in read-only (Plan) mode. Switch to workspace-write or full-access with /mode before editing files.",
			}, nil
		}
		var extAsk *agent.Decision
		if hooks != nil {
			extDec, extErr := hooks.BeforeToolCall(ctx, sessionID, runID, ch)
			if extErr != nil {
				return agent.Decision{}, extErr
			}
			switch extDec.Verdict {
			case agent.Deny:
				return extDec, nil
			case agent.Ask:
				extAsk = &extDec
			}
		}
		if s.isAllowed(sessionID, policy, ch) {
			return agent.Decision{Verdict: agent.Allow}, nil
		}
		if extAsk != nil {
			return *extAsk, nil
		}
		if matchesAny(policy.RequireApproval, ch) {
			return agent.Decision{Verdict: agent.Ask, Reason: "Approval required by tool policy."}, nil
		}
		if custom == nil {
			return decision, nil
		}
		return custom(ctx, ch)
	}
}

func (s *Service) isAllowed(sessionID string, snapshotPolicy ToolPolicy, ch agent.Check) bool {
	if matchesAny(snapshotPolicy.Allow, ch) {
		return true
	}
	s.gate.Lock()
	sessionRules := append([]string(nil), s.sessionAllow[sessionID]...)
	s.gate.Unlock()
	if matchesAny(sessionRules, ch) {
		return true
	}
	if s.options != nil {
		if _, live, err := s.options(); err == nil && matchesAny(live.Allow, ch) {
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

func (s *Service) Submit(sessionID, submission, input string, attachments []agent.Attachment, p model.Profile) (Run, error) {
	input = strings.TrimSpace(input)
	if (input == "" && len(attachments) == 0) || len(input) > 100000 || submission == "" || len(submission) > 128 {
		return Run{}, model.InputError("provide a non-empty task and submission ID")
	}
	r, err := s.runs.Submit(sessionID, submission, input, attachments, p)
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

func (s *Service) Run(id string) (Run, error) {
	return s.runs.Run(id)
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

func (s *Service) Partial(sessionID string) Partial {
	s.progress.RLock()
	defer s.progress.RUnlock()
	return s.partials[sessionID]
}

// WithSessionProgressRLock runs fn under the progress read lock with the
// session's live Partial so snapshots stay aligned with concurrent streaming.
func (s *Service) WithSessionProgressRLock(sessionID string, fn func(partial Partial)) {
	s.progress.RLock()
	defer s.progress.RUnlock()
	fn(s.partials[sessionID])
}

func canonicalWorkspace(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir)
}

type interruptError struct{ err error }

func (e interruptError) Error() string { return e.err.Error() }
func (e interruptError) Unwrap() error { return e.err }

func (s *Service) Worker(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()

	for ctx.Err() == nil {
		for ctx.Err() == nil {
			s.gate.Lock()
			if len(s.active) >= s.maxWorkers {
				s.gate.Unlock()
				break
			}
			exclude := make([]string, 0, len(s.busyWorkspaces))
			for ws := range s.busyWorkspaces {
				exclude = append(exclude, ws)
			}
			job, err := s.runs.Claim(exclude)
			if err != nil {
				s.gate.Unlock()
				if !errors.Is(err, model.ErrNotFound) {
					slog.Error("claim run", "error", err)
				}
				break
			}
			runCtx, cancel := context.WithCancelCause(context.Background())
			stopBridge := context.AfterFunc(ctx, func() { cancel(agent.ErrShutdown) })
			wsKey := canonicalWorkspace(job.Workspace)
			s.active[job.ID] = activeRun{
				sessionID: job.SessionID,
				workspace: wsKey,
				cancel:    cancel,
			}
			if wsKey != "" {
				s.busyWorkspaces[wsKey] = job.ID
			}
			s.gate.Unlock()

			wg.Add(1)
			go func(job Job, runCtx context.Context, cancel context.CancelCauseFunc, stopBridge func() bool, wsKey string) {
				defer wg.Done()
				defer s.wakeWorker()
				outcome, hooks, runErr := s.execute(runCtx, job)
				stopBridge()

				s.gate.Lock()
				wasCancelled := runCtx.Err() != nil
				cancel(nil)
				delete(s.active, job.ID)
				s.gate.Unlock()

				finalState, finalDetail := s.finalizeRun(ctx, job, outcome, runErr, wasCancelled)

				s.gate.Lock()
				if wsKey != "" && s.busyWorkspaces[wsKey] == job.ID {
					delete(s.busyWorkspaces, wsKey)
				}
				s.gate.Unlock()

				if hooks != nil && finalState != "" {
					hooks.OnRunFinish(context.Background(), job.SessionID, job.ID, finalState, finalDetail)
				}
			}(job, runCtx, cancel, stopBridge, wsKey)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

func (s *Service) finalizeRun(ctx context.Context, job Job, outcome agent.Outcome, runErr error, wasCancelled bool) (string, string) {
	s.progress.Lock()
	defer s.progress.Unlock()
	cur := s.partials[job.SessionID]
	s.partials[job.SessionID] = Partial{Revision: cur.Revision + 1}
	switch {
	case ctx.Err() != nil || errors.Is(runErr, agent.ErrShutdown):
		// Daemon is shutting down; leave run state intact so Recover resumes it on restart.
		return "", ""
	case runErr == nil && outcome.Kind == agent.Paused:
		if err := s.runs.Pause(job.Run, outcome.Approval); err != nil {
			slog.Error("pause run", "run", job.ID, "error", err)
		}
		return "", ""
	default:
		state, detail := "completed", ""
		var interrupt interruptError
		switch {
		case wasCancelled:
			state = "cancelled"
		case errors.As(runErr, &interrupt):
			state, detail = "interrupted", interrupt.Error()
		case runErr != nil:
			state, detail = "failed", runErr.Error()
		}
		if err := s.runs.Finish(job.Run, state, detail); err != nil {
			slog.Error("finalize run", "run", job.ID, "error", err)
			return "", ""
		}
		return state, detail
	}
}

func (s *Service) execute(ctx context.Context, j Job) (agent.Outcome, LifecycleHooks, error) {
	resumed := j.Tools != nil && len(j.Tools.Digests) > 0
	m, err := s.models.Open(j.Profile)
	if err != nil {
		if resumed {
			return agent.Outcome{}, nil, interruptError{err}
		}
		return agent.Outcome{}, nil, err
	}
	var mcpServers []MCPServer
	var policy ToolPolicy
	mode := j.Mode
	if mode == "" {
		mode = "workspace-write"
	}
	if resumed {
		mcpServers = EffectiveMCPServers(j.Tools.MCP, j.Tools.MCPServers)
		policy = j.Tools.Policy
		if j.Tools.Mode != "" {
			mode = j.Tools.Mode
		}
	} else if s.options != nil {
		mcpServers, policy, err = s.options()
		if err != nil {
			return agent.Outcome{}, nil, err
		}
	}
	env, err := s.tools.Build(ctx, j.Workspace, BuildOptions{
		MCPServers:   mcpServers,
		Disabled:     policy.Disabled,
		Mode:         mode,
		AllowNetwork: policy.AllowNetwork,
	})
	if err != nil {
		if resumed {
			return agent.Outcome{}, nil, interruptError{err}
		}
		return agent.Outcome{}, nil, err
	}
	if env.Cleanup != nil {
		defer env.Cleanup()
	}
	subDisabled := false
	for _, name := range policy.Disabled {
		if name == "run_subagent" {
			subDisabled = true
			break
		}
	}
	if !subDisabled {
		allTools := make([]agent.Tool, 0, len(env.Tools.Specs())+1)
		for _, spec := range env.Tools.Specs() {
			if t, ok := env.Tools.Lookup(spec.Name); ok {
				allTools = append(allTools, t)
			}
		}
		allTools = append(allTools, subagentTool{
			s:          s,
			job:        j,
			mode:       mode,
			mcpServers: mcpServers,
			policy:     policy,
		})
		merged, err := agent.NewToolset(allTools)
		if err != nil {
			return agent.Outcome{}, env.Hooks, err
		}
		env.Tools = merged
	}
	if !resumed {
		if err := s.runs.SaveTools(j.ID, ToolSnapshot{
			Digests:    env.Tools.Digests(),
			MCPServers: mcpServers,
			Policy:     policy,
			Mode:       mode,
		}); err != nil {
			return agent.Outcome{}, env.Hooks, err
		}
	}
	state, err := s.runs.LoadState(j.ID, j.SessionID)
	if err != nil {
		return agent.Outcome{}, env.Hooks, err
	}
	state.History = completeHistory(state.History, state.Open)
	var lastSeq int64
	for i := len(state.History) - 1; i >= 0; i-- {
		if state.History[i].Role == "assistant" {
			lastSeq = state.History[i].Seq
			break
		}
	}
	rec := &journal{
		s:         s,
		r:         j.Run,
		workspace: j.Workspace,
		mode:      mode,
		tools:     env.Tools,
		hooks:     env.Hooks,
		turn:      state.Turns,
		lastSeq:   lastSeq,
	}
	loop := &agent.Loop{
		Model:    m,
		Tools:    env.Tools,
		Recorder: rec,
		Observe:  rec.observe,
		Before:   s.beforeHook(j.SessionID, j.ID, mode, policy, env.Hooks),
		Config: agent.Config{
			Instructions: env.Instructions,
			Window:       j.Profile.Context,
			Output:       j.Profile.Output,
		},
	}
	outcome, runErr := loop.Run(ctx, state)
	return outcome, env.Hooks, runErr
}

type journal struct {
	s           *Service
	r           Run
	workspace   string
	mode        string
	tools       *agent.Toolset
	hooks       LifecycleHooks
	turn        int
	lastSeq     int64
	snapshotted int64
}

func (j *journal) TakeInputs() ([]agent.Entry, error) {
	return j.s.records.TakeInputs(j.r)
}

func (j *journal) HasSteering() (bool, error) {
	return j.s.records.HasSteering(j.r)
}

func (j *journal) Reply(m agent.Message) (int64, error) {
	j.s.progress.Lock()
	defer j.s.progress.Unlock()
	n, err := j.s.records.Reply(j.r, m)
	if err == nil {
		cur := j.s.partials[j.r.SessionID]
		j.s.partials[j.r.SessionID] = Partial{Revision: cur.Revision + 1}
		j.turn++
		j.lastSeq = n
	}
	return n, err
}

func (j *journal) Begin(c agent.Call) error {
	if j.mode != "read-only" && j.tools != nil && j.lastSeq > 0 && j.snapshotted != j.lastSeq {
		if tool, ok := j.tools.Lookup(c.Name); ok && tool.Spec().Effect != agent.ReadOnly {
			prev, err := j.s.runs.LatestUndoManifest(j.r.SessionID)
			if err != nil {
				return err
			}
			manifest, err := j.s.tools.CaptureSnapshot(j.workspace, prev, j.s.runs)
			if err != nil {
				return err
			}
			if err := j.s.runs.SaveUndoCheckpoint(j.r, j.turn, j.lastSeq, manifest); err != nil {
				return err
			}
			j.snapshotted = j.lastSeq
		}
	}
	return j.s.records.Begin(j.r, c)
}

func (j *journal) Output(c agent.Call, chunks []agent.OutputChunk, truncated bool) error {
	return j.s.records.Output(j.r, ToolOutput{CallID: c.ID, Chunks: chunks, Truncated: truncated})
}

func (j *journal) Finish(c agent.Call, res agent.Result) (int64, error) {
	seq, err := j.s.records.FinishCall(j.r, c, res)
	if err == nil && j.hooks != nil {
		j.hooks.AfterToolCall(context.Background(), j.r.SessionID, j.r.ID, c, res)
	}
	return seq, err
}

func (j *journal) Await(c agent.Call, req agent.ApprovalRequest) (string, error) {
	return j.s.records.Await(j.r, c, req)
}

func (j *journal) Compact(cp agent.Checkpoint, stats agent.CompactStats) error {
	err := j.s.records.Compact(j.r, cp, stats)
	if err == nil && j.hooks != nil {
		j.hooks.OnCompaction(context.Background(), j.r.SessionID, j.r.ID, cp, stats)
	}
	return err
}

func (j *journal) observe(ev agent.Event) {
	j.s.progress.Lock()
	defer j.s.progress.Unlock()
	p := j.s.partials[j.r.SessionID]
	switch e := ev.(type) {
	case agent.ModelRequest:
		p = Partial{
			RunID:    j.r.ID,
			Phase:    "requesting",
			Attempt:  e.Attempt,
			Revision: p.Revision + 1,
		}
	case agent.ModelDelta:
		if e.Text == "" {
			return
		}
		if e.Reasoning {
			if len(p.Reasoning)+len(e.Text) > 128000 {
				return
			}
			p.Reasoning += e.Text
		} else {
			if len(p.Text)+len(e.Text) > 128000 {
				return
			}
			p.Text += e.Text
		}
		p.RunID = j.r.ID
		p.Phase = "streaming"
		p.RetryAt = ""
		p.Revision++
	case agent.ModelRetry:
		p = Partial{
			RunID:    j.r.ID,
			Phase:    "retrying",
			Attempt:  e.Attempt,
			RetryAt:  time.Now().Add(e.Delay).UTC().Format(time.RFC3339),
			Revision: p.Revision + 1,
		}
	case agent.Compacting:
		p = Partial{
			RunID:    j.r.ID,
			Phase:    "compacting",
			Revision: p.Revision + 1,
		}
	default:
		return
	}
	j.s.partials[j.r.SessionID] = p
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
	case "edit_file":
		var args struct{ Path string }
		if err := json.Unmarshal(ch.Call.Args, &args); err == nil && containsGitSegment(args.Path) {
			return agent.Decision{Verdict: agent.Deny, Reason: "Editing Git metadata (.git) is not permitted."}, nil
		}
	case "apply_patch":
		var args struct {
			Files []struct{ Path string } `json:"files"`
		}
		if err := json.Unmarshal(ch.Call.Args, &args); err == nil {
			for _, f := range args.Files {
				if containsGitSegment(f.Path) {
					return agent.Decision{Verdict: agent.Deny, Reason: "Editing Git metadata (.git) is not permitted."}, nil
				}
			}
		}
	}
	return agent.Decision{Verdict: agent.Allow}, nil
}

// Providers require every past tool call to have a paired result. Calls from
// an earlier interrupted run that were never settled receive a synthetic
// result for model context only. Open calls belonging to the current run are
// left for Loop.Run to settle.
func completeHistory(entries []agent.Entry, open []agent.CallState) []agent.Entry {
	skip := make(map[string]bool, len(open))
	for _, cs := range open {
		skip[cs.Call.ID] = true
	}
	out := make([]agent.Entry, 0, len(entries))
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		out = append(out, e)
		if len(e.Calls) == 0 {
			continue
		}
		results := map[string]agent.Entry{}
		for i+1 < len(entries) && entries[i+1].Role == "tool" {
			i++
			results[entries[i].CallID] = entries[i]
		}
		for _, c := range e.Calls {
			if result, ok := results[c.ID]; ok {
				out = append(out, result)
			} else if !skip[c.ID] {
				out = append(out, agent.Entry{Seq: e.Seq, Message: agent.Message{
					Role: "tool", CallID: c.ID, Failed: true,
					Text: "Previous run stopped before a result was recorded. Execution outcome is unknown. Inspect state before repeating.",
				}})
			}
		}
	}
	return out
}
