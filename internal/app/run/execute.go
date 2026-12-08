package run

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"cobo.local/agent/internal/adapters/provider"
	"cobo.local/agent/internal/agent"
)

// collectReadPaths extracts workspace-relative paths previously read, edited,
// or patched in the durable session history so RequireReadBefore remains seamless
// across approval pauses, daemon restarts, and follow-up runs in the same session.
func collectReadPaths(history []agent.Entry) []string {
	completed := make(map[string]bool)
	for _, e := range history {
		if e.Role == "tool" && e.CallID != "" && !e.Failed {
			completed[e.CallID] = true
		}
	}
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || strings.HasPrefix(p, "@spill/") || filepath.IsAbs(p) || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, e := range history {
		if e.Role != "assistant" {
			continue
		}
		for _, c := range e.Calls {
			if !completed[c.ID] {
				continue
			}
			switch c.Name {
			case "read_file", "edit_file":
				var a struct {
					Path string `json:"path"`
				}
				if json.Unmarshal(c.Args, &a) == nil {
					add(a.Path)
				}
			case "apply_patch":
				var a struct {
					Files []struct {
						Path     string `json:"path"`
						RenameTo string `json:"renameTo"`
					} `json:"files"`
					Patch string `json:"patch"`
				}
				if json.Unmarshal(c.Args, &a) == nil {
					for _, f := range a.Files {
						add(f.Path)
						add(f.RenameTo)
					}
					for _, line := range strings.Split(a.Patch, "\n") {
						for _, pfx := range []string{"*** Add File: ", "*** Update File: ", "*** Move to: "} {
							if strings.HasPrefix(line, pfx) {
								add(strings.TrimPrefix(line, pfx))
							}
						}
					}
				}
			}
		}
	}
	return out
}

type interruptError struct{ err error }

func (e interruptError) Error() string { return e.err.Error() }
func (e interruptError) Unwrap() error { return e.err }

