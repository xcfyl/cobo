package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
)

func baseConfig() agent.Config {
	return agent.Config{
		Window:    16384,
		Output:    1024,
		RetryBase: time.Millisecond,
	}
}

func mustToolset(t *testing.T, tools ...agent.Tool) *agent.Toolset {
	t.Helper()
	ts, err := agent.NewToolset(tools)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func TestLoopNormalAndObserveEvents(t *testing.T) {
	var ran int
	readTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
		RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
			ran++
			return agent.Result{Text: "file-body"}, nil
		},
	}
	model := &agenttest.Model{Steps: []agenttest.Step{
		{
			Fragments: []agent.Fragment{{Reasoning: true, Text: "thinking"}, {Text: "checking"}},
			Reply: agent.Reply{
				Text: "checking", Reasoning: "thinking",
				Calls: []agent.Call{{Name: "read", Args: json.RawMessage(`{}`)}},
				Usage: agent.Usage{InputTokens: 100, OutputTokens: 20, CacheReadTokens: 60},
			},
		},
		{
			Fragments: []agent.Fragment{{Text: "all good"}},
			Reply:     agent.Reply{Text: "all good", Usage: agent.Usage{InputTokens: 150, OutputTokens: 10, CacheReadTokens: 120}},
		},
	}}
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "check"})
	var events []agent.Event
	loop := &agent.Loop{
		Model:    model,
		Tools:    mustToolset(t, readTool),
		Recorder: rec,
		Observe:  func(e agent.Event) { events = append(events, e) },
		Config:   baseConfig(),
	}
	out, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("Run = %+v, %v", out, err)
	}
	if ran != 1 || len(rec.Calls) != 1 || rec.Calls[0].Terminal != agent.Completed {
		t.Fatalf("unexpected call state: ran=%d calls=%+v", ran, rec.Calls)
	}
	var sawTurn, sawReq, sawDelta, sawFin int
	for _, ev := range events {
		switch ev.(type) {
		case agent.TurnStarted:
			sawTurn++
		case agent.ModelRequest:
			sawReq++
		case agent.ModelDelta:
			sawDelta++
		case agent.ModelFinished:
			sawFin++
		}
	}
	if sawTurn != 2 || sawReq != 2 || sawDelta != 3 || sawFin != 2 {
		t.Fatalf("events counts = turn:%d req:%d delta:%d fin:%d", sawTurn, sawReq, sawDelta, sawFin)
	}
}

func TestInvalidToolAndArgsRecordedAsInvalid(t *testing.T) {
	okTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			t.Fatal("tool with invalid args should not run")
			return agent.Result{}, nil
		},
	}
	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{
			{Name: "missing", Args: json.RawMessage(`{}`)},
			{Name: "read", Args: json.RawMessage(`not json`)},
		}}},
		{Reply: agent.Reply{Text: "handled"}},
	}}
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
	loop := &agent.Loop{Model: model, Tools: mustToolset(t, okTool), Recorder: rec, Config: baseConfig()}
	out, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("Run = %+v, %v", out, err)
	}
	if len(rec.Calls) != 2 || rec.Calls[0].Terminal != agent.Invalid || rec.Calls[1].Terminal != agent.Invalid {
		t.Fatalf("calls = %+v", rec.Calls)
	}
}

