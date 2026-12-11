package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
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
		if p == "" || strings.HasPrefix(p, "@spill/") || seen[p] {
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
			case "read_file", "edit_file", "write_file":
				var a struct {
					Path string `json:"path"`
				}
				if json.Unmarshal(c.Args, &a) == nil {
					add(a.Path)
				}
			case "apply_patch":
				paths, _ := extractApplyPatchPaths(c.Args, false)
				for _, p := range paths {
					add(p)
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
	wrappedModel := newSwitchableModel(prep.model)
	skillRT := newSkillRuntime(s, j, prep.build.Mode, prep.build.MCPServers, prep.policy, prep.workspace, env.Tools, wrappedModel, true, func(grants []SkillGrant) error {
		return s.runs.SaveActiveSkills(j.ID, grants)
	})
	if env.Skills != nil {
		env.Skills.Bind(skillRT)
	}
	if err := s.addSessionTools(j, prep, &env, skillRT); err != nil {
		return agent.Outcome{}, env.Hooks, err
	}
	hideDeniedTools(env.Tools, prep.policy.Deny)

	state := prep.state
	eff := prep.workspace.Resolved.Effective

	var lastSeq int64
	lastUserIdx := -1
	var latestPrompt string
	for i := len(state.History) - 1; i >= 0; i-- {
		if lastSeq == 0 && state.History[i].Role == "assistant" {
			lastSeq = state.History[i].Seq
		}
		if lastUserIdx < 0 && state.History[i].Role == "user" {
			lastUserIdx = i
			latestPrompt = state.History[i].Text
		}
	}
	var startSeq int64
	if prep.resumed {
		startSeq = j.Tools.StartSeq
	} else if lastUserIdx >= 0 {
		startSeq = state.History[lastUserIdx].Seq
	}
	if !prep.resumed {
		if err := s.runs.SaveTools(j.ID, ToolSnapshot{
			Digests:    env.Tools.Digests(),
			MCPServers: prep.build.MCPServers,
			Policy:     prep.policy,
			Mode:       prep.build.Mode,
			StartSeq:   startSeq,
		}); err != nil {
			return agent.Outcome{}, env.Hooks, err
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

	liveMode := prep.build.ModeFunc
	if liveMode == nil {
		liveMode = func() string { return prep.build.Mode }
	}
	rec := &journal{
		ctx:     ctx,
		s:       s,
		r:       j.Run,
		tools:   env.Tools,
		hooks:   env.Hooks,
		turn:    state.Turns,
		lastSeq: lastSeq,
		undo:    s.newUndoRecorder(j.Run, j.Workspace, liveMode, eff.Snapshot),
	}
	defer rec.undo.finish(ctx)
	runCtx := agent.WithSessionCacheKey(ctx, j.SessionID)

	if prep.resumed {
		if err := skillRT.Restore(j.Tools.ActiveSkills); err != nil {
			return agent.Outcome{}, env.Hooks, interruptError{err}
		}
		if startSeq > 0 {
			for i := range state.History {
				if state.History[i].Role == "user" && state.History[i].Seq == startSeq {
					if slashName, slashArgs, ok := ParseSlashSkill(state.History[i].Text); ok {
						if env.Skills == nil {
							return agent.Outcome{}, env.Hooks, interruptError{fmt.Errorf("restore skill %q: skill unavailable (check workspace trust)", slashName)}
						}
						expanded, spec, err := env.Skills.Expand(slashName, slashArgs)
						if err != nil {
							return agent.Outcome{}, env.Hooks, interruptError{fmt.Errorf("restore skill %q: %w", slashName, err)}
						}
						if strings.EqualFold(strings.TrimSpace(spec.Context), "fork") {
							return agent.Outcome{}, env.Hooks, interruptError{fmt.Errorf("forked skill %q was interrupted before completion; re-run /skill:%s to retry", spec.Name, spec.Name)}
						}
						state.History[i].Text = formatSkillHeader(spec, spec.Model) + expanded
					}
					break
				}
			}
		}
	} else if lastUserIdx >= 0 {
		if slashName, slashArgs, ok := ParseSlashSkill(latestPrompt); ok {
			if env.Skills == nil {
				return agent.Outcome{}, env.Hooks, fmt.Errorf("skill %q is unavailable (if it is a project skill, trust this workspace first)", slashName)
			}
			expanded, spec, err := env.Skills.Expand(slashName, slashArgs)
			if err != nil {
				return agent.Outcome{}, env.Hooks, fmt.Errorf("load skill %q: %w", slashName, err)
			}
			if !spec.UserInvocable {
				return agent.Outcome{}, env.Hooks, model.InputError("skill " + slashName + " is not user-invocable")
			}
			act := SkillActivation{
				CallID:    "skill_" + j.ID,
				Spec:      spec,
				Body:      expanded,
				Arguments: slashArgs,
			}
			if strings.EqualFold(strings.TrimSpace(spec.Context), "fork") {
				res, forkErr := skillRT.RunFork(runCtx, act)
				if forkErr != nil {
					return agent.Outcome{}, env.Hooks, forkErr
				}
				if res.Status != agent.Completed {
					msg := strings.TrimSpace(res.Text)
					if msg == "" {
						msg = fmt.Sprintf("forked skill %q ended with status %s", spec.Name, res.Status)
					}
					return agent.Outcome{}, env.Hooks, errors.New(msg)
				}
				if _, replyErr := rec.Reply(agent.Message{Role: "assistant", Text: res.Text}); replyErr != nil {
					return agent.Outcome{}, env.Hooks, replyErr
				}
				return agent.Outcome{Kind: agent.Finished}, env.Hooks, nil
			}
			resolvedModel, actErr := skillRT.ActivateInline(act)
			if actErr != nil {
				return agent.Outcome{}, env.Hooks, actErr
			}
			state.History[lastUserIdx].Text = formatSkillHeader(spec, resolvedModel) + expanded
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

	baseInstructions := env.Instructions
	if initGoal, initVerify := s.SessionGoal(j.SessionID, j.Goal, j.GoalVerify); initGoal != "" {
		baseInstructions += "\n\n" + formatActiveGoalNotice(initGoal, initVerify)
	}

	loop := &agent.Loop{
		Model:            wrappedModel,
		Tools:            env.Tools,
		Recorder:         rec,
		Observe:          rec.observe,
		Before:           s.beforeHookWithGuard(j.SessionID, j.ID, liveMode, prep.policy, env.Hooks, skillRT.Check),
		After:            afterFn,
		OnStop:           stopFn,
		TransformContext: transformFn,
		CheckBudget:      s.budgetChecker(j.ID, eff, nil),
		Config: agent.Config{
			Instructions:      baseInstructions,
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
				var blocks []string
				if cur := liveMode(); cur != "" && cur != prep.build.Mode {
					blocks = append(blocks, formatLiveModeNotice(cur))
				}
				if g, gv := s.SessionGoal(j.SessionID, j.Goal, j.GoalVerify); g != "" {
					blocks = append(blocks, formatActiveGoalNotice(g, gv))
				}
				if todos, tErr := s.sessionTools.Todos(j.SessionID); tErr == nil && len(todos) > 0 {
					blocks = append(blocks, FormatTodos(todos))
				}
				return strings.Join(blocks, "\n\n")
			},
		},
	}
	outcome, runErr := loop.Run(runCtx, state)
	return outcome, env.Hooks, runErr
}

func formatLiveModeNotice(mode string) string {
	desc := mode
	switch mode {
	case "read-only":
		desc = "read-only (Plan Mode — filesystem writes are blocked)"
	case "workspace-write":
		desc = "workspace-write (writes limited to workspace, /tmp, private $TMPDIR, and caches)"
	case "full-access":
		desc = "full-access (OS sandbox disabled; full host filesystem and shell access active)"
	}
	return "## Live Execution Mode Update\n- The user switched this session's execution mode to: " + desc + ". Follow this updated mode immediately."
}

func formatActiveGoalNotice(goal, verifyCmd string) string {
	var b strings.Builder
	b.WriteString("## Active Session Goal\n")
	b.WriteString("- Objective: " + goal + "\n")
	if verifyCmd != "" {
		b.WriteString("- Verification check: `" + verifyCmd + "`\n")
	}
	b.WriteString("- Keep working thoroughly until the objective is verified and complete. Do not stop prematurely; if blocked by permissions, ambiguity, or external dependencies, report the exact blocker clearly.")
	return b.String()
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
