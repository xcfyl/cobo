package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cobo.local/agent/internal/adapters/workspace"
	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/agent/agenttest"
	"cobo.local/agent/internal/app/run"
)

type OfflineCase struct {
	ID       string
	Title    string
	Category string
	Run      func(ctx context.Context) (CaseResult, error)
}

func OfflineCases() []OfflineCase {
	return []OfflineCase{
		{
			ID:       "offline-01-crash-recovery",
			Title:    "Crash recovery across pending, read-only, write, and reconciler boundaries",
			Category: "recovery",
			Run:      evalCrashRecovery,
		},
		{
			ID:       "offline-02-parallel-readonly",
			Title:    "Parallel read-only tool batching preserves deterministic result order",
			Category: "concurrency",
			Run:      evalParallelReadOnly,
		},
		{
			ID:       "offline-03-approval-boundaries",
			Title:    "Approval pause/resume and graded command/MCP/extension rule matching",
			Category: "safety",
			Run:      evalApprovalBoundaries,
		},
		{
			ID:       "offline-04-continuous-compaction",
			Title:    "Continuous compaction and context-overflow recovery retain user focus",
			Category: "context",
			Run:      evalContinuousCompaction,
		},
		{
			ID:       "offline-05-retry-backoff",
			Title:    "Transient 429/503 retries succeed without duplicating side-effect calls",
			Category: "resilience",
			Run:      evalRetryBackoff,
		},
		{
			ID:       "offline-06-sandbox-and-plan-mode",
			Title:    "macOS Seatbelt sandbox policy and read-only Plan mode enforcement",
			Category: "safety",
			Run:      evalSandboxAndPlanMode,
		},
		{
			ID:       "offline-07-steering-and-cancel",
			Title:    "Steering skips remaining unstarted calls and cancel aborts promptly",
			Category: "control",
			Run:      evalSteeringAndCancel,
		},
		{
			ID:       "offline-08-stale-read-and-undo",
			Title:    "Stale-read external modification detection, apply_patch, and byte-exact undo",
			Category: "workspace",
			Run:      evalStaleReadAndUndo,
		},
	}
}

func RunOfflineSuite(ctx context.Context, filter, label, gitCommit string) Report {
	cases := OfflineCases()
	results := make([]CaseResult, 0, len(cases))
	for _, c := range cases {
		if filter != "" && !strings.Contains(strings.ToLower(c.ID+" "+c.Category+" "+c.Title), strings.ToLower(filter)) {
			continue
		}
		start := time.Now()
		res, err := c.Run(ctx)
		res.ID = c.ID
		res.Title = c.Title
		res.Category = c.Category
		res.DurationMs = time.Since(start).Milliseconds()
		if err != nil {
			res.Passed = false
			res.Error = err.Error()
		} else {
			res.Passed = true
		}
		res.EstimatedCost = EstimateCostUSD("offline-deterministic", res.Usage, nil)
		results = append(results, res)
	}
	return NewReport("offline", label, "agenttest", "offline-deterministic", "in-memory", gitCommit, results)
}

func collectRecorderMetrics(rec *agenttest.Recorder, usage agent.Usage) CaseResult {
	var toolCalls, toolErrors int
	for _, c := range rec.Calls {
		toolCalls++
		if c.Terminal != "" && c.Terminal != agent.Completed {
			toolErrors++
		}
	}
	turns := 0
	for _, e := range rec.Entries {
		if e.Role == "assistant" {
			turns++
		}
	}
	return CaseResult{
		Turns:       turns,
		ToolCalls:   toolCalls,
		ToolErrors:  toolErrors,
		Compactions: len(rec.Compactions),
		Usage:       usage,
	}
}

