package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
)

type s3Model struct {
	turn atomic.Int32
	fn   func(turn int, system string, msgs []agent.Message) (agent.Reply, error)
}

func (m *s3Model) Generate(_ context.Context, system string, msgs []agent.Message, _ []agent.Spec, _ func(agent.Fragment)) (agent.Reply, error) {
	return m.fn(int(m.turn.Add(1)), system, msgs)
}

type s3Tool struct {
	spec agent.Spec
	fn   func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t s3Tool) Spec() agent.Spec { return t.spec }
func (t s3Tool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.fn(ctx, inv)
}

func TestDoomLoopWarnsAndHaltsIdenticalStagnantCalls(t *testing.T) {
	var seenWarning atomic.Bool
	model := &s3Model{
		fn: func(turn int, _ string, msgs []agent.Message) (agent.Reply, error) {
			for _, m := range msgs {
				if m.Role == "tool" && strings.Contains(m.Text, "[doom-loop warning]") {
					seenWarning.Store(true)
				}
			}
			// Repeat the exact same arguments with alternating JSON key order.
			args := `{"path":"a.go","start":1}`
			if turn%2 == 0 {
				args = `{"start":1,"path":"a.go"}`
			}
			return agent.Reply{
				Calls: []agent.Call{{Name: "probe", Args: json.RawMessage(args)}},
			}, nil
		},
	}
	tool := s3Tool{
		spec: agent.Spec{
			Name:   "probe",
			Effect: agent.ReadOnly,
			Schema: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"start":{"type":"integer"}}}`),
		},
		fn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Status: agent.Completed, Text: "identical-output"}, nil
		},
	}
	rec := &agenttest.Recorder{}
	cfg := baseConfig()
	cfg.DoomLoopThreshold = 3
	cfg.MaxTurns = 20
	loop := &agent.Loop{Model: model, Tools: mustToolset(t, tool), Recorder: rec, Config: cfg}
	_, err := loop.Run(context.Background(), rec.State(nil))
	if !errors.Is(err, agent.ErrDoomLoop) {
		t.Fatalf("expected ErrDoomLoop, got %v", err)
	}
	if !seenWarning.Load() {
		t.Fatal("expected doom-loop warning injected before hard halt")
	}
}

func TestDoomLoopAllowsPollingWithChangingOutput(t *testing.T) {
	var callNum atomic.Int32
	model := &s3Model{
		fn: func(turn int, _ string, _ []agent.Message) (agent.Reply, error) {
			if turn <= 5 {
				return agent.Reply{
					Calls: []agent.Call{{Name: "poll", Args: json.RawMessage(`{"id":"t1"}`)}},
				}, nil
			}
			return agent.Reply{Text: "done polling"}, nil
		},
	}
	tool := s3Tool{
		spec: agent.Spec{
			Name:   "poll",
			Effect: agent.ReadOnly,
			Schema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
		},
		fn: func(context.Context, agent.Invocation) (agent.Result, error) {
			n := callNum.Add(1)
			return agent.Result{Status: agent.Completed, Text: strings.Repeat("x", int(n))}, nil
		},
	}
	rec := &agenttest.Recorder{}
	cfg := baseConfig()
	cfg.DoomLoopThreshold = 3
	loop := &agent.Loop{Model: model, Tools: mustToolset(t, tool), Recorder: rec, Config: cfg}
	out, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("changing output must not trip doom-loop: out=%+v err=%v", out, err)
	}
}

func TestDoomLoopHaltsConsecutiveToolFailures(t *testing.T) {
	model := &s3Model{
		fn: func(turn int, _ string, _ []agent.Message) (agent.Reply, error) {
			return agent.Reply{
				Calls: []agent.Call{{Name: "bad", Args: json.RawMessage(fmt.Sprintf(`{"n":%d}`, turn))}},
			}, nil
		},
	}
	tool := s3Tool{
		spec: agent.Spec{
			Name:   "bad",
			Effect: agent.Writes,
			Schema: json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}}}`),
		},
		fn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Status: agent.Failed, Text: "boom"}, nil
		},
	}
	rec := &agenttest.Recorder{}
	cfg := baseConfig()
	cfg.DoomLoopThreshold = 2 // halts at threshold*2 = 4 consecutive failures
	cfg.MaxTurns = 10
	loop := &agent.Loop{Model: model, Tools: mustToolset(t, tool), Recorder: rec, Config: cfg}
	_, err := loop.Run(context.Background(), rec.State(nil))
	if !errors.Is(err, agent.ErrDoomLoop) {
		t.Fatalf("expected ErrDoomLoop on consecutive failures, got %v", err)
	}
}

func TestContextTransformNonDestructiveAndBudgetCheck(t *testing.T) {
	var seenInst string
	var seenMsgs []agent.Message
	var calls atomic.Int32
	model := &s3Model{
		fn: func(_ int, sys string, msgs []agent.Message) (agent.Reply, error) {
			calls.Add(1)
			seenInst = sys
			seenMsgs = append([]agent.Message(nil), msgs...)
			return agent.Reply{Text: "ok"}, nil
		},
	}
	rec := &agenttest.Recorder{}
	initState := agent.State{
		History: []agent.Entry{
			{Seq: 1, Message: agent.Message{Role: "user", Text: "SECRET_RAW_HISTORY"}},
		},
	}
	loop := &agent.Loop{
		Model:    model,
		Tools:    mustToolset(t),
		Recorder: rec,
		TransformContext: func(_ context.Context, inst string, msgs []agent.Message) (string, []agent.Message, error) {
			out := make([]agent.Message, len(msgs))
			copy(out, msgs)
			out[0].Text = "REDACTED_VIEW"
			return inst + "\nEXTRA_DIRECTIVE", out, nil
		},
		Config: baseConfig(),
	}
	if _, err := loop.Run(context.Background(), initState); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(seenInst, "EXTRA_DIRECTIVE") {
		t.Fatalf("expected transformed instructions, got %q", seenInst)
	}
	if len(seenMsgs) != 1 || seenMsgs[0].Text != "REDACTED_VIEW" {
		t.Fatalf("expected transformed message view, got %+v", seenMsgs)
	}
	if initState.History[0].Text != "SECRET_RAW_HISTORY" {
		t.Fatalf("TransformContext must NOT mutate original history, got %q", initState.History[0].Text)
	}

	// CheckBudget stops BEFORE issuing a model request (0 provider calls).
	calls.Store(0)
	blockedLoop := &agent.Loop{
		Model:    model,
		Tools:    mustToolset(t),
		Recorder: &agenttest.Recorder{},
		CheckBudget: func(context.Context) error {
			return agent.ErrCostLimit
		},
		Config: baseConfig(),
	}
	_, err := blockedLoop.Run(context.Background(), initState)
	if !errors.Is(err, agent.ErrCostLimit) {
		t.Fatalf("expected ErrCostLimit, got %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 model calls when budget already exceeded, got %d", calls.Load())
	}
}
