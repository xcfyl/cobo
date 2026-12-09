package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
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
	Profile                       model.Profile
	Mode                          string
	MaxTurns                      int
	AllowNetwork                  bool
	RestrictProjectExtensions     bool   `json:"restrictProjectExtensions,omitempty"`
	Workspace                     string // optional isolated worktree path
	Branch                        string // optional isolated worktree branch
	RolePrompt                    string // optional custom agent prompt
	AllowedTools                  []string
	InheritedAllowedSets          [][]string `json:"inheritedAllowedSets,omitempty"`
	DeniedTools                   []string
	ActiveSkillName               string `json:"activeSkillName,omitempty"`
	ActiveSkillHasSupportingFiles bool   `json:"activeSkillHasSupportingFiles,omitempty"`
}

type SubagentJob struct {
	Parent Run
	Status SubagentEvent
	Config SubagentConfig
}

type subagentRecorder struct {
	s           *Service
	run         Run
	workspace   string
	mode        string
	tools       *agent.Toolset
	id          string
	seq         int64
	turns       int
	snapshotted int
	summary     string
}

func (r *subagentRecorder) append(m agent.Message) (int64, error) {
	entry := agent.Entry{Seq: r.seq + 1, Message: m}
	if err := r.s.subagents.RecordSubagentEvent(r.run, r.id, "message.added", entry); err != nil {
		return 0, err
	}
	r.seq = entry.Seq
	return entry.Seq, nil
}

func (r *subagentRecorder) TakeInputs() ([]agent.Entry, error) {
	entries, err := r.s.subagents.TakeSubagentInputs(r.run, r.id, r.seq)
	if err == nil && len(entries) > 0 {
		r.seq = entries[len(entries)-1].Seq
	}
	return entries, err
}

func (r *subagentRecorder) HasSteering() (bool, error) {
	return r.s.subagents.HasSubagentSteering(r.id)
}