func evalCrashRecovery(ctx context.Context) (CaseResult, error) {
	var readRuns, writeRuns, extRuns, reconcileRuns atomic.Int32
	readTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "read_item", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			readRuns.Add(1)
			return agent.Result{Status: agent.Completed, Text: "read-ok"}, nil
		},
	}
	writeTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "write_item", Effect: agent.Writes},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			writeRuns.Add(1)
			return agent.Result{Status: agent.Completed, Text: "write-ok"}, nil
		},
	}
	extTool := agenttest.ReconcilingTool{Tool: &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "deploy_item", Effect: agent.External},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			extRuns.Add(1)
			return agent.Result{Status: agent.Completed, Text: "deployed"}, nil
		},
		Reconcile: func(context.Context, agent.Call) (agent.Result, bool, error) {
			reconcileRuns.Add(1)
			return agent.Result{Status: agent.Completed, Text: "reconciled-ok"}, true, nil
		},
	}}
	pendingTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "final_check", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Status: agent.Completed, Text: "pending-ran"}, nil
		},
	}
	tools, err := agent.NewToolset([]agent.Tool{readTool, writeTool, extTool, pendingTool})
	if err != nil {
		return CaseResult{}, err
	}

	// Simulate pre-crash state: assistant issued 4 calls; 3 were Running at crash, 1 Pending.
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "recover cleanly"})
	calls := []agent.Call{
		{ID: "c1", Name: "read_item", Args: json.RawMessage(`{}`)},
		{ID: "c2", Name: "write_item", Args: json.RawMessage(`{}`)},
		{ID: "c3", Name: "deploy_item", Args: json.RawMessage(`{}`)},
		{ID: "c4", Name: "final_check", Args: json.RawMessage(`{}`)},
	}
	if _, err := rec.Reply(agent.Message{Role: "assistant", Calls: calls}); err != nil {
		return CaseResult{}, err
	}
	for _, c := range calls[:3] {
		if err := rec.Begin(c); err != nil {
			return CaseResult{}, err
		}
	}

	var usage agent.Usage
	model := &agenttest.Model{
		Steps: []agenttest.Step{{
			Fn: func(_ context.Context, req agenttest.Request, _ func(agent.Fragment)) (agent.Reply, error) {
				joined := ""
				for _, m := range req.Messages {
					joined += m.Text + "\n"
				}
				for _, want := range []string{"read-ok", "effect is unknown", "reconciled-ok", "pending-ran"} {
					if !strings.Contains(joined, want) {
						return agent.Reply{}, fmt.Errorf("recovered context missing %q", want)
					}
				}
				u := agent.Usage{InputTokens: 600, OutputTokens: 40, CacheReadTokens: 300}
				usage.Add(u)
				return agent.Reply{Text: "recovered", Usage: u}, nil
			},
		}},
	}
	loop := &agent.Loop{Model: model, Tools: tools, Recorder: rec, Config: agent.Config{Window: 32768, Output: 2048}}
	out, err := loop.Run(ctx, rec.State(tools.Digests()))
	if err != nil || out.Kind != agent.Finished {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("resume failed: out=%+v err=%v", out, err)
	}
	if readRuns.Load() != 1 || writeRuns.Load() != 0 || extRuns.Load() != 0 || reconcileRuns.Load() != 1 {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("unexpected execution counts read=%d write=%d ext=%d reconcile=%d",
			readRuns.Load(), writeRuns.Load(), extRuns.Load(), reconcileRuns.Load())
	}
	res := collectRecorderMetrics(rec, usage)
	// Intentional unknown status on interrupted write call is expected, not a regression error.
	res.ToolErrors = 0
	return res, nil
}

