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

type Message struct {
	Role               string `json:"role"`
	Text               string `json:"text"`
	Reasoning          string `json:"reasoning,omitempty"`
	ReasoningSignature string `json:"reasoningSignature,omitempty"`
	Calls              []Call `json:"calls,omitempty"`
	CallID             string `json:"callId,omitempty"`
	Failed             bool   `json:"failed,omitempty"`
}

type Entry struct {
	Seq int64 `json:"seq"`
	Message
}

type Reply struct {
	Text               string
	Reasoning          string
	ReasoningSignature string
	Calls              []Call
	InputTokens        int
	OutputTokens       int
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
