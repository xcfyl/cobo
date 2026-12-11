package eval

import (
	"math"
	"sort"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
)

// Pricing defines USD per 1M tokens for cost estimation.
type Pricing struct {
	InputPer1M      float64 `json:"inputPer1M"`
	OutputPer1M     float64 `json:"outputPer1M"`
	CacheReadPer1M  float64 `json:"cacheReadPer1M"`
	CacheWritePer1M float64 `json:"cacheWritePer1M"`
}

func DefaultPricing(model string) Pricing {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.Contains(m, "opus"):
		return Pricing{InputPer1M: 15.0, OutputPer1M: 75.0, CacheReadPer1M: 1.5, CacheWritePer1M: 18.75}
	case strings.Contains(m, "sonnet"):
		return Pricing{InputPer1M: 3.0, OutputPer1M: 15.0, CacheReadPer1M: 0.30, CacheWritePer1M: 3.75}
	case strings.Contains(m, "haiku"):
		return Pricing{InputPer1M: 0.80, OutputPer1M: 4.0, CacheReadPer1M: 0.08, CacheWritePer1M: 1.0}
	case strings.Contains(m, "deepseek-reasoner") || strings.Contains(m, "deepseek-r1"):
		return Pricing{InputPer1M: 0.55, OutputPer1M: 2.19, CacheReadPer1M: 0.14, CacheWritePer1M: 0.55}
	case strings.Contains(m, "deepseek-flash"):
		return Pricing{InputPer1M: 0.14, OutputPer1M: 0.56, CacheReadPer1M: 0.035, CacheWritePer1M: 0.14}
	case strings.Contains(m, "deepseek"):
		return Pricing{InputPer1M: 0.27, OutputPer1M: 1.10, CacheReadPer1M: 0.07, CacheWritePer1M: 0.27}
	case strings.Contains(m, "gemini") && strings.Contains(m, "pro"):
		return Pricing{InputPer1M: 1.25, OutputPer1M: 10.0, CacheReadPer1M: 0.3125, CacheWritePer1M: 1.25}
	case strings.Contains(m, "gemini") && strings.Contains(m, "flash"):
		return Pricing{InputPer1M: 0.15, OutputPer1M: 0.60, CacheReadPer1M: 0.0375, CacheWritePer1M: 0.15}
	case strings.Contains(m, "mini") || strings.Contains(m, "flash"):
		return Pricing{InputPer1M: 0.40, OutputPer1M: 1.60, CacheReadPer1M: 0.10, CacheWritePer1M: 0.40}
	case strings.Contains(m, "gpt-5") || strings.Contains(m, "codex") || strings.Contains(m, "gpt-4"):
		return Pricing{InputPer1M: 2.50, OutputPer1M: 10.0, CacheReadPer1M: 0.625, CacheWritePer1M: 2.50}
	default:
		return Pricing{InputPer1M: 2.0, OutputPer1M: 8.0, CacheReadPer1M: 0.25, CacheWritePer1M: 2.5}
	}
}

func EstimateCostUSD(model string, u agent.Usage, override *Pricing) float64 {
	if u.Empty() {
		return 0
	}
	p := DefaultPricing(model)
	if override != nil {
		p = *override
	}
	uncached := u.InputTokens - u.CacheReadTokens - u.CacheWriteTokens
	if uncached < 0 {
		uncached = 0
	}
	cost := (float64(uncached)*p.InputPer1M +
		float64(u.CacheReadTokens)*p.CacheReadPer1M +
		float64(u.CacheWriteTokens)*p.CacheWritePer1M +
		float64(u.OutputTokens)*p.OutputPer1M) / 1_000_000.0
	return math.Round(cost*1_000_000) / 1_000_000
}

type CaseResult struct {
	ID               string        `json:"id"`
	Title            string        `json:"title"`
	Category         string        `json:"category"`
	Passed           bool          `json:"passed"`
	Skipped          bool          `json:"skipped,omitempty"`
	Turns            int           `json:"turns"`
	ToolCalls        int           `json:"toolCalls"`
	ToolErrors       int           `json:"toolErrors"`
	Compactions      int           `json:"compactions"`
	MicroCompactions int           `json:"microCompactions,omitempty"`
	CompactionMs     int64         `json:"compactionMs,omitempty"`
	DurationMs       int64         `json:"durationMs"`
	Usage            agent.Usage   `json:"usage"`
	EstimatedCost    float64       `json:"estimatedCostUsd"`
	Error            string        `json:"error,omitempty"`
	StopReason       string        `json:"stopReason,omitempty"`
	VerifyOutput     string        `json:"verifyOutput,omitempty"`
	ToolOutcomes     *ToolOutcomes `json:"toolOutcomes,omitempty"`
	Trace            []TraceEvent  `json:"-"`
}

type CategorySummary struct {
	Category string  `json:"category"`
	Total    int     `json:"total"`
	Passed   int     `json:"passed"`
	PassRate float64 `json:"passRate"`
}