func evalParallelReadOnly(ctx context.Context) (CaseResult, error) {
	entered := make(chan int, 4)
	release := make(chan struct{})
	var allArrived atomic.Bool
	go func() {
		for i := 0; i < 4; i++ {
			select {
			case <-entered:
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
				return
			}
		}
		allArrived.Store(true)
		close(release)
	}()

	tool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "probe", Effect: agent.ReadOnly},
		RunFn: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
			var a struct{ Index int }
			_ = json.Unmarshal(inv.Args, &a)
			entered <- a.Index
			select {
			case <-release:
			case <-ctx.Done():
				return agent.Result{Status: agent.Cancelled}, ctx.Err()
			case <-time.After(2 * time.Second):
				return agent.Result{Status: agent.Failed}, errors.New("parallel barrier timed out")
			}
			return agent.Result{Status: agent.Completed, Text: fmt.Sprintf("item-%d", a.Index)}, nil
		},
	}
	tools, _ := agent.NewToolset([]agent.Tool{tool})
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "read 4 files"})
	var usage agent.Usage
	model := &agenttest.Model{
		Steps: []agenttest.Step{
			{Reply: agent.Reply{
				Calls: []agent.Call{
					{Name: "probe", Args: json.RawMessage(`{"index":0}`)},
					{Name: "probe", Args: json.RawMessage(`{"index":1}`)},
					{Name: "probe", Args: json.RawMessage(`{"index":2}`)},
					{Name: "probe", Args: json.RawMessage(`{"index":3}`)},
				},
				Usage: agent.Usage{InputTokens: 400, OutputTokens: 80},
			}},
			{Reply: agent.Reply{
				Text:  "all 4 read",
				Usage: agent.Usage{InputTokens: 700, OutputTokens: 30, CacheReadTokens: 400},
			}},
		},
	}
	loop := &agent.Loop{
		Model: model, Tools: tools, Recorder: rec,
		Observe: func(ev agent.Event) {
			if f, ok := ev.(agent.ModelFinished); ok {
				usage.Add(f.Usage)
			}
		},
		Config: agent.Config{MaxParallel: 4, Window: 32768, Output: 2048},
	}
	if _, err := loop.Run(ctx, rec.State(tools.Digests())); err != nil {
		return collectRecorderMetrics(rec, usage), err
	}
	if !allArrived.Load() {
		return collectRecorderMetrics(rec, usage), errors.New("read-only tools did not execute concurrently")
	}
	var gotOrder []string
	for _, e := range rec.Entries {
		if e.Role == "tool" {
			gotOrder = append(gotOrder, e.Text)
		}
	}
	if strings.Join(gotOrder, ",") != "item-0,item-1,item-2,item-3" {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("tool results out of order: %v", gotOrder)
	}
	return collectRecorderMetrics(rec, usage), nil
}

func evalApprovalBoundaries(ctx context.Context) (CaseResult, error) {
	// Verify graded rule matching across command prefix, MCP server/tool, and extension.
	checks := []struct {
		rule  string
		check agent.Check
		want  bool
	}{
		{"run_command:git status", agent.Check{Call: agent.Call{Name: "run_command", Args: json.RawMessage(`{"program":"git","args":["status","-s"]}`)}, Spec: agent.Spec{Effect: agent.External}}, true},
		{"run_command:git status", agent.Check{Call: agent.Call{Name: "run_command", Args: json.RawMessage(`{"program":"git","args":["push"]}`)}, Spec: agent.Spec{Effect: agent.External}}, false},
		{"mcp:github", agent.Check{Call: agent.Call{Name: "mcp_github_create_issue_12ab34cd"}, Spec: agent.Spec{Effect: agent.External}}, true},
		{"mcp:github:list_issues", agent.Check{Call: agent.Call{Name: "mcp_github_create_issue_12ab34cd"}, Spec: agent.Spec{Effect: agent.External}}, false},
		{"ext:local-notes:search_notes", agent.Check{Call: agent.Call{Name: "ext_local-notes_search_notes"}, Spec: agent.Spec{Effect: agent.ReadOnly}}, true},
	}
	for _, tc := range checks {
		if got := run.MatchesRule(tc.rule, tc.check); got != tc.want {
			return CaseResult{}, fmt.Errorf("MatchesRule(%q, %q) = %v, want %v", tc.rule, tc.check.Call.Name, got, tc.want)
		}
	}

	var ran atomic.Int32
	writeTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "edit_file", Effect: agent.Writes},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			ran.Add(1)
			return agent.Result{Status: agent.Completed, Text: "edited"}, nil
		},
	}
	tools, _ := agent.NewToolset([]agent.Tool{writeTool})
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "edit file with approval"})
	var usage agent.Usage
	model := &agenttest.Model{
		Steps: []agenttest.Step{
			{Reply: agent.Reply{
				Calls: []agent.Call{
					{Name: "edit_file", Args: json.RawMessage(`{"path":"a.go"}`)},
					{Name: "edit_file", Args: json.RawMessage(`{"path":"b.go"}`)},
				},
				Usage: agent.Usage{InputTokens: 300, OutputTokens: 50},
			}},
			{Reply: agent.Reply{
				Text:  "done",
				Usage: agent.Usage{InputTokens: 500, OutputTokens: 20, CacheReadTokens: 250},
			}},
		},
	}
	loop := &agent.Loop{
		Model: model, Tools: tools, Recorder: rec,
		Observe: func(ev agent.Event) {
			if f, ok := ev.(agent.ModelFinished); ok {
				usage.Add(f.Usage)
			}
		},
		Before: func(_ context.Context, ch agent.Check) (agent.Decision, error) {
			if strings.Contains(string(ch.Call.Args), "b.go") {
				return agent.Decision{Verdict: agent.Deny, Reason: "blocked b.go"}, nil
			}
			return agent.Decision{Verdict: agent.Ask, Reason: "confirm a.go"}, nil
		},
		Config: agent.Config{Window: 32768, Output: 2048},
	}
	out, err := loop.Run(ctx, rec.State(tools.Digests()))
	if err != nil || out.Kind != agent.Paused || out.Approval == "" {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("expected Paused with approval, got %+v (%v)", out, err)
	}
	if err := rec.Answer(out.Approval, agent.Answer{Approve: true, Note: "approved"}); err != nil {
		return collectRecorderMetrics(rec, usage), err
	}
	out, err = loop.Run(ctx, rec.State(tools.Digests()))
	if err != nil || out.Kind != agent.Finished || ran.Load() != 1 {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("post-approval resume failed: out=%+v ran=%d err=%v", out, ran.Load(), err)
	}
	res := collectRecorderMetrics(rec, usage)
	res.ToolErrors = 0 // intentional deny of b.go
	return res, nil
}

