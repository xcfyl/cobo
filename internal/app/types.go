package app

import (
	"context"
	"encoding/json"

	"cobo.local/agent/internal/agent"
)

type Profile struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	URL        string `json:"url"`
	Model      string `json:"model"`
	Context    int    `json:"context"`
	Output     int    `json:"output"`
	HasKey     bool   `json:"hasKey"`
	Credential string `json:"-"`
}

type Session struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Workspace string `json:"workspace"`
	ProfileID string `json:"profileId"`
	Created   string `json:"created"`
}

type Run struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Created   string `json:"created"`
	Started   string `json:"started,omitempty"`
	Finished  string `json:"finished,omitempty"`
}

type Event struct {
	ID    int64           `json:"id"`
	RunID string          `json:"runId,omitempty"`
	Type  string          `json:"type"`
	Data  json.RawMessage `json:"data"`
}

type ToolRecord struct {
	ID              string              `json:"id"`
	Name            string              `json:"name"`
	RunID           string              `json:"runId"`
	State           string              `json:"state"`
	Preview         []agent.OutputChunk `json:"preview,omitempty"`
	OutputTruncated bool                `json:"outputTruncated,omitempty"`
	Execution       *agent.Execution    `json:"execution,omitempty"`
}

type ToolOutput struct {
	CallID    string              `json:"callId"`
	Chunks    []agent.OutputChunk `json:"chunks"`
	Truncated bool                `json:"truncated"`
}

type ToolLog struct {
	Chunks    []agent.OutputChunk `json:"chunks"`
	After     int64               `json:"after"`
	Truncated bool                `json:"truncated"`
}

type Snapshot struct {
	Session  Session       `json:"session"`
	Messages []agent.Entry `json:"messages"`
	Runs     []Run         `json:"runs"`
	Tools    []ToolRecord  `json:"tools"`
	After    int64         `json:"after"`
	Partial  Partial       `json:"partial"`
}

type Partial struct {
	RunID    string `json:"runId,omitempty"`
	Text     string `json:"text"`
	Revision uint64 `json:"revision"`
}

type ModelFactory interface {
	New(Profile, string) (agent.Model, error)
	List(context.Context, Profile, string) ([]string, error)
}

type Credentials interface {
	Get(string) (string, error)
	Set(string, string) error
}

type MCPConfig struct {
	Name    string   `json:"name"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

type ToolFactory interface {
	Build(context.Context, string, MCPConfig) ([]agent.Tool, string, func(), error)
	Diff(context.Context, string) (string, error)
}
