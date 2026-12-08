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

type responsesUsage struct {
	Input        int `json:"input_tokens"`
	Output       int `json:"output_tokens"`
	InputDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

type responsesContent struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal"`
}

type responsesItem struct {
	ID               string             `json:"id"`
	Type             string             `json:"type"`
	Role             string             `json:"role"`
	CallID           string             `json:"call_id"`
	Name             string             `json:"name"`
	Arguments        string             `json:"arguments"`
	EncryptedContent string             `json:"encrypted_content"`
	Content          []responsesContent `json:"content"`
	Summary          []responsesContent `json:"summary"`
}

type responsesError struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

type responsesObject struct {
	Status            string          `json:"status"`
	Output            []responsesItem `json:"output"`
	Usage             *responsesUsage `json:"usage"`
	Error             *responsesError `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

type responsesEvent struct {
	Type        string           `json:"type"`
	OutputIndex int              `json:"output_index"`
	ItemID      string           `json:"item_id"`
	Delta       string           `json:"delta"`
	Text        string           `json:"text"`
	Arguments   string           `json:"arguments"`
	Refusal     string           `json:"refusal"`
	Item        *responsesItem   `json:"item"`
	Response    *responsesObject `json:"response"`
	Error       *responsesError  `json:"error"`
	Code        string           `json:"code"`
	Message     string           `json:"message"`
}

func (m *model) responses(ctx context.Context, system string, history []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	input := make([]map[string]any, 0, len(history))
	for _, msg := range history {
		switch msg.Role {
		case "user":
			if len(msg.Attachments) > 0 {
				parts := make([]map[string]any, 0, len(msg.Attachments)+1)
				if msg.Text != "" {
					parts = append(parts, map[string]any{"type": "input_text", "text": msg.Text})
				}
				for _, att := range msg.Attachments {
					if att.Kind == "image" && att.MimeType != "" && att.Data != "" {
						parts = append(parts, map[string]any{
							"type":      "input_image",
							"image_url": "data:" + att.MimeType + ";base64," + att.Data,
						})
					}
				}
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": parts,
				})
			} else {
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": msg.Text,
				})
			}
		case "assistant":
			if msg.ReasoningEncrypted != "" {
				summary := []map[string]any{}
				if msg.Reasoning != "" {
					summary = append(summary, map[string]any{"type": "summary_text", "text": msg.Reasoning})
				}
				input = append(input, map[string]any{
					"type":              "reasoning",
					"summary":           summary,
					"encrypted_content": msg.ReasoningEncrypted,
				})
			}
			if msg.Text != "" {
				input = append(input, map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{
						{"type": "output_text", "text": msg.Text},
					},
				})
			}
			for _, c := range msg.Calls {
				args := strings.TrimSpace(string(c.Args))
				if args == "" {
					args = "{}"
				}
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   c.ID,
					"name":      c.Name,
					"arguments": args,
				})
			}
		case "tool":
			var output any = msg.Text
			if len(msg.Attachments) > 0 {
				parts := make([]map[string]any, 0, len(msg.Attachments)+1)
				if msg.Text != "" {
					parts = append(parts, map[string]any{"type": "input_text", "text": msg.Text})
				}
				hasImage := false
				for _, att := range msg.Attachments {
					if att.Kind == "image" && att.MimeType != "" && att.Data != "" {
						hasImage = true
						parts = append(parts, map[string]any{
							"type":      "input_image",
							"image_url": "data:" + att.MimeType + ";base64," + att.Data,
						})
					}
				}
				if hasImage {
					output = parts
				}
			}
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": msg.CallID,
				"output":  output,
			})
		}
	}
	req := map[string]any{
		"model":             m.p.Model,
		"input":             input,
		"stream":            true,
		"store":             false,
		"include":           []string{"reasoning.encrypted_content"},
		"max_output_tokens": m.p.Output,
	}
	if system != "" {
		req["instructions"] = system
	}
	if mapped := mapOpenAIReasoningEffort(m.p.ReasoningEffort); mapped != "" {
		req["reasoning"] = map[string]any{"effort": mapped, "summary": "auto"}
	}
	if key := sessionCacheKey(ctx); key != "" {
		req["prompt_cache_key"] = key
	}
	if len(specs) > 0 {
		tools := make([]map[string]any, 0, len(specs))
		for _, s := range specs {
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        s.Name,
				"description": s.Description,
				"parameters":  s.Schema,
			})
		}
		req["tools"] = tools
	}

	resp, err := m.request(ctx, http.MethodPost, "/responses", req)
	for range 4 {
		var rejected *agent.ModelError
		if !errors.As(err, &rejected) || rejected.Status != http.StatusBadRequest {
			break
		}
		detail := strings.ToLower(rejected.Detail)
		changed := false
		if _, has := req["include"]; has && (strings.Contains(detail, "include") || strings.Contains(detail, "encrypted_content")) {
			delete(req, "include")
			changed = true
		} else if _, has := req["store"]; has && strings.Contains(detail, "store") {
			delete(req, "store")
			changed = true
		} else if _, has := req["reasoning"]; has && strings.Contains(detail, "reasoning") {
			delete(req, "reasoning")
			changed = true
		} else if _, has := req["prompt_cache_key"]; has && strings.Contains(detail, "prompt_cache_key") {
			delete(req, "prompt_cache_key")
			changed = true
		}
		if !changed {
			break
		}
		resp, err = m.request(ctx, http.MethodPost, "/responses", req)
	}
	if err != nil {
		return agent.Reply{}, err
	}
	defer resp.Body.Close()

	type callBuilder struct {
		id        string
		callID    string
		name      string
		arguments string
	}
	var reply agent.Reply
	var answer strings.Builder
	var reasoning strings.Builder
	var encryptedReasoning string
	var status string
	var incompleteReason string
	var refused bool
	finished := false
	sawTextDelta := false
	sawReasoningDelta := false
	calls := map[int]*callBuilder{}
	indexByItemID := map[string]int{}

	appendText := func(s string, live bool) error {
		if s == "" {
			return nil
		}
		if answer.Len()+len(s) > 2<<20 {
			return errors.New("model response exceeds size limit")
		}
		answer.WriteString(s)
		if live {
			sawTextDelta = true
			if delta != nil {
				delta(agent.Fragment{Text: s})
			}
		}
		return nil
	}
	appendReasoning := func(s string, live bool) error {
		if s == "" {
			return nil
		}
		if reasoning.Len()+len(s) > 2<<20 {
			return errors.New("model reasoning exceeds size limit")
		}
		reasoning.WriteString(s)
		if live {
			sawReasoningDelta = true
			if delta != nil {
				delta(agent.Fragment{Reasoning: true, Text: s})
			}
		}
		return nil
	}
	applyUsage := func(u *responsesUsage) {
		if u == nil {
			return
		}
		if u.Input > 0 {
			reply.Usage.InputTokens = u.Input
		}
		if u.Output > 0 {
			reply.Usage.OutputTokens = u.Output
		}
		if u.InputDetails != nil && u.InputDetails.CachedTokens > 0 {
			reply.Usage.CacheReadTokens = u.InputDetails.CachedTokens
		}
		if u.OutputDetails != nil && u.OutputDetails.ReasoningTokens > 0 {
			reply.Usage.ReasoningTokens = u.OutputDetails.ReasoningTokens
		}
	}
	ensureCall := func(idx int, itemID string) (*callBuilder, error) {
		if idx < 0 || idx > 128 {
			return nil, errors.New("invalid Responses API output index")
		}
		if b, ok := calls[idx]; ok {
			return b, nil
		}
		if itemID != "" {
			if existingIdx, ok := indexByItemID[itemID]; ok {
				return calls[existingIdx], nil
			}
		}
		b := &callBuilder{id: itemID}
		calls[idx] = b
		if itemID != "" {
			indexByItemID[itemID] = idx
		}
		return b, nil
	}
	applyItem := func(idx int, item responsesItem, final bool) error {
		switch item.Type {
		case "function_call":
			b, err := ensureCall(idx, item.ID)
			if err != nil {
				return err
			}
			if item.ID != "" {
				b.id = item.ID
				indexByItemID[item.ID] = idx
			}
			if item.CallID != "" {
				b.callID = item.CallID
			}
			if item.Name != "" {
				b.name = item.Name
			}
			if item.Arguments != "" && (final || b.arguments == "") {
				if len(item.Arguments) > 1<<20 {
					return errors.New("tool arguments exceed size limit")
				}
				b.arguments = item.Arguments
			}
		case "reasoning":
			if item.EncryptedContent != "" {
				encryptedReasoning = item.EncryptedContent
			}
			if final && !sawReasoningDelta && reasoning.Len() == 0 {
				for _, part := range item.Summary {
					if part.Text != "" {
						if err := appendReasoning(part.Text, false); err != nil {
							return err
						}
					}
				}
			}
		case "message":
			for _, part := range item.Content {
				if part.Type == "refusal" || part.Refusal != "" {
					refused = true
				}
				if final && !sawTextDelta && part.Text != "" && (part.Type == "output_text" || part.Type == "text") {
					if err := appendText(part.Text, false); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	applyResponse := func(obj *responsesObject, allowItems bool) error {
		if obj == nil {
			return nil
		}
		if obj.Status != "" {
			status = obj.Status
		}
		if obj.IncompleteDetails != nil && obj.IncompleteDetails.Reason != "" {
			incompleteReason = obj.IncompleteDetails.Reason
		}
		applyUsage(obj.Usage)
		if obj.Status == "failed" || obj.Error != nil {
			detail := "provider returned an error during generation"
			code := ""
			if obj.Error != nil {
				code = obj.Error.Code
				if strings.TrimSpace(obj.Error.Message) != "" {
					detail = strings.TrimSpace(obj.Error.Message)
				}
			}
			return &agent.ModelError{Kind: classifyResponsesError(code, detail), Detail: detail}
		}
		if allowItems {
			for idx, item := range obj.Output {
				if err := applyItem(idx, item, true); err != nil {
					return err
				}
			}
		}
		return nil
	}

	if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return agent.Reply{}, err
		}
		var obj responsesObject
		if err := json.Unmarshal(raw, &obj); err != nil {
			return agent.Reply{}, errors.New("invalid Responses API response")
		}
		if err := applyResponse(&obj, true); err != nil {
			return agent.Reply{}, err
		}
		finished = status == "completed" || status == "incomplete"
	} else {
		handle := func(packet string) error {
			if packet == "[DONE]" {
				return io.EOF
			}
			var ev responsesEvent
			if err := json.Unmarshal([]byte(packet), &ev); err != nil {
				return errors.New("invalid Responses API event")
			}
			switch ev.Type {
			case "response.output_text.delta":
				return appendText(ev.Delta, true)
			case "response.reasoning_summary_text.delta":
				return appendReasoning(ev.Delta, true)
			case "response.refusal.delta", "response.refusal.done":
				refused = true
			case "response.output_item.added":
				if ev.Item != nil {
					return applyItem(ev.OutputIndex, *ev.Item, false)
				}
			case "response.function_call_arguments.delta":
				b, err := ensureCall(ev.OutputIndex, ev.ItemID)
				if err != nil {
					return err
				}
				if len(b.arguments)+len(ev.Delta) > 1<<20 {
					return errors.New("tool arguments exceed size limit")
				}
				b.arguments += ev.Delta
			case "response.function_call_arguments.done":
				b, err := ensureCall(ev.OutputIndex, ev.ItemID)
				if err != nil {
					return err
				}
				if ev.Arguments != "" {
					if len(ev.Arguments) > 1<<20 {
						return errors.New("tool arguments exceed size limit")
					}
					b.arguments = ev.Arguments
				}
			case "response.output_item.done":
				if ev.Item != nil {
					return applyItem(ev.OutputIndex, *ev.Item, true)
				}
			case "response.completed":
				finished = true
				if status == "" {
					status = "completed"
				}
				return applyResponse(ev.Response, true)
			case "response.incomplete":
				finished = true
				status = "incomplete"
				return applyResponse(ev.Response, true)
			case "response.failed":
				if ev.Response != nil {
					if err := applyResponse(ev.Response, false); err != nil {
						return err
					}
				}
				return &agent.ModelError{Kind: agent.ErrUnavailable, Detail: "Responses API request failed"}
			case "error":
				detail := strings.TrimSpace(ev.Message)
				code := ev.Code
				if ev.Error != nil {
					if strings.TrimSpace(ev.Error.Message) != "" {
						detail = strings.TrimSpace(ev.Error.Message)
					}
					if ev.Error.Code != "" {
						code = ev.Error.Code
					}
				}
				if detail == "" {
					detail = "provider returned an error during generation"
				}
				return &agent.ModelError{Kind: classifyResponsesError(code, detail), Detail: detail}
			}
			return nil
		}
		if err := stream(resp.Body, handle); err != nil && !errors.Is(err, io.EOF) {
			return agent.Reply{}, err
		}
	}

	if !finished {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrUnavailable, Detail: "Responses API stream ended without a completion marker"}
	}
	if refused {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrProtocol, Detail: "response refused by provider"}
	}
	if status == "incomplete" {
		if incompleteReason == "content_filter" {
			return agent.Reply{}, &agent.ModelError{Kind: agent.ErrProtocol, Detail: "response filtered by provider"}
		}
		reply.Truncated = true
	}
	reply.Text = answer.String()
	reply.Reasoning = reasoning.String()
	reply.ReasoningEncrypted = encryptedReasoning

	indices := make([]int, 0, len(calls))
	for i := range calls {
		indices = append(indices, i)
	}
	sort.Ints(indices)
	for _, i := range indices {
		b := calls[i]
		id := b.callID
		if id == "" {
			id = b.id
		}
		reply.Calls = append(reply.Calls, agent.Call{
			ID:   id,
			Name: b.name,
			Args: json.RawMessage(b.arguments),
		})
	}
	return reply, nil
}

func classifyResponsesError(code, detail string) agent.ErrorKind {
	lower := strings.ToLower(code + " " + detail)
	switch {
	case strings.Contains(lower, "context_length") || strings.Contains(lower, "context window") ||
		strings.Contains(lower, "maximum context") || strings.Contains(lower, "prompt is too long") ||
		strings.Contains(lower, "token limit"):
		return agent.ErrContextOverflow
	case strings.Contains(lower, "rate_limit") || strings.Contains(lower, "too many requests"):
		return agent.ErrRateLimit
	case strings.Contains(lower, "server_error") || strings.Contains(lower, "overloaded") || strings.Contains(lower, "unavailable"):
		return agent.ErrUnavailable
	case strings.Contains(lower, "timeout"):
		return agent.ErrTimeout
	case strings.Contains(lower, "invalid_api_key") || strings.Contains(lower, "authentication"):
		return agent.ErrAuth
	default:
		return agent.ErrProtocol
	}
}
