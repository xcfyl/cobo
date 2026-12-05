package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
)

type Call struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type Message struct {
	Role   string `json:"role"`
	Text   string `json:"text"`
	Calls  []Call `json:"calls,omitempty"`
	CallID string `json:"callId,omitempty"`
	Failed bool   `json:"failed,omitempty"`
}

type Entry struct {
	Seq int64 `json:"seq"`
	Message
}

type Spec struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

type Reply struct {
	Text         string
	Calls        []Call
	InputTokens  int
	OutputTokens int
	Truncated    bool
}

type Model interface {
	Generate(context.Context, string, []Message, []Spec, func(string)) (Reply, error)
}

type Tool interface {
	Spec() Spec
	Run(context.Context, json.RawMessage) (string, error)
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
	ExitCode   *int   `json:"exitCode,omitempty"`
	DurationMs int64  `json:"durationMs"`
	Outcome    string `json:"outcome"`
	Truncated  bool   `json:"truncated"`
	Error      string `json:"error,omitempty"`
}

type OutputSink func(chunks []OutputChunk, truncated bool) error

type StreamingTool interface {
	Tool
	RunStreaming(context.Context, json.RawMessage, OutputSink) (string, *Execution, error)
}

type Checkpoint struct {
	Through int64
	Summary string
	Focus   string
}

type Recorder interface {
	Message(Message) (int64, error)
	Start(Call) error
	Output(Call, []OutputChunk, bool) error
	Result(Call, Message, *Execution) (int64, error)
	Compact(Checkpoint) error
	Delta(string)
}

type Config struct {
	Window       int
	Output       int
	Rounds       int
	Instructions string
}

var ErrBudget = errors.New("model context budget exhausted")
var ErrRounds = errors.New("tool round limit reached")

func ID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}