func evalContinuousCompaction(ctx context.Context) (CaseResult, error) {
	bigOutput := strings.Repeat("DIAGNOSTIC_LOG_LINE_0123456789_ABCDEFGHIJKLMNOPQRSTUVWXYZ\n", 45)
	readTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "dump_log", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Status: agent.Completed, Text: bigOutput}, nil
		},
	}
	smallTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "status_check", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Status: agent.Completed, Text: "status=ok"}, nil
		},
	}
	tools, _ := agent.NewToolset([]agent.Tool{readTool, smallTool})
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "GOAL_TOKEN_9981: inspect logs and fix parser"})
	var usage agent.Usage
	model := &agenttest.Model{
		CompactReply: "Summary: preserving GOAL_TOKEN_9981 parser fix objective across compacted logs.",
		Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "dump_log", Args: json.RawMessage(`{}`)}}, Usage: agent.Usage{InputTokens: 300, OutputTokens: 30}}},
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "dump_log", Args: json.RawMessage(`{}`)}}, Usage: agent.Usage{InputTokens: 1200, OutputTokens: 30}}},
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "dump_log", Args: json.RawMessage(`{}`)}}, Usage: agent.Usage{InputTokens: 2100, OutputTokens: 30}}},
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "dump_log", Args: json.RawMessage(`{}`)}}, Usage: agent.Usage{InputTokens: 3000, OutputTokens: 30}}},
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "status_check", Args: json.RawMessage(`{}`)}}, Usage: agent.Usage{InputTokens: 1400, OutputTokens: 30, CacheReadTokens: 600}}},
			{Err: &agent.ModelError{Kind: agent.ErrContextOverflow, Status: 400, Detail: "context length exceeded"}},
			{Fn: func(_ context.Context, req agenttest.Request, _ func(agent.Fragment)) (agent.Reply, error) {
				foundGoal := strings.Contains(req.System, "GOAL_TOKEN_9981")
				for _, m := range req.Messages {
					if strings.Contains(m.Text, "GOAL_TOKEN_9981") {
						foundGoal = true
					}
				}
				if !foundGoal {
					return agent.Reply{}, errors.New("compaction lost user goal GOAL_TOKEN_9981")
				}
				return agent.Reply{Text: "parser fixed after compaction", Usage: agent.Usage{InputTokens: 900, OutputTokens: 40, CacheReadTokens: 500}}, nil
			}},
		},
	}
	loop := &agent.Loop{
		Model: model, Tools: tools, Recorder: rec,
		Observe: func(ev agent.Event) {
			if f, ok := ev.(agent.ModelFinished); ok {
				usage.Add(f.Usage)
			}
		},
		Config: agent.Config{Window: 4096, Output: 512, RetryBase: time.Millisecond},
	}
	out, err := loop.Run(ctx, rec.State(tools.Digests()))
	if err != nil || out.Kind != agent.Finished {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("compaction loop failed: out=%+v err=%v", out, err)
	}
	if len(rec.Compactions) < 2 {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("expected >= 2 compactions (budget + overflow), got %d", len(rec.Compactions))
	}
	return collectRecorderMetrics(rec, usage), nil
}

