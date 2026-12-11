package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

func init() {
	RegisterProtocol(anthropicProtocol{})
}

type anthropicProtocol struct{}

func (anthropicProtocol) Name() string { return "anthropic" }

func (anthropicProtocol) Build(tr *transport, p appmodel.Profile, compat ResolvedCompat, cache *compatCache, key string) agent.Model {
	return &anthropicModel{
		tr:       tr,
		p:        p,
		compat:   compat,
		cache:    cache,
		cacheKey: compatCacheKey(p),
		key:      key,
	}
}

func anthropicEndpoint(rawURL, path string) string {
	base := strings.TrimRight(rawURL, "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + path
}

func anthropicHeaders(key string, extra map[string]string) requestHeaders {
	return requestHeaders{
		redactKey: key,
		setHeader: func(req *http.Request) {
			req.Header.Set("anthropic-version", "2023-06-01")
			if key != "" {
				req.Header.Set("x-api-key", key)
			}
			for k, v := range extra {
				req.Header.Set(k, v)
			}
		},
	}
}

func (anthropicProtocol) ListModels(ctx context.Context, tr *transport, p appmodel.Profile, compat ResolvedCompat, key string) ([]string, error) {
	headers := anthropicHeaders(key, compat.ExtraHeaders)
	out := []string{}
	path := "/models"
	for range 20 {
		resp, err := tr.do(ctx, http.MethodGet, anthropicEndpoint(p.URL, path), headers, nil)
		if err != nil {
			return nil, err
		}
		var page struct {
			Data []struct {
				ID string `json:"id"`
			}
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		err = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		for _, m := range page.Data {
			if m.ID != "" {
				out = append(out, m.ID)
			}
		}
		if !page.HasMore || page.LastID == "" {
			break
		}
		path = "/models?after_id=" + url.QueryEscape(page.LastID)
	}
	sort.Strings(out)
	return out, nil
}

type anthropicModel struct {
	tr       *transport
	p        appmodel.Profile
	compat   ResolvedCompat
	cache    *compatCache
	cacheKey string
	key      string
}

type content struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Input     json.RawMessage `json:"input"`
}
type anthropicUsage struct {
	Input      int `json:"input_tokens"`
	Output     int `json:"output_tokens"`
	CacheRead  int `json:"cache_read_input_tokens"`
	CacheWrite int `json:"cache_creation_input_tokens"`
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
	Usage   anthropicUsage `json:"usage"`
	Message struct {
		Usage anthropicUsage `json:"usage"`
	}
}

func (m *anthropicModel) effectiveCompat() ResolvedCompat {
	if m.cache == nil {
		return m.compat
	}
	return resolveCompat(m.p, m.cache.get(m.cacheKey))
}

func (m *anthropicModel) Generate(ctx context.Context, system string, history []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	compat := m.effectiveCompat()
	request := m.buildRequest(system, history, specs, compat)
	response, err := m.tr.postWithFallback(ctx, anthropicEndpoint(m.p.URL, "/messages"), anthropicHeaders(m.key, compat.ExtraHeaders), request.body, 2, request.fallback)
	if err != nil {
		return agent.Reply{}, err
	}
	defer response.Body.Close()
	return decodeAnthropicReply(response, delta)
}

type anthropicRequest struct {
	body                  map[string]any
	system                string
	lastTool, cachedBlock map[string]any
	strippedCache         bool
	cache                 *compatCache
	cacheKey              string
}

func (m *anthropicModel) buildRequest(system string, history []agent.Message, specs []agent.Spec, compat ResolvedCompat) anthropicRequest {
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
			var toolContent any = msg.Text
			if len(msg.Attachments) > 0 {
				parts := make([]map[string]any, 0, len(msg.Attachments)+1)
				if msg.Text != "" {
					parts = append(parts, map[string]any{"type": "text", "text": msg.Text})
				}
				hasImage := false
				for _, att := range msg.Attachments {
					if att.Kind == "image" && att.MimeType != "" && att.Data != "" {
						hasImage = true
						parts = append(parts, map[string]any{
							"type": "image",
							"source": map[string]any{
								"type":       "base64",
								"media_type": att.MimeType,
								"data":       att.Data,
							},
						})
					}
				}
				if hasImage {
					toolContent = parts
				}
			}
			blocks = append(blocks, map[string]any{"type": "tool_result", "tool_use_id": msg.CallID, "content": toolContent, "is_error": msg.Failed})
		} else {
			if msg.Reasoning != "" && msg.ReasoningSignature != "" {
				blocks = append(blocks, map[string]any{"type": "thinking", "thinking": msg.Reasoning, "signature": msg.ReasoningSignature})
			}
			for _, att := range msg.Attachments {
				if att.Kind == "image" && att.MimeType != "" && att.Data != "" {
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": att.MimeType,
							"data":       att.Data,
						},
					})
				}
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
	ephemeral := map[string]string{"type": "ephemeral"}
	var cachedBlock map[string]any
	if compat.SupportsCacheControl {
		for i := len(messages) - 1; i >= 0 && cachedBlock == nil; i-- {
			for j := len(messages[i].Content) - 1; j >= 0; j-- {
				b := messages[i].Content[j]
				if t, _ := b["type"].(string); t != "thinking" && t != "redacted_thinking" {
					b["cache_control"] = ephemeral
					cachedBlock = b
					break
				}
			}
		}
	}
	req := map[string]any{"model": m.p.Model, "messages": messages, "max_tokens": m.p.Output, "stream": true}
	if system != "" {
		if compat.SupportsCacheControl {
			req["system"] = []map[string]any{{"type": "text", "text": system, "cache_control": ephemeral}}
		} else {
			req["system"] = system
		}
	}
	if compat.SupportsThinking {
		effort := strings.ToLower(strings.TrimSpace(m.p.ReasoningEffort))
		switch effort {
		case "off":
			req["thinking"] = map[string]string{"type": "disabled"}
		case "low", "medium", "high", "max":
			budget := m.p.ThinkingBudget
			if budget <= 0 {
				switch effort {
				case "low":
					budget = 2048
				case "medium":
					budget = 8192
				case "high":
					budget = 16384
				case "max":
					budget = 32768
				}
			}
			if m.p.Output > 1024 {
				if budget >= m.p.Output {
					budget = m.p.Output - 1
				}
				if budget < 1024 {
					budget = 1024
				}
				req["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
			}
		default:
			if m.p.ThinkingBudget > 0 {
				if m.p.Output > 1024 {
					budget := m.p.ThinkingBudget
					if budget >= m.p.Output {
						budget = m.p.Output - 1
					}
					if budget < 1024 {
						budget = 1024
					}
					req["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
				}
			} else if compat.ThinkingFormat == "disabled" {
				req["thinking"] = map[string]string{"type": "disabled"}
			}
		}
	}
	var lastTool map[string]any
	if len(specs) > 0 {
		var tools []map[string]any
		for _, s := range specs {
			tools = append(tools, map[string]any{"name": s.Name, "description": s.Description, "input_schema": s.Schema})
		}
		lastTool = tools[len(tools)-1]
		if compat.SupportsCacheControl {
			lastTool["cache_control"] = ephemeral
		}
		req["tools"] = tools
	}
	return anthropicRequest{
		body:          req,
		system:        system,
		lastTool:      lastTool,
		cachedBlock:   cachedBlock,
		strippedCache: !compat.SupportsCacheControl,
		cache:         m.cache,
		cacheKey:      m.cacheKey,
	}
}

func (r *anthropicRequest) fallback(detail string) bool {
	if !r.strippedCache && (strings.Contains(detail, "cache_control") || r.system != "" && strings.Contains(detail, "system")) {
		if r.system != "" {
			r.body["system"] = r.system
		}
		delete(r.lastTool, "cache_control")
		delete(r.cachedBlock, "cache_control")
		r.strippedCache = true
		r.cache.update(r.cacheKey, func(l *learnedCompat) { l.disableCacheControl = true })
		return true
	}
	if r.body["thinking"] != nil && (strings.Contains(detail, "thinking") || strings.Contains(detail, "budget_tokens")) {
		delete(r.body, "thinking")
		r.cache.update(r.cacheKey, func(l *learnedCompat) { l.disableThinking = true })
		return true
	}
	return false
}

func decodeAnthropicReply(resp *http.Response, delta func(agent.Fragment)) (agent.Reply, error) {
	var reply agent.Reply
	var rawInput, cacheRead, cacheWrite, outputTokens int
	var answer strings.Builder
	var reasoning strings.Builder
	var signature strings.Builder
	var stop string
	finished := false
	calls := map[int]agent.Call{}
	fragments := map[int]string{}
	recordUsage := func(u anthropicUsage) {
		if u.Input > 0 {
			rawInput = u.Input
		}
		if u.CacheRead > 0 {
			cacheRead = u.CacheRead
		}
		if u.CacheWrite > 0 {
			cacheWrite = u.CacheWrite
		}
		if u.Output > 0 {
			outputTokens = u.Output
		}
	}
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
			recordUsage(p.Usage)
			stop, finished = p.Stop, true
		case "message_start":
			recordUsage(p.Message.Usage)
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
			recordUsage(p.Usage)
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
	// Anthropic's input_tokens excludes cached tokens; normalize InputTokens to
	// total input tokens so callers see the full context footprint uniformly.
	reply.Usage = agent.Usage{
		InputTokens:      rawInput + cacheRead + cacheWrite,
		OutputTokens:     outputTokens,
		CacheReadTokens:  cacheRead,
		CacheWriteTokens: cacheWrite,
	}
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
