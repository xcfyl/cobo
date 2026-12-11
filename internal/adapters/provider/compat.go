package provider

import (
	"maps"
	"net/url"
	"strings"
	"sync"

	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

// ResolvedCompat holds concrete wire-dialect flags resolved from:
//
//	Protocol Defaults -> Built-in Provider Preset -> Learned 400 Fallback Cache -> Profile.Compat
type ResolvedCompat struct {
	ThinkingFormat       string
	MaxTokensField       string
	SystemRole           string
	SupportsStreamUsage  bool
	SupportsCacheControl bool
	SupportsStore        bool
	SupportsInclude      bool
	SupportsThinking     bool
	SupportsReasoning    bool
	SupportsPromptCache  bool
	ToolCallCodec        string
	ExtraHeaders         map[string]string
}

type presetEntry struct {
	match func(p appmodel.Profile, host, modelLower string) bool
	apply func(c *ResolvedCompat, p appmodel.Profile, host, modelLower string)
}

var builtinPresets = []presetEntry{
	{
		// Official DeepSeek API: native thinking toggle + DSML recovery codec.
		match: func(_ appmodel.Profile, host, _ string) bool {
			return host == "api.deepseek.com"
		},
		apply: func(c *ResolvedCompat, _ appmodel.Profile, _, _ string) {
			c.ThinkingFormat = "deepseek"
			c.ToolCallCodec = "dsml"
		},
	},
	{
		// DeepSeek models served through third-party OpenAI-compatible gateways
		// (OpenRouter, SiliconFlow, vLLM, etc.): enable DSML codec fallback without
		// leaking official-only `thinking` request fields to unknown gateways.
		match: func(p appmodel.Profile, host, modelLower string) bool {
			return host != "api.deepseek.com" && p.Protocol == "chat-completions" && strings.Contains(modelLower, "deepseek")
		},
		apply: func(c *ResolvedCompat, _ appmodel.Profile, _, _ string) {
			c.ToolCallCodec = "dsml"
		},
	},
	{
		// MiniMax Anthropic-compatible endpoints default MiniMax-M3 to disabled thinking
		// unless the user explicitly requested reasoning effort or thinking budget.
		match: func(p appmodel.Profile, host, _ string) bool {
			if p.Protocol != "anthropic" || p.Model != "MiniMax-M3" {
				return false
			}
			return host == "api.minimax.cn" || host == "api.minimax.io" || host == "api.minimaxi.com"
		},
		apply: func(c *ResolvedCompat, _ appmodel.Profile, _, _ string) {
			c.ThinkingFormat = "disabled"
		},
	},
}

func officialHost(rawURL string) string {
	base, err := url.Parse(rawURL)
	if err != nil || base.Scheme != "https" || (base.Port() != "" && base.Port() != "443") {
		return ""
	}
	return strings.ToLower(base.Hostname())
}

func defaultCompatForProtocol(protocol string) ResolvedCompat {
	switch protocol {
	case "anthropic":
		return ResolvedCompat{
			ThinkingFormat:       "anthropic",
			MaxTokensField:       "max_tokens",
			SystemRole:           "system",
			SupportsCacheControl: true,
			SupportsThinking:     true,
			SupportsReasoning:    true,
		}
	case "responses":
		return ResolvedCompat{
			ThinkingFormat:      "openai",
			MaxTokensField:      "max_output_tokens",
			SystemRole:          "system",
			SupportsStore:       true,
			SupportsInclude:     true,
			SupportsThinking:    true,
			SupportsReasoning:   true,
			SupportsPromptCache: true,
		}
	default: // chat-completions
		return ResolvedCompat{
			ThinkingFormat:      "openai",
			MaxTokensField:      "max_tokens",
			SystemRole:          "system",
			SupportsStreamUsage: true,
			SupportsThinking:    true,
			SupportsReasoning:   true,
		}
	}
}

func resolveCompat(p appmodel.Profile, learned *learnedCompat) ResolvedCompat {
	c := defaultCompatForProtocol(p.Protocol)
	host := officialHost(p.URL)
	modelLower := strings.ToLower(strings.TrimSpace(p.Model))

	for _, preset := range builtinPresets {
		if preset.match(p, host, modelLower) {
			preset.apply(&c, p, host, modelLower)
		}
	}

	if learned != nil {
		if learned.disableStreamUsage {
			c.SupportsStreamUsage = false
		}
		if learned.useMaxCompletionTokens {
			c.MaxTokensField = "max_completion_tokens"
		}
		if learned.disableThinking {
			c.SupportsThinking = false
		}
		if learned.disableReasoning {
			c.SupportsReasoning = false
		}
		if learned.disableCacheControl {
			c.SupportsCacheControl = false
		}
		if learned.disableStore {
			c.SupportsStore = false
		}
		if learned.disableInclude {
			c.SupportsInclude = false
		}
		if learned.disablePromptCache {
			c.SupportsPromptCache = false
		}
	}

	if u := p.Compat; u != nil {
		if u.ThinkingFormat != "" {
			c.ThinkingFormat = strings.ToLower(strings.TrimSpace(u.ThinkingFormat))
		}
		if u.MaxTokensField != "" {
			c.MaxTokensField = strings.ToLower(strings.TrimSpace(u.MaxTokensField))
		}
		if u.SystemRole != "" {
			c.SystemRole = strings.ToLower(strings.TrimSpace(u.SystemRole))
		}
		if u.SupportsStreamUsage != nil {
			c.SupportsStreamUsage = *u.SupportsStreamUsage
		}
		if u.SupportsCacheControl != nil {
			c.SupportsCacheControl = *u.SupportsCacheControl
		}
		if u.SupportsStore != nil {
			c.SupportsStore = *u.SupportsStore
		}
		if u.ToolCallCodec != "" {
			codec := strings.ToLower(strings.TrimSpace(u.ToolCallCodec))
			if codec == "none" {
				c.ToolCallCodec = ""
			} else {
				c.ToolCallCodec = codec
			}
		}
		if len(u.ExtraHeaders) > 0 {
			c.ExtraHeaders = make(map[string]string, len(u.ExtraHeaders))
			maps.Copy(c.ExtraHeaders, u.ExtraHeaders)
		}
	}
	return c
}

// learnedCompat caches wire-level capability rejections observed from 400
// responses so subsequent turns against custom/unknown gateways skip wasted
// probe-and-retry round trips.
type learnedCompat struct {
	disableStreamUsage     bool
	useMaxCompletionTokens bool
	disableThinking        bool
	disableReasoning       bool
	disableCacheControl    bool
	disableStore           bool
	disableInclude         bool
	disablePromptCache     bool
}

const maxCompatCacheEntries = 256

type compatCache struct {
	mu      sync.RWMutex
	entries map[string]learnedCompat
}

func newCompatCache() *compatCache {
	return &compatCache{entries: make(map[string]learnedCompat)}
}

func compatCacheKey(p appmodel.Profile) string {
	return p.Protocol + "|" + strings.TrimRight(strings.TrimSpace(p.URL), "/") + "|" + strings.TrimSpace(p.Model)
}

func (c *compatCache) get(key string) *learnedCompat {
	if c == nil || key == "" {
		return nil
	}
	c.mu.RLock()
	v, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok {
		return nil
	}
	return &v
}

func (c *compatCache) update(key string, fn func(*learnedCompat)) {
	if c == nil || key == "" || fn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]learnedCompat)
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= maxCompatCacheEntries {
		clear(c.entries)
	}
	v := c.entries[key]
	fn(&v)
	c.entries[key] = v
}
