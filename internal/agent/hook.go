package agent

import (
	"context"
	"encoding/json"
	"time"
)

// Event is a transient observation of loop progress. Observers must not
// block; nothing in an Event is needed to resume a run.
type Event interface{ event() }

type TurnStarted struct{ Turn int }

type ModelRequest struct {
	Turn, Attempt int
	Estimate      int
}

type ModelDelta struct {
	Reasoning bool
	Text      string
}

type ModelRetry struct {
	Attempt int
	Delay   time.Duration
	Err     error
}

type ModelFinished struct {
	Usage Usage
	Ratio float64
}

type Compacting struct {
	Estimate, Budget int
}

// Compacted reports the outcome of a micro-compaction or durable checkpoint
// compaction pass, including its tier, token estimates, and wall time.
type Compacted struct {
	Tier       string // "micro", "summary", "full_fold", "fallback"
	Reason     string // "budget" or "overflow"
	Before     int
	After      int
	Budget     int
	DurationMs int64
}

func (TurnStarted) event()   {}
func (ModelRequest) event()  {}
func (ModelDelta) event()    {}
func (ModelRetry) event()    {}
func (ModelFinished) event() {}
func (Compacting) event()    {}
func (Compacted) event()     {}

type Verdict int

const (
	Allow Verdict = iota
	Deny
	Ask
)

type Decision struct {
	Verdict     Verdict
	Reason      string
	Kind        string          // optional approval kind: ""/"approval" or "question"
	UpdatedArgs json.RawMessage // optional rewritten arguments to execute or present for approval
}

type Check struct {
	Call Call
	Spec Spec
	// Approved refers to the exact arguments in Call. The policy may still deny
	// them. An approval recheck keeps these arguments fixed.
	Approved bool
}

// BeforeToolCall decides whether a validated call may run. An error stops the run.
type BeforeToolCall func(context.Context, Check) (Decision, error)

// AfterToolCall runs after a tool completes and before Recorder.Finish commits
// its result to history, allowing hooks to append diagnostic context.
type AfterToolCall func(context.Context, Call, Result) (Result, error)

// StopHook runs when the model finishes a turn with no tool calls. Returning a
// non-empty continuation prompt appends a user follow-up and continues the loop.
type StopHook func(context.Context, State, Reply) (string, error)

// ContextTransform inspects or rewrites the effective instructions and message
// list immediately before a model request without mutating persisted history.
type ContextTransform func(ctx context.Context, instructions string, messages []Message) (string, []Message, error)

// BudgetChecker runs before each model turn to enforce external run/daily cost
// caps. Returning a non-nil error (typically wrapping ErrCostLimit) aborts the
// run before issuing another provider request.
type BudgetChecker func(ctx context.Context) error
