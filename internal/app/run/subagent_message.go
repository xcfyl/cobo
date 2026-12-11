package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
)

type subagentMessageTool struct {
	s         *Service
	sessionID string
}

func (t subagentMessageTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "send_subagent_message",
		Description: "Send a follow-up (or steering) message to a subagent in this session by the ID returned by run_subagent. Call wait_subagent afterward to read the subagent's reply.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"},"message":{"type":"string"},"kind":{"type":"string","enum":["followup","steering"],"description":"Defaults to followup; steering skips unstarted tool calls in the subagent's current turn"}},"required":["id","message"],"additionalProperties":false}`),
		Effect:      agent.External,
	}
}

func (t subagentMessageTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		ID      string `json:"id"`
		Message string `json:"message"`
		Kind    string `json:"kind"`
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
	kind := args.Kind
	if kind == "" {
		kind = InputKindFollowup
	}
	text := "Follow-up from the main agent:\n" + message
	if err := t.s.SendSubagentInput(t.sessionID, args.ID, inv.CallID, text, kind); err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	return agent.Result{Status: agent.Completed, Text: "Message queued for " + args.ID + ". Call wait_subagent to collect its response when ready."}, nil
}

type waitSubagentTool struct {
	s         *Service
	sessionID string
}

func (t waitSubagentTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "wait_subagent",
		Description: "Wait for one or more background or resumed subagents in this session to reach a terminal state (completed/failed/cancelled/interrupted) and return their latest status and final report.",
		Schema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"ids":{"type":"array","items":{"type":"string"},"minItems":1,"maxItems":16,"description":"Subagent IDs returned by run_subagent"},
				"timeoutSeconds":{"type":"integer","minimum":1,"maximum":600,"description":"Max seconds to wait (default 180)"}
			},
			"required":["ids"],
			"additionalProperties":false
		}`),
		Effect: agent.ReadOnly,
	}
}

func isTerminalSubagentPhase(phase string) bool {
	switch phase {
	case "completed", "failed", "cancelled", "interrupted":
		return true
	}
	return false
}

func (t waitSubagentTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		IDs            []string `json:"ids"`
		TimeoutSeconds int      `json:"timeoutSeconds"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	if len(args.IDs) == 0 {
		return agent.Result{Status: agent.Invalid}, errors.New("provide at least one subagent ID")
	}
	timeout := args.TimeoutSeconds
	if timeout <= 0 {
		timeout = 180
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()

	// Brief settle check + polling loop backed by durable SQLite subagent status.
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	latest := make(map[string]SubagentEvent, len(args.IDs))
	for {
		allDone := true
		for _, id := range args.IDs {
			st, err := t.s.subagents.SubagentStatus(t.sessionID, id)
			if err != nil {
				return agent.Result{Status: agent.Failed}, fmt.Errorf("subagent %s: %w", id, err)
			}
			latest[id] = st
			if st.Phase == "queued" {
				// Parent holds busyWorkspaces[ws], so worker.ClaimSubagent skips it;
				// claim and resume directly under parent ctx to prevent deadlock.
				t.s.tryResumeQueuedSubagent(ctx, t.sessionID, id)
			}
			if !isTerminalSubagentPhase(st.Phase) {
				allDone = false
			}
		}
		if allDone {
			break
		}
		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return agent.Result{Status: agent.Cancelled}, ctx.Err()
			}
			// Return partial status cleanly on wait timeout rather than hard-failing.
			goto render
		case <-tick.C:
		}
	}

render:
	var out strings.Builder
	for _, id := range args.IDs {
		st := latest[id]
		report := t.s.latestSubagentReply(t.sessionID, id)
		if report == "" {
			report = st.Summary
		}
		if report == "" {
			report = st.Detail
		}
		fmt.Fprintf(&out, "[subagent:%s | role:%s | model:%s | phase:%s | turns:%d]\n", id, st.Role, st.Model, st.Phase, st.Turn)
		if st.Detail != "" && st.Detail != report {
			fmt.Fprintf(&out, "detail: %s\n", st.Detail)
		}
		if report != "" {
			out.WriteString(report)
			out.WriteString("\n")
		}
		out.WriteByte('\n')
	}
	return agent.Result{Status: agent.Completed, Text: strings.TrimSpace(out.String())}, nil
}

func (s *Service) latestSubagentReply(sessionID, subID string) string {
	state, err := s.subagents.LoadSubagentState(sessionID, subID)
	if err != nil {
		return ""
	}
	for i := len(state.History) - 1; i >= 0; i-- {
		if state.History[i].Role == "assistant" && strings.TrimSpace(state.History[i].Text) != "" {
			return strings.TrimSpace(state.History[i].Text)
		}
	}
	return ""
}
