package model

import (
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/config"
)

// Price defines per-million-token USD pricing for a model.
type Price = config.Price

// builtinPrices holds approximate list prices (USD per 1M tokens) for common
// models. Entries are matched case-insensitively by exact name or longest
// boundary-aware prefix (ignoring optional provider prefixes like "openai/").
var builtinPrices = map[string]Price{
	"claude-opus-4":     {InputPerMillion: 15.0, OutputPerMillion: 75.0, CacheReadPerMillion: 1.50, CacheWritePerMillion: 18.75},
	"claude-sonnet-4":   {InputPerMillion: 3.0, OutputPerMillion: 15.0, CacheReadPerMillion: 0.30, CacheWritePerMillion: 3.75},
	"claude-haiku-4":    {InputPerMillion: 0.80, OutputPerMillion: 4.0, CacheReadPerMillion: 0.08, CacheWritePerMillion: 1.0},
	"gpt-5":             {InputPerMillion: 1.25, OutputPerMillion: 10.0, CacheReadPerMillion: 0.125, CacheWritePerMillion: 1.25},
	"gpt-5-mini":        {InputPerMillion: 0.25, OutputPerMillion: 2.0, CacheReadPerMillion: 0.025, CacheWritePerMillion: 0.25},
	"gpt-4.1":           {InputPerMillion: 2.0, OutputPerMillion: 8.0, CacheReadPerMillion: 0.50, CacheWritePerMillion: 2.0},
	"o3":                {InputPerMillion: 2.0, OutputPerMillion: 8.0, CacheReadPerMillion: 0.50, CacheWritePerMillion: 2.0},
	"o4-mini":           {InputPerMillion: 1.10, OutputPerMillion: 4.40, CacheReadPerMillion: 0.275, CacheWritePerMillion: 1.10},
	"deepseek-chat":     {InputPerMillion: 0.27, OutputPerMillion: 1.10, CacheReadPerMillion: 0.07, CacheWritePerMillion: 0.27},
	"deepseek-reasoner": {InputPerMillion: 0.55, OutputPerMillion: 2.19, CacheReadPerMillion: 0.14, CacheWritePerMillion: 0.55},
	"deepseek-flash":    {InputPerMillion: 0.14, OutputPerMillion: 0.56, CacheReadPerMillion: 0.035, CacheWritePerMillion: 0.14},
	"minimax-m3":        {InputPerMillion: 0.30, OutputPerMillion: 1.20, CacheReadPerMillion: 0.03, CacheWritePerMillion: 0.375},
	"gemini-2.5-pro":    {InputPerMillion: 1.25, OutputPerMillion: 10.0, CacheReadPerMillion: 0.3125, CacheWritePerMillion: 1.25},
	"gemini-2.5-flash":  {InputPerMillion: 0.15, OutputPerMillion: 0.60, CacheReadPerMillion: 0.0375, CacheWritePerMillion: 0.15},
}

// EstimateCost calculates the estimated USD cost and prompt-cache savings for u
// using overrides first and falling back to the built-in pricing table.
// u.InputTokens is treated as total input tokens including cache reads and
// writes, so uncached input tokens are max(0, InputTokens - CacheReadTokens - CacheWriteTokens).
func EstimateCost(modelName string, u agent.Usage, overrides map[string]config.Price) (costUSD float64, cacheSavedUSD float64, known bool) {
	p, ok := lookupPrice(modelName, overrides)
	if !ok {
		return 0, 0, false
	}
	if u.Empty() {
		return 0, 0, true
	}
	cacheRead := max(0, u.CacheReadTokens)
	cacheWrite := max(0, u.CacheWriteTokens)
	output := max(0, u.OutputTokens)
	uncached := max(0, u.InputTokens-cacheRead-cacheWrite)

	costUSD = (float64(uncached)*p.InputPerMillion +
		float64(cacheRead)*p.CacheReadPerMillion +
		float64(cacheWrite)*p.CacheWritePerMillion +
		float64(output)*p.OutputPerMillion) / 1_000_000.0
	if saved := float64(cacheRead) * (p.InputPerMillion - p.CacheReadPerMillion) / 1_000_000.0; saved > 0 {
		cacheSavedUSD = saved
	}
	return costUSD, cacheSavedUSD, true
}

func lookupPrice(modelName string, overrides map[string]config.Price) (Price, bool) {
	norm := strings.ToLower(strings.TrimSpace(modelName))
	if norm == "" {
		return Price{}, false
	}
	if p, ok := matchPriceTable(norm, overrides); ok {
		return p, true
	}
	return matchPriceTable(norm, builtinPrices)
}

func matchPriceTable(norm string, table map[string]Price) (Price, bool) {
	if len(table) == 0 {
		return Price{}, false
	}
	base := norm
	if idx := strings.LastIndex(norm, "/"); idx >= 0 && idx+1 < len(norm) {
		base = norm[idx+1:]
	}

	var bestExactKey string
	var bestExact Price
	hasExact := false
	var bestBaseKey string
	var bestBase Price
	hasBase := false
	var bestPrefixKey string
	var bestPrefix Price
	hasPrefix := false

	for rawKey, price := range table {
		key := strings.ToLower(strings.TrimSpace(rawKey))
		if key == "" {
			continue
		}
		if key == norm {
			if !hasExact || rawKey < bestExactKey {
				bestExact, bestExactKey, hasExact = price, rawKey, true
			}
			continue
		}
		if key == base {
			if !hasBase || rawKey < bestBaseKey {
				bestBase, bestBaseKey, hasBase = price, rawKey, true
			}
			continue
		}
		if hasModelPrefix(norm, key) || (base != norm && hasModelPrefix(base, key)) {
			if !hasPrefix || len(key) > len(bestPrefixKey) || (len(key) == len(bestPrefixKey) && key < bestPrefixKey) {
				bestPrefix, bestPrefixKey, hasPrefix = price, key, true
			}
		}
	}
	if hasExact {
		return bestExact, true
	}
	if hasBase {
		return bestBase, true
	}
	if hasPrefix {
		return bestPrefix, true
	}
	return Price{}, false
}

func hasModelPrefix(modelName, prefix string) bool {
	if !strings.HasPrefix(modelName, prefix) {
		return false
	}
	if len(modelName) == len(prefix) {
		return true
	}
	switch modelName[len(prefix)] {
	case '-', '.', ':', '_', '@':
		return true
	default:
		return false
	}
}
