package agenttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/xcfyl/cobo/internal/agent"
)

var ErrCrash = errors.New("simulated recorder crash")

type Request struct {
	System   string
	Messages []agent.Message
	Specs    []agent.Spec
}

type Step struct {
	Fragments []agent.Fragment
	Reply     agent.Reply
	Err       error
	Fn        func(context.Context, Request, func(agent.Fragment)) (agent.Reply, error)
}

// Model replays scripted replies and records every request it receives.
type Model struct {
	mu           sync.Mutex
	Steps        []Step
	CompactReply string // when non-empty, handles no-tool compaction calls without consuming Steps
	Requests     []Request
	step         int
}

func (m *Model) Generate(ctx context.Context, system string, messages []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	m.mu.Lock()
	req := Request{
		System:   system,
		Messages: append([]agent.Message(nil), messages...),
		Specs:    append([]agent.Spec(nil), specs...),
	}
	m.Requests = append(m.Requests, req)
	if len(specs) == 0 && m.CompactReply != "" && strings.HasPrefix(system, "Summarize prior work") {
		reply := agent.Reply{Text: m.CompactReply}
		m.mu.Unlock()
		return reply, nil
	}
	if m.step >= len(m.Steps) {
		m.mu.Unlock()
		return agent.Reply{}, fmt.Errorf("agenttest.Model: unexpected request #%d", m.step+1)
	}
	s := m.Steps[m.step]
	m.step++
	m.mu.Unlock()

	if s.Fn != nil {
		return s.Fn(ctx, req, delta)
	}
	for _, f := range s.Fragments {
		if delta != nil {
			delta(f)
		}
	}
	return s.Reply, s.Err
}

type CallRecord struct {
	Call          agent.Call
	EffectiveArgs json.RawMessage
	Seq           int64
	Status        agent.CallStatus // valid while Terminal == ""
	Terminal      agent.Status
	Approval      string
	Reason        string
	Answer        *agent.Answer
	Outputs       []agent.OutputChunk
	Truncated     bool
	Execution     *agent.Execution
}

type CompactionRecord struct {
	Checkpoint agent.Checkpoint
	Stats      agent.CompactStats
}

// Recorder is an in-memory agent.Recorder that supports crash injection and
// building a fresh agent.State for resume tests.
type Recorder struct {
	mu          sync.Mutex
	Entries     []agent.Entry
	Checkpoint  agent.Checkpoint
	Calls       []*CallRecord
	Compactions []CompactionRecord
	Pending     []string // queued follow-up user inputs
	Steering    []string // immediate steering user inputs

	// CrashOn, when > 0, returns ErrCrash on that 1-based write operation
	// (TakeInputs with data, Reply, Begin, Output, Finish, Await, Compact).
	CrashOn int
	Writes  int

	seq       int64
	approvals int
	turns     int
}

func NewRecorder(initial ...agent.Message) *Recorder {
	r := &Recorder{}
	for _, m := range initial {
		r.seq++
		r.Entries = append(r.Entries, agent.Entry{Seq: r.seq, Message: m})
	}
	return r
}

func (r *Recorder) QueueInput(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Pending = append(r.Pending, text)
}

func (r *Recorder) QueueSteering(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.Steering = append(r.Steering, text)
}

func (r *Recorder) HasSteering() (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.Steering) > 0, nil
}

func (r *Recorder) Answer(approvalID string, answer agent.Answer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.Calls {
		if c.Approval == approvalID {
			if c.Answer != nil {
				return nil
			}
			a := answer
			c.Answer = &a
			c.Status = agent.Answered
			return nil
		}
	}
	return fmt.Errorf("approval %q not found", approvalID)
}

func (r *Recorder) write() error {
	r.Writes++
	if r.CrashOn > 0 && r.Writes == r.CrashOn {
		return ErrCrash
	}
	return nil
}

func (r *Recorder) TakeInputs() ([]agent.Entry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	total := len(r.Steering) + len(r.Pending)
	if total == 0 {
		return nil, nil
	}
	if err := r.write(); err != nil {
		return nil, err
	}
	combined := append(append([]string(nil), r.Steering...), r.Pending...)
	out := make([]agent.Entry, 0, len(combined))
	for _, text := range combined {
		r.seq++
		e := agent.Entry{Seq: r.seq, Message: agent.Message{Role: "user", Text: text}}
		r.Entries = append(r.Entries, e)
		out = append(out, e)
	}
	r.Steering = nil
	r.Pending = nil
	return out, nil
}