func TestCrashAndResumeBoundaries(t *testing.T) {
	t.Run("pending call resumes and runs once", func(t *testing.T) {
		var writes int
		edit := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "edit", Effect: agent.Writes},
			RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
				writes++
				return agent.Result{Text: "edited"}, nil
			},
		}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "edit", Args: json.RawMessage(`{}`)}}}},
			{Reply: agent.Reply{Text: "done"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "edit"})
		rec.CrashOn = 2 // write 1=Reply (succeeds), write 2=Begin (crashes!)
		loop := &agent.Loop{Model: model, Tools: mustToolset(t, edit), Recorder: rec, Config: baseConfig()}
		if _, err := loop.Run(context.Background(), rec.State(nil)); !errors.Is(err, agenttest.ErrCrash) {
			t.Fatalf("expected crash, got %v", err)
		}
		if writes != 0 || rec.Calls[0].Status != agent.Pending || rec.Calls[0].Terminal != "" {
			t.Fatalf("before resume: writes=%d call=%+v", writes, rec.Calls[0])
		}
		rec.CrashOn = 0
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("resume = %+v, %v", out, err)
		}
		if writes != 1 || rec.Calls[0].Terminal != agent.Completed {
			t.Fatalf("after resume: writes=%d call=%+v", writes, rec.Calls[0])
		}
	})

	t.Run("running write tool becomes unknown, readonly reruns, reconciler reconciles", func(t *testing.T) {
		var writeRuns, readRuns, reconRuns int
		writeTool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "edit", Effect: agent.Writes},
			RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
				writeRuns++
				_ = inv.Output([]agent.OutputChunk{{Stream: agent.Stdout, Text: "partial"}}, false)
				return agent.Result{Text: "edited"}, nil
			},
		}
		readTool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
			RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
				readRuns++
				return agent.Result{Text: "read-ok"}, nil
			},
		}
		reconTool := agenttest.ReconcilingTool{Tool: &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "deploy", Effect: agent.External},
			RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
				reconRuns++
				return agent.Result{Text: "deployed"}, nil
			},
			Reconcile: func(_ context.Context, c agent.Call) (agent.Result, bool, error) {
				return agent.Result{Status: agent.Completed, Text: "confirmed:" + c.ID}, true, nil
			},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "do three"})
		calls := []agent.Call{
			{ID: "c1", Name: "edit", Args: json.RawMessage(`{}`)},
			{ID: "c2", Name: "read", Args: json.RawMessage(`{}`)},
			{ID: "c3", Name: "deploy", Args: json.RawMessage(`{}`)},
		}
		if _, err := rec.Reply(agent.Message{Role: "assistant", Calls: calls}); err != nil {
			t.Fatal(err)
		}
		for _, c := range calls {
			if err := rec.Begin(c); err != nil {
				t.Fatal(err)
			}
		}
		model := &agenttest.Model{Steps: []agenttest.Step{{Reply: agent.Reply{Text: "recovered"}}}}
		loop := &agent.Loop{Model: model, Tools: mustToolset(t, writeTool, readTool, reconTool), Recorder: rec, Config: baseConfig()}
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("resume = %+v, %v", out, err)
		}
		if writeRuns != 0 || rec.Calls[0].Terminal != agent.Unknown {
			t.Fatalf("write tool: runs=%d call=%+v", writeRuns, rec.Calls[0])
		}
		if readRuns != 1 || rec.Calls[1].Terminal != agent.Completed {
			t.Fatalf("read tool: runs=%d call=%+v", readRuns, rec.Calls[1])
		}
		if reconRuns != 0 || rec.Calls[2].Terminal != agent.Completed {
			t.Fatalf("reconcile tool: runs=%d call=%+v", reconRuns, rec.Calls[2])
		}
	})

	t.Run("crash during Output stops run leaving call running", func(t *testing.T) {
		var runs int
		cmdTool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "cmd", Effect: agent.External},
			RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
				runs++
				if err := inv.Output([]agent.OutputChunk{{Stream: agent.Stdout, Text: "line"}}, false); err != nil {
					return agent.Result{}, err
				}
				return agent.Result{Text: "ok"}, nil
			},
		}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "cmd", Args: json.RawMessage(`{}`)}}}},
			{Reply: agent.Reply{Text: "noticed unknown"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "run"})
		rec.CrashOn = 3 // 1=Reply, 2=Begin, 3=Output
		loop := &agent.Loop{Model: model, Tools: mustToolset(t, cmdTool), Recorder: rec, Config: baseConfig()}
		if _, err := loop.Run(context.Background(), rec.State(nil)); !errors.Is(err, agenttest.ErrCrash) {
			t.Fatalf("expected crash on Output, got %v", err)
		}
		if rec.Calls[0].Status != agent.Running || rec.Calls[0].Terminal != "" {
			t.Fatalf("call should still be running: %+v", rec.Calls[0])
		}
		rec.CrashOn = 0
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("resume = %+v, %v", out, err)
		}
		if runs != 1 || rec.Calls[0].Terminal != agent.Unknown {
			t.Fatalf("expected unknown without rerun: runs=%d call=%+v", runs, rec.Calls[0])
		}
	})

	t.Run("finished first call is reused, second pending call runs on resume", func(t *testing.T) {
		var c1Runs, c2Runs int
		t1 := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "t1", Effect: agent.Writes},
			RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
				c1Runs++
				return agent.Result{Text: "r1"}, nil
			},
		}
		t2 := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "t2", Effect: agent.Writes},
			RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
				c2Runs++
				return agent.Result{Text: "r2"}, nil
			},
		}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{
				{Name: "t1", Args: json.RawMessage(`{}`)},
				{Name: "t2", Args: json.RawMessage(`{}`)},
			}}},
			{Reply: agent.Reply{Text: "both done"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "two"})
		rec.CrashOn = 4 // 1=Reply, 2=Begin(t1), 3=Finish(t1), 4=Begin(t2)
		loop := &agent.Loop{Model: model, Tools: mustToolset(t, t1, t2), Recorder: rec, Config: baseConfig()}
		if _, err := loop.Run(context.Background(), rec.State(nil)); !errors.Is(err, agenttest.ErrCrash) {
			t.Fatalf("expected crash, got %v", err)
		}
		if c1Runs != 1 || c2Runs != 0 || rec.Calls[0].Terminal != agent.Completed || rec.Calls[1].Terminal != "" {
			t.Fatalf("mid-crash state: c1=%d c2=%d calls=%+v", c1Runs, c2Runs, rec.Calls)
		}
		rec.CrashOn = 0
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("resume = %+v, %v", out, err)
		}
		if c1Runs != 1 || c2Runs != 1 || rec.Calls[1].Terminal != agent.Completed {
			t.Fatalf("after resume: c1=%d c2=%d", c1Runs, c2Runs)
		}
	})
}