func (r *subagentRecorder) Reply(m agent.Message) (int64, error) {
	p := r.s.acquireProgress(r.id)
	defer r.s.releaseProgress(r.id, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	seq, err := r.append(m)
	if err != nil {
		return 0, err
	}
	r.s.clearPartialLocked(r.id, p)
	r.turns++
	if text := strings.TrimSpace(m.Text); text != "" {
		r.summary = text
	}
	return seq, nil
}

func (r *subagentRecorder) Begin(c agent.Call) error {
	// Capture an undo snapshot on the parent workspace before a task subagent mutates files.
	if r.mode != "read-only" && r.workspace != "" && r.tools != nil && r.snapshotted != r.turns {
		if tool, ok := r.tools.Lookup(c.Name); ok && tool.Spec().Effect != agent.ReadOnly {
			prev, err := r.s.checkpoints.LatestUndoManifest(r.run.SessionID)
			if err != nil {
				return err
			}
			manifest, err := r.s.tools.CaptureSnapshot(r.workspace, prev, r.s.checkpoints)
			if err != nil {
				return err
			}
			if err := r.s.checkpoints.SaveUndoCheckpoint(r.run, r.turns, r.seq, manifest); err != nil {
				return err
			}
			r.snapshotted = r.turns
		}
	}
	return r.s.subagents.RecordSubagentEvent(r.run, r.id, "tool.started", ToolRecord{
		ID: c.ID, Name: c.Name, RunID: r.run.ID, State: "running", EffectiveArgs: c.Args,
	})
}

func (r *subagentRecorder) Output(c agent.Call, chunks []agent.OutputChunk, truncated bool) error {
	return r.s.subagents.RecordSubagentEvent(r.run, r.id, "tool.output", ToolOutput{
		CallID: c.ID, Chunks: chunks, Truncated: truncated,
	})
}

func (r *subagentRecorder) Finish(c agent.Call, res agent.Result) (int64, error) {
	entry := agent.Entry{Seq: r.seq + 1, Message: res.Message(c.ID)}
	if err := r.s.subagents.FinishSubagentCall(r.run, r.id, entry, ToolRecord{
		ID: c.ID, Name: c.Name, RunID: r.run.ID, State: string(res.Status), EffectiveArgs: c.Args, Execution: res.Execution,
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
	return r.s.subagents.SaveSubagentCheckpoint(r.run, r.id, cp, stats)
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
	if err := s.subagents.QueueSubagentInput(session, id, submission, input, kind); err != nil {
		return err
	}
	s.wakeWorker()
	return nil
}

type subagentTool struct {
	s            *Service
	job          Job
	mode         string
	mcpServers   []MCPServer
	policy       ToolPolicy
	wsCfg        WorkspaceConfig
	customAgents map[string]CustomAgentDef
	skillRT      *skillRuntime
}

// CanParallel unlocks true same-turn fan-out for read-only roles (explore, review,
// custom readOnly agents) and worktree-isolated subtasks while retaining Effect: External
// for safe crash recovery.
func (t subagentTool) CanParallel(args json.RawMessage) bool {
	var a struct {
		Role       string `json:"role"`
		Isolation  string `json:"isolation"`
		Background bool   `json:"background"`
	}
	if json.Unmarshal(args, &a) != nil {
		return false
	}
	if a.Background || a.Isolation == "worktree" || a.Role == "explore" || a.Role == "review" {
		return true
	}
	if def, ok := t.customAgents[a.Role]; ok && def.IsReadOnly() {
		return true
	}
	return false
}

func (t subagentTool) Spec() agent.Spec {
	desc := "Delegate a scoped subtask to an isolated subagent (built-in roles: explore, review, task; or custom .cobo/agents/*.md / .claude/agents/*.md roles). Read-only roles and worktree-isolated tasks execute concurrently when called together in one turn. Set background=true to spawn asynchronously and collect results with wait_subagent."
	if len(t.customAgents) > 0 {
		names := make([]string, 0, len(t.customAgents))
		for k := range t.customAgents {
			names = append(names, k)
		}
		sort.Strings(names)
		var extra []string
		for _, n := range names {
			d := t.customAgents[n]
			tag := "rw"
			if d.IsReadOnly() {
				tag = "ro"
			}
			extra = append(extra, fmt.Sprintf("%s[%s]: %s", d.Name, tag, d.Description))
		}
		desc += " Custom roles available: " + strings.Join(extra, "; ")
	}
	return agent.Spec{
		Name:        "run_subagent",
		Description: desc,
		Schema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"role":{"type":"string","description":"Built-in role (explore, review, task) or custom agent name"},
				"task":{"type":"string"},
				"profileId":{"type":"string","description":"Optional profile ID, name, or model for an alternate/lighter model"},
				"maxTurns":{"type":"integer","minimum":1,"maximum":40,"description":"Budget for model replies including final summary turn (default 14)"},
				"isolation":{"type":"string","enum":["inherit","worktree"],"description":"Optional workspace isolation; worktree creates an isolated Git worktree for parallel edits"},
				"background":{"type":"boolean","description":"Run asynchronously and immediately return subagent ID; collect later with wait_subagent"}
			},
			"required":["role","task"],
			"additionalProperties":false
		}`),
		Effect: agent.External,
	}
}

func (t subagentTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Role       string `json:"role"`
		Task       string `json:"task"`
		ProfileID  string `json:"profileId"`
		MaxTurns   int    `json:"maxTurns"`
		Isolation  string `json:"isolation"`
		Background bool   `json:"background"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	args.Task = strings.TrimSpace(args.Task)
	args.Role = strings.TrimSpace(args.Role)
	if args.Task == "" {
		return agent.Result{Status: agent.Invalid}, errors.New("provide a non-empty task for the subagent")
	}
	customDef, isCustom := t.customAgents[args.Role]
	if !isCustom && args.Role != "explore" && args.Role != "review" && args.Role != "task" {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("unknown subagent role %q (use explore, review, task, or a configured custom agent)", args.Role)
	}
	roleReadOnly := args.Role == "explore" || args.Role == "review" || (isCustom && customDef.IsReadOnly())
	if t.mode == "read-only" && !roleReadOnly {
		return agent.Result{Status: agent.Denied}, errors.New("writable subagent cannot run in read-only (Plan) mode; use explore or review")
	}
	maxTurns := args.MaxTurns
	if maxTurns <= 0 && isCustom && customDef.MaxTurns > 0 {
		maxTurns = customDef.MaxTurns
	}
	if maxTurns <= 0 {
		maxTurns = 14
	}
	maxTurns = min(maxTurns, 40)

	profile := t.job.Profile
	ref := strings.TrimSpace(args.ProfileID)
	if ref == "" && isCustom {
		ref = strings.TrimSpace(customDef.Model)
	}
	if ref != "" {
		resolved, err := t.s.models.ResolveProfile(ref)
		if err != nil {
			return agent.Result{Status: agent.Failed}, fmt.Errorf("subagent profile %q: %w", ref, err)
		}
		profile = resolved
	}
	eff := t.wsCfg.Resolved.Effective
	// Per-role reasoningEffort precedence: custom agent frontmatter > config.roleReasoning > profile > global config.
	roleEffort := ""
	if isCustom && strings.TrimSpace(customDef.ReasoningEffort) != "" {
		roleEffort = strings.ToLower(strings.TrimSpace(customDef.ReasoningEffort))
	} else if len(eff.RoleReasoning) > 0 {
		if v := strings.ToLower(strings.TrimSpace(eff.RoleReasoning[strings.ToLower(args.Role)])); v != "" {
			roleEffort = v
		}
	}
	if roleEffort != "" {
		switch roleEffort {
		case "off", "low", "medium", "high", "max":
			profile.ReasoningEffort = roleEffort
			if roleEffort == "off" {
				profile.ThinkingBudget = 0
			}
		}
	} else if profile.ReasoningEffort == "" && eff.ReasoningEffort != "" {
		profile.ReasoningEffort = eff.ReasoningEffort
	}
	mode := t.mode
	if roleReadOnly {
		mode = "read-only"
	} else if isCustom && customDef.Mode == "workspace-write" && mode == "full-access" {
		mode = "workspace-write"
	}

	targetWS := t.job.Workspace
	branch := ""
	if args.Isolation == "worktree" {
		wtPath, _, wtBranch, err := t.s.tools.CreateWorktree(ctx, t.job.Workspace, args.Role+"-sub")
		if err != nil {
			return agent.Result{Status: agent.Failed}, fmt.Errorf("create subagent worktree: %w", err)
		}
		targetWS = wtPath
		branch = wtBranch
	}

	cfg := SubagentConfig{
		Profile:                   profile,
		Mode:                      mode,
		MaxTurns:                  maxTurns,
		AllowNetwork:              t.policy.AllowNetwork,
		RestrictProjectExtensions: eff.Sandbox != nil && eff.Sandbox.RestrictProjectExtensions,
		Workspace:                 targetWS,
		Branch:                    branch,
		InheritedAllowedSets:      t.skillRT.inheritedAllowedSets(),
	}
	if isCustom {
		cfg.RolePrompt = customDef.Prompt
		cfg.AllowedTools = customDef.Tools
		cfg.DeniedTools = customDef.DisallowedTools
	}
	status := SubagentEvent{
		ID: "sub_" + agent.ID(), CallID: inv.CallID, RunID: t.job.ID, Role: args.Role,
		Model: profile.Model, Phase: "started", Task: truncateLabel(args.Task, 120),
	}
	task := agent.Entry{Seq: 1, Message: agent.Message{Role: "user", Text: args.Task}}
	if err := t.s.subagents.StartSubagent(t.job.Run, status, task, cfg); err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	buildOpts := BuildOptions{
		RunID:             t.job.ID,
		MCPServers:        t.mcpServers,
		Disabled:          t.policy.Disabled,
		Mode:              mode,
		AllowNetwork:      cfg.AllowNetwork,
		Protocol:          profile.Protocol,
		ModelName:         profile.Model,
		TrustProject:      t.wsCfg.Trusted,
		HasProjectConfig:  t.wsCfg.HasProjectConfig,
		IncludeUserSkills: t.wsCfg.HomeDir != "",
		MemoryEnabled:     false,
		RequireReadBefore: true,
		DeferBuiltinTools: eff.DeferBuiltinTools == nil || *eff.DeferBuiltinTools,
		LSP:               eff.LSP,
	}
	if t.wsCfg.HomeDir != "" {
		buildOpts.SpillDir = filepath.Join(t.wsCfg.HomeDir, "tmp", "outputs", t.job.ID+"_"+status.ID)
	}
	if eff.Sandbox != nil {
		buildOpts.WritablePaths = eff.Sandbox.WritablePaths
		buildOpts.ExtraReadDirs = eff.Sandbox.ExtraReadDirs
		buildOpts.RestrictProjectExtensions = eff.Sandbox.RestrictProjectExtensions
	}
	if eff.Web != nil {
		buildOpts.WebSearch = eff.Web.Search
		buildOpts.WebFetch = eff.Web.Fetch
	}
	child := SubagentJob{Parent: t.job.Run, Status: status, Config: cfg}
	initState := agent.State{History: []agent.Entry{task}}
	if args.Background {
		go func() {
			_, _ = t.s.executeSubagent(ctx, targetWS, child, initState, buildOpts, t.policy)
		}()
		msg := fmt.Sprintf("Started background subagent %s (role: %s, model: %s). Call wait_subagent(ids=[%q]) to collect its report.", status.ID, status.Role, profile.Model, status.ID)
		if branch != "" {
			msg += fmt.Sprintf("\nIsolated worktree: %s (branch: %s)", targetWS, branch)
		}
		return agent.Result{Status: agent.Completed, Text: msg}, nil
	}
	return t.s.executeSubagent(ctx, targetWS, child, initState, buildOpts, t.policy)
}

func (s *Service) tryResumeQueuedSubagent(ctx context.Context, sessionID, id string) {
	job, err := s.subagents.ClaimSubagentByID(sessionID, id)
	if err != nil {
		return
	}
	go s.resumeSubagent(ctx, job)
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
	ws := job.Workspace
	if cfg.Workspace != "" {
		ws = cfg.Workspace
	}
	wsCfg := s.workspaceConfig(ws)
	state, err := s.subagents.LoadSubagentState(job.SessionID, child.Status.ID)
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
	eff := wsCfg.Resolved.Effective
	buildOpts := BuildOptions{
		RunID:                     child.Parent.ID,
		MCPServers:                servers,
		Disabled:                  policy.Disabled,
		Mode:                      mode,
		AllowNetwork:              cfg.AllowNetwork && policy.AllowNetwork,
		RestrictProjectExtensions: cfg.RestrictProjectExtensions,
		Protocol:                  cfg.Profile.Protocol,
		ModelName:                 cfg.Profile.Model,
		TrustProject:              wsCfg.Trusted,
		HasProjectConfig:          wsCfg.HasProjectConfig,
		IncludeUserSkills:         wsCfg.HomeDir != "",
		MemoryEnabled:             false,
		RequireReadBefore:         true,
		PreReadPaths:              collectReadPaths(state),
	}
	if wsCfg.HomeDir != "" {
		buildOpts.SpillDir = filepath.Join(wsCfg.HomeDir, "tmp", "outputs", child.Parent.ID+"_"+child.Status.ID)
	}
	if eff.Sandbox != nil {
		buildOpts.WritablePaths = eff.Sandbox.WritablePaths
		buildOpts.ExtraReadDirs = eff.Sandbox.ExtraReadDirs
		buildOpts.RestrictProjectExtensions = buildOpts.RestrictProjectExtensions || eff.Sandbox.RestrictProjectExtensions
	}
	if eff.Web != nil {
		buildOpts.WebSearch = eff.Web.Search
		buildOpts.WebFetch = eff.Web.Fetch
	}
	_, _ = s.executeSubagent(ctx, ws, child, state, buildOpts, policy)
}

func (s *Service) endSubagent(parent Run, status SubagentEvent, phase, detail string, usage *agent.Usage) {
	p := s.acquireProgress(status.ID)
	defer s.releaseProgress(status.ID, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	status.Phase, status.Detail, status.Usage = phase, detail, usage
	if err := s.subagents.EndSubagent(parent, status); err != nil {
		slog.Error("record subagent end", "subagent", status.ID, "error", err)
	}
	p.Partial = Partial{}
	p.text.Reset()
	p.reasoning.Reset()
	s.notifyProgress(status.ID)
	s.wakeWorker()
}

func (s *Service) executeSubagent(ctx context.Context, workspace string, child SubagentJob, state agent.State, opts BuildOptions, policy ToolPolicy) (agent.Result, error) {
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
	env.Tools.Restrict(func(spec agent.Spec) bool {
		if spec.Name == "run_subagent" || spec.Name == "send_subagent_message" || spec.Name == "wait_subagent" || spec.Name == "ask_user" {
			return false
		}
		if opts.Mode == "read-only" && spec.Effect != agent.ReadOnly {
			return false
		}
		return true
	})
	hideDeniedTools(env.Tools, policy.Deny)
	hideDeniedTools(env.Tools, cfg.DeniedTools)
	for _, inherited := range cfg.InheritedAllowedSets {
		applyAllowedToolVisibility(env.Tools, inherited, cfg.ActiveSkillHasSupportingFiles)
	}
	applyAllowedToolVisibility(env.Tools, cfg.AllowedTools, cfg.ActiveSkillHasSupportingFiles)
	subToolset := env.Tools
	wrappedModel := newSwitchableModel(subModel)
	subWS := s.workspaceConfig(workspace)
	subSkillRT := newSkillRuntime(s, Job{Run: child.Parent, Workspace: workspace, Mode: opts.Mode, Profile: profile}, opts.Mode, opts.MCPServers, policy, subWS, subToolset, wrappedModel, false, nil)
	subSkillRT.MarkActive(cfg.ActiveSkillName)
	if env.Skills != nil {
		env.Skills.Bind(subSkillRT)
	}
	activeSkillSet := map[string]bool{}
	if cfg.ActiveSkillName != "" {
		activeSkillSet[cfg.ActiveSkillName] = true
	}

	rolePrompt := cfg.RolePrompt
	if rolePrompt == "" {
		rolePrompt = map[string]string{
			"explore": "You are a read-only exploration subagent. Batch parallel read-only calls to inspect the codebase thoroughly, then return a concise, high-signal report with exact file paths, line numbers, and findings.",
			"review":  "You are a read-only code review subagent. Inspect changes and relevant code, then return a concise list of concrete bugs, security risks, and edge cases with file paths and line numbers.",
			"task":    "You are a focused subtask agent. Complete the delegated subtask cleanly within the workspace, run relevant verification checks, and report the exact changes and test results concisely.",
		}[status.Role]
	}

	var usageMu sync.Mutex
	var totalUsage agent.Usage
	var seq int64
	for _, entry := range state.History {
		seq = max(seq, entry.Seq)
	}
	snapshotWS := ""
	if cfg.Branch == "" && opts.Mode != "read-only" {
		snapshotWS = workspace
	}
	rec := &subagentRecorder{
		s:         s,
		run:       child.Parent,
		workspace: snapshotWS,
		mode:      opts.Mode,
		tools:     subToolset,
		id:        subID,
		seq:       seq,
	}
	// Inherit parent policy, deny rules, extension guardrail hooks, and custom Before hook!
	// Also enforce scoped allowed/denied rules (e.g. shell:go test, apply_patch:docs/**)
	// and any inline skill loaded inside the subagent across both raw and hook-rewritten args.
	// Because subagents cannot pause for interactive approval, Ask verdicts degrade cleanly to Deny.
	subGuard := func(ch agent.Check) (agent.Decision, bool) {
		if opts.Mode == "read-only" && ch.Spec.Effect != agent.ReadOnly {
			return agent.Decision{Verdict: agent.Deny, Reason: "Read-only subagent cannot invoke non-readonly tools."}, true
		}
		if matchesAny(cfg.DeniedTools, ch) {
			return agent.Decision{Verdict: agent.Deny, Reason: "Call denied by subagent disallowedTools rule."}, true
		}
		for _, inherited := range cfg.InheritedAllowedSets {
			if len(inherited) > 0 && !isAllowedSkillSupportCall(activeSkillSet, ch) && !matchesAllow(inherited, ch) {
				return agent.Decision{Verdict: agent.Deny, Reason: fmt.Sprintf("Call denied by inherited skill allowed-tools policy (%s).", strings.Join(inherited, ", "))}, true
			}
		}
		if len(cfg.AllowedTools) > 0 && !isAllowedSkillSupportCall(activeSkillSet, ch) && !matchesAllow(cfg.AllowedTools, ch) {
			return agent.Decision{Verdict: agent.Deny, Reason: fmt.Sprintf("Call denied by subagent allowed-tools policy (%s).", strings.Join(cfg.AllowedTools, ", "))}, true
		}
		return subSkillRT.Check(ch)
	}
	parentBefore := s.beforeHookWithGuard(child.Parent.SessionID, child.Parent.ID, opts.Mode, policy, env.Hooks, subGuard)
	var afterFn agent.AfterToolCall
	if env.Hooks != nil {
		afterFn = func(actx context.Context, c agent.Call, res agent.Result) (agent.Result, error) {
			if extra := env.Hooks.AfterToolCall(actx, child.Parent.SessionID, child.Parent.ID, c, res); strings.TrimSpace(extra) != "" {
				if res.Text != "" {
					res.Text += "\n\n" + extra
				} else {
					res.Text = extra
				}
			}
			return res, nil
		}
	}
	wsEff := subWS.Resolved.Effective
	doomThreshold := 3
	if wsEff.DoomLoopThreshold != nil {
		doomThreshold = *wsEff.DoomLoopThreshold
	}
	var transformFn agent.ContextTransform
	if env.Hooks != nil {
		transformFn = func(tctx context.Context, instructions string, messages []agent.Message) (string, []agent.Message, error) {
			ni, nm := env.Hooks.ContextTransform(tctx, child.Parent.SessionID, child.Parent.ID, instructions, messages)
			return ni, nm, nil
		}
	}
	pendingSubCost := func() float64 {
		usageMu.Lock()
		u := totalUsage
		usageMu.Unlock()
		cost, _, _ := model.EstimateCost(profile.Model, u, wsEff.Pricing)
		return cost
	}
	loop := &agent.Loop{
		Model:    wrappedModel,
		Tools:    subToolset,
		Recorder: rec,
		Observe: func(ev agent.Event) {
			switch e := ev.(type) {
			case agent.TurnStarted:
				status.Phase, status.Turn = "running", e.Turn
				if err := s.subagents.SubagentEvent(child.Parent, status); err != nil {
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
			if opts.Mode == "read-only" && ch.Spec.Effect != agent.ReadOnly {
				return agent.Decision{Verdict: agent.Deny, Reason: "Read-only subagent cannot invoke non-readonly tools."}, nil
			}
			dec, err := parentBefore(bctx, ch)
			if err != nil {
				return dec, err
			}
			if dec.Verdict == agent.Ask {
				reason := dec.Reason
				if reason == "" {
					reason = "Tool requires user approval."
				}
				return agent.Decision{
					Verdict: agent.Deny,
					Reason:  reason + " Subagents cannot pause for interactive approval; report back to the main agent to request permission.",
				}, nil
			}
			return dec, nil
		},
		After:            afterFn,
		TransformContext: transformFn,
		CheckBudget:      s.budgetChecker(child.Parent.ID, wsEff, pendingSubCost),
		Config: agent.Config{
			Instructions:      rolePrompt + "\n\n" + env.Instructions,
			ToolInstructions:  env.ToolInstructions,
			LedgerUpdater:     UpdateWorkLedger,
			ClassifyStep:      ClassifyStep,
			OutputSpillDir:    opts.SpillDir,
			MaxContinuations:  1,
			Window:            profile.Context,
			Output:            profile.Output,
			MaxTurns:          maxTurns,
			TurnBudgetWarn:    2,
			DoomLoopThreshold: doomThreshold,
			FinalSummary:      true,
		},
	}

	_, runErr := loop.Run(ctx, state)
	usageMu.Lock()
	u := totalUsage
	usageMu.Unlock()
	var usagePtr *agent.Usage
	if !u.Empty() {
		usagePtr = &u
		pricedParent := child.Parent
		pricedParent.Model = profile.Model
		if rollErr := s.accounting.AddRunUsage(pricedParent, u); rollErr != nil {
			slog.Warn("roll up subagent usage", "subagent", subID, "error", rollErr)
		}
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
	if len(summary) > 16000 {
		head := strings.ToValidUTF8(summary[:4800], "")
		tail := strings.ToValidUTF8(summary[len(summary)-11200:], "")
		summary = head + "\n\n... [summary truncated: showing head+tail] ...\n\n" + tail
	}
	status.Summary = truncateLabel(summary, 300)
	header := fmt.Sprintf("[subagent:%s · model:%s · turns:%d · id:%s]\n", status.Role, profile.Model, turns, subID)
	if cfg.Branch != "" {
		header += fmt.Sprintf("[worktree: %s · branch: %s]\n", workspace, cfg.Branch)
	}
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
