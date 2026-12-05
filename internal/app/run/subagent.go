package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"cobo.local/agent/internal/agent"
)

type SubagentEvent struct {
	ID      string       `json:"id"`
	CallID  string       `json:"callId"`
	RunID   string       `json:"runId"`
	Role    string       `json:"role"`
	Model   string       `json:"model"`
	Phase   string       `json:"phase"` // "started", "running", "completed", "failed", "cancelled"
	Turn    int          `json:"turn,omitempty"`
	Detail  string       `json:"detail,omitempty"`
	Summary string       `json:"summary,omitempty"`
	Usage   *agent.Usage `json:"usage,omitempty"`
}

type subagentRecorder struct {
	mu      sync.Mutex
	seq     int64
	entries []agent.Entry
	cp      agent.Checkpoint
	turns   int
}

func newSubagentRecorder(task string) *subagentRecorder {
	return &subagentRecorder{
		seq:     1,
		entries: []agent.Entry{{Seq: 1, Message: agent.Message{Role: "user", Text: task}}},
	}
}

func (r *subagentRecorder) TakeInputs() ([]agent.Entry, error) { return nil, nil }
func (r *subagentRecorder) Reply(m agent.Message) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.turns++
	r.entries = append(r.entries, agent.Entry{Seq: r.seq, Message: m})
	return r.seq, nil
}
func (r *subagentRecorder) Begin(agent.Call) error                          { return nil }
func (r *subagentRecorder) Output(agent.Call, []agent.OutputChunk, bool) error { return nil }
func (r *subagentRecorder) Finish(c agent.Call, res agent.Result) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.entries = append(r.entries, agent.Entry{Seq: r.seq, Message: res.Message(c.ID)})
	return r.seq, nil
}
func (r *subagentRecorder) Await(agent.Call, agent.ApprovalRequest) (string, error) {
	return "", errors.New("subagents cannot pause for interactive approval")
}
func (r *subagentRecorder) Compact(cp agent.Checkpoint, _ agent.CompactStats) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cp = cp
	return nil
}

func (r *subagentRecorder) initialState() agent.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return agent.State{History: append([]agent.Entry(nil), r.entries...)}
}

func (r *subagentRecorder) finalText() (string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.entries) - 1; i >= 0; i-- {
		if r.entries[i].Role == "assistant" && strings.TrimSpace(r.entries[i].Text) != "" {
			return strings.TrimSpace(r.entries[i].Text), r.turns
		}
	}
	return "", r.turns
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
				"maxTurns":{"type":"integer","minimum":1,"maximum":25}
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
	subModel, err := t.s.models.Open(profile)
	if err != nil {
		return agent.Result{Status: agent.Failed}, err
	}

	subMode := t.mode
	if args.Role == "explore" || args.Role == "review" {
		subMode = "read-only"
	}
	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	env, err := t.s.tools.Build(subCtx, t.job.Workspace, BuildOptions{
		MCPServers:   t.mcpServers,
		Disabled:     t.policy.Disabled,
		Mode:         subMode,
		AllowNetwork: t.policy.AllowNetwork,
	})
	if err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	defer func() {
		if env.Cleanup != nil {
			env.Cleanup()
		}
	}()

	// Filter tools for subagent role (never include run_subagent to prevent recursion).
	var subTools []agent.Tool
	for _, spec := range env.Tools.Specs() {
		if spec.Name == "run_subagent" {
			continue
		}
		if (args.Role == "explore" || args.Role == "review") && spec.Effect != agent.ReadOnly {
			continue
		}
		if tool, ok := env.Tools.Lookup(spec.Name); ok {
			subTools = append(subTools, tool)
		}
	}
	subToolset, err := agent.NewToolset(subTools)
	if err != nil {
		return agent.Result{Status: agent.Failed}, err
	}

	subID := "sub_" + agent.ID()[:12]
	emit := func(ev SubagentEvent) {
		ev.ID = subID
		ev.CallID = inv.CallID
		ev.RunID = t.job.ID
		ev.Role = args.Role
		ev.Model = profile.Model
		_ = t.s.records.SubagentEvent(t.job.Run, ev)
	}
	emit(SubagentEvent{Phase: "started", Detail: truncateLabel(args.Task, 120)})

	rolePrompt := map[string]string{
		"explore": "You are a read-only exploration subagent. Search and read files thoroughly, then return a concise, high-signal report with exact file paths, line numbers, and findings. Keep your final summary focused and compact.",
		"review":  "You are a read-only code review subagent. Inspect changes and relevant code, then return a concise list of concrete bugs, risks, and edge cases with file paths and line numbers.",
		"task":    "You are a focused subtask agent. Complete the delegated subtask cleanly within the workspace and report the exact changes and verification results concisely.",
	}[args.Role]

	var usageMu sync.Mutex
	var totalUsage agent.Usage
	rec := newSubagentRecorder(args.Task)
	loop := &agent.Loop{
		Model:    subModel,
		Tools:    subToolset,
		Recorder: rec,
		Observe: func(ev agent.Event) {
			switch e := ev.(type) {
			case agent.TurnStarted:
				emit(SubagentEvent{Phase: "running", Turn: e.Turn, Detail: fmt.Sprintf("Turn %d", e.Turn)})
			case agent.ModelFinished:
				usageMu.Lock()
				totalUsage.Add(e.Usage)
				usageMu.Unlock()
			}
		},
		Before: func(bctx context.Context, ch agent.Check) (agent.Decision, error) {
			dec, err := defaultBeforeToolCall(bctx, ch)
			if err != nil || dec.Verdict != agent.Allow {
				return dec, err
			}
			if subMode == "read-only" && ch.Spec.Effect != agent.ReadOnly {
				return agent.Decision{Verdict: agent.Deny, Reason: "Read-only subagent cannot invoke non-readonly tools."}, nil
			}
			return agent.Decision{Verdict: agent.Allow}, nil
		},
		Config: agent.Config{
			Instructions: rolePrompt + "\n\n" + env.Instructions,
			Window:       profile.Context,
			Output:       profile.Output,
			MaxTurns:     maxTurns,
		},
	}

	_, runErr := loop.Run(subCtx, rec.initialState())
	usageMu.Lock()
	u := totalUsage
	usageMu.Unlock()
	var usagePtr *agent.Usage
	if !u.Empty() {
		usagePtr = &u
	}

	if ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), agent.ErrShutdown) {
			return agent.Result{}, agent.ErrShutdown
		}
		emit(SubagentEvent{Phase: "cancelled", Detail: "Cancelled with parent run.", Usage: usagePtr})
		return agent.Result{Status: agent.Cancelled, Text: "Subagent cancelled."}, ctx.Err()
	}
	if runErr != nil {
		emit(SubagentEvent{Phase: "failed", Detail: runErr.Error(), Usage: usagePtr})
		return agent.Result{Status: agent.Failed}, runErr
	}
	summary, turns := rec.finalText()
	if summary == "" {
		summary = "Subagent completed without a final summary."
	}
	if len(summary) > 8000 {
		summary = strings.ToValidUTF8(summary[:8000], "") + "\n[summary truncated]"
	}
	emit(SubagentEvent{
		Phase:   "completed",
		Turn:    turns,
		Summary: truncateLabel(summary, 300),
		Usage:   usagePtr,
	})
	header := fmt.Sprintf("[subagent:%s · model:%s · turns:%d]\n", args.Role, profile.Model, turns)
	return agent.Result{Status: agent.Completed, Text: header + summary}, nil
}

func truncateLabel(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxLen {
		return s
	}
	return strings.ToValidUTF8(s[:maxLen], "") + "…"
}