func TestBeforeToolCallDenyAndApprovalFlow(t *testing.T) {
	var runs []string
	makeTool := func(name string) *agenttest.Tool {
		return &agenttest.Tool{
			ToolSpec: agent.Spec{Name: name, Effect: agent.External},
			RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
				runs = append(runs, name)
				return agent.Result{Text: "ok:" + name}, nil
			},
		}
	}
	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{
			{Name: "blocked", Args: json.RawMessage(`{}`)},
			{Name: "ask_approve", Args: json.RawMessage(`{}`)},
			{Name: "ask_decline", Args: json.RawMessage(`{}`)},
		}}},
		{Reply: agent.Reply{Text: "finished"}},
	}}
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "run all"})
	var sawApprovedReCheck bool
	loop := &agent.Loop{
		Model:    model,
		Tools:    mustToolset(t, makeTool("blocked"), makeTool("ask_approve"), makeTool("ask_decline")),
		Recorder: rec,
		Before: func(_ context.Context, ch agent.Check) (agent.Decision, error) {
			switch ch.Call.Name {
			case "blocked":
				return agent.Decision{Verdict: agent.Deny, Reason: "forbidden path"}, nil
			case "ask_approve":
				if ch.Approved {
					sawApprovedReCheck = true
				}
				return agent.Decision{Verdict: agent.Ask, Reason: "needs ok"}, nil
			case "ask_decline":
				return agent.Decision{Verdict: agent.Ask, Reason: "dangerous"}, nil
			}
			return agent.Decision{Verdict: agent.Allow}, nil
		},
		Config: baseConfig(),
	}

	// First pass: blocked is denied, ask_approve pauses.
	out, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out.Kind != agent.Paused || out.Approval == "" {
		t.Fatalf("first pass = %+v, %v", out, err)
	}
	if rec.Calls[0].Terminal != agent.Denied || rec.Calls[1].Status != agent.Awaiting || rec.Calls[2].Status != agent.Pending {
		t.Fatalf("unexpected call states after first pause: %+v %+v %+v", rec.Calls[0], rec.Calls[1], rec.Calls[2])
	}

	// Approve call 2; second pass runs call 2 and pauses on call 3.
	if err := rec.Answer(out.Approval, agent.Answer{Approve: true}); err != nil {
		t.Fatal(err)
	}
	out2, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out2.Kind != agent.Paused || out2.Approval == "" || out2.Approval == out.Approval {
		t.Fatalf("second pass = %+v, %v", out2, err)
	}
	if !sawApprovedReCheck || len(runs) != 1 || runs[0] != "ask_approve" || rec.Calls[1].Terminal != agent.Completed {
		t.Fatalf("after approval: recheck=%v runs=%v call1=%+v", sawApprovedReCheck, runs, rec.Calls[1])
	}

	// Decline call 3 with a note; third pass finishes.
	if err := rec.Answer(out2.Approval, agent.Answer{Approve: false, Note: "use dry-run"}); err != nil {
		t.Fatal(err)
	}
	out3, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out3.Kind != agent.Finished {
		t.Fatalf("third pass = %+v, %v", out3, err)
	}
	if len(runs) != 1 || rec.Calls[2].Terminal != agent.Denied {
		t.Fatalf("declined call should not run: runs=%v call2=%+v", runs, rec.Calls[2])
	}
	// Verify model received the decline note.
	lastReq := model.Requests[len(model.Requests)-1]
	foundNote := false
	for _, m := range lastReq.Messages {
		if m.Role == "tool" && strings.Contains(m.Text, "use dry-run") {
			foundNote = true
		}
	}
	if !foundNote {
		t.Fatalf("decline note missing from model history: %+v", lastReq.Messages)
	}
}

