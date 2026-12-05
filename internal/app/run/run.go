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
	ID       string `json:"id"`
	RunID    string `json:"runId"`
	CallID   string `json:"callId"`
	Tool     string `json:"tool"`
	Reason   string `json:"reason"`
	Approve  *bool  `json:"approve,omitempty"`
	Note     string `json:"note,omitempty"`
	Answered string `json:"answered,omitempty"`
}

type Input struct {
	ID         int64  `json:"id"`
	RunID      string `json:"runId"`
	Submission string `json:"submissionId"`
	Text       string `json:"text"`
	Seq        int64  `json:"seq,omitempty"`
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

// ToolPolicy controls which tools are hidden from the model and which require
// user approval before running. RequireApproval accepts tool names or effect
// classes ("writes", "external").
type ToolPolicy struct {
	Disabled        []string `json:"disabled,omitempty"`
	RequireApproval []string `json:"requireApproval,omitempty"`
}

// ToolSnapshot captures the exact tool definitions, MCP config and policy
// bound to a run on its first execution so resumes preserve them.
type ToolSnapshot struct {
	Digests map[string]string `json:"digests"`
	MCP     MCPConfig         `json:"mcp,omitempty"`
	Policy  ToolPolicy        `json:"policy,omitempty"`
}

// Environment is the per-run execution context prepared by ToolFactory.
type Environment struct {
	Tools        *agent.Toolset
	Instructions string
	Cleanup      func()
}

type ToolFactory interface {
	Build(ctx context.Context, workspace string, mcp MCPConfig, disabled []string) (Environment, error)
	Diff(ctx context.Context, workspace string) (string, error)
}

type Job struct {
	Run
	Workspace string
	Profile   model.Profile
	Tools     *ToolSnapshot
}

type Store interface {
	Submit(session, submission string, input string, profile model.Profile) (Run, error)
	AddInput(runID, submission, text string) (Input, error)
	Run(string) (Run, error)
	Claim() (Job, error)
	SaveTools(runID string, snapshot ToolSnapshot) error
	Pause(Run, string) error
	AnswerApproval(id string, approve bool, note string) (Approval, error)
	Finish(Run, string, string) error
	CancelQueuedOrWaiting(string) (bool, error)
	Recover() error
	LoadState(runID, sessionID string) (agent.State, error)
}

type JournalStore interface {
	TakeInputs(Run) ([]agent.Entry, error)
	Reply(Run, agent.Message) (int64, error)
	Begin(Run, agent.Call) error
	Output(Run, ToolOutput) error
	FinishCall(Run, agent.Call, agent.Result) (int64, error)
	Await(Run, agent.Call, agent.ApprovalRequest) (string, error)
	Compact(Run, agent.Checkpoint, agent.CompactStats) error
}

type ModelOpener interface {
	Open(model.Profile) (agent.Model, error)
}

type OptionsProvider func() (MCPConfig, ToolPolicy, error)

type Service struct {
	runs    Store
	records JournalStore
	models  ModelOpener
	tools   ToolFactory
	options OptionsProvider
	wake    chan struct{}

	gate   sync.Mutex
	active string
	cancel context.CancelCauseFunc
	before agent.BeforeToolCall

	progress       sync.RWMutex
	partial        Partial
	partialSession string
}

func New(runs Store, records JournalStore, models ModelOpener, tools ToolFactory, options OptionsProvider) *Service {
	return &Service{
		runs:    runs,
		records: records,
		models:  models,
		tools:   tools,
		options: options,
		wake:    make(chan struct{}, 1),
	}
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

func (s *Service) beforeHook(policy ToolPolicy) agent.BeforeToolCall {
	s.gate.Lock()
	custom := s.before
	s.gate.Unlock()
	return func(ctx context.Context, ch agent.Check) (agent.Decision, error) {
		decision, err := defaultBeforeToolCall(ctx, ch)
		if err != nil || decision.Verdict != agent.Allow {
			return decision, err
		}
		if requiresApproval(policy.RequireApproval, ch) {
			return agent.Decision{Verdict: agent.Ask, Reason: "Approval required by tool policy."}, nil
		}
		if custom == nil {
			return decision, nil
		}
		return custom(ctx, ch)
	}
}

func requiresApproval(rules []string, ch agent.Check) bool {
	for _, rule := range rules {
		switch strings.ToLower(strings.TrimSpace(rule)) {
		case ch.Call.Name:
			return true
		case "writes":
			if ch.Spec.Effect == agent.Writes {
				return true
			}
		case "external":
			if ch.Spec.Effect == agent.External {
				return true
			}
		}
	}
	return false
}

func (s *Service) Submit(sessionID, submission, input string, p model.Profile) (Run, error) {
	input = strings.TrimSpace(input)
	if input == "" || len(input) > 100000 || submission == "" || len(submission) > 128 {
		return Run{}, model.InputError("provide a non-empty task and submission ID")
	}
	r, err := s.runs.Submit(sessionID, submission, input, p)
	if err == nil {
		s.wakeWorker()
	}
	return r, err
}

func (s *Service) AddInput(runID, submission, input string) (Input, error) {
	input = strings.TrimSpace(input)
	if input == "" || len(input) > 100000 || submission == "" || len(submission) > 128 {
		return Input{}, model.InputError("provide a non-empty follow-up instruction and submission ID")
	}
	return s.runs.AddInput(runID, submission, input)
}

func (s *Service) AnswerApproval(id string, approve bool, note string) (Approval, error) {
	if len(note) > 10000 {
		return Approval{}, model.InputError("approval note is too long")
	}
	approval, err := s.runs.AnswerApproval(id, approve, strings.TrimSpace(note))
	if err == nil {
		s.wakeWorker()
	}
	return approval, err
}

func (s *Service) Cancel(id string) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	if s.active == id {
		s.cancel(context.Canceled)
		return nil
	}
	_, err := s.runs.CancelQueuedOrWaiting(id)
	return err
}

func (s *Service) Partial(sessionID string) Partial {
	s.progress.RLock()
	defer s.progress.RUnlock()
	if s.partialSession != sessionID {
		return Partial{Revision: s.partial.Revision}
	}
	return s.partial
}

// WithProgressRLock runs fn under the progress read lock, passing the active
// partial session ID and snapshot so session snapshots stay aligned with live progress.
func (s *Service) WithProgressRLock(fn func(sessionID string, partial Partial)) {
	s.progress.RLock()
	defer s.progress.RUnlock()
	fn(s.partialSession, s.partial)
}

type interruptError struct{ err error }

func (e interruptError) Error() string { return e.err.Error() }
func (e interruptError) Unwrap() error { return e.err }

func (s *Service) Worker(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		s.gate.Lock()
		job, err := s.runs.Claim()
		var runCtx context.Context
		var stopBridge func() bool
		if err == nil {
			runCtx, s.cancel = context.WithCancelCause(context.Background())
			cancel := s.cancel
			stopBridge = context.AfterFunc(ctx, func() { cancel(agent.ErrShutdown) })
			s.active = job.ID
		}
		s.gate.Unlock()
		if err == nil {
			outcome, runErr := s.execute(runCtx, job)
			stopBridge()
			s.gate.Lock()
			wasCancelled := runCtx.Err() != nil
			s.cancel(nil)
			s.active = ""
			s.gate.Unlock()

			s.progress.Lock()
			s.partial = Partial{Revision: s.partial.Revision + 1}
			switch {
			case ctx.Err() != nil || errors.Is(runErr, agent.ErrShutdown):
				// Daemon is shutting down; leave run state intact so Recover resumes it on restart.
			case runErr == nil && outcome.Kind == agent.Paused:
				if err := s.runs.Pause(job.Run, outcome.Approval); err != nil {
					slog.Error("pause run", "run", job.ID, "error", err)
				}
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
				}
			}
			s.progress.Unlock()
			continue
		}
		if !errors.Is(err, model.ErrNotFound) {
			slog.Error("claim run", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.wake:
		}
	}
}

