package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
)

type Call struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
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

type Checkpoint struct {
	Through int64
	Summary string
	Focus   string
}

func ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
