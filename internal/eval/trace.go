package eval

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
	"github.com/xcfyl/cobo/internal/app"
)

// TraceEvent records timings and redacted outcomes without printing prompts,
// tool arguments, raw commands, process output, or provider errors.
type TraceEvent struct {
	Kind           string       `json:"kind"`
	Turn           int          `json:"turn,omitempty"`
	Attempt        int          `json:"attempt,omitempty"`
	ElapsedMs      int64        `json:"elapsedMs"`
	DurationMs     int64        `json:"durationMs,omitempty"`
	Tool           string       `json:"tool,omitempty"`
	ShellKind      string       `json:"shellKind,omitempty"`
	CheckFamily    string       `json:"checkFamily,omitempty"`
	Piped          bool         `json:"piped,omitempty"`
	Status         string       `json:"status,omitempty"`
	Category       string       `json:"category,omitempty"`
	Tier           string       `json:"tier,omitempty"`
	StopReason     string       `json:"stopReason,omitempty"`
	ExitCode       *int         `json:"exitCode,omitempty"`
	Repeated       bool         `json:"repeated,omitempty"`
	RepeatedFamily bool         `json:"repeatedFamily,omitempty"`
	Estimate       int          `json:"inputEstimate,omitempty"`
	TokensAfter    int          `json:"tokensAfter,omitempty"`
	Usage          *agent.Usage `json:"usage,omitempty"`
}

type ToolOutcomes struct {
	InvalidArguments     int `json:"invalidArguments,omitempty"`
	Denied               int `json:"denied,omitempty"`
	CommandNonzero       int `json:"commandNonzero,omitempty"`
	OtherFailures        int `json:"otherFailures,omitempty"`
	RepeatedChecks       int `json:"repeatedChecks,omitempty"`
	RepeatedFamilyChecks int `json:"repeatedFamilyChecks,omitempty"`
}

func (o *ToolOutcomes) Add(other ToolOutcomes) {
	o.InvalidArguments += other.InvalidArguments
	o.Denied += other.Denied
	o.CommandNonzero += other.CommandNonzero
	o.OtherFailures += other.OtherFailures
	o.RepeatedChecks += other.RepeatedChecks
	o.RepeatedFamilyChecks += other.RepeatedFamilyChecks
}

func (o ToolOutcomes) Any() bool {
	return o.InvalidArguments > 0 || o.Denied > 0 || o.CommandNonzero > 0 ||
		o.OtherFailures > 0 || o.RepeatedChecks > 0 || o.RepeatedFamilyChecks > 0
}

func classifyRunError(err error) string {
	switch {
	case err == nil:
		return "completed"
	case errors.Is(err, agent.ErrTurns):
		return "max_turns"
	case errors.Is(err, agent.ErrCostLimit):
		return "cost_limit"
	case errors.Is(err, agent.ErrBudget):
		return "context_budget"
	case errors.Is(err, agent.ErrDoomLoop):
		return "doom_loop"
	case errors.Is(err, agent.ErrOutputLimit):
		return "output_limit"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		var me *agent.ModelError
		if errors.As(err, &me) {
			return "model_error"
		}
		return "runtime_error"
	}
}

type benchmarkRecorder struct {
	*agenttest.Recorder
	tools            *agent.Toolset
	outcomes         ToolOutcomes
	commands         map[string]bool // exact check commands, kept in memory only
	families         map[string]bool // check families since last write/failure
	microCompactions int
	compactionMs     int64
	timeline         []TraceEvent
	started          map[string]time.Time
	wallStart        time.Time
	requestAt        time.Time
	turn             int
}

func newBenchmarkRecorder(prompt string, tools *agent.Toolset, start time.Time, trace bool) *benchmarkRecorder {
	r := &benchmarkRecorder{
		Recorder:  agenttest.NewRecorder(agent.Message{Role: "user", Text: prompt}),
		tools:     tools,
		wallStart: start,
		commands:  make(map[string]bool),
		families:  make(map[string]bool),
	}
	if trace {
		r.started = make(map[string]time.Time)
	}
	return r
}

func (r *benchmarkRecorder) add(e TraceEvent) {
	if r.started != nil {
		e.Turn = r.turn
		e.ElapsedMs = time.Since(r.wallStart).Milliseconds()
		r.timeline = append(r.timeline, e)
	}
}

func (r *benchmarkRecorder) observe(ev agent.Event) {
	switch e := ev.(type) {
	case agent.TurnStarted:
		r.turn = e.Turn
	case agent.Compacted:
		if e.Tier == "micro" {
			r.microCompactions++
		}
		r.compactionMs += e.DurationMs
		r.add(TraceEvent{
			Kind:        "compaction",
			Tier:        e.Tier,
			Status:      e.Reason,
			Estimate:    e.Before,
			TokensAfter: e.After,
			DurationMs:  e.DurationMs,
		})
	case agent.ModelRequest:
		if r.started != nil {
			r.requestAt = time.Now()
			r.add(TraceEvent{Kind: "model_request", Attempt: e.Attempt, Estimate: e.Estimate})
		}
	case agent.ModelFinished:
		if r.started != nil {
			r.add(TraceEvent{Kind: "model_reply", DurationMs: time.Since(r.requestAt).Milliseconds(), Usage: &e.Usage})
		}
	case agent.ModelRetry:
		if r.started != nil {
			r.add(TraceEvent{Kind: "model_retry", Attempt: e.Attempt, DurationMs: e.Delay.Milliseconds()})
		}
	}
}

