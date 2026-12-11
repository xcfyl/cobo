package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"sync"
)

// Effect declares what a tool may change. Recovery re-runs interrupted
// ReadOnly calls and marks the others as unknown.
type Effect int

const (
	ReadOnly Effect = iota
	Writes
	External
)

type Spec struct {
	Name        string
	Description string
	Schema      json.RawMessage
	Effect      Effect
	Deferred    bool // hidden from model prompt until activated via Toolset.Activate
	Destructive bool // optional hint (e.g. MCP destructiveHint=true) requiring approval unless explicitly allowed
}

// Digest identifies a tool definition for resume verification.
func (s Spec) Digest() string {
	h := sha256.New()
	h.Write([]byte(s.Name))
	h.Write([]byte{0})
	h.Write([]byte(s.Description))
	h.Write([]byte{0})
	h.Write([]byte(strconv.Itoa(int(s.Effect))))
	h.Write([]byte{0})
	h.Write(s.Schema)
	if s.Destructive {
		h.Write([]byte("\x00destructive=1"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

type OutputStream string

const (
	Stdout OutputStream = "stdout"
	Stderr OutputStream = "stderr"
)

type OutputChunk struct {
	Stream OutputStream `json:"stream"`
	Text   string       `json:"text"`
}

type Execution struct {
	ExitCode      *int   `json:"exitCode,omitempty"`
	DurationMs    int64  `json:"durationMs"`
	Outcome       string `json:"outcome"`
	Truncated     bool   `json:"truncated"`
	Error         string `json:"error,omitempty"`
	Sandbox       string `json:"sandbox,omitempty"`
	SandboxDenied bool   `json:"sandboxDenied,omitempty"`
}

type OutputSink func(chunks []OutputChunk, truncated bool) error

type Invocation struct {
	CallID string
	Args   json.RawMessage
	// Output receives incremental output. It is never nil when called by Loop.
	Output OutputSink
	// Answer carries the user's approval/question response when a paused call resumes.
	Answer *Answer
}

// Status is the terminal state of a tool call. The values double as the
// persisted call state shown to clients.
type Status string

const (
	Completed  Status = "completed"
	Failed     Status = "failed"
	Invalid    Status = "invalid"
	Denied     Status = "denied"
	Cancelled  Status = "cancelled"
	NotStarted Status = "not_started"
	Unknown    Status = "unknown"
)

type Result struct {
	Status      Status
	Text        string
	Attachments []Attachment
	Execution   *Execution
}

// Message is the tool result as stored in the session history.
func (r Result) Message(callID string) Message {
	return Message{
		Role:        "tool",
		CallID:      callID,
		Text:        r.Text,
		Attachments: r.Attachments,
		Failed:      r.Status != Completed,
	}
}

// Parallelizable overrides default same-turn batch concurrency for specific call
// arguments while retaining the tool's crash-recovery Effect classification.
// Non-ReadOnly tools may opt in for read-only/isolated invocations (e.g. explore
// subagents or worktree tasks), and ReadOnly tools may opt out when a call alters
// run-scoped state (e.g. activating a skill with runtime constraints).
type Parallelizable interface {
	CanParallel(args json.RawMessage) bool
}

// ResourceScoped may be implemented by Writes tools to declare the logical
// resource keys (e.g. normalized workspace-relative paths) a call mutates.
// Consecutive ResourceScoped Writes calls with non-empty, pairwise-disjoint
// resource keys may execute concurrently within a write batch, while overlapping
// keys or transitions between read and write batches serialize strictly.
type ResourceScoped interface {
	ResourceKeys(args json.RawMessage) []string
}

// Tool runs one call. A returned error marks the call failed and is shown to
// the model together with any Result text; Result.Status may refine it.
type Tool interface {
	Spec() Spec
	Run(context.Context, Invocation) (Result, error)
}

// ArgumentValidator checks the exact arguments that would be executed or shown
// for approval. It must not perform I/O or modify the arguments.
type ArgumentValidator interface {
	ValidateArgs(json.RawMessage) error
}

// ArgumentNormalizer canonicalizes model-emitted JSON arguments (such as
// unambiguous parameter aliases or string-encoded scalars) before policy
// checks, approval prompts, validation, and execution. It must be pure and
// idempotent (no I/O).
type ArgumentNormalizer interface {
	NormalizeArgs(json.RawMessage) (json.RawMessage, error)
}

// Reconciler is implemented by tools that can confirm the outcome of a call
// whose result was not recorded, for example through an idempotency key.
type Reconciler interface {
	Reconcile(context.Context, Call) (Result, bool, error)
}

// Toolset is the fixed set of tools for one run. The model sees exactly the
// specs of the tools that can be executed.
type Toolset struct {
	specs     []Spec
	lookup    map[string]toolEntry
	mu        sync.RWMutex
	activated map[string]bool
	visible   func(Spec) bool
}

type toolEntry struct {
	tool  Tool
	index int
}

func NewToolset(tools []Tool) (*Toolset, error) {
	set := &Toolset{
		lookup:    make(map[string]toolEntry, len(tools)),
		specs:     make([]Spec, 0, len(tools)),
		activated: make(map[string]bool),
	}
	if err := set.Add(tools...); err != nil {
		return nil, err
	}
	return set, nil
}

// Add appends additional tools to the Toolset prior to starting Loop.Run.
func (s *Toolset) Add(tools ...Tool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	specs := make([]Spec, len(tools))
	names := make(map[string]struct{}, len(tools))
	for i, t := range tools {
		spec := t.Spec()
		_, registered := s.lookup[spec.Name]
		_, repeated := names[spec.Name]
		if registered || repeated {
			return fmt.Errorf("duplicate tool %s", spec.Name)
		}
		names[spec.Name] = struct{}{}
		specs[i] = spec
	}
	for i, spec := range specs {
		s.lookup[spec.Name] = toolEntry{tool: tools[i], index: len(s.specs) + i}
	}
	s.specs = append(s.specs, specs...)
	return nil
}

// Defer changes model visibility without wrapping the tool or changing its capabilities.
// It is called during assembly, before Loop.Run.
func (s *Toolset) Defer(names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range names {
		if entry, ok := s.lookup[name]; ok {
			s.specs[entry.index].Deferred = true
		}
	}
}

// Restrict removes tools during assembly, retaining the same activation catalog.
func (s *Toolset) Restrict(keep func(Spec) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	specs := s.specs[:0]
	for _, spec := range s.specs {
		if !keep(spec) {
			delete(s.lookup, spec.Name)
			delete(s.activated, spec.Name)
			continue
		}
		entry := s.lookup[spec.Name]
		entry.index = len(specs)
		s.lookup[spec.Name] = entry
		specs = append(specs, spec)
	}
	clear(s.specs[len(specs):])
	s.specs = specs
}

// Specs returns a read-only view of all tool specifications, including deferred ones.
func (s *Toolset) Specs() []Spec { return s.specs }

// FilterModelTools narrows the model's view of the catalog during assembly.
// Multiple calls compose with logical AND. Lookup and digests still include
// filtered tools for policy checks and recovery.
func (s *Toolset) FilterModelTools(visible func(Spec) bool) {
	if visible == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.visible == nil {
		s.visible = visible
		return
	}
	prev := s.visible
	s.visible = func(spec Spec) bool {
		return prev(spec) && visible(spec)
	}
}

// ModelSpecs includes deferred tools that the model is allowed to discover.
func (s *Toolset) ModelSpecs() []Spec {
	s.mu.RLock()
	visible := s.visible
	s.mu.RUnlock()
	if visible == nil {
		return s.specs
	}
	var out []Spec
	for _, spec := range s.specs {
		if visible(spec) {
			out = append(out, spec)
		}
	}
	return out
}

// ActiveSpecs returns non-deferred tool specifications plus any deferred tools
// explicitly activated during the current run.
func (s *Toolset) ActiveSpecs() []Spec {
	specs := s.ModelSpecs()
	hasDeferred := false
	for _, sp := range specs {
		if sp.Deferred {
			hasDeferred = true
			break
		}
	}
	if !hasDeferred {
		return specs
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Spec, 0, len(specs))
	for _, sp := range specs {
		if !sp.Deferred || s.activated[sp.Name] {
			out = append(out, sp)
		}
	}
	return out
}

// Activate makes a deferred tool visible to subsequent model requests in the run.
func (s *Toolset) Activate(names ...string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var added []string
	for _, n := range names {
		entry, ok := s.lookup[n]
		if !ok || s.activated[n] {
			continue
		}
		spec := s.specs[entry.index]
		if !spec.Deferred || (s.visible != nil && !s.visible(spec)) {
			continue
		}
		s.activated[n] = true
		added = append(added, n)
	}
	return added
}
func (s *Toolset) Lookup(name string) (Tool, bool) {
	entry, ok := s.lookup[name]
	return entry.tool, ok
}

// Digests maps each tool name to its Spec digest.
func (s *Toolset) Digests() map[string]string {
	out := make(map[string]string, len(s.specs))
	for _, spec := range s.specs {
		out[spec.Name] = spec.Digest()
	}
	return out
}

// Fingerprint is a stable hash of the entire toolset.
func (s *Toolset) Fingerprint() string {
	names := make([]string, 0, len(s.specs))
	digests := s.Digests()
	for name := range digests {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		h.Write([]byte(name))
		h.Write([]byte{'='})
		h.Write([]byte(digests[name]))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