func (s *Service) execute(ctx context.Context, j Job) (agent.Outcome, error) {
	resumed := j.Tools != nil && len(j.Tools.Digests) > 0
	m, err := s.models.Open(j.Profile)
	if err != nil {
		if resumed {
			return agent.Outcome{}, interruptError{err}
		}
		return agent.Outcome{}, err
	}
	var mcp MCPConfig
	var policy ToolPolicy
	if resumed {
		mcp = j.Tools.MCP
		policy = j.Tools.Policy
	} else if s.options != nil {
		mcp, policy, err = s.options()
		if err != nil {
			return agent.Outcome{}, err
		}
	}
	env, err := s.tools.Build(ctx, j.Workspace, mcp, policy.Disabled)
	if err != nil {
		if resumed {
			return agent.Outcome{}, interruptError{err}
		}
		return agent.Outcome{}, err
	}
	if env.Cleanup != nil {
		defer env.Cleanup()
	}
	if !resumed {
		if err := s.runs.SaveTools(j.ID, ToolSnapshot{
			Digests: env.Tools.Digests(),
			MCP:     mcp,
			Policy:  policy,
		}); err != nil {
			return agent.Outcome{}, err
		}
	}
	state, err := s.runs.LoadState(j.ID, j.SessionID)
	if err != nil {
		return agent.Outcome{}, err
	}
	state.History = completeHistory(state.History, state.Open)
	rec := journal{s: s, r: j.Run}
	loop := &agent.Loop{
		Model:    m,
		Tools:    env.Tools,
		Recorder: rec,
		Observe:  rec.observe,
		Before:   s.beforeHook(policy),
		Config: agent.Config{
			Instructions: env.Instructions,
			Window:       j.Profile.Context,
			Output:       j.Profile.Output,
		},
	}
	return loop.Run(ctx, state)
}

