package run

import (
	"context"
	"slices"

	"cobo.local/agent/internal/agent"
)

type interruptError struct{ err error }

func (e interruptError) Error() string { return e.err.Error() }
func (e interruptError) Unwrap() error { return e.err }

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
	if !slices.Contains(policy.Disabled, "run_subagent") {
		allTools := make([]agent.Tool, 0, len(env.Tools.Specs())+2)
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
		if !slices.Contains(policy.Disabled, "send_subagent_message") {
			allTools = append(allTools, subagentMessageTool{s: s, sessionID: j.SessionID})
		}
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
