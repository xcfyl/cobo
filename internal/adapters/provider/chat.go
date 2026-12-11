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
	RegisterProtocol(chatProtocol{})
}

type chatProtocol struct{}

func (chatProtocol) Name() string { return "chat-completions" }

func (chatProtocol) Build(tr *transport, p appmodel.Profile, compat ResolvedCompat, cache *compatCache, key string) agent.Model {
	return &chatModel{
		tr:       tr,
		p:        p,
		compat:   compat,
		cache:    cache,
		cacheKey: compatCacheKey(p),
		key:      key,
	}
}

func (chatProtocol) ListModels(ctx context.Context, tr *transport, p appmodel.Profile, compat ResolvedCompat, key string) ([]string, error) {
	return listBearerModels(ctx, tr, p, compat, key)
}

func listBearerModels(ctx context.Context, tr *transport, p appmodel.Profile, compat ResolvedCompat, key string) ([]string, error) {
	base := strings.TrimRight(p.URL, "/")
	resp, err := tr.do(ctx, http.MethodGet, base+"/models", bearerHeaders(key, compat.ExtraHeaders), nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var page struct {
		Data []struct {
			ID string `json:"id"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&page); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(page.Data))
	for _, m := range page.Data {
		if m.ID != "" {
			out = append(out, m.ID)
		}
	}
	sort.Strings(out)
	return out, nil
}

type chatModel struct {
	tr       *transport
	p        appmodel.Profile
	compat   ResolvedCompat
	cache    *compatCache
	cacheKey string
	key      string
}

type chatCall struct {
	Index    *int   `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatMessage struct {
	Content      string     `json:"content"`
	Reasoning    string     `json:"reasoning_content"`
	ReasoningAlt string     `json:"reasoning"`
	Calls        []chatCall `json:"tool_calls"`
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
		Prompt         int `json:"prompt_tokens"`
		Completion     int `json:"completion_tokens"`
		PromptCacheHit int `json:"prompt_cache_hit_tokens"`
		PromptDetails  *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		CompletionDetails *struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
	}
}

// replayable reports whether every assistant tool-call message already carries
// reasoning. DeepSeek rejects thinking-mode tool histories without it.
func replayable(history []agent.Message) bool {
	for _, msg := range history {
		if msg.Role == "assistant" && len(msg.Calls) > 0 && msg.Reasoning == "" {
			return false
		}
	}
	return true
}

func (m *chatModel) effectiveCompat() ResolvedCompat {
	if m.cache == nil {
		return m.compat
	}
	return resolveCompat(m.p, m.cache.get(m.cacheKey))
}

func (m *chatModel) Generate(ctx context.Context, system string, history []agent.Message, specs []agent.Spec, delta func(agent.Fragment)) (agent.Reply, error) {
	compat := m.effectiveCompat()
	request := m.buildRequest(system, history, specs, compat)
	fullURL := strings.TrimRight(m.p.URL, "/") + "/chat/completions"
	headers := bearerHeaders(m.key, compat.ExtraHeaders)
	response, err := m.tr.postWithFallback(ctx, fullURL, headers, request, 4, func(detail string) bool {
		return chatFallback(request, detail, m.p.Output, m.cache, m.cacheKey)
	})
	if err != nil {
		return agent.Reply{}, err
	}
	defer response.Body.Close()
	return decodeChatReply(response, delta)
}

func (m *chatModel) buildRequest(system string, history []agent.Message, specs []agent.Spec, compat ResolvedCompat) map[string]any {
	sysRole := compat.SystemRole
	if sysRole == "" {
		sysRole = "system"
	}
	messages := []map[string]any{{"role": sysRole, "content": system}}
	var pendingToolImages []map[string]any
	flushToolImages := func() {
		if len(pendingToolImages) == 0 {
			return
		}
		parts := make([]map[string]any, 0, len(pendingToolImages)+1)
		parts = append(parts, map[string]any{"type": "text", "text": "[Tool returned image attachment(s)]"})
		parts = append(parts, pendingToolImages...)
		messages = append(messages, map[string]any{"role": "user", "content": parts})
		pendingToolImages = nil
	}
	for _, msg := range history {
		if msg.Role != "tool" {
			flushToolImages()
		}
		row := map[string]any{"role": msg.Role, "content": msg.Text}
		if msg.Role == "user" && len(msg.Attachments) > 0 {
			parts := make([]map[string]any, 0, len(msg.Attachments)+1)
			if msg.Text != "" {
				parts = append(parts, map[string]any{"type": "text", "text": msg.Text})
			}
			for _, att := range msg.Attachments {
				if att.Kind == "image" && att.MimeType != "" && att.Data != "" {
					parts = append(parts, map[string]any{
						"type":      "image_url",
						"image_url": map[string]any{"url": "data:" + att.MimeType + ";base64," + att.Data},
					})
				}
			}
			if len(parts) > 0 {
				row["content"] = parts
			}
		}
		if msg.Role == "assistant" && len(msg.Calls) > 0 && msg.Reasoning != "" {
			// Thinking-mode tool calls require the original reasoning to be
			// replayed alongside the assistant message. Plain answers skip it
			// to keep later requests from paying for old reasoning tokens.
			row["reasoning_content"] = msg.Reasoning
		}
		if len(msg.Calls) > 0 {
			calls := make([]map[string]any, 0, len(msg.Calls))
			for _, c := range msg.Calls {
				calls = append(calls, map[string]any{"id": c.ID, "type": "function", "function": map[string]string{"name": c.Name, "arguments": string(c.Args)}})
			}
			row["tool_calls"] = calls
		}
		if msg.Role == "tool" {
			row["tool_call_id"] = msg.CallID
			for _, att := range msg.Attachments {
				if att.Kind == "image" && att.MimeType != "" && att.Data != "" {
					pendingToolImages = append(pendingToolImages, map[string]any{
						"type":      "image_url",
						"image_url": map[string]any{"url": "data:" + att.MimeType + ";base64," + att.Data},
					})
				}
			}
		}
		messages = append(messages, row)
	}
	flushToolImages()

	maxTokensField := compat.MaxTokensField
	if maxTokensField == "" {
		maxTokensField = "max_tokens"
	}
	req := map[string]any{
		"model":        m.p.Model,
		"messages":     messages,
		"stream":       true,
		maxTokensField: m.p.Output,
	}
	if compat.SupportsStreamUsage {
		req["stream_options"] = map[string]any{"include_usage": true}
	}
	switch compat.ThinkingFormat {
	case "deepseek":
		if compat.SupportsThinking {
			// DeepSeek thinking is only safe once every past tool-call assistant
			// message has reasoning that can be replayed. Older histories stay in
			// non-thinking mode so they remain usable.
			if strings.EqualFold(strings.TrimSpace(m.p.ReasoningEffort), "off") {
				req["thinking"] = map[string]string{"type": "disabled"}
			} else if replayable(history) {
				req["thinking"] = map[string]string{"type": "enabled"}
			} else {
				req["thinking"] = map[string]string{"type": "disabled"}
			}
		}
	case "disabled":
		// Explicitly omit reasoning_effort / thinking.
	default:
		if compat.SupportsReasoning {
			if mapped := mapOpenAIReasoningEffort(m.p.ReasoningEffort); mapped != "" {
				req["reasoning_effort"] = mapped
			}
		}
	}
	if len(specs) > 0 {
		tools := make([]map[string]any, 0, len(specs))
		for _, s := range specs {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{"name": s.Name, "description": s.Description, "parameters": s.Schema}})
		}
		req["tools"] = tools
	}
	return req
}

func chatFallback(request map[string]any, detail string, outputLimit int, cache *compatCache, cacheKey string) bool {
	switch {
	case request["stream_options"] != nil && (strings.Contains(detail, "stream_options") || strings.Contains(detail, "include_usage")):
		delete(request, "stream_options")
		cache.update(cacheKey, func(l *learnedCompat) { l.disableStreamUsage = true })
	case request["max_tokens"] != nil && strings.Contains(detail, "max_tokens") && strings.Contains(detail, "max_completion_tokens"):
		delete(request, "max_tokens")
		request["max_completion_tokens"] = outputLimit
		cache.update(cacheKey, func(l *learnedCompat) { l.useMaxCompletionTokens = true })
	case request["thinking"] != nil && strings.Contains(detail, "thinking"):
		delete(request, "thinking")
		cache.update(cacheKey, func(l *learnedCompat) { l.disableThinking = true })
	case request["reasoning_effort"] != nil && (strings.Contains(detail, "reasoning_effort") || strings.Contains(detail, "reasoning effort")):
		delete(request, "reasoning_effort")
		cache.update(cacheKey, func(l *learnedCompat) { l.disableReasoning = true })
	default:
		return false
	}
	return true
}

func decodeChatReply(resp *http.Response, delta func(agent.Fragment)) (agent.Reply, error) {
	var reply agent.Reply
	var answer strings.Builder
	var reasoning strings.Builder
	calls := map[int]chatCall{}
	idToSlot := map[string]int{}
	indexAlias := map[int]int{}
	lastSlot := -1
	nextFreeSlot := func() int {
		slot := 0
		for {
			if _, exists := calls[slot]; !exists {
				return slot
			}
			slot++
		}
	}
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
			reply.Usage.InputTokens = chunk.Usage.Prompt
		}
		if chunk.Usage.Completion > 0 {
			reply.Usage.OutputTokens = chunk.Usage.Completion
		}
		if chunk.Usage.PromptDetails != nil && chunk.Usage.PromptDetails.CachedTokens > 0 {
			reply.Usage.CacheReadTokens = chunk.Usage.PromptDetails.CachedTokens
		} else if chunk.Usage.PromptCacheHit > 0 {
			reply.Usage.CacheReadTokens = chunk.Usage.PromptCacheHit
		}
		if chunk.Usage.CompletionDetails != nil && chunk.Usage.CompletionDetails.ReasoningTokens > 0 {
			reply.Usage.ReasoningTokens = chunk.Usage.CompletionDetails.ReasoningTokens
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			msg := choice.Delta
			if full {
				msg = choice.Message
			}
			thinking := msg.Reasoning
			if thinking == "" {
				thinking = msg.ReasoningAlt
			}
			if thinking != "" {
				if reasoning.Len()+len(thinking) > 2<<20 {
					return errors.New("model reasoning exceeds size limit")
				}
				reasoning.WriteString(thinking)
				if delta != nil && !full {
					delta(agent.Fragment{Reasoning: true, Text: thinking})
				}
			}
			if msg.Content != "" {
				if answer.Len()+len(msg.Content) > 2<<20 {
					return errors.New("model response exceeds size limit")
				}
				answer.WriteString(msg.Content)
				if delta != nil && !full {
					delta(agent.Fragment{Text: msg.Content})
				}
			}
			if choice.Finish != "" {
				finish = choice.Finish
			}
			for i, c := range msg.Calls {
				var slot int
				switch {
				case full:
					slot = i
				case c.Index != nil:
					rawIdx := *c.Index
					if rawIdx < 0 || rawIdx >= 32 {
						return errors.New("invalid tool call index")
					}
					if c.ID != "" {
						if prevSlot, seen := idToSlot[c.ID]; seen {
							slot = prevSlot
						} else if existing, occupied := calls[rawIdx]; occupied && existing.ID != "" && existing.ID != c.ID {
							// Some OpenAI-compatible gateways repeat index=0 for multiple tool calls
							// with distinct IDs; allocate a fresh slot instead of concatenating them.
							slot = nextFreeSlot()
							indexAlias[rawIdx] = slot
						} else {
							slot = rawIdx
							indexAlias[rawIdx] = slot
						}
					} else if aliased, ok := indexAlias[rawIdx]; ok {
						slot = aliased
					} else {
						slot = rawIdx
					}
				default:
					// Missing index in stream chunk: resolve by ID or continue last active slot.
					if c.ID != "" {
						if prevSlot, seen := idToSlot[c.ID]; seen {
							slot = prevSlot
						} else {
							slot = nextFreeSlot()
						}
					} else if lastSlot >= 0 {
						slot = lastSlot
					} else {
						slot = 0
					}
				}
				if slot < 0 || slot >= 32 {
					return errors.New("invalid tool call index")
				}
				old := calls[slot]
				if c.ID != "" {
					old.ID = c.ID
					idToSlot[c.ID] = slot
				}
				old.Function.Name += c.Function.Name
				old.Function.Arguments += c.Function.Arguments
				if len(old.Function.Arguments) > 1<<20 {
					return errors.New("tool arguments exceed size limit")
				}
				calls[slot] = old
				lastSlot = slot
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
		if err := stream(resp.Body, func(packet string) error { return consume(packet, false) }); err != nil && !errors.Is(err, io.EOF) {
			return agent.Reply{}, err
		}
	}
	if finish == "" {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrUnavailable, Detail: "provider stream ended without a completion marker"}
	}
	if finish == "content_filter" {
		return agent.Reply{}, &agent.ModelError{Kind: agent.ErrProtocol, Detail: "response filtered by provider"}
	}
	reply.Text = answer.String()
	reply.Reasoning = reasoning.String()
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