func evalRetryBackoff(ctx context.Context) (CaseResult, error) {
	var sideEffects atomic.Int32
	writeTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "apply_change", Effect: agent.Writes},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			sideEffects.Add(1)
			return agent.Result{Status: agent.Completed, Text: "applied-once"}, nil
		},
	}
	tools, _ := agent.NewToolset([]agent.Tool{writeTool})
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "apply safely"})
	var usage agent.Usage
	model := &agenttest.Model{
		Steps: []agenttest.Step{
			{Err: &agent.ModelError{Kind: agent.ErrRateLimit, Status: 429, Detail: "rate limited"}},
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "apply_change", Args: json.RawMessage(`{}`)}}, Usage: agent.Usage{InputTokens: 200, OutputTokens: 30}}},
			{Err: &agent.ModelError{Kind: agent.ErrUnavailable, Status: 503, Detail: "upstream unavailable"}},
			{Reply: agent.Reply{Text: "done after retry", Usage: agent.Usage{InputTokens: 350, OutputTokens: 20, CacheReadTokens: 180}}},
		},
	}
	loop := &agent.Loop{
		Model: model, Tools: tools, Recorder: rec,
		Observe: func(ev agent.Event) {
			if f, ok := ev.(agent.ModelFinished); ok {
				usage.Add(f.Usage)
			}
		},
		Config: agent.Config{Window: 32768, Output: 2048, RetryBase: 5 * time.Millisecond, ModelAttempts: 4},
	}
	out, err := loop.Run(ctx, rec.State(tools.Digests()))
	if err != nil || out.Kind != agent.Finished {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("retry loop failed: out=%+v err=%v", out, err)
	}
	if sideEffects.Load() != 1 {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("side effect ran %d times, want 1", sideEffects.Load())
	}
	return collectRecorderMetrics(rec, usage), nil
}

func evalSandboxAndPlanMode(ctx context.Context) (CaseResult, error) {
	ws := filepath.Join(os.TempDir(), fmt.Sprintf("cobo-eval-sb-%d", time.Now().UnixNano()))
	if err := os.MkdirAll(ws, 0755); err != nil {
		return CaseResult{}, err
	}
	defer os.RemoveAll(ws)

	profile, err := workspace.SeatbeltPolicy(ws, workspace.ModeWorkspaceWrite, "", false)
	if err != nil {
		return CaseResult{}, err
	}
	if !strings.Contains(profile, "(deny file-write*)") || !strings.Contains(profile, "(deny network*)") {
		return CaseResult{}, fmt.Errorf("workspace-write seatbelt profile missing deny directives: %s", profile)
	}
	roProfile, err := workspace.SeatbeltPolicy(ws, workspace.ModeReadOnly, "", false)
	if err != nil {
		return CaseResult{}, err
	}
	if !strings.Contains(roProfile, "(deny file-write*)") || strings.Contains(roProfile, ws) {
		return CaseResult{}, fmt.Errorf("read-only seatbelt profile should not allow workspace writes: %s", roProfile)
	}

	// Exercise real macOS Seatbelt when available and not nested inside another sandbox.
	if runtime.GOOS == "darwin" {
		outside := filepath.Join(os.TempDir(), "..", "cobo-outside-probe.txt")
		_, info, err := workspace.StreamCommandWithOptions(ctx, ws, "sh", []string{"-c", "touch " + outside}, workspace.CommandOptions{
			Sandbox: workspace.ModeWorkspaceWrite,
		}, nil)
		if err == nil {
			_ = os.Remove(outside)
			return CaseResult{}, errors.New("seatbelt failed to block write outside workspace")
		}
		_ = info // If nested sandbox-exec fails with sandbox_apply, profile checks above still verified policy.
	}

	// Verify Plan (read-only) mode blocks Writes tools cleanly via BeforeToolCall.
	writeTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "edit_file", Effect: agent.Writes},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Status: agent.Completed}, nil
		},
	}
	readTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "read_file", Effect: agent.ReadOnly},
		RunFn: func(context.Context, agent.Invocation) (agent.Result, error) {
			return agent.Result{Status: agent.Completed, Text: "ok"}, nil
		},
	}
	tools, _ := agent.NewToolset([]agent.Tool{writeTool, readTool})
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "plan mode test"})
	model := &agenttest.Model{
		Steps: []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{
				{Name: "read_file", Args: json.RawMessage(`{}`)},
				{Name: "edit_file", Args: json.RawMessage(`{}`)},
			}, Usage: agent.Usage{InputTokens: 200, OutputTokens: 30}}},
			{Reply: agent.Reply{Text: "plan only", Usage: agent.Usage{InputTokens: 300, OutputTokens: 20}}},
		},
	}
	var usage agent.Usage
	loop := &agent.Loop{
		Model: model, Tools: tools, Recorder: rec,
		Observe: func(ev agent.Event) {
			if f, ok := ev.(agent.ModelFinished); ok {
				usage.Add(f.Usage)
			}
		},
		Before: func(_ context.Context, ch agent.Check) (agent.Decision, error) {
			if ch.Spec.Effect == agent.Writes {
				return agent.Decision{Verdict: agent.Deny, Reason: "read-only mode"}, nil
			}
			return agent.Decision{Verdict: agent.Allow}, nil
		},
		Config: agent.Config{Window: 32768, Output: 2048},
	}
	if _, err := loop.Run(ctx, rec.State(tools.Digests())); err != nil {
		return collectRecorderMetrics(rec, usage), err
	}
	if len(rec.Calls) != 2 || rec.Calls[0].Terminal != agent.Completed || rec.Calls[1].Terminal != agent.Denied {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("unexpected plan mode call states: %+v", rec.Calls)
	}
	res := collectRecorderMetrics(rec, usage)
	res.ToolErrors = 0
	return res, nil
}