type Metrics struct {
	Total             int               `json:"total"`
	Passed            int               `json:"passed"`
	Failed            int               `json:"failed"`
	Skipped           int               `json:"skipped"`
	PassRate          float64           `json:"passRate"`
	AvgTurns          float64           `json:"avgTurns"`
	TotalToolCalls    int               `json:"totalToolCalls"`
	TotalToolErrors   int               `json:"totalToolErrors"`
	ToolErrorRate     float64           `json:"toolErrorRate"`
	ToolOutcomes      *ToolOutcomes     `json:"toolOutcomes,omitempty"`
	TotalCompactions  int               `json:"totalCompactions"`
	MicroCompactions  int               `json:"microCompactions,omitempty"`
	TotalCompactionMs int64             `json:"totalCompactionMs,omitempty"`
	TotalUsage        agent.Usage       `json:"totalUsage"`
	CacheHitRate      float64           `json:"cacheHitRate"`
	TotalDurationMs   int64             `json:"totalDurationMs"`
	AvgDurationMs     float64           `json:"avgDurationMs"`
	P95DurationMs     int64             `json:"p95DurationMs"`
	EstimatedCostUSD  float64           `json:"estimatedCostUsd"`
	ByCategory        []CategorySummary `json:"byCategory,omitempty"`
}

type Report struct {
	Suite     string       `json:"suite"`
	Label     string       `json:"label,omitempty"`
	Provider  string       `json:"provider"`
	Model     string       `json:"model"`
	Protocol  string       `json:"protocol,omitempty"`
	CreatedAt string       `json:"createdAt"`
	GitCommit string       `json:"gitCommit,omitempty"`
	Metrics   Metrics      `json:"metrics"`
	Results   []CaseResult `json:"results"`
}

func Summarize(results []CaseResult) Metrics {
	var m Metrics
	var durations []int64
	var totalTurns int
	var outcomes ToolOutcomes
	hasOutcomes := false
	byCat := map[string]*CategorySummary{}

	for _, r := range results {
		m.Total++
		if r.Skipped {
			m.Skipped++
			continue
		}
		if r.Passed {
			m.Passed++
		} else {
			m.Failed++
		}
		totalTurns += r.Turns
		m.TotalToolCalls += r.ToolCalls
		m.TotalToolErrors += r.ToolErrors
		if r.ToolOutcomes != nil {
			outcomes.Add(*r.ToolOutcomes)
			hasOutcomes = true
		}
		m.TotalCompactions += r.Compactions
		m.MicroCompactions += r.MicroCompactions
		m.TotalCompactionMs += r.CompactionMs
		m.TotalUsage.Add(r.Usage)
		m.TotalDurationMs += r.DurationMs
		m.EstimatedCostUSD += r.EstimatedCost
		durations = append(durations, r.DurationMs)

		cat := r.Category
		if cat == "" {
			cat = "general"
		}
		cs, ok := byCat[cat]
		if !ok {
			cs = &CategorySummary{Category: cat}
			byCat[cat] = cs
		}
		cs.Total++
		if r.Passed {
			cs.Passed++
		}
	}

	executed := m.Total - m.Skipped
	if executed > 0 {
		m.PassRate = round4(float64(m.Passed) / float64(executed))
		m.AvgTurns = round2(float64(totalTurns) / float64(executed))
		m.AvgDurationMs = round2(float64(m.TotalDurationMs) / float64(executed))
	}
	if m.TotalToolCalls > 0 {
		m.ToolErrorRate = round4(float64(m.TotalToolErrors) / float64(m.TotalToolCalls))
	}
	if hasOutcomes {
		m.ToolOutcomes = &outcomes
	}
	if m.TotalUsage.InputTokens > 0 {
		m.CacheHitRate = round4(float64(m.TotalUsage.CacheReadTokens) / float64(m.TotalUsage.InputTokens))
	}
	m.EstimatedCostUSD = math.Round(m.EstimatedCostUSD*1_000_000) / 1_000_000

	if len(durations) > 0 {
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		idx := int(math.Ceil(0.95*float64(len(durations)))) - 1
		if idx < 0 {
			idx = 0
		}
		if idx >= len(durations) {
			idx = len(durations) - 1
		}
		m.P95DurationMs = durations[idx]
	}

	cats := make([]string, 0, len(byCat))
	for k := range byCat {
		cats = append(cats, k)
	}
	sort.Strings(cats)
	for _, k := range cats {
		cs := byCat[k]
		if cs.Total > 0 {
			cs.PassRate = round4(float64(cs.Passed) / float64(cs.Total))
		}
		m.ByCategory = append(m.ByCategory, *cs)
	}
	return m
}

func NewReport(suite, label, provider, model, protocol, gitCommit string, results []CaseResult) Report {
	return Report{
		Suite:     suite,
		Label:     label,
		Provider:  provider,
		Model:     model,
		Protocol:  protocol,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		GitCommit: gitCommit,
		Metrics:   Summarize(results),
		Results:   results,
	}
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round4(v float64) float64 { return math.Round(v*10000) / 10000 }
