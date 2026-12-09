package agent

import "encoding/json"

// CallStatus is the durable progress of a call that has no result yet.
type CallStatus int

const (
	Pending  CallStatus = iota // registered with its reply, not started
	Running                    // Begin committed, result not committed
	Awaiting                   // waiting for an approval answer
	Answered                   // approval answered, not started
)

type Answer struct {
	Approve bool
	Note    string
}

type CallState struct {
	Call          Call
	Status        CallStatus
	Approval      string          // request ID when Awaiting
	Answer        *Answer         // the durable user decision, if any
	EffectiveArgs json.RawMessage // the arguments submitted for approval or recorded at Begin
	SpecDigest    string          // optional expected Spec.Digest from when the run started
}

// State is everything Loop.Run needs to advance a run, loaded from the
// durable record. A new run and a resumed run differ only in its contents.
type State struct {
	History       []Entry // history after the checkpoint, every past call paired with a result except Open
	Checkpoint    Checkpoint
	Open          []CallState                // calls of the run's latest reply without a result, in order
	Turns         int                        // model replies already committed by this run
	RewrittenArgs map[string]json.RawMessage // effective arguments of completed calls when different from the proposal
}

type ApprovalRequest struct {
	Reason string
	Kind   string // ""/"approval" or "question"
}

type CompactStats struct {
	Reason   string `json:"reason"` // "budget" or "overflow"
	Estimate int    `json:"estimate"`
	Budget   int    `json:"budget"`
}

// Recorder commits the durable boundaries of a run. Each method is one
// transaction together with its client event. Methods take no context so that
// results are still written after the run is cancelled; an error stops the run.
type Recorder interface {
	// TakeInputs commits follow-up user instructions queued for the run.
	TakeInputs() ([]Entry, error)
	// Reply commits an assistant message and registers its calls as pending.
	Reply(Message) (int64, error)
	// Begin marks a pending or approved call running and records its effective arguments.
	// The tool runs only after Begin commits.
	Begin(Call) error
	Output(Call, []OutputChunk, bool) error
	// Finish commits the result message and the terminal call state.
	Finish(Call, Result) (int64, error)
	// Await records an approval request and its exact tool arguments, then returns its ID.
	Await(Call, ApprovalRequest) (string, error)
	Compact(Checkpoint, CompactStats) error
}

// SteeringChecker is an optional extension implemented by Recorders that
// distinguish immediate steering inputs from queued follow-up inputs. When
// HasSteering returns true between tool calls, Loop skips remaining unstarted
// calls in the current reply so the steering input enters the next model turn.
type SteeringChecker interface {
	HasSteering() (bool, error)
}