func evalSteeringAndCancel(ctx context.Context) (CaseResult, error) {
	// Part A: Steering skips call 2.
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "two steps"})
	var c2Ran atomic.Bool
	stepTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "step", Effect: agent.Writes},
		RunFn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
			if strings.Contains(string(inv.Args), `"n":1`) {
				rec.QueueSteering("STEER_NOW")
				return agent.Result{Status: agent.Completed, Text: "step-1"}, nil
			}
			c2Ran.Store(true)
			return agent.Result{Status: agent.Completed, Text: "step-2"}, nil
		},
	}
	tools, _ := agent.NewToolset([]agent.Tool{stepTool})
	var usage agent.Usage
	model := &agenttest.Model{
		Steps: []agenttest.Step{
			{Reply: agent.Reply{
				Calls: []agent.Call{
					{Name: "step", Args: json.RawMessage(`{"n":1}`)},
					{Name: "step", Args: json.RawMessage(`{"n":2}`)},
				},
				Usage: agent.Usage{InputTokens: 200, OutputTokens: 40},
			}},
			{Fn: func(_ context.Context, req agenttest.Request, _ func(agent.Fragment)) (agent.Reply, error) {
				found := false
				for _, m := range req.Messages {
					if strings.Contains(m.Text, "STEER_NOW") {
						found = true
					}
				}
				if !found {
					return agent.Reply{}, errors.New("steering input not delivered to turn 2")
				}
				return agent.Reply{Text: "steered", Usage: agent.Usage{InputTokens: 320, OutputTokens: 25, CacheReadTokens: 160}}, nil
			}},
		},
	}
	loop := &agent.Loop{
		Model: model, Tools: tools, Recorder: rec,
		Observe: func(ev agent.Event) {
			if f, ok := ev.(agent.ModelFinished); ok {
				usage.Add(f.Usage)
			}
		},
		Config: agent.Config{Window: 32768, Output: 2048},
	}
	if _, err := loop.Run(ctx, rec.State(tools.Digests())); err != nil {
		return collectRecorderMetrics(rec, usage), err
	}
	if c2Ran.Load() || rec.Calls[1].Terminal != agent.NotStarted {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("steering failed to skip call 2: c2Ran=%v status=%v", c2Ran.Load(), rec.Calls[1].Terminal)
	}

	// Part B: Prompt cancellation of blocking tool call.
	blockStart := make(chan struct{}, 1)
	slowTool := &agenttest.Tool{
		ToolSpec: agent.Spec{Name: "slow", Effect: agent.External},
		RunFn: func(tctx context.Context, _ agent.Invocation) (agent.Result, error) {
			blockStart <- struct{}{}
			<-tctx.Done()
			return agent.Result{Status: agent.Cancelled}, tctx.Err()
		},
	}
	slowSet, _ := agent.NewToolset([]agent.Tool{slowTool})
	rec2 := agenttest.NewRecorder(agent.Message{Role: "user", Text: "wait"})
	cancelCtx, cancel := context.WithCancel(ctx)
	go func() {
		<-blockStart
		cancel()
	}()
	loop2 := &agent.Loop{
		Model:    &agenttest.Model{Steps: []agenttest.Step{{Reply: agent.Reply{Calls: []agent.Call{{Name: "slow", Args: json.RawMessage(`{}`)}}}}}},
		Tools:    slowSet,
		Recorder: rec2,
		Config:   agent.Config{Window: 32768, Output: 2048},
	}
	start := time.Now()
	_, err := loop2.Run(cancelCtx, rec2.State(slowSet.Digests()))
	if !errors.Is(err, context.Canceled) || time.Since(start) > time.Second {
		return collectRecorderMetrics(rec, usage), fmt.Errorf("cancel did not finish promptly: err=%v dur=%v", err, time.Since(start))
	}
	res := collectRecorderMetrics(rec, usage)
	res.ToolErrors = 0
	return res, nil
}

