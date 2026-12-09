package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/agent/agenttest"
)

func TestApprovedArgumentsStayFixedAcrossResumesAndScheduling(t *testing.T) {
	for _, parallel := range []int{1, 4} {
		t.Run(fmt.Sprint(parallel), func(t *testing.T) {
			original := json.RawMessage(`{"path":"proposed.txt"}`)
			approved := json.RawMessage(`{"path":"approved.txt"}`)
			tool := &agenttest.Tool{
				ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
				RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
					return agent.Result{Text: string(inv.Args)}, nil
				},
			}
			model := &agenttest.Model{Steps: []agenttest.Step{
				{Reply: agent.Reply{Calls: []agent.Call{
					{Name: "read", Args: json.RawMessage(`{}`)},
					{Name: "read", Args: original},
					{Name: "read", Args: json.RawMessage(`{}`)},
				}}},
				{Reply: agent.Reply{Text: "done"}},
			}}
			rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "read"})
			cfg := baseConfig()
			cfg.MaxParallel = parallel
			loop := agent.Loop{Model: model, Tools: mustToolset(t, tool), Recorder: rec, Config: cfg,
				Before: func(_ context.Context, check agent.Check) (agent.Decision, error) {
					if check.Approved {
						if string(check.Call.Args) != string(approved) {
							return agent.Decision{}, errors.New("approval recheck received other arguments")
						}
						return agent.Decision{Verdict: agent.Allow, UpdatedArgs: json.RawMessage(`{"path":"unexpected.txt"}`)}, nil
					}
					if string(check.Call.Args) == string(original) {
						return agent.Decision{Verdict: agent.Ask, UpdatedArgs: approved}, nil
					}
					return agent.Decision{Verdict: agent.Allow}, nil
				},
			}
			out, err := loop.Run(t.Context(), rec.State(nil))
			if err != nil || out.Kind != agent.Paused || rec.Calls[0].Terminal != agent.Completed || string(rec.Calls[1].EffectiveArgs) != string(approved) || rec.Calls[2].Status != agent.Pending {
				t.Fatalf("unexpected approval boundary for parallel=%d: %+v (%v)", parallel, out, err)
			}
			if err := rec.Answer(out.Approval, agent.Answer{Approve: true}); err != nil {
				t.Fatal(err)
			}
			out, err = loop.Run(t.Context(), rec.State(nil))
			if err != nil || out.Kind != agent.Finished {
				t.Fatalf("resume: %+v (%v)", out, err)
			}
			if string(rec.Calls[1].Call.Args) != string(original) || string(rec.Calls[1].EffectiveArgs) != string(approved) || rec.Entries[3].Text != string(approved) {
				t.Fatalf("original, approved and executed arguments diverged: %+v (%+v)", rec.Calls[1], rec.Entries)
			}
		})
	}
}
