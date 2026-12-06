package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app/model"
)

type SubagentEvent struct {
	ID      string       `json:"id"`
	CallID  string       `json:"callId"`
	RunID   string       `json:"runId"`
	Role    string       `json:"role"`
	Model   string       `json:"model"`
	Phase   string       `json:"phase"` // "queued", "started", "running", "completed", "failed", "cancelled", "interrupted"
	Task    string       `json:"task,omitempty"`
	Turn    int          `json:"turn,omitempty"`
	Detail  string       `json:"detail,omitempty"`
	Summary string       `json:"summary,omitempty"`
	Usage   *agent.Usage `json:"usage,omitempty"`
}

type SubagentConfig struct {
	Profile      model.Profile
	Mode         string
	MaxTurns     int
	AllowNetwork bool
}

type SubagentJob struct {
	Parent Run
	Status SubagentEvent
	Config SubagentConfig
}

type subagentRecorder struct {
	s       *Service
	run     Run
	id      string
	seq     int64
	turns   int
	summary string
}

func (r *subagentRecorder) append(m agent.Message) (int64, error) {
	entry := agent.Entry{Seq: r.seq + 1, Message: m}
	if err := r.s.records.RecordSubagentEvent(r.run, r.id, "message.added", entry); err != nil {
		return 0, err
	}
	r.seq = entry.Seq
	return entry.Seq, nil
}

func (r *subagentRecorder) TakeInputs() ([]agent.Entry, error) {
	entries, err := r.s.records.TakeSubagentInputs(r.run, r.id, r.seq)
	if err == nil && len(entries) > 0 {
		r.seq = entries[len(entries)-1].Seq
	}
	return entries, err
}

func (r *subagentRecorder) HasSteering() (bool, error) {
	return r.s.records.HasSubagentSteering(r.id)
}
func (r *subagentRecorder) Reply(m agent.Message) (int64, error) {
	r.s.progress.Lock()
	defer r.s.progress.Unlock()
	seq, err := r.append(m)
	if err != nil {
		return 0, err
	}
	cur := r.s.partials[r.id]
	r.s.partials[r.id] = Partial{Revision: cur.Revision + 1}
	r.turns++
	if text := strings.TrimSpace(m.Text); text != "" {
		r.summary = text
	}
	return seq, nil
}
func (r *subagentRecorder) Begin(c agent.Call) error {
	return r.s.records.RecordSubagentEvent(r.run, r.id, "tool.started", ToolRecord{
		ID: c.ID, Name: c.Name, RunID: r.run.ID, State: "running",
	})
}
func (r *subagentRecorder) Output(c agent.Call, chunks []agent.OutputChunk, truncated bool) error {
	return r.s.records.RecordSubagentEvent(r.run, r.id, "tool.output", ToolOutput{
		CallID: c.ID, Chunks: chunks, Truncated: truncated,
	})
}
func (r *subagentRecorder) Finish(c agent.Call, res agent.Result) (int64, error) {
	entry := agent.Entry{Seq: r.seq + 1, Message: res.Message(c.ID)}
	if err := r.s.records.FinishSubagentCall(r.run, r.id, entry, ToolRecord{
		ID: c.ID, Name: c.Name, RunID: r.run.ID, State: string(res.Status), Execution: res.Execution,
	}); err != nil {
		return 0, err
	}
	r.seq = entry.Seq
	return entry.Seq, nil
}
func (r *subagentRecorder) Await(agent.Call, agent.ApprovalRequest) (string, error) {
	return "", errors.New("subagents cannot pause for interactive approval")
}
func (r *subagentRecorder) Compact(cp agent.Checkpoint, stats agent.CompactStats) error {
	return r.s.records.SaveSubagentCheckpoint(r.run, r.id, cp, stats)
}

func (s *Service) SendSubagentInput(session, id, submission, input, kind string) error {
	input = strings.TrimSpace(input)
	if input == "" || len(input) > 100000 || submission == "" || len(submission) > 128 {
		return model.InputError("provide a non-empty subagent instruction and submission ID")
	}
	if kind == "" {
		kind = InputKindFollowup
	}
	if kind != InputKindFollowup && kind != InputKindSteering {
		return model.InputError("select a supported input kind (followup or steering)")
	}
	if err := s.records.QueueSubagentInput(session, id, submission, input, kind); err != nil {
		return err
	}
	s.wakeWorker()
	return nil
}

type subagentTool struct {
	s          *Service
	job        Job
	mode       string
	mcpServers []MCPServer
	policy     ToolPolicy
}