type journal struct {
	s *Service
	r Run
}

func (j journal) TakeInputs() ([]agent.Entry, error) {
	return j.s.records.TakeInputs(j.r)
}

func (j journal) Reply(m agent.Message) (int64, error) {
	j.s.progress.Lock()
	defer j.s.progress.Unlock()
	n, err := j.s.records.Reply(j.r, m)
	if err == nil {
		j.s.partial = Partial{Revision: j.s.partial.Revision + 1}
	}
	return n, err
}

func (j journal) Begin(c agent.Call) error { return j.s.records.Begin(j.r, c) }

func (j journal) Output(c agent.Call, chunks []agent.OutputChunk, truncated bool) error {
	return j.s.records.Output(j.r, ToolOutput{CallID: c.ID, Chunks: chunks, Truncated: truncated})
}

func (j journal) Finish(c agent.Call, res agent.Result) (int64, error) {
	return j.s.records.FinishCall(j.r, c, res)
}

func (j journal) Await(c agent.Call, req agent.ApprovalRequest) (string, error) {
	return j.s.records.Await(j.r, c, req)
}

func (j journal) Compact(cp agent.Checkpoint, stats agent.CompactStats) error {
	return j.s.records.Compact(j.r, cp, stats)
}

func (j journal) observe(ev agent.Event) {
	j.s.progress.Lock()
	defer j.s.progress.Unlock()
	p := &j.s.partial
	switch e := ev.(type) {
	case agent.ModelRequest:
		j.s.partialSession = j.r.SessionID
		*p = Partial{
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
		j.s.partialSession = j.r.SessionID
		p.RunID = j.r.ID
		p.Phase = "streaming"
		p.RetryAt = ""
		p.Revision++
	case agent.ModelRetry:
		j.s.partialSession = j.r.SessionID
		*p = Partial{
			RunID:    j.r.ID,
			Phase:    "retrying",
			Attempt:  e.Attempt,
			RetryAt:  time.Now().Add(e.Delay).UTC().Format(time.RFC3339),
			Revision: p.Revision + 1,
		}
	case agent.Compacting:
		j.s.partialSession = j.r.SessionID
		*p = Partial{
			RunID:    j.r.ID,
			Phase:    "compacting",
			Revision: p.Revision + 1,
		}
	}
}

func defaultBeforeToolCall(_ context.Context, ch agent.Check) (agent.Decision, error) {
	if ch.Call.Name == "edit_file" {
		var args struct{ Path string }
		if err := json.Unmarshal(ch.Call.Args, &args); err == nil && args.Path != "" {
			for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(args.Path)), "/") {
				if part == ".git" {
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
