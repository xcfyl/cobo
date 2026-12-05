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

type chatCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}
type chatMessage struct {
	Content string     `json:"content"`
	Calls   []chatCall `json:"tool_calls"`
}
type chatPacket struct {
	Error   *struct{ Message string } `json:"error"`
	Choices []struct {
		Index   int
		Message chatMessage
		Delta   chatMessage
		Finish  string `json:"finish_reason"`
	}
	Usage struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
	}
}

func (m *model) chat(ctx context.Context, system string, history []agent.Message, specs []agent.Spec, delta func(string)) (agent.Reply, error) {
	messages := []map[string]any{{"role": "system", "content": system}}
	for _, msg := range history {
		row := map[string]any{"role": msg.Role, "content": msg.Text}
		if len(msg.Calls) > 0 {
			calls := make([]map[string]any, 0, len(msg.Calls))
			for _, c := range msg.Calls {
				calls = append(calls, map[string]any{"id": c.ID, "type": "function", "function": map[string]string{"name": c.Name, "arguments": string(c.Args)}})
			}
			row["tool_calls"] = calls
		}
		if msg.Role == "tool" {
			row["tool_call_id"] = msg.CallID
		}
		messages = append(messages, row)
	}
	req := map[string]any{"model": m.p.Model, "messages": messages, "stream": true, "max_tokens": m.p.Output}
	if m.officialHost() == "api.deepseek.com" {
		// DeepSeek in thinking mode requires replaying reasoning_content with tools.
		// Non-thinking mode accepts our provider-neutral message history.
		req["thinking"] = map[string]string{"type": "disabled"}
	}
	if len(specs) > 0 {
		tools := make([]map[string]any, 0, len(specs))
		for _, s := range specs {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": s.Name, "description": s.Description, "parameters": s.Schema}})
		}
		req["tools"] = tools
	}
	resp, err := m.request(ctx, http.MethodPost, "/chat/completions", req)
	var rejected *responseError
	if errors.As(err, &rejected) && rejected.status == http.StatusBadRequest {
		detail := strings.ToLower(rejected.detail)
		if strings.Contains(detail, "max_tokens") && strings.Contains(detail, "max_completion_tokens") {
			delete(req, "max_tokens")
			req["max_completion_tokens"] = m.p.Output
			resp, err = m.request(ctx, http.MethodPost, "/chat/completions", req)
		}
	}
	if err != nil {
		return agent.Reply{}, err
	}
	defer resp.Body.Close()
	var reply agent.Reply
	var answer strings.Builder
	calls := map[int]chatCall{}
	finish := ""
	consume := func(packet string, full bool) error {
		if packet == "[DONE]" {
			return io.EOF
		}
		var chunk chatPacket
		if err := json.Unmarshal([]byte(packet), &chunk); err != nil {
			return errors.New("invalid chat completion response")
		}
		if chunk.Error != nil {
			return errors.New("provider returned an error during generation")
		}
		if chunk.Usage.Prompt > 0 {
			reply.InputTokens = chunk.Usage.Prompt
		}
		if chunk.Usage.Completion > 0 {
			reply.OutputTokens = chunk.Usage.Completion
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			msg := choice.Delta
			if full {
				msg = choice.Message
			}
			if msg.Content != "" {
				if answer.Len()+len(msg.Content) > 2<<20 {
					return errors.New("model response exceeds size limit")
				}
				answer.WriteString(msg.Content)
				if delta != nil && !full {
					delta(msg.Content)
				}
			}
			if choice.Finish != "" {
				finish = choice.Finish
			}
			for i, c := range msg.Calls {
				if full {
					c.Index = i
				}
				if c.Index < 0 || c.Index >= 32 {
					return errors.New("invalid tool call index")
				}
				old := calls[c.Index]
				if c.ID != "" {
					old.ID = c.ID
				}
				old.Function.Name += c.Function.Name
				old.Function.Arguments += c.Function.Arguments
				if len(old.Function.Arguments) > 1<<20 {
					return errors.New("tool arguments exceed size limit")
				}
				calls[c.Index] = old
			}
		}
		return nil
	}
	if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return agent.Reply{}, err
		}
		err = consume(string(raw), true)
		if err != nil {
			return agent.Reply{}, err
		}
	} else {
		err = stream(resp.Body, func(packet string) error { return consume(packet, false) })
		if err != nil && !errors.Is(err, io.EOF) {
			return agent.Reply{}, err
		}
	}
	if finish == "" {
		return agent.Reply{}, errors.New("provider stream ended without a completion marker")
	}
	if finish == "content_filter" {
		return agent.Reply{}, errors.New("response filtered by provider")
	}
	reply.Text = answer.String()
	reply.Truncated = finish == "length"
	indices := make([]int, 0, len(calls))
	for i := range calls {
		indices = append(indices, i)
	}
	sort.Ints(indices)
	for _, i := range indices {
		c := calls[i]
		reply.Calls = append(reply.Calls, agent.Call{ID: c.ID, Name: c.Function.Name, Args: json.RawMessage(c.Function.Arguments)})
	}
	return reply, nil
}