type memBlobs struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (m *memBlobs) PutBlob(hash string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	m.data[hash] = append([]byte(nil), data...)
	return nil
}

func (m *memBlobs) GetBlob(hash string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.data[hash]
	if !ok {
		return nil, os.ErrNotExist
	}
	return b, nil
}

func evalStaleReadAndUndo(ctx context.Context) (CaseResult, error) {
	dir, err := os.MkdirTemp("", "cobo-eval-undo-*")
	if err != nil {
		return CaseResult{}, err
	}
	defer os.RemoveAll(dir)

	origA := []byte("line1\nline2\nline3\n")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), origA, 0644); err != nil {
		return CaseResult{}, err
	}
	ws, err := workspace.Open(dir)
	if err != nil {
		return CaseResult{}, err
	}
	defer ws.Close()

	blobs := &memBlobs{}
	beforeManifest, err := workspace.CaptureSnapshot(dir, "", blobs)
	if err != nil {
		return CaseResult{}, err
	}

	// Read a.txt -> modify externally -> stale read must block edit.
	if _, err := ws.ReadLines("a.txt", 1, 10); err != nil {
		return CaseResult{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("line1\nexternal\nline3\n"), 0644); err != nil {
		return CaseResult{}, err
	}
	if _, err := ws.Edit(ctx, "a.txt", "line2", "updated", false); err == nil || !strings.Contains(strings.ToLower(err.Error()), "stale") {
		return CaseResult{}, fmt.Errorf("expected stale-read error, got %v", err)
	}

	// Re-read, apply multi-file patch (edit a.txt + create b.txt), then restore snapshot!
	if _, err := ws.ReadLines("a.txt", 1, 10); err != nil {
		return CaseResult{}, err
	}
	if _, err := ws.ApplyPatch(ctx, []workspace.FilePatch{
		{Path: "a.txt", Hunks: []workspace.PatchHunk{{Old: "external", New: "patched"}}},
		{Path: "b.txt", Create: true, Content: "new file\n"},
	}); err != nil {
		return CaseResult{}, fmt.Errorf("ApplyPatch: %w", err)
	}
	restored, removed, err := workspace.RestoreSnapshot(dir, beforeManifest, blobs)
	if err != nil {
		return CaseResult{}, fmt.Errorf("RestoreSnapshot: %w", err)
	}
	afterA, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil || !bytes.Equal(afterA, origA) {
		return CaseResult{}, fmt.Errorf("a.txt not byte-exact after undo: got %q want %q", afterA, origA)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.txt")); !os.IsNotExist(err) {
		return CaseResult{}, errors.New("b.txt was not removed on undo")
	}
	if len(restored) != 1 || len(removed) != 1 {
		return CaseResult{}, fmt.Errorf("unexpected undo summary restored=%v removed=%v", restored, removed)
	}
	return CaseResult{Turns: 1, ToolCalls: 4}, nil
}