func TestFollowUpInputsWaitForToolResultsAndContinueAfterFinalReply(t *testing.T) {
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "start"})
	tool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "step", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			rec.QueueInput("mid-tool guidance")
			return agent.Result{Text: "step-ok"}, nil
		},
	}
	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{{Name: "step", Args: json.RawMessage(`{}`)}}}},
		{Fn: func(_ context.Context, req agenttest.Request, _ func(agent.Fragment)) (agent.Reply, error) {
			// Verify tool result comes before mid-tool guidance.
			n := len(req.Messages)
			if n < 3 || req.Messages[n-2].Role != "tool" || req.Messages[n-1].Role != "user" || req.Messages[n-1].Text != "mid-tool guidance" {
				t.Errorf("wrong ordering: %+v", req.Messages)
			}
			// Queue another input during the final reply.
			rec.QueueInput("one more thing")
			return agent.Reply{Text: "first final"}, nil
		}},
		{Fn: func(_ context.Context, req agenttest.Request, _ func(agent.Fragment)) (agent.Reply, error) {
			if req.Messages[len(req.Messages)-1].Text != "one more thing" {
				t.Errorf("missing late follow-up: %+v", req.Messages)
			}
			return agent.Reply{Text: "really done"}, nil
		}},
	}}
	loop := &agent.Loop{Model: model, Tools: mustToolset(t, tool), Recorder: rec, Config: baseConfig()}
	out, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("Run = %+v, %v", out, err)
	}
	if len(model.Requests) != 3 {
		t.Fatalf("expected 3 turns, got %d", len(model.Requests))
	}
}

func TestCancellationRecordsCancelledAndNotStarted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t1 := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "t1", Effect: agent.External},
		RunFn: func(ctx context.Context, _ agent.Invocation) (agent.Result, error) {
			cancel()
			return agent.Result{Text: "partial"}, ctx.Err()
		},
	}
	t2 := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "t2", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			t.Fatal("second call must not run after cancellation")
			return agent.Result{}, nil
		},
	}
	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{
			{Name: "t1", Args: json.RawMessage(`{}`)},
			{Name: "t2", Args: json.RawMessage(`{}`)},
		}}},
	}}
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
	loop := &agent.Loop{Model: model, Tools: mustToolset(t, t1, t2), Recorder: rec, Config: baseConfig()}
	_, err := loop.Run(ctx, rec.State(nil))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if len(rec.Calls) != 2 || rec.Calls[0].Terminal != agent.Cancelled || rec.Calls[1].Terminal != agent.NotStarted {
		t.Fatalf("calls = %+v %+v", rec.Calls[0], rec.Calls[1])
	}
}