func (r *benchmarkRecorder) Begin(call agent.Call) error {
	if err := r.Recorder.Begin(call); err != nil {
		return err
	}
	if r.started != nil {
		r.started[call.ID] = time.Now()
	}
	return nil
}

func (r *benchmarkRecorder) Finish(call agent.Call, result agent.Result) (int64, error) {
	seq, err := r.Recorder.Finish(call, result)
	if err != nil {
		return seq, err
	}
	event := TraceEvent{Kind: "tool_result", Tool: call.Name, Status: string(result.Status)}
	tool, registered := r.tools.Lookup(call.Name)
	if !registered {
		event.Tool = "unknown"
	}
	if started, ok := r.started[call.ID]; ok {
		event.DurationMs = time.Since(started).Milliseconds()
		delete(r.started, call.ID)
	}
	if result.Execution != nil {
		event.ExitCode = result.Execution.ExitCode
		event.DurationMs = result.Execution.DurationMs
	}
	switch {
	case result.Status == agent.Invalid && registered:
		r.outcomes.InvalidArguments++
		event.Category = "invalid_arguments"
	case result.Status == agent.Invalid && !registered:
		r.outcomes.OtherFailures++
		event.Category = "unknown_tool"
	case result.Status == agent.Denied || result.Execution != nil && result.Execution.SandboxDenied:
		r.outcomes.Denied++
		event.Category = "denied"
	case result.Status == agent.Failed && event.ExitCode != nil && *event.ExitCode != 0:
		r.outcomes.CommandNonzero++
		event.Category = "command_nonzero"
	case result.Status != agent.Completed:
		r.outcomes.OtherFailures++
		event.Category = "other_failure"
	}

	step := app.ClassifyStep(call, result)
	if call.Name == "shell" && registered {
		event.ShellKind = step.Label
		event.CheckFamily = step.Family
		event.Piped = step.Piped
	}

	executedCheck := result.Status == agent.Completed || event.Category == "command_nonzero"
	key := verificationKey(call)
	if key != "" && executedCheck {
		event.Repeated = r.commands[key]
		if event.Repeated {
			r.outcomes.RepeatedChecks++
		}
		r.commands[key] = true
	}

	switch {
	case step.Kind == agent.StepCheck && step.Family != "" && executedCheck:
		if result.Status == agent.Completed {
			if r.families[step.Family] {
				event.RepeatedFamily = true
				r.outcomes.RepeatedFamilyChecks++
			}
			r.families[step.Family] = true
		} else {
			clear(r.families)
		}
	case registered && tool.Spec().Effect != agent.ReadOnly &&
		step.Kind != agent.StepRead &&
		result.Status != agent.NotStarted && result.Status != agent.Invalid && result.Status != agent.Denied:
		// An intervening write or arbitrary external shell command may change future checks.
		clear(r.commands)
		clear(r.families)
	}
	r.add(event)
	return seq, nil
}

func verificationKey(call agent.Call) string {
	if call.Name != "shell" {
		return ""
	}
	var args struct{ Command, Cwd string }
	if json.Unmarshal(call.Args, &args) != nil || strings.ContainsAny(args.Command, "\n;|&<>`$") {
		return "" // Conservatively count exact repeated checks without pipelines.
	}
	words := strings.Fields(args.Command)
	if len(words) == 0 {
		return ""
	}
	info := app.ClassifyShellCommand(args.Command)
	if info.Kind != agent.StepCheck {
		return ""
	}
	return args.Cwd + "\x00" + strings.Join(words, " ")
}

func (r *benchmarkRecorder) verification(start time.Time, err error) {
	e := TraceEvent{Kind: "verification", Status: "passed", DurationMs: time.Since(start).Milliseconds()}
	if err != nil {
		e.Status = "failed"
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code := exit.ExitCode()
			e.ExitCode = &code
		}
	}
	r.add(e)
}

// WriteTrace emits one JSONL record per event, grouped by benchmark case.
func WriteTrace(w io.Writer, report Report) error {
	encoder := json.NewEncoder(w)
	for _, result := range report.Results {
		emit := func(e TraceEvent) error {
			return encoder.Encode(struct {
				Case string `json:"case"`
				TraceEvent
			}{result.ID, e})
		}
		for _, event := range result.Trace {
			if err := emit(event); err != nil {
				return err
			}
		}
		status := "failed"
		if result.Passed {
			status = "passed"
		} else if result.Skipped {
			status = "skipped"
		}
		stopReason := result.StopReason
		if stopReason == "" {
			stopReason = status
		}
		if err := emit(TraceEvent{Kind: "case_finished", Status: status, StopReason: stopReason, ElapsedMs: result.DurationMs}); err != nil {
			return err
		}
	}
	return nil
}
