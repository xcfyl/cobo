package agent

import (
	"context"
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
	InputTokens, OutputTokens int
}

type Compacting struct {
	Estimate, Budget int
}

func (TurnStarted) event()   {}
func (ModelRequest) event()  {}
func (ModelDelta) event()    {}
func (ModelRetry) event()    {}
func (ModelFinished) event() {}
func (Compacting) event()    {}

type Verdict int

const (
	Allow Verdict = iota
	Deny
	Ask
)

type Decision struct {
	Verdict Verdict
	Reason  string
}

type Check struct {
	Call Call
	Spec Spec
	// Approved is set when the user already approved the call. The policy may
	// still deny it, for example after a permission change; Ask is treated as Allow.
	Approved bool
}

// BeforeToolCall decides whether a validated call may run. An error stops the run.
type BeforeToolCall func(context.Context, Check) (Decision, error)
