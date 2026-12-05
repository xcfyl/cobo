package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"

	"cobo.local/agent/internal/agent"
)

type content struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Input     json.RawMessage `json:"input"`
}
type anthropicPacket struct {
	Type    string
	Index   int
	Block   content `json:"content_block"`
	Content []content
	Stop    string `json:"stop_reason"`
	Delta   struct {
		Text      string
		Thinking  string
		Signature string
		Input     string `json:"partial_json"`
		Stop      string `json:"stop_reason"`
	}
	Usage struct {
		Input  int `json:"input_tokens"`
		Output int `json:"output_tokens"`
	}
	Message struct {
		Usage struct {
			Input int `json:"input_tokens"`
		}
	}
}

func (m *model) anthropic(ctx context.Context, system string, history []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	type row struct {
		Role    string           `json:"role"`
		Content []map[string]any `json:"content"`
	}
	var messages []row
	for _, msg := range history {
		role := msg.Role
		var blocks []map[string]any
		if role == "tool" {
			role = "user"
			blocks = append(blocks, map[string]any{"type": "tool_result", "tool_use_id": msg.CallID, "content": msg.Text, "is_error": msg.Failed})
		} else {
			if msg.Reasoning != "" && msg.ReasoningSignature != "" {
				blocks = append(blocks, map[string]any{"type": "thinking", "thinking": msg.Reasoning, "signature": msg.ReasoningSignature})
			}
			if msg.Text != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": msg.Text})
			}
			for _, call := range msg.Calls {
				args := call.Args
				if len(args) == 0 || args[0] != '{' {
					args = json.RawMessage("{}")
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name, "input": args})
			}
		}
		if len(blocks) == 0 {
			continue
		}
		prev := len(messages) - 1
		if prev >= 0 && messages[prev].Role == role {
			messages[prev].Content = append(messages[prev].Content, blocks...)
		} else {
			messages = append(messages, row{role, blocks})
		}
	}
	req := map[string]any{"model": m.p.Model, "system": system, "messages": messages, "max_tokens": m.p.Output, "stream": true}
	switch m.officialHost() {
	case "api.minimax.cn", "api.minimax.io", "api.minimaxi.com":
		if m.p.Model == "MiniMax-M3" {
			req["thinking"] = map[string]string{"type": "disabled"}
		}
	}
	if len(specs) > 0 {
		var tools []map[string]any
		for _, s := range specs {
			tools = append(tools, map[string]any{"name": s.Name, "description": s.Description, "input_schema": s.Schema})
		}
		req["tools"] = tools
	}
	resp, err := m.request(ctx, http.MethodPost, "/messages", req)
	if err != nil {
		return agent.Reply{}, err
	}
	defer resp.Body.Close()
	var reply agent.Reply
	var answer strings.Builder
	var reasoning strings.Builder
	var signature strings.Builder
	var stop string
	finished := false
	calls := map[int]agent.Call{}
	fragments := map[int]string{}
	text := func(s string, live bool) error {
		if answer.Len()+len(s) > 2<<20 {
			return errors.New("model response exceeds size limit")
		}
		answer.WriteString(s)
		if live && delta != nil && s != "" {
			delta(agent.Fragment{Text: s})
		}
		return nil
	}
	thinking := func(s string, live bool) error {
		if reasoning.Len()+len(s) > 2<<20 {
			return errors.New("model reasoning exceeds size limit")
		}
		reasoning.WriteString(s)
		if live && delta != nil && s != "" {
			delta(agent.Fragment{Reasoning: true, Text: s})
		}
		return nil
	}
	handle := func(raw string) error {
		var p anthropicPacket
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return errors.New("invalid Messages API response")
		}
		switch p.Type {
		case "error":
			return errors.New("provider returned an error during generation")
		case "message":
			for i, b := range p.Content {
				if b.Type == "tool_use" {
					calls[i] = agent.Call{ID: b.ID, Name: b.Name, Args: b.Input}
				}
				if b.Type == "text" {
					if err := text(b.Text, false); err != nil {
						return err
					}
				}
				if b.Type == "thinking" {
					if err := thinking(b.Thinking, false); err != nil {
						return err
					}
					signature.Reset()
					signature.WriteString(b.Signature)
				}
			}
			reply.InputTokens, reply.OutputTokens = p.Usage.Input, p.Usage.Output
			stop, finished = p.Stop, true
		case "message_start":
			reply.InputTokens = p.Message.Usage.Input
		case "content_block_start":
			if p.Index < 0 || p.Index > 128 {
				return errors.New("invalid Messages API block index")
			}
			if p.Block.Type == "tool_use" {
				calls[p.Index] = agent.Call{ID: p.Block.ID, Name: p.Block.Name, Args: p.Block.Input}
			}
			if p.Block.Type == "text" {
				return text(p.Block.Text, true)
			}
			if p.Block.Type == "thinking" {
				return thinking(p.Block.Thinking, true)
			}
		case "content_block_delta":
			if p.Index < 0 || p.Index > 128 {
				return errors.New("invalid Messages API block index")
			}
			if p.Delta.Input != "" {
				fragments[p.Index] += p.Delta.Input
				if len(fragments[p.Index]) > 1<<20 {
					return errors.New("tool arguments exceed size limit")
				}
			}
			if p.Delta.Signature != "" {
				signature.Reset()
				signature.WriteString(p.Delta.Signature)
			}
			if p.Delta.Thinking != "" {
				if err := thinking(p.Delta.Thinking, true); err != nil {
					return err
				}
			}
			return text(p.Delta.Text, true)
		case "message_delta":
			if p.Delta.Stop != "" {
				stop = p.Delta.Stop
			}
			if p.Usage.Output > 0 {
				reply.OutputTokens = p.Usage.Output
			}
		case "message_stop":
			finished = true
		}
		return nil
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return agent.Reply{}, err
		}
		if err := handle(string(raw)); err != nil {
			return agent.Reply{}, err
		}
	} else if err := stream(resp.Body, handle); err != nil {
		return agent.Reply{}, err
	}
	if !finished || stop == "" {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrUnavailable, Detail: "Messages API stream ended without a completion marker"}
	}
	if stop == "refusal" {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrProtocol, Detail: "response refused by provider"}
	}
	reply.Text, reply.Truncated = answer.String(), stop == "max_tokens"
	reply.Reasoning = reasoning.String()
	reply.ReasoningSignature = signature.String()
	var indices []int
	for i := range calls {
		indices = append(indices, i)
	}
	sort.Ints(indices)
	for _, i := range indices {
		call := calls[i]
		if fragments[i] != "" {
			call.Args = json.RawMessage(fragments[i])
		}
		reply.Calls = append(reply.Calls, call)
	}
	return reply, nil
}
