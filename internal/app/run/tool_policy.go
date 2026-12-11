package run

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/xcfyl/cobo/internal/agent"
)

func (s *Service) beforeHook(sessionID, runID, mode string, policy ToolPolicy, hooks LifecycleHooks) agent.BeforeToolCall {
	return s.beforeHookWithGuard(sessionID, runID, func() string { return mode }, policy, hooks, nil)
}

func (s *Service) beforeHookWithGuard(sessionID, runID string, modeFn func() string, policy ToolPolicy, hooks LifecycleHooks, extraGuard func(agent.Check) (agent.Decision, bool)) agent.BeforeToolCall {
	s.gate.Lock()
	custom := s.before
	s.gate.Unlock()

	return func(ctx context.Context, check agent.Check) (agent.Decision, error) {
		original := check.Call.Args
		guard := func() (agent.Decision, error) {
			mode := ""
			if modeFn != nil {
				mode = modeFn()
			}
			decision, err := guardToolCall(ctx, mode, policy, check)
			if err != nil || decision.Verdict != agent.Allow {
				return decision, err
			}
			if extraGuard != nil {
				if gd, blocked := extraGuard(check); blocked {
					return gd, nil
				}
			}
			return decision, nil
		}
		if decision, err := guard(); err != nil || decision.Verdict != agent.Allow {
			return decision, err
		}
		if check.Call.Name == "ask_user" && !check.Approved {
			return agent.Decision{Verdict: agent.Ask, Kind: "question", Reason: "The agent asked clarifying question(s)."}, nil
		}

		// A hook can change an unapproved call. Every rewrite is subject to the
		// same hard checks, and an approved call keeps the arguments shown to the user.
		applyRewrite := func(args json.RawMessage) (agent.Decision, error) {
			if len(args) == 0 || check.Approved || bytes.Equal(check.Call.Args, args) {
				return agent.Decision{Verdict: agent.Allow}, nil
			}
			args = bytes.TrimSpace(args)
			if len(args) == 0 || args[0] != '{' || !json.Valid(args) {
				return agent.Decision{Verdict: agent.Deny, Reason: "Invalid arguments returned by a before-tool hook."}, nil
			}
			check.Call.Args = args
			return guard()
		}
		withArgs := func(decision agent.Decision) agent.Decision {
			decision.UpdatedArgs = nil
			if !bytes.Equal(check.Call.Args, original) {
				decision.UpdatedArgs = check.Call.Args
			}
			return decision
		}

		extensionDecision := agent.Decision{Verdict: agent.Allow}
		if hooks != nil {
			decision, err := hooks.BeforeToolCall(ctx, sessionID, runID, check)
			if err != nil || decision.Verdict == agent.Deny {
				return decision, err
			}
			if guarded, err := applyRewrite(decision.UpdatedArgs); err != nil || guarded.Verdict != agent.Allow {
				return guarded, err
			}
			extensionDecision = decision
		}
		if s.isAllowed(sessionID, policy, check) {
			return withArgs(agent.Decision{Verdict: agent.Allow}), nil
		}
		if extensionDecision.Verdict == agent.Ask {
			return withArgs(extensionDecision), nil
		}
		ask := agent.Decision{Verdict: agent.Ask, Reason: "Approval required by tool policy."}
		if matchesAny(policy.RequireApproval, check) {
			return withArgs(ask), nil
		}
		destructiveAsk := agent.Decision{Verdict: agent.Ask, Reason: "Approval required because this tool is marked destructive."}
		if check.Spec.Destructive {
			return withArgs(destructiveAsk), nil
		}
		if custom == nil {
			return withArgs(agent.Decision{Verdict: agent.Allow}), nil
		}
		decision, err := custom(ctx, check)
		if err != nil || decision.Verdict == agent.Deny {
			return decision, err
		}
		if guarded, err := applyRewrite(decision.UpdatedArgs); err != nil || guarded.Verdict != agent.Allow {
			return guarded, err
		}
		if decision.Verdict == agent.Allow && !s.isAllowed(sessionID, policy, check) {
			if matchesAny(policy.RequireApproval, check) {
				decision = ask
			} else if check.Spec.Destructive {
				decision = destructiveAsk
			}
		}
		return withArgs(decision), nil
	}
}

func guardToolCall(ctx context.Context, mode string, policy ToolPolicy, check agent.Check) (agent.Decision, error) {
	if decision, err := defaultBeforeToolCall(ctx, check); err != nil || decision.Verdict != agent.Allow {
		return decision, err
	}
	if mode == "read-only" && check.Spec.Effect == agent.Writes {
		return agent.Decision{Verdict: agent.Deny, Reason: "Session is in read-only (Plan) mode. Switch to workspace-write or full-access with /permission before editing files."}, nil
	}
	if matchesAny(policy.Deny, check) {
		return agent.Decision{Verdict: agent.Deny, Reason: "Call denied by tool policy deny rule."}, nil
	}
	return agent.Decision{Verdict: agent.Allow}, nil
}

// hideDeniedTools removes unconditionally denied tools (e.g. bare tool names,
// "writes", "external", "mcp:server:*") from the model's visible catalog while
// keeping Lookup and Digests intact for runtime policy enforcement and resume.
// Argument-scoped rules (e.g. "shell:rm", "edit_file:*.env") do not match an
// empty Call.Args and therefore stay visible.
func hideDeniedTools(tools *agent.Toolset, deny []string) {
	if tools == nil || len(deny) == 0 {
		return
	}
	rules := append([]string(nil), deny...)
	tools.FilterModelTools(func(spec agent.Spec) bool {
		return !matchesAny(rules, agent.Check{Call: agent.Call{Name: spec.Name}, Spec: spec})
	})
}