func (t subagentTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "run_subagent",
		Description: "Delegate a scoped subtask to an isolated subagent (role: explore, review, or task) with its own context window and turn budget. Returns only the concise summary so large intermediate reads stay out of parent context.",
		Schema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"role":{"type":"string","enum":["explore","review","task"]},
				"task":{"type":"string"},
				"profileId":{"type":"string","description":"Optional profile ID or name for a lighter/alternate model"},
				"maxTurns":{"type":"integer","minimum":1,"maximum":25,"description":"Budget for model replies, including the last reply for reporting with no tools. Use at least two turns for a task that needs tools."}
			},
			"required":["role","task"],
			"additionalProperties":false
		}`),
		Effect: agent.External,
	}
}

func (t subagentTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Role      string `json:"role"`
		Task      string `json:"task"`
		ProfileID string `json:"profileId"`
		MaxTurns  int    `json:"maxTurns"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	args.Task = strings.TrimSpace(args.Task)
	if args.Task == "" {
		return agent.Result{Status: agent.Invalid}, errors.New("provide a non-empty task for the subagent")
	}
	if args.Role != "explore" && args.Role != "review" && args.Role != "task" {
		return agent.Result{Status: agent.Invalid}, errors.New("subagent role must be explore, review, or task")
	}
	if t.mode == "read-only" && args.Role == "task" {
		return agent.Result{Status: agent.Denied}, errors.New("task subagent cannot run in read-only (Plan) mode; use explore or review")
	}
	maxTurns := args.MaxTurns
	if maxTurns <= 0 {
		maxTurns = 12
	}
	maxTurns = min(maxTurns, 25)

	profile := t.job.Profile
	if ref := strings.TrimSpace(args.ProfileID); ref != "" {
		resolved, err := t.s.models.ResolveProfile(ref)
		if err != nil {
			return agent.Result{Status: agent.Failed}, fmt.Errorf("subagent profile %q: %w", ref, err)
		}
		profile = resolved
	}
	mode := t.mode
	if args.Role == "explore" || args.Role == "review" {
		mode = "read-only"
	}
	cfg := SubagentConfig{Profile: profile, Mode: mode, MaxTurns: maxTurns, AllowNetwork: t.policy.AllowNetwork}
	status := SubagentEvent{
		ID: "sub_" + agent.ID(), CallID: inv.CallID, RunID: t.job.ID, Role: args.Role,
		Model: profile.Model, Phase: "started", Task: truncateLabel(args.Task, 120),
	}
	task := agent.Entry{Seq: 1, Message: agent.Message{Role: "user", Text: args.Task}}
	if err := t.s.records.StartSubagent(t.job.Run, status, task, cfg); err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	return t.s.executeSubagent(ctx, t.job.Workspace, SubagentJob{Parent: t.job.Run, Status: status, Config: cfg},
		agent.State{History: []agent.Entry{task}}, BuildOptions{
			MCPServers: t.mcpServers, Disabled: t.policy.Disabled, Mode: mode, AllowNetwork: cfg.AllowNetwork,
		})
}

func (s *Service) resumeSubagent(ctx context.Context, job Job) {
	child := *job.Subagent
	cfg := child.Config
	mode := cfg.Mode
	switch {
	case job.Mode == "read-only" || mode == "read-only":
		mode = "read-only"
	case job.Mode != "full-access" && mode == "full-access":
		mode = "workspace-write"
	}
	state, err := s.records.LoadSubagentState(job.SessionID, child.Status.ID)
	var servers []MCPServer
	var policy ToolPolicy
	if err == nil && s.options != nil {
		servers, policy, err = s.options()
	}
	if err != nil {
		s.endSubagent(child.Parent, child.Status, "failed", err.Error(), nil)
		return
	}
	state.History = completeHistory(state.History, nil)
	_, _ = s.executeSubagent(ctx, job.Workspace, child, state, BuildOptions{
		MCPServers: servers, Disabled: policy.Disabled, Mode: mode, AllowNetwork: cfg.AllowNetwork && policy.AllowNetwork,
	})
}

func (s *Service) endSubagent(parent Run, status SubagentEvent, phase, detail string, usage *agent.Usage) {
	s.progress.Lock()
	defer s.progress.Unlock()
	status.Phase, status.Detail, status.Usage = phase, detail, usage
	if err := s.records.EndSubagent(parent, status); err != nil {
		slog.Error("record subagent end", "subagent", status.ID, "error", err)
	}
	delete(s.partials, status.ID)
	s.wakeWorker()
}

