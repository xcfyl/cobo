package run

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"

	"cobo.local/agent/internal/agent"
)

// collectReadPaths extracts workspace-relative paths previously read, edited,
// or patched in the durable session history so RequireReadBefore remains seamless
// across approval pauses, daemon restarts, and follow-up runs in the same session.
func collectReadPaths(state agent.State) []string {
	history := state.History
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
			if effective := state.RewrittenArgs[c.ID]; len(effective) != 0 {
				c.Args = effective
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
	prep, err := s.prepareRun(j)
	if err != nil {
		return agent.Outcome{}, nil, err
	}
	env, err := s.tools.Build(ctx, j.Workspace, prep.build)
	if err != nil {
		if prep.resumed {
			return agent.Outcome{}, nil, interruptError{err}
		}
		return agent.Outcome{}, nil, err
	}
	if env.Cleanup != nil {
		defer env.Cleanup()
	}
	if err := s.addSessionTools(j, prep, &env); err != nil {
		return agent.Outcome{}, env.Hooks, err
	}
	hideDeniedTools(env.Tools, prep.policy.Deny)

	state := prep.state
	eff := prep.workspace.Resolved.Effective

	if !prep.resumed {
		if err := s.runs.SaveTools(j.ID, ToolSnapshot{
			Digests:    env.Tools.Digests(),
			MCPServers: prep.build.MCPServers,
			Policy:     prep.policy,
			Mode:       prep.build.Mode,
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
	if env.Hooks != nil && !prep.resumed {
		if state.Turns == 0 {
			env.Hooks.SessionStart(ctx, j.SessionID, j.ID)
		}
		if latestPrompt != "" {
			env.Hooks.UserPromptSubmit(ctx, j.SessionID, j.ID, latestPrompt)
		}
	}

	initRatio := 1.0
	if r, rErr := s.accounting.TokenRatio(j.SessionID); rErr == nil && r >= 0.5 && r <= 2.0 {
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
		mode:      prep.build.Mode,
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

	runCtx := agent.WithSessionCacheKey(ctx, j.SessionID)
	loop := &agent.Loop{
		Model:            prep.model,
		Tools:            env.Tools,
		Recorder:         rec,
		Observe:          rec.observe,
		Before:           s.beforeHook(j.SessionID, j.ID, prep.build.Mode, prep.policy, env.Hooks),
		After:            afterFn,
		OnStop:           stopFn,
		TransformContext: transformFn,
		CheckBudget:      s.budgetChecker(j.ID, eff, nil),
		Config: agent.Config{
			Instructions:      env.Instructions,
			ToolInstructions:  env.ToolInstructions,
			LedgerUpdater:     UpdateWorkLedger,
			ClassifyStep:      ClassifyStep,
			CompactModel:      prep.compactModel,
			OutputSpillDir:    prep.build.SpillDir,
			InitialRatio:      initRatio,
			MaxContinuations:  2,
			Window:            prep.profile.Context,
			Output:            prep.profile.Output,
			MaxTurns:          maxTurns,
			FinalSummary:      true,
			TurnBudgetWarn:    3,
			MaxParallel:       maxParallel,
			DoomLoopThreshold: doomThreshold,
			DynamicContext: func() string {
				todos, tErr := s.sessionTools.Todos(j.SessionID)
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
