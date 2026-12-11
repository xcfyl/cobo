package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
)

func TestBenchmarkRecorderClassifiesOutcomesAndRedactsTrace(t *testing.T) {
	secret := "sk-secret-canary-12345"
	set, err := agent.NewToolset([]agent.Tool{
		&agenttest.Tool{ToolSpec: agent.Spec{Name: "shell", Effect: agent.External}},
		&agenttest.Tool{ToolSpec: agent.Spec{Name: "edit_file", Effect: agent.Writes}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := newBenchmarkRecorder("prompt containing "+secret, set, time.Now(), true)
	rec.observe(agent.TurnStarted{Turn: 1})
	rec.observe(agent.Compacted{Tier: "micro", Reason: "budget", Before: 5000, After: 3100, Budget: 4500, DurationMs: 2})
	rec.observe(agent.Compacted{Tier: "summary", Reason: "budget", Before: 6200, After: 3400, Budget: 4500, DurationMs: 120})

	exitOne := 1
	exitZero := 0
	calls := []struct {
		call agent.Call
		res  agent.Result
	}{
		{
			call: agent.Call{ID: "c1", Name: "edit_file", Args: json.RawMessage(`{"content":"` + secret + `"}`)},
			res:  agent.Result{Status: agent.Invalid, Text: "bad args " + secret},
		},
		{
			call: agent.Call{ID: "c2", Name: "write_file", Args: json.RawMessage(`{}`)},
			res:  agent.Result{Status: agent.Invalid, Text: "unknown tool"},
		},
		{
			call: agent.Call{ID: "c3", Name: "edit_file", Args: json.RawMessage(`{"path":"a.go","new":"x"}`)},
			res:  agent.Result{Status: agent.Denied, Text: "read-only"},
		},
		{
			call: agent.Call{ID: "c4", Name: "shell", Args: json.RawMessage(`{"command":"go test ./..."}`)},
			res:  agent.Result{Status: agent.Failed, Text: "FAIL " + secret, Execution: &agent.Execution{ExitCode: &exitOne, DurationMs: 12}},
		},
		{
			call: agent.Call{ID: "c5", Name: "shell", Args: json.RawMessage(`{"command":"go  test   ./..."}`)},
			res:  agent.Result{Status: agent.Completed, Text: "ok", Execution: &agent.Execution{ExitCode: &exitZero, DurationMs: 10}},
		},
		{
			// Variant flags + pipe: NOT an exact repeat, but IS a repeated check family ("go:test").
			call: agent.Call{ID: "c5b", Name: "shell", Args: json.RawMessage(`{"command":"go test -v -cover ./... | tail -n 20"}`)},
			res:  agent.Result{Status: agent.Completed, Text: "ok", Execution: &agent.Execution{ExitCode: &exitZero, DurationMs: 14}},
		},
		{
			// Intervening successful write resets repeated-check and family tracking.
			call: agent.Call{ID: "c6", Name: "edit_file", Args: json.RawMessage(`{"path":"a.go","old":"1","new":"2"}`)},
			res:  agent.Result{Status: agent.Completed, Text: "Updated a.go"},
		},
		{
			call: agent.Call{ID: "c7", Name: "shell", Args: json.RawMessage(`{"command":"go test ./..."}`)},
			res:  agent.Result{Status: agent.Completed, Text: "ok", Execution: &agent.Execution{ExitCode: &exitZero, DurationMs: 11}},
		},
	}
	var planned []agent.Call
	for _, item := range calls {
		planned = append(planned, item.call)
	}
	if _, err := rec.Reply(agent.Message{Role: "assistant", Calls: planned}); err != nil {
		t.Fatal(err)
	}
	for _, item := range calls {
		if err := rec.Begin(item.call); err != nil {
			t.Fatal(err)
		}
		if _, err := rec.Finish(item.call, item.res); err != nil {
			t.Fatal(err)
		}
	}

	want := ToolOutcomes{
		InvalidArguments:     1,
		Denied:               1,
		CommandNonzero:       1,
		OtherFailures:        1, // unknown tool write_file
		RepeatedChecks:       1, // c5 repeated c4; c5b used flags+pipe; c7 was after edit_file c6
		RepeatedFamilyChecks: 1, // c5b repeated passing go:test family after c5
	}
	if rec.outcomes != want {
		t.Fatalf("outcomes = %+v, want %+v", rec.outcomes, want)
	}
	if rec.microCompactions != 1 || rec.compactionMs != 122 {
		t.Fatalf("compaction tracking = (micro=%d, ms=%d), want (1, 122)", rec.microCompactions, rec.compactionMs)
	}

	report := NewReport("benchmark", "test", "deepseek", "deepseek-flash", "chat", "abc", []CaseResult{
		{ID: "case-1", Category: "testing", Passed: true, StopReason: "passed", ToolCalls: 8, ToolErrors: 4, Compactions: 1, MicroCompactions: rec.microCompactions, CompactionMs: rec.compactionMs, ToolOutcomes: &rec.outcomes, Trace: rec.timeline},
		{ID: "case-2", Category: "testing", Skipped: true, StopReason: "skipped", ToolOutcomes: &ToolOutcomes{InvalidArguments: 9}},
	})
	if report.Metrics.ToolOutcomes == nil || *report.Metrics.ToolOutcomes != want {
		t.Fatalf("aggregated Metrics.ToolOutcomes = %+v, want %+v", report.Metrics.ToolOutcomes, want)
	}
	if report.Metrics.MicroCompactions != 1 || report.Metrics.TotalCompactionMs != 122 {
		t.Fatalf("aggregated compaction metrics = (micro=%d, ms=%d)", report.Metrics.MicroCompactions, report.Metrics.TotalCompactionMs)
	}
	md := FormatReportMarkdown(report)
	if !strings.Contains(md, "| Tool Outcomes | invalid=1 / denied=1 / nonzero=1 / other=1 / repeatedExact=1 / repeatedFamily=1 |") {
		t.Fatalf("markdown missing Tool Outcomes row:\n%s", md)
	}
	if !strings.Contains(md, "| Compactions | 1 (micro=1, 122ms) |") {
		t.Fatalf("markdown missing Compactions timing row:\n%s", md)
	}

	var buf bytes.Buffer
	if err := WriteTrace(&buf, report); err != nil {
		t.Fatal(err)
	}
	raw := buf.String()
	if strings.Contains(raw, secret) {
		t.Fatalf("trace leaked secret/prompt/arg/output:\n%s", raw)
	}
	for _, wantTok := range []string{`"category":"unknown_tool"`, `"tool":"unknown"`, `"shellKind":"test"`, `"checkFamily":"go:test"`, `"piped":true`, `"repeatedFamily":true`, `"tier":"micro"`, `"tokensAfter":3100`, `"stopReason":"passed"`, `"stopReason":"skipped"`} {
		if !strings.Contains(raw, wantTok) {
			t.Fatalf("trace missing %s:\n%s", wantTok, raw)
		}
	}
}

func TestClassifyRunError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{nil, "completed"},
		{agent.ErrTurns, "max_turns"},
		{agent.ErrCostLimit, "cost_limit"},
		{agent.ErrBudget, "context_budget"},
		{agent.ErrDoomLoop, "doom_loop"},
		{agent.ErrOutputLimit, "output_limit"},
		{context.DeadlineExceeded, "timeout"},
		{context.Canceled, "cancelled"},
		{&agent.ModelError{Kind: agent.ErrRateLimit, Status: 429}, "model_error"},
		{errors.New("boom"), "runtime_error"},
	}
	for _, tc := range cases {
		if got := classifyRunError(tc.err); got != tc.want {
			t.Errorf("classifyRunError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
