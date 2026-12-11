package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

func init() {
	RegisterProtocol(responsesProtocol{})
}

type responsesProtocol struct{}

func (responsesProtocol) Name() string { return "responses" }

func (responsesProtocol) Build(tr *transport, p appmodel.Profile, compat ResolvedCompat, cache *compatCache, key string) agent.Model {
	return &responsesModel{
		tr:       tr,
		p:        p,
		compat:   compat,
		cache:    cache,
		cacheKey: compatCacheKey(p),
		key:      key,
	}
}

func (responsesProtocol) ListModels(ctx context.Context, tr *transport, p appmodel.Profile, compat ResolvedCompat, key string) ([]string, error) {
	return listBearerModels(ctx, tr, p, compat, key)
}

type responsesModel struct {
	tr       *transport
	p        appmodel.Profile
	compat   ResolvedCompat
	cache    *compatCache
	cacheKey string
	key      string
}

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

func (m *responsesModel) effectiveCompat() ResolvedCompat {
	if m.cache == nil {
		return m.compat
	}
	return resolveCompat(m.p, m.cache.get(m.cacheKey))
}

func (m *responsesModel) Generate(ctx context.Context, system string, history []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	compat := m.effectiveCompat()
	request := m.buildRequest(ctx, system, history, specs, compat)
	fullURL := strings.TrimRight(m.p.URL, "/") + "/responses"
	headers := bearerHeaders(m.key, compat.ExtraHeaders)
	response, err := m.tr.postWithFallback(ctx, fullURL, headers, request, 4, func(detail string) bool {
		return responsesFallback(request, detail, m.cache, m.cacheKey)
	})
	if err != nil {
		return agent.Reply{}, err
	}
	defer response.Body.Close()
	return decodeResponsesReply(response, delta)
}

func (m *responsesModel) buildRequest(ctx context.Context, system string, history []agent.Message, specs []agent.Spec, compat ResolvedCompat) map[string]any {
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
		"max_output_tokens": m.p.Output,
	}
	if compat.SupportsStore {
		req["store"] = false
	}
	if compat.SupportsInclude {
		req["include"] = []string{"reasoning.encrypted_content"}
	}
	if system != "" {
		req["instructions"] = system
	}
	if compat.SupportsReasoning && compat.ThinkingFormat != "disabled" {
		if mapped := mapOpenAIReasoningEffort(m.p.ReasoningEffort); mapped != "" {
			req["reasoning"] = map[string]any{"effort": mapped, "summary": "auto"}
		}
	}
	if compat.SupportsPromptCache {
		if key := agent.SessionCacheKey(ctx); key != "" {
			req["prompt_cache_key"] = key
		}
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

	return req
}

func responsesFallback(request map[string]any, detail string, cache *compatCache, cacheKey string) bool {
	switch {
	case request["include"] != nil && (strings.Contains(detail, "include") || strings.Contains(detail, "encrypted_content")):
		delete(request, "include")
		cache.update(cacheKey, func(l *learnedCompat) { l.disableInclude = true })
	case request["store"] != nil && strings.Contains(detail, "store"):
		delete(request, "store")
		cache.update(cacheKey, func(l *learnedCompat) { l.disableStore = true })
	case request["reasoning"] != nil && strings.Contains(detail, "reasoning"):
		delete(request, "reasoning")
		cache.update(cacheKey, func(l *learnedCompat) { l.disableReasoning = true })
	case request["prompt_cache_key"] != nil && strings.Contains(detail, "prompt_cache_key"):
		delete(request, "prompt_cache_key")
		cache.update(cacheKey, func(l *learnedCompat) { l.disablePromptCache = true })
	default:
		return false
	}
	return true
}

func decodeResponsesReply(resp *http.Response, delta func(agent.Fragment)) (agent.Reply, error) {
	r := responsesReply{
		delta: delta, calls: make(map[int]*responsesCall), indexByItemID: make(map[string]int),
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
		if err := r.applyResponse(&obj, true); err != nil {
			return agent.Reply{}, err
		}
		r.finished = r.status == "completed" || r.status == "incomplete"
	} else {
		if err := stream(resp.Body, r.consume); err != nil && !errors.Is(err, io.EOF) {
			return agent.Reply{}, err
		}
	}
	return r.finalReply()
}

type responsesCall struct {
	id, callID, name, arguments string
}

type responsesReply struct {
	reply                                              agent.Reply
	answer, reasoning                                  strings.Builder
	delta                                              func(agent.Fragment)
	encryptedReasoning, status, incompleteReason       string
	refused, finished, sawTextDelta, sawReasoningDelta bool
	calls                                              map[int]*responsesCall
	indexByItemID                                      map[string]int
}

func (r *responsesReply) appendText(s string, live bool) error {
	if s == "" {
		return nil
	}
	if r.answer.Len()+len(s) > 2<<20 {
		return errors.New("model response exceeds size limit")
	}
	r.answer.WriteString(s)
	if live {
		r.sawTextDelta = true
		if r.delta != nil {
			r.delta(agent.Fragment{Text: s})
		}
	}
	return nil
}

func (r *responsesReply) appendReasoning(s string, live bool) error {
	if s == "" {
		return nil
	}
	if r.reasoning.Len()+len(s) > 2<<20 {
		return errors.New("model reasoning exceeds size limit")
	}
	r.reasoning.WriteString(s)
	if live {
		r.sawReasoningDelta = true
		if r.delta != nil {
			r.delta(agent.Fragment{Reasoning: true, Text: s})
		}
	}
	return nil
}