func (r *Recorder) Reply(m agent.Message) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.write(); err != nil {
		return 0, err
	}
	r.seq++
	r.turns++
	r.Entries = append(r.Entries, agent.Entry{Seq: r.seq, Message: m})
	for _, c := range m.Calls {
		r.Calls = append(r.Calls, &CallRecord{Call: c, Seq: r.seq, Status: agent.Pending})
	}
	return r.seq, nil
}

func (r *Recorder) findCall(id string) (*CallRecord, error) {
	for _, c := range r.Calls {
		if c.Call.ID == id {
			return c, nil
		}
	}
	return nil, fmt.Errorf("call %q not registered", id)
}

func (r *Recorder) Begin(c agent.Call) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.write(); err != nil {
		return err
	}
	rec, err := r.findCall(c.ID)
	if err != nil {
		return err
	}
	rec.Status = agent.Running
	rec.EffectiveArgs = append(json.RawMessage(nil), c.Args...)
	return nil
}

func (r *Recorder) Output(c agent.Call, chunks []agent.OutputChunk, truncated bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.write(); err != nil {
		return err
	}
	rec, err := r.findCall(c.ID)
	if err != nil {
		return err
	}
	rec.Outputs = append(rec.Outputs, chunks...)
	rec.Truncated = rec.Truncated || truncated
	return nil
}

func (r *Recorder) Finish(c agent.Call, res agent.Result) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.write(); err != nil {
		return 0, err
	}
	rec, err := r.findCall(c.ID)
	if err != nil {
		return 0, err
	}
	rec.Terminal = res.Status
	rec.Execution = res.Execution
	r.seq++
	r.Entries = append(r.Entries, agent.Entry{Seq: r.seq, Message: res.Message(c.ID)})
	return r.seq, nil
}

func (r *Recorder) Await(c agent.Call, req agent.ApprovalRequest) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.write(); err != nil {
		return "", err
	}
	rec, err := r.findCall(c.ID)
	if err != nil {
		return "", err
	}
	r.approvals++
	id := fmt.Sprintf("appr_%d", r.approvals)
	rec.Status = agent.Awaiting
	rec.EffectiveArgs = append(json.RawMessage(nil), c.Args...)
	rec.Approval = id
	rec.Reason = req.Reason
	return id, nil
}

func (r *Recorder) Compact(cp agent.Checkpoint, stats agent.CompactStats) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.write(); err != nil {
		return err
	}
	r.Checkpoint = cp
	r.Compactions = append(r.Compactions, CompactionRecord{Checkpoint: cp, Stats: stats})
	return nil
}

// State constructs an agent.State from the durable records, ready to start or
// resume Loop.Run.
func (r *Recorder) State(digests map[string]string) agent.State {
	r.mu.Lock()
	defer r.mu.Unlock()
	var history []agent.Entry
	for _, e := range r.Entries {
		if e.Seq > r.Checkpoint.Through {
			history = append(history, e)
		}
	}
	var open []agent.CallState
	for _, c := range r.Calls {
		if c.Terminal != "" {
			continue
		}
		cs := agent.CallState{
			Call:          c.Call,
			EffectiveArgs: c.EffectiveArgs,
			Status:        c.Status,
			Approval:      c.Approval,
			Answer:        c.Answer,
		}
		if digests != nil {
			cs.SpecDigest = digests[c.Call.Name]
		}
		open = append(open, cs)
	}
	return agent.State{
		History:    history,
		Checkpoint: r.Checkpoint,
		Open:       open,
		Turns:      r.turns,
	}
}

type Tool struct {
	ToolSpec  agent.Spec
	RunFn     func(context.Context, agent.Invocation) (agent.Result, error)
	Reconcile func(context.Context, agent.Call) (agent.Result, bool, error)
}

func (t *Tool) Spec() agent.Spec {
	s := t.ToolSpec
	if len(s.Schema) == 0 {
		s.Schema = json.RawMessage(`{"type":"object"}`)
	}
	return s
}

func (t *Tool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.RunFn(ctx, inv)
}

type ReconcilingTool struct {
	*Tool
}

func (t ReconcilingTool) Reconcile(ctx context.Context, c agent.Call) (agent.Result, bool, error) {
	return t.Tool.Reconcile(ctx, c)
}
