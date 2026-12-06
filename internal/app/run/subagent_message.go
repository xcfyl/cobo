package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"cobo.local/agent/internal/agent"
)

type subagentMessageTool struct {
	s         *Service
	sessionID string
}

func (t subagentMessageTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "send_subagent_message",
		Description: "Send a follow-up to a subagent in this session by the ID returned by run_subagent. Queues work for an idle subagent and returns after the message is accepted.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"message":{"type":"string"}},"required":["id","message"],"additionalProperties":false}`),
		Effect:      agent.External,
	}
}

func (t subagentMessageTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	message := strings.TrimSpace(args.Message)
	if message == "" || args.ID == "" {
		return agent.Result{Status: agent.Invalid}, errors.New("provide a subagent ID and non-empty message")
	}
	if err := ctx.Err(); err != nil {
		return agent.Result{Status: agent.Cancelled}, err
	}
	text := "Follow-up from the main agent:\n" + message
	if err := t.s.SendSubagentInput(t.sessionID, args.ID, inv.CallID, text, InputKindFollowup); err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	return agent.Result{Status: agent.Completed, Text: "Message queued for " + args.ID + "."}, nil
}