func TestModelRetryOverflowAndErrors(t *testing.T) {
	t.Run("retries rate limit then succeeds", func(t *testing.T) {
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Err: &agent.ModelError{Kind: agent.ErrRateLimit, Status: 429, Detail: "slow down"}},
			{Reply: agent.Reply{Text: "ok"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "hi"})
		var retries int
		loop := &agent.Loop{
			Model: model, Tools: mustToolset(t), Recorder: rec, Config: baseConfig(),
			Observe: func(e agent.Event) {
				if _, ok := e.(agent.ModelRetry); ok {
					retries++
				}
			},
		}
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished || retries != 1 {
			t.Fatalf("out=%+v err=%v retries=%d", out, err, retries)
		}
	})

	t.Run("auth error is not retried", func(t *testing.T) {
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Err: &agent.ModelError{Kind: agent.ErrAuth, Status: 401, Detail: "bad key"}},
			{Reply: agent.Reply{Text: "should not reach"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "hi"})
		loop := &agent.Loop{Model: model, Tools: mustToolset(t), Recorder: rec, Config: baseConfig()}
		_, err := loop.Run(context.Background(), rec.State(nil))
		var me *agent.ModelError
		if !errors.As(err, &me) || me.Kind != agent.ErrAuth || len(model.Requests) != 1 {
			t.Fatalf("err=%v requests=%d", err, len(model.Requests))
		}
	})

	t.Run("context overflow compacts once and retries", func(t *testing.T) {
		model := &agenttest.Model{
			CompactReply: "Summary of earlier work.",
			Steps: []agenttest.Step{
				{Err: &agent.ModelError{Kind: agent.ErrContextOverflow, Status: 400, Detail: "too long"}},
				{Reply: agent.Reply{Text: "recovered after compact"}},
			},
		}
		rec := agenttest.NewRecorder(
			agent.Message{Role: "user", Text: "original task"},
			agent.Message{Role: "assistant", Text: strings.Repeat("verbose context ", 200)},
			agent.Message{Role: "user", Text: "latest question"},
		)
		var sawCompacting bool
		loop := &agent.Loop{
			Model: model, Tools: mustToolset(t), Recorder: rec, Config: baseConfig(),
			Observe: func(e agent.Event) {
				if _, ok := e.(agent.Compacting); ok {
					sawCompacting = true
				}
			},
		}
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("out=%+v err=%v", out, err)
		}
		if !sawCompacting || len(rec.Compactions) != 1 || rec.Compactions[0].Stats.Reason != "overflow" {
			t.Fatalf("compactions = %+v saw=%v", rec.Compactions, sawCompacting)
		}
	})

	t.Run("turn limit counts across resumes", func(t *testing.T) {
		tool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "noop", Effect: agent.ReadOnly},
			RunFn:    func(context.Context, agent.Invocation) (agent.Result, error) { return agent.Result{Text: "ok"}, nil },
		}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "noop", Args: json.RawMessage(`{}`)}}}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "go"})
		cfg := baseConfig()
		cfg.MaxTurns = 1
		loop := &agent.Loop{Model: model, Tools: mustToolset(t, tool), Recorder: rec, Config: cfg}
		if _, err := loop.Run(context.Background(), rec.State(nil)); !errors.Is(err, agent.ErrTurns) {
			t.Fatalf("expected ErrTurns, got %v", err)
		}
	})
}

