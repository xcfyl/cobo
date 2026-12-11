package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

type Call struct {
	ID       string          `json:"id"`
	Name     string          `json:"name"`
	Args     json.RawMessage `json:"args"`
	RawArgs  string          `json:"-"` // bounded raw snippet preserved when model emitted malformed JSON
	ParseErr string          `json:"-"` // exact JSON parse diagnostic shown back to the model
}

// Usage records normalized token accounting for a single model reply or
// cumulative totals across turns. InputTokens is always total input tokens
// (including cached tokens); OutputTokens is total output tokens (including
// reasoning tokens).
type Usage struct {
	InputTokens      int `json:"inputTokens,omitempty"`
	OutputTokens     int `json:"outputTokens,omitempty"`
	CacheReadTokens  int `json:"cacheReadTokens,omitempty"`
	CacheWriteTokens int `json:"cacheWriteTokens,omitempty"`
	ReasoningTokens  int `json:"reasoningTokens,omitempty"`
}

func (u *Usage) Add(other Usage) {
	u.InputTokens += other.InputTokens
	u.OutputTokens += other.OutputTokens
	u.CacheReadTokens += other.CacheReadTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.ReasoningTokens += other.ReasoningTokens
}

func (u Usage) Empty() bool {
	return u.InputTokens == 0 && u.OutputTokens == 0 &&
		u.CacheReadTokens == 0 && u.CacheWriteTokens == 0 && u.ReasoningTokens == 0
}

type Attachment struct {
	Kind     string `json:"kind"`
	Path     string `json:"path,omitempty"`
	MimeType string `json:"mimeType"`
	Data     string `json:"data,omitempty"`
}

type Message struct {
	Role               string       `json:"role"`
	Text               string       `json:"text"`
	Reasoning          string       `json:"reasoning,omitempty"`
	ReasoningSignature string       `json:"reasoningSignature,omitempty"`
	ReasoningEncrypted string       `json:"reasoningEncrypted,omitempty"`
	Calls              []Call       `json:"calls,omitempty"`
	CallID             string       `json:"callId,omitempty"`
	Failed             bool         `json:"failed,omitempty"`
	Usage              *Usage       `json:"usage,omitempty"`
	Attachments        []Attachment `json:"attachments,omitempty"`
}

type Entry struct {
	Seq int64 `json:"seq"`
	Message
}

type Reply struct {
	Text               string
	Reasoning          string
	ReasoningSignature string
	ReasoningEncrypted string
	Calls              []Call
	Usage              Usage
	Truncated          bool
}

// Fragment is one streamed piece of model output. Reasoning fragments carry
// thinking text; Text fragments carry the user-visible answer.
type Fragment struct {
	Reasoning bool
	Text      string
}

type Model interface {
	Generate(context.Context, string, []Message, []Spec, func(Fragment)) (Reply, error)
}

// CheckRecord records the latest known outcome of a redacted verification family
// (for example "go:test" or "pytest") in Checkpoint.Ledger.
type CheckRecord struct {
	Family string `json:"family"`
	Passed bool   `json:"passed"`
	Stale  bool   `json:"stale,omitempty"`
}

// WorkLedger stores deterministic, program-owned working state extracted across
// compactions so files read/modified and verification status survive without
// relying on LLM recall or fragile Markdown parsing.
type WorkLedger struct {
	Read     []string      `json:"read,omitempty"`
	Modified []string      `json:"modified,omitempty"`
	Checks   []CheckRecord `json:"checks,omitempty"`
}

func (l *WorkLedger) IsEmpty() bool {
	return l == nil || (len(l.Read) == 0 && len(l.Modified) == 0 && len(l.Checks) == 0)
}

func (l *WorkLedger) Clone() *WorkLedger {
	if l.IsEmpty() {
		return nil
	}
	return &WorkLedger{
		Read:     slices.Clone(l.Read),
		Modified: slices.Clone(l.Modified),
		Checks:   slices.Clone(l.Checks),
	}
}

func (l *WorkLedger) Equal(other *WorkLedger) bool {
	if l.IsEmpty() && other.IsEmpty() {
		return true
	}
	if l.IsEmpty() || other.IsEmpty() {
		return false
	}
	return slices.Equal(l.Read, other.Read) &&
		slices.Equal(l.Modified, other.Modified) &&
		slices.Equal(l.Checks, other.Checks)
}

func (l *WorkLedger) Format() string {
	if l.IsEmpty() {
		return ""
	}
	var lines []string
	if len(l.Read) > 0 {
		lines = append(lines, "- Files already read (avoid re-reading unless changed): "+strings.Join(l.Read, ", "))
	}
	if len(l.Modified) > 0 {
		lines = append(lines, "- Files modified: "+strings.Join(l.Modified, ", "))
	}
	if len(l.Checks) > 0 {
		parts := make([]string, 0, len(l.Checks))
		for _, c := range l.Checks {
			status := "failed"
			if c.Passed {
				status = "passed"
			}
			if c.Stale {
				status += " (stale after later edit)"
			}
			parts = append(parts, c.Family+"="+status)
		}
		lines = append(lines, "- Verification checks: "+strings.Join(parts, "; "))
	}
	return strings.Join(lines, "\n")
}

// LedgerUpdater deterministically folds compacted entries into the structured
// WorkLedger without LLM involvement or raw secrets/outputs.
type LedgerUpdater func(prev *WorkLedger, compacted []Entry) *WorkLedger

// StepKind classifies a tool call for domain-agnostic churn guidance without
// coupling internal/agent to concrete tool names or shell syntax.
type StepKind uint8

const (
	StepOther StepKind = iota
	StepRead
	StepWrite
	StepCheck
)

// StepInfo holds redacted semantic metadata for a completed tool call.
type StepInfo struct {
	Kind   StepKind
	Family string // normalized verification family, e.g. "go:test"
	Piped  bool   // whether a command used pipes/redirections
	Label  string // redacted subcategory, e.g. "test", "lint_vet", "build", "inspect"
}

// StepClassifier maps a tool invocation and its outcome to redacted StepInfo.
type StepClassifier func(Call, Result) StepInfo

type Checkpoint struct {
	Through int64       `json:"through"`
	Summary string      `json:"summary"`
	Focus   string      `json:"focus"`
	Ledger  *WorkLedger `json:"ledger,omitempty"`
}

func (c Checkpoint) Equal(other Checkpoint) bool {
	return c.Through == other.Through &&
		c.Summary == other.Summary &&
		c.Focus == other.Focus &&
		c.Ledger.Equal(other.Ledger)
}

func ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