func (r *responsesReply) applyUsage(u *responsesUsage) {
	if u == nil {
		return
	}
	if u.Input > 0 {
		r.reply.Usage.InputTokens = u.Input
	}
	if u.Output > 0 {
		r.reply.Usage.OutputTokens = u.Output
	}
	if u.InputDetails != nil && u.InputDetails.CachedTokens > 0 {
		r.reply.Usage.CacheReadTokens = u.InputDetails.CachedTokens
	}
	if u.OutputDetails != nil && u.OutputDetails.ReasoningTokens > 0 {
		r.reply.Usage.ReasoningTokens = u.OutputDetails.ReasoningTokens
	}
}

func (r *responsesReply) ensureCall(idx int, itemID string) (*responsesCall, error) {
	if idx < 0 || idx > 128 {
		return nil, errors.New("invalid Responses API output index")
	}
	if b, ok := r.calls[idx]; ok {
		return b, nil
	}
	if itemID != "" {
		if existingIdx, ok := r.indexByItemID[itemID]; ok {
			return r.calls[existingIdx], nil
		}
	}
	b := &responsesCall{id: itemID}
	r.calls[idx] = b
	if itemID != "" {
		r.indexByItemID[itemID] = idx
	}
	return b, nil
}

func (r *responsesReply) applyItem(idx int, item responsesItem, final bool) error {
	switch item.Type {
	case "function_call":
		b, err := r.ensureCall(idx, item.ID)
		if err != nil {
			return err
		}
		if item.ID != "" {
			b.id = item.ID
			r.indexByItemID[item.ID] = idx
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
			r.encryptedReasoning = item.EncryptedContent
		}
		if final && !r.sawReasoningDelta && r.reasoning.Len() == 0 {
			for _, part := range item.Summary {
				if part.Text != "" {
					if err := r.appendReasoning(part.Text, false); err != nil {
						return err
					}
				}
			}
		}
	case "message":
		for _, part := range item.Content {
			if part.Type == "refusal" || part.Refusal != "" {
				r.refused = true
			}
			if final && !r.sawTextDelta && part.Text != "" && (part.Type == "output_text" || part.Type == "text") {
				if err := r.appendText(part.Text, false); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (r *responsesReply) applyResponse(obj *responsesObject, allowItems bool) error {
	if obj == nil {
		return nil
	}
	if obj.Status != "" {
		r.status = obj.Status
	}
	if obj.IncompleteDetails != nil && obj.IncompleteDetails.Reason != "" {
		r.incompleteReason = obj.IncompleteDetails.Reason
	}
	r.applyUsage(obj.Usage)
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
			if err := r.applyItem(idx, item, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *responsesReply) consume(packet string) error {
	if packet == "[DONE]" {
		return io.EOF
	}
	var ev responsesEvent
	if err := json.Unmarshal([]byte(packet), &ev); err != nil {
		return errors.New("invalid Responses API event")
	}
	switch ev.Type {
	case "response.output_text.delta":
		return r.appendText(ev.Delta, true)
	case "response.reasoning_summary_text.delta":
		return r.appendReasoning(ev.Delta, true)
	case "response.refusal.delta", "response.refusal.done":
		r.refused = true
	case "response.output_item.added":
		if ev.Item != nil {
			return r.applyItem(ev.OutputIndex, *ev.Item, false)
		}
	case "response.function_call_arguments.delta":
		b, err := r.ensureCall(ev.OutputIndex, ev.ItemID)
		if err != nil {
			return err
		}
		if len(b.arguments)+len(ev.Delta) > 1<<20 {
			return errors.New("tool arguments exceed size limit")
		}
		b.arguments += ev.Delta
	case "response.function_call_arguments.done":
		b, err := r.ensureCall(ev.OutputIndex, ev.ItemID)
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
			return r.applyItem(ev.OutputIndex, *ev.Item, true)
		}
	case "response.completed":
		r.finished = true
		if r.status == "" {
			r.status = "completed"
		}
		return r.applyResponse(ev.Response, true)
	case "response.incomplete":
		r.finished = true
		r.status = "incomplete"
		return r.applyResponse(ev.Response, true)
	case "response.failed":
		if ev.Response != nil {
			if err := r.applyResponse(ev.Response, false); err != nil {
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

func (r *responsesReply) finalReply() (agent.Reply, error) {
	if !r.finished {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrUnavailable, Detail: "Responses API stream ended without a completion marker"}
	}
	if r.refused {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrProtocol, Detail: "response refused by provider"}
	}
	if r.status == "incomplete" {
		if r.incompleteReason == "content_filter" {
			return agent.Reply{}, &agent.ModelError{Kind: agent.ErrProtocol, Detail: "response filtered by provider"}
		}
		r.reply.Truncated = true
	}
	r.reply.Text = r.answer.String()
	r.reply.Reasoning = r.reasoning.String()
	r.reply.ReasoningEncrypted = r.encryptedReasoning

	indices := make([]int, 0, len(r.calls))
	for i := range r.calls {
		indices = append(indices, i)
	}
	sort.Ints(indices)
	for _, i := range indices {
		b := r.calls[i]
		id := b.callID
		if id == "" {
			id = b.id
		}
		r.reply.Calls = append(r.reply.Calls, agent.Call{
			ID:   id,
			Name: b.name,
			Args: json.RawMessage(b.arguments),
		})
	}
	return r.reply, nil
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