func (s *Service) executeSubagent(ctx context.Context, workspace string, child SubagentJob, state agent.State, opts BuildOptions) (agent.Result, error) {
	status, cfg := child.Status, child.Config
	subID := status.ID
	profile, maxTurns := cfg.Profile, cfg.MaxTurns
	fail := func(err error) (agent.Result, error) {
		s.endSubagent(child.Parent, status, "failed", err.Error(), nil)
		return agent.Result{Status: agent.Failed}, err
	}
	subModel, err := s.models.Open(profile)
	if err != nil {
		return fail(err)
	}
	env, err := s.tools.Build(ctx, workspace, opts)
	if err != nil {
		return fail(err)
	}
	if env.Cleanup != nil {
		defer env.Cleanup()
	}
	var subTools []agent.Tool
	for _, spec := range env.Tools.Specs() {
		if spec.Name == "run_subagent" || (opts.Mode == "read-only" && spec.Effect != agent.ReadOnly) {
			continue
		}
		if tool, ok := env.Tools.Lookup(spec.Name); ok {
			subTools = append(subTools, tool)
		}
	}
	subToolset, err := agent.NewToolset(subTools)
	if err != nil {
		return fail(err)
	}

	rolePrompt := map[string]string{
		"explore": "You are a read-only exploration subagent. Search and read files thoroughly, then return a concise, high-signal report with exact file paths, line numbers, and findings. Keep your final summary focused and compact.",
		"review":  "You are a read-only code review subagent. Inspect changes and relevant code, then return a concise list of concrete bugs, risks, and edge cases with file paths and line numbers.",
		"task":    "You are a focused subtask agent. Complete the delegated subtask cleanly within the workspace and report the exact changes and verification results concisely.",
	}[status.Role]

	var usageMu sync.Mutex
	var totalUsage agent.Usage
	var seq int64
	for _, entry := range state.History {
		seq = max(seq, entry.Seq)
	}
	rec := &subagentRecorder{s: s, run: child.Parent, id: subID, seq: seq}
	loop := &agent.Loop{
		Model:    subModel,
		Tools:    subToolset,
		Recorder: rec,
		Observe: func(ev agent.Event) {
			switch e := ev.(type) {
			case agent.TurnStarted:
				status.Phase, status.Turn = "running", e.Turn
				if err := s.records.SubagentEvent(child.Parent, status); err != nil {
					slog.Error("record subagent status", "subagent", subID, "error", err)
				}
			case agent.ModelFinished:
				usageMu.Lock()
				totalUsage.Add(e.Usage)
				usageMu.Unlock()
			default:
				s.observeProgress(subID, subID, ev)
			}
		},
		Before: func(bctx context.Context, ch agent.Check) (agent.Decision, error) {
			dec, err := defaultBeforeToolCall(bctx, ch)
			if err != nil || dec.Verdict != agent.Allow {
				return dec, err
			}
			if opts.Mode == "read-only" && ch.Spec.Effect != agent.ReadOnly {
				return agent.Decision{Verdict: agent.Deny, Reason: "Read-only subagent cannot invoke non-readonly tools."}, nil
			}
			return agent.Decision{Verdict: agent.Allow}, nil
		},
		Config: agent.Config{
			Instructions: rolePrompt + "\n\n" + env.Instructions,
			Window:       profile.Context,
			Output:       profile.Output,
			MaxTurns:     maxTurns,
			FinalSummary: true,
		},
	}

	_, runErr := loop.Run(ctx, state)
	usageMu.Lock()
	u := totalUsage
	usageMu.Unlock()
	var usagePtr *agent.Usage
	if !u.Empty() {
		usagePtr = &u
	}

	if ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), agent.ErrShutdown) {
			s.endSubagent(child.Parent, status, "interrupted", "Daemon shut down before this subagent finished.", usagePtr)
			return agent.Result{}, agent.ErrShutdown
		}
		s.endSubagent(child.Parent, status, "cancelled", "Subagent run cancelled.", usagePtr)
		return agent.Result{Status: agent.Cancelled, Text: "Subagent cancelled."}, ctx.Err()
	}
	if runErr != nil {
		s.endSubagent(child.Parent, status, "failed", runErr.Error(), usagePtr)
		return agent.Result{Status: agent.Failed}, runErr
	}
	summary, turns := rec.summary, rec.turns
	if summary == "" {
		summary = "Subagent completed without a final summary."
	}
	if len(summary) > 8000 {
		summary = strings.ToValidUTF8(summary[:8000], "") + "\n[summary truncated]"
	}
	status.Summary = truncateLabel(summary, 300)
	header := fmt.Sprintf("[subagent:%s · model:%s · turns:%d · id:%s]\n", status.Role, profile.Model, turns, subID)
	detail := ""
	if turns == maxTurns {
		detail = "Turn budget reached. The final report may be incomplete."
		header += detail + "\n"
	}
	s.endSubagent(child.Parent, status, "completed", detail, usagePtr)
	return agent.Result{Status: agent.Completed, Text: header + summary}, nil
}

func truncateLabel(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	return strings.ToValidUTF8(s[:maxLen], "") + "…"
}