func TestSpecDigestMismatchMarksPendingCallInvalid(t *testing.T) {
	v1 := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "mcp_tool", Schema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`), Effect: agent.External},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			t.Fatal("must not run with mismatched schema")
			return agent.Result{}, nil
		},
	}
	v2 := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "mcp_tool", Schema: json.RawMessage(`{"type":"object","properties":{"b":{"type":"integer"}}}`), Effect: agent.External},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			t.Fatal("must not run with mismatched schema")
			return agent.Result{}, nil
		},
	}
	ts1 := mustToolset(t, v1)
	ts2 := mustToolset(t, v2)
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "call mcp"})
	if _, err := rec.Reply(agent.Message{Role: "assistant", Calls: []agent.Call{{ID: "c1", Name: "mcp_tool", Args: json.RawMessage(`{"a":"x"}`)}}}); err != nil {
		t.Fatal(err)
	}
	model := &agenttest.Model{Steps: []agenttest.Step{{Reply: agent.Reply{Text: "noted schema change"}}}}
	loop := &agent.Loop{Model: model, Tools: ts2, Recorder: rec, Config: baseConfig()}
	out, err := loop.Run(context.Background(), rec.State(ts1.Digests()))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	if rec.Calls[0].Terminal != agent.Invalid {
		t.Fatalf("expected Invalid, got %+v", rec.Calls[0])
	}
}

func TestParallelReadOnlyBatchingAndOrder(t *testing.T) {
	t.Run("runs 4 ReadOnly calls concurrently and commits results in original order", func(t *testing.T) {
		var inFlight, peak atomic.Int32
		ready := make(chan struct{})
		var arrived atomic.Int32
		readTool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
			RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
				var args struct {
					Idx int `json:"idx"`
				}
				_ = json.Unmarshal(inv.Args, &args)
				cur := inFlight.Add(1)
				for {
					prev := peak.Load()
					if cur <= prev || peak.CompareAndSwap(prev, cur) {
						break
					}
				}
				defer inFlight.Add(-1)
				if arrived.Add(1) == 4 {
					close(ready)
				}
				select {
				case <-ready:
				case <-time.After(2 * time.Second):
					return agent.Result{}, errors.New("timed out waiting for parallel barrier")
				}
				// Finish in reverse order (3 fastest, 0 slowest) to verify deterministic Finish order.
				time.Sleep(time.Duration(3-args.Idx) * 15 * time.Millisecond)
				return agent.Result{Text: fmt.Sprintf("result-%d", args.Idx)}, nil
			},
		}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{
				{Name: "read", Args: json.RawMessage(`{"idx":0}`)},
				{Name: "read", Args: json.RawMessage(`{"idx":1}`)},
				{Name: "read", Args: json.RawMessage(`{"idx":2}`)},
				{Name: "read", Args: json.RawMessage(`{"idx":3}`)},
			}}},
			{Reply: agent.Reply{Text: "done"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "read 4"})
		loop := &agent.Loop{Model: model, Tools: mustToolset(t, readTool), Recorder: rec, Config: baseConfig()}
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("Run = %+v, %v", out, err)
		}
		if peak.Load() != 4 {
			t.Fatalf("expected 4 concurrent calls, peak=%d", peak.Load())
		}
		var toolResults []string
		for _, e := range rec.Entries {
			if e.Role == "tool" {
				toolResults = append(toolResults, e.Text)
			}
		}
		want := []string{"result-0", "result-1", "result-2", "result-3"}
		if strings.Join(toolResults, ",") != strings.Join(want, ",") {
			t.Fatalf("tool results order = %v, want %v", toolResults, want)
		}
	})

	t.Run("respects MaxParallel and uses Writes as a serial barrier", func(t *testing.T) {
		var inFlight, peakRead atomic.Int32
		var mu sync.Mutex
		var events []string
		readTool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
			RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
				cur := inFlight.Add(1)
				for {
					prev := peakRead.Load()
					if cur <= prev || peakRead.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(20 * time.Millisecond)
				inFlight.Add(-1)
				var args struct{ Tag string }
				_ = json.Unmarshal(inv.Args, &args)
				mu.Lock()
				events = append(events, "read:"+args.Tag)
				mu.Unlock()
				return agent.Result{Text: "ok:" + args.Tag}, nil
			},
		}
		writeTool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "edit", Effect: agent.Writes},
			RunFn: func(_ context.Context, _ agent.Invocation) (agent.Result, error) {
				if inFlight.Load() != 0 {
					t.Errorf("write ran while ReadOnly call was in flight")
				}
				mu.Lock()
				events = append(events, "write")
				mu.Unlock()
				return agent.Result{Text: "written"}, nil
			},
		}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{
				{Name: "read", Args: json.RawMessage(`{"tag":"a"}`)},
				{Name: "read", Args: json.RawMessage(`{"tag":"b"}`)},
				{Name: "read", Args: json.RawMessage(`{"tag":"c"}`)},
				{Name: "edit", Args: json.RawMessage(`{}`)},
				{Name: "read", Args: json.RawMessage(`{"tag":"d"}`)},
				{Name: "read", Args: json.RawMessage(`{"tag":"e"}`)},
			}}},
			{Reply: agent.Reply{Text: "all done"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "mixed"})
		cfg := baseConfig()
		cfg.MaxParallel = 2
		loop := &agent.Loop{Model: model, Tools: mustToolset(t, readTool, writeTool), Recorder: rec, Config: cfg}
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Finished {
			t.Fatalf("Run = %+v, %v", out, err)
		}
		if peakRead.Load() != 2 {
			t.Fatalf("peak concurrency = %d, want 2", peakRead.Load())
		}
		// Verify write happened strictly after a,b,c and before d,e.
		writeIdx := -1
		for idx, ev := range events {
			if ev == "write" {
				writeIdx = idx
			}
		}
		if writeIdx != 3 {
			t.Fatalf("write barrier violated: events=%v", events)
		}
	})

	t.Run("BeforeToolCall Ask truncates ReadOnly batch without calling Before twice", func(t *testing.T) {
		var beforeCounts sync.Map
		readTool := &agenttest.Tool{
			ToolSpec: agent.Spec{Name: "read", Effect: agent.ReadOnly},
			RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
				var args struct{ Tag string }
				_ = json.Unmarshal(inv.Args, &args)
				return agent.Result{Text: "read:" + args.Tag}, nil
			},
		}
		model := &agenttest.Model{Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{
				{Name: "read", Args: json.RawMessage(`{"tag":"1"}`)},
				{Name: "read", Args: json.RawMessage(`{"tag":"2"}`)},
				{Name: "read", Args: json.RawMessage(`{"tag":"3"}`)},
			}}},
			{Reply: agent.Reply{Text: "finished"}},
		}}
		rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "ask mid-batch"})
		loop := &agent.Loop{
			Model:    model,
			Tools:    mustToolset(t, readTool),
			Recorder: rec,
			Before: func(_ context.Context, ch agent.Check) (agent.Decision, error) {
				var args struct{ Tag string }
				_ = json.Unmarshal(ch.Call.Args, &args)
				v, _ := beforeCounts.LoadOrStore(args.Tag, new(atomic.Int32))
				v.(*atomic.Int32).Add(1)
				if args.Tag == "2" && !ch.Approved {
					return agent.Decision{Verdict: agent.Ask, Reason: "confirm 2"}, nil
				}
				return agent.Decision{Verdict: agent.Allow}, nil
			},
			Config: baseConfig(),
		}
		out, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out.Kind != agent.Paused {
			t.Fatalf("first pass = %+v, %v", out, err)
		}
		if rec.Calls[0].Terminal != agent.Completed || rec.Calls[1].Status != agent.Awaiting || rec.Calls[2].Status != agent.Pending {
			t.Fatalf("unexpected states on pause: %+v %+v %+v", rec.Calls[0], rec.Calls[1], rec.Calls[2])
		}
		if c2, _ := beforeCounts.Load("2"); c2.(*atomic.Int32).Load() != 1 {
			t.Fatalf("Before called %d times for call 2 before pause, want 1", c2.(*atomic.Int32).Load())
		}
		if err := rec.Answer(out.Approval, agent.Answer{Approve: true}); err != nil {
			t.Fatal(err)
		}
		out2, err := loop.Run(context.Background(), rec.State(nil))
		if err != nil || out2.Kind != agent.Finished {
			t.Fatalf("second pass = %+v, %v", out2, err)
		}
		if rec.Calls[1].Terminal != agent.Completed || rec.Calls[2].Terminal != agent.Completed {
			t.Fatalf("remaining calls not completed: %+v %+v", rec.Calls[1], rec.Calls[2])
		}
	})
}

func TestSteeringSkipsRemainingCallsAndReachesNextTurn(t *testing.T) {
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "do two writes"})
	var t2Ran bool
	t1 := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "w1", Effect: agent.Writes},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			rec.QueueSteering("change direction immediately")
			return agent.Result{Text: "w1-done"}, nil
		},
	}
	t2 := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "w2", Effect: agent.Writes},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			t2Ran = true
			return agent.Result{Text: "w2-done"}, nil
		},
	}
	model := &agenttest.Model{Steps: []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{
			{Name: "w1", Args: json.RawMessage(`{}`)},
			{Name: "w2", Args: json.RawMessage(`{}`)},
		}}},
		{Fn: func(_ context.Context, req agenttest.Request, _ func(agent.Fragment)) (agent.Reply, error) {
			last := req.Messages[len(req.Messages)-1]
			if last.Role != "user" || last.Text != "change direction immediately" {
				t.Errorf("steering message missing at tail of next turn: %+v", req.Messages)
			}
			return agent.Reply{Text: "steered cleanly"}, nil
		}},
	}}
	loop := &agent.Loop{Model: model, Tools: mustToolset(t, t1, t2), Recorder: rec, Config: baseConfig()}
	out, err := loop.Run(context.Background(), rec.State(nil))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("Run = %+v, %v", out, err)
	}
	if t2Ran {
		t.Fatal("w2 should have been skipped after steering instruction")
	}
	if rec.Calls[0].Terminal != agent.Completed || rec.Calls[1].Terminal != agent.NotStarted {
		t.Fatalf("unexpected call states: %+v %+v", rec.Calls[0], rec.Calls[1])
	}
}