func unionStr(base, extra []string) []string {
	out := append([]string(nil), base...)
	seen := make(map[string]bool, len(out))
	for _, s := range out {
		seen[s] = true
	}
	for _, s := range extra {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func (s *Service) execute(ctx context.Context, j Job) (agent.Outcome, LifecycleHooks, error) {
	resumed := j.Tools != nil && len(j.Tools.Digests) > 0
	wsCfg := s.workspaceConfig(j.Workspace)
	eff := wsCfg.Resolved.Effective

	profile := j.Profile
	if profile.ReasoningEffort == "" && eff.ReasoningEffort != "" {
		profile.ReasoningEffort = eff.ReasoningEffort
	}
	if profile.ThinkingBudget == 0 && eff.ThinkingBudget != nil {
		profile.ThinkingBudget = *eff.ThinkingBudget
	}
	m, err := s.models.Open(profile)
	if err != nil {
		if resumed {
			return agent.Outcome{}, nil, interruptError{err}
		}
		return agent.Outcome{}, nil, err
	}
	var compactModel agent.Model
	if cmRef := strings.TrimSpace(eff.CompactModel); cmRef != "" {
		if cp, cpErr := s.models.ResolveProfile(cmRef); cpErr == nil {
			if cm, cmErr := s.models.Open(cp); cmErr == nil {
				compactModel = cm
			}
		}
	}

	var mcpServers []MCPServer
	var policy ToolPolicy
	mode := j.Mode
	if mode == "" {
		mode = eff.Mode
	}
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
		// Merge layered config.json policy restrictions (project/local/default).
		if eff.Policy != nil {
			policy.Disabled = unionStr(policy.Disabled, eff.Policy.Disabled)
			policy.Deny = unionStr(policy.Deny, eff.Policy.Deny)
			policy.RequireApproval = unionStr(policy.RequireApproval, eff.Policy.RequireApproval)
			policy.Allow = unionStr(policy.Allow, eff.Policy.Allow)
			if eff.AllowNetwork() {
				policy.AllowNetwork = true
			}
		}
	}
	if !slices.Contains(policy.RequireApproval, "skill_manage") && !slices.Contains(policy.Allow, "skill_manage") {
		policy.RequireApproval = append(policy.RequireApproval, "skill_manage")
	}

	var profileLabels []string
	if profs, _, pErr := s.models.Profiles(); pErr == nil {
		for _, p := range profs {
			profileLabels = append(profileLabels, fmt.Sprintf("%s (%s: %s)", p.ID, p.Name, p.Model))
		}
	}
	spillDir := ""
	if wsCfg.HomeDir != "" {
		spillDir = filepath.Join(wsCfg.HomeDir, "tmp", "outputs", j.ID)
	}
	var writablePaths, extraReadDirs []string
	if eff.Sandbox != nil {
		writablePaths = eff.Sandbox.WritablePaths
		extraReadDirs = eff.Sandbox.ExtraReadDirs
	}
	memEnabled := eff.Memory == nil || eff.Memory.Enabled == nil || *eff.Memory.Enabled
	memMaxBytes := 8192
	if eff.Memory != nil && eff.Memory.MaxIndexBytes != nil && *eff.Memory.MaxIndexBytes > 0 {
		memMaxBytes = *eff.Memory.MaxIndexBytes
	}

	state, err := s.runs.LoadState(j.ID, j.SessionID)
	if err != nil {
		return agent.Outcome{}, nil, err
	}
	state.History = completeHistory(state.History, state.Open)

	deferBuiltins := eff.DeferBuiltinTools == nil || *eff.DeferBuiltinTools
	buildOpts := BuildOptions{
		RunID:               j.ID,
		MCPServers:          mcpServers,
		Disabled:            policy.Disabled,
		Mode:                mode,
		AllowNetwork:        policy.AllowNetwork,
		Protocol:            profile.Protocol,
		ModelName:           profile.Model,
		Profiles:            profileLabels,
		TrustProject:        wsCfg.Trusted,
		HasProjectConfig:    wsCfg.HasProjectConfig,
		IgnoredUntrusted:    wsCfg.Resolved.IgnoredUntrusted,
		WritablePaths:       writablePaths,
		ExtraReadDirs:       extraReadDirs,
		SpillDir:            spillDir,
		MemoryEnabled:       memEnabled,
		MemoryMaxIndexBytes: memMaxBytes,
		IncludeUserSkills:   wsCfg.HomeDir != "",
		RequireReadBefore:   true,
		PreReadPaths:        collectReadPaths(state.History),
		DeferBuiltinTools:   deferBuiltins,
		LSP:                 eff.LSP,
	}
	if eff.Web != nil {
		buildOpts.WebSearch = eff.Web.Search
		buildOpts.WebFetch = eff.Web.Fetch
	}
	env, err := s.tools.Build(ctx, j.Workspace, buildOpts)
	if err != nil {
		if resumed {
			return agent.Outcome{}, nil, interruptError{err}
		}
		return agent.Outcome{}, nil, err
	}
	if env.Cleanup != nil {
		defer env.Cleanup()
	}

	var extraTools []agent.Tool
	customAgents := DiscoverCustomAgents(j.Workspace, wsCfg.HomeDir)
	if !slices.Contains(policy.Disabled, "run_subagent") {
		extraTools = append(extraTools, subagentTool{
			s:            s,
			job:          j,
			mode:         mode,
			mcpServers:   mcpServers,
			policy:       policy,
			wsCfg:        wsCfg,
			customAgents: customAgents,
		})
		if !slices.Contains(policy.Disabled, "send_subagent_message") {
			extraTools = append(extraTools, maybeDeferTool(subagentMessageTool{s: s, sessionID: j.SessionID}, deferBuiltins))
		}
		if !slices.Contains(policy.Disabled, "wait_subagent") {
			extraTools = append(extraTools, maybeDeferTool(waitSubagentTool{s: s, sessionID: j.SessionID}, deferBuiltins))
		}
	}
	if !slices.Contains(policy.Disabled, "todo") {
		extraTools = append(extraTools, todoTool{s: s, r: j.Run})
	}
	if !slices.Contains(policy.Disabled, "ask_user") {
		extraTools = append(extraTools, askUserTool{})
	}
	if !slices.Contains(policy.Disabled, "session_search") {
		extraTools = append(extraTools, maybeDeferTool(sessionSearchTool{s: s, workspace: j.Workspace}, deferBuiltins))
	}
	if err := env.Tools.Add(extraTools...); err != nil {
		return agent.Outcome{}, env.Hooks, err
	}
	if deferBuiltins {
		var extraDef []string
		for _, t := range extraTools {
			if sp := t.Spec(); sp.Deferred {
				extraDef = append(extraDef, sp.Name)
			}
		}
		if len(extraDef) > 0 {
			env.Instructions += "\n- Deferred session tools (call search_tools to activate): " + strings.Join(extraDef, ", ")
		}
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
	var lastSeq int64
	var latestPrompt string
	for i := len(state.History) - 1; i >= 0; i-- {
		if lastSeq == 0 && state.History[i].Role == "assistant" {
			lastSeq = state.History[i].Seq
		}
		if latestPrompt == "" && state.History[i].Role == "user" {
			latestPrompt = state.History[i].Text
		}
	}
	if env.Hooks != nil && !resumed {
		if state.Turns == 0 {
			env.Hooks.SessionStart(ctx, j.SessionID, j.ID)
		}
		if latestPrompt != "" {
			env.Hooks.UserPromptSubmit(ctx, j.SessionID, j.ID, latestPrompt)
		}
	}

	initRatio := 1.0
	if r, rErr := s.runs.TokenRatio(j.SessionID); rErr == nil && r >= 0.5 && r <= 2.0 {
		initRatio = r
	}
	maxTurns := 100
	if eff.MaxTurns != nil && *eff.MaxTurns > 0 {
		maxTurns = *eff.MaxTurns
	}
	maxParallel := 4
	if eff.MaxParallel != nil && *eff.MaxParallel > 0 {
		maxParallel = *eff.MaxParallel
	}
	doomThreshold := 3
	if eff.DoomLoopThreshold != nil {
		doomThreshold = *eff.DoomLoopThreshold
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
	var afterFn agent.AfterToolCall
	var stopFn agent.StopHook
	var transformFn agent.ContextTransform
	if env.Hooks != nil {
		afterFn = func(actx context.Context, c agent.Call, res agent.Result) (agent.Result, error) {
			extra := env.Hooks.AfterToolCall(actx, j.SessionID, j.ID, c, res)
			if strings.TrimSpace(extra) != "" {
				if res.Text != "" {
					res.Text += "\n\n" + extra
				} else {
					res.Text = extra
				}
			}
			return res, nil
		}
		stopFn = func(sctx context.Context, st agent.State, rep agent.Reply) (string, error) {
			return env.Hooks.Stop(sctx, j.SessionID, j.ID, st.Turns, rep.Text), nil
		}
		transformFn = func(tctx context.Context, instructions string, messages []agent.Message) (string, []agent.Message, error) {
			ni, nm := env.Hooks.ContextTransform(tctx, j.SessionID, j.ID, instructions, messages)
			return ni, nm, nil
		}
	}

	runCtx := provider.WithSessionCacheKey(ctx, j.SessionID)
	loop := &agent.Loop{
		Model:            m,
		Tools:            env.Tools,
		Recorder:         rec,
		Observe:          rec.observe,
		Before:           s.beforeHook(j.SessionID, j.ID, mode, policy, env.Hooks),
		After:            afterFn,
		OnStop:           stopFn,
		TransformContext: transformFn,
		CheckBudget:      s.budgetChecker(j.ID, eff, nil),
		Config: agent.Config{
			Instructions:      env.Instructions,
			CompactModel:      compactModel,
			OutputSpillDir:    spillDir,
			InitialRatio:      initRatio,
			MaxContinuations:  2,
			Window:            profile.Context,
			Output:            profile.Output,
			MaxTurns:          maxTurns,
			MaxParallel:       maxParallel,
			DoomLoopThreshold: doomThreshold,
			DynamicContext: func() string {
				todos, tErr := s.runs.Todos(j.SessionID)
				if tErr != nil || len(todos) == 0 {
					return ""
				}
				return FormatTodos(todos)
			},
		},
	}
	outcome, runErr := loop.Run(runCtx, state)
	return outcome, env.Hooks, runErr
}

type deferredRunTool struct {
	inner agent.Tool
	spec  agent.Spec
}

func (d deferredRunTool) Spec() agent.Spec { return d.spec }
func (d deferredRunTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return d.inner.Run(ctx, inv)
}

func maybeDeferTool(t agent.Tool, enabled bool) agent.Tool {
	if !enabled {
		return t
	}
	sp := t.Spec()
	sp.Deferred = true
	return deferredRunTool{inner: t, spec: sp}
}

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
