package eval

import (
	"fmt"
	"sort"
	"strings"
)

type RegressionPolicy struct {
	MaxPassRateDrop   float64 // default 0.0 (any pass rate drop fails)
	MaxToolErrorRise  float64 // default 0.05 (+5pp tool error rate)
	RequireAllOffline bool
}

type Comparison struct {
	Baseline           Report   `json:"baseline"`
	Candidate          Report   `json:"candidate"`
	PassRateDelta      float64  `json:"passRateDelta"`
	AvgTurnsDelta      float64  `json:"avgTurnsDelta"`
	ToolErrorRateDelta float64  `json:"toolErrorRateDelta"`
	CacheHitRateDelta  float64  `json:"cacheHitRateDelta"`
	AvgDurationMsDelta float64  `json:"avgDurationMsDelta"`
	CostDeltaUSD       float64  `json:"costDeltaUsd"`
	RegressedCases     []string `json:"regressedCases,omitempty"`
	ImprovedCases      []string `json:"improvedCases,omitempty"`
	Regressed          bool     `json:"regressed"`
	Reasons            []string `json:"reasons,omitempty"`
}

func Compare(base, cand Report, policy RegressionPolicy) Comparison {
	if policy.MaxToolErrorRise == 0 {
		policy.MaxToolErrorRise = 0.05
	}
	c := Comparison{
		Baseline:           base,
		Candidate:          cand,
		PassRateDelta:      round4(cand.Metrics.PassRate - base.Metrics.PassRate),
		AvgTurnsDelta:      round2(cand.Metrics.AvgTurns - base.Metrics.AvgTurns),
		ToolErrorRateDelta: round4(cand.Metrics.ToolErrorRate - base.Metrics.ToolErrorRate),
		CacheHitRateDelta:  round4(cand.Metrics.CacheHitRate - base.Metrics.CacheHitRate),
		AvgDurationMsDelta: round2(cand.Metrics.AvgDurationMs - base.Metrics.AvgDurationMs),
		CostDeltaUSD:       round4(cand.Metrics.EstimatedCostUSD - base.Metrics.EstimatedCostUSD),
	}

	baseByID := make(map[string]CaseResult, len(base.Results))
	for _, r := range base.Results {
		baseByID[r.ID] = r
	}
	for _, r := range cand.Results {
		prev, ok := baseByID[r.ID]
		if !ok || r.Skipped || prev.Skipped {
			continue
		}
		if prev.Passed && !r.Passed {
			c.RegressedCases = append(c.RegressedCases, r.ID)
		} else if !prev.Passed && r.Passed {
			c.ImprovedCases = append(c.ImprovedCases, r.ID)
		}
	}
	sort.Strings(c.RegressedCases)
	sort.Strings(c.ImprovedCases)

	if c.PassRateDelta < -policy.MaxPassRateDrop {
		c.Regressed = true
		c.Reasons = append(c.Reasons, fmt.Sprintf("pass rate dropped by %.2f%% (%.2f%% -> %.2f%%)",
			-c.PassRateDelta*100, base.Metrics.PassRate*100, cand.Metrics.PassRate*100))
	}
	if policy.RequireAllOffline && cand.Suite == "offline" && cand.Metrics.Failed > 0 {
		c.Regressed = true
		c.Reasons = append(c.Reasons, fmt.Sprintf("offline suite has %d failing cases", cand.Metrics.Failed))
	}
	if len(c.RegressedCases) > 0 && c.PassRateDelta <= 0 {
		c.Regressed = true
		c.Reasons = append(c.Reasons, fmt.Sprintf("%d previously passing case(s) regressed: %s",
			len(c.RegressedCases), strings.Join(c.RegressedCases, ", ")))
	}
	if c.ToolErrorRateDelta > policy.MaxToolErrorRise {
		c.Regressed = true
		c.Reasons = append(c.Reasons, fmt.Sprintf("tool error rate rose by %.2f%% (%.2f%% -> %.2f%%)",
			c.ToolErrorRateDelta*100, base.Metrics.ToolErrorRate*100, cand.Metrics.ToolErrorRate*100))
	}
	return c
}

func FormatReportMarkdown(r Report) string {
	var b strings.Builder
	title := r.Suite
	if r.Label != "" {
		title += " (" + r.Label + ")"
	}
	fmt.Fprintf(&b, "# Cobo Eval Report — %s\n\n", title)
	fmt.Fprintf(&b, "- **Provider / Model**: `%s` / `%s`", r.Provider, r.Model)
	if r.Protocol != "" {
		fmt.Fprintf(&b, " (`%s`)", r.Protocol)
	}
	b.WriteByte('\n')
	if r.GitCommit != "" {
		fmt.Fprintf(&b, "- **Git Commit**: `%s`\n", r.GitCommit)
	}
	fmt.Fprintf(&b, "- **Generated At**: `%s`\n\n", r.CreatedAt)

	m := r.Metrics
	b.WriteString("## Summary\n\n")
	b.WriteString("| Metric | Value |\n| --- | --- |\n")
	fmt.Fprintf(&b, "| Pass Rate | **%.1f%%** (%d/%d passed, %d skipped) |\n", m.PassRate*100, m.Passed, m.Total-m.Skipped, m.Skipped)
	fmt.Fprintf(&b, "| Avg Turns | %.2f |\n", m.AvgTurns)
	fmt.Fprintf(&b, "| Tool Error Rate | %.1f%% (%d/%d calls) |\n", m.ToolErrorRate*100, m.TotalToolErrors, m.TotalToolCalls)
	if m.ToolOutcomes != nil && m.ToolOutcomes.Any() {
		fmt.Fprintf(&b, "| Tool Outcomes | invalid=%d / denied=%d / nonzero=%d / other=%d / repeatedExact=%d / repeatedFamily=%d |\n",
			m.ToolOutcomes.InvalidArguments, m.ToolOutcomes.Denied, m.ToolOutcomes.CommandNonzero,
			m.ToolOutcomes.OtherFailures, m.ToolOutcomes.RepeatedChecks, m.ToolOutcomes.RepeatedFamilyChecks)
	}
	fmt.Fprintf(&b, "| Total Tokens | in=%d / out=%d / cacheRead=%d / reasoning=%d |\n",
		m.TotalUsage.InputTokens, m.TotalUsage.OutputTokens, m.TotalUsage.CacheReadTokens, m.TotalUsage.ReasoningTokens)
	fmt.Fprintf(&b, "| Cache Hit Rate | %.1f%% |\n", m.CacheHitRate*100)
	fmt.Fprintf(&b, "| Avg / P95 Latency | %.0fms / %dms |\n", m.AvgDurationMs, m.P95DurationMs)
	if m.MicroCompactions > 0 || m.TotalCompactionMs > 0 {
		fmt.Fprintf(&b, "| Compactions | %d (micro=%d, %dms) |\n", m.TotalCompactions, m.MicroCompactions, m.TotalCompactionMs)
	} else {
		fmt.Fprintf(&b, "| Compactions | %d |\n", m.TotalCompactions)
	}
	fmt.Fprintf(&b, "| Estimated Cost | $%.4f |\n\n", m.EstimatedCostUSD)

	if len(m.ByCategory) > 0 {
		b.WriteString("## Breakdown by Category\n\n")
		b.WriteString("| Category | Passed | Total | Pass Rate |\n| --- | ---: | ---: | ---: |\n")
		for _, cs := range m.ByCategory {
			fmt.Fprintf(&b, "| %s | %d | %d | %.1f%% |\n", cs.Category, cs.Passed, cs.Total, cs.PassRate*100)
		}
		b.WriteByte('\n')
	}

	b.WriteString("## Cases\n\n")
	b.WriteString("| ID | Category | Status | Turns | Tools (Err) | Tokens (In/Out) | Latency | Cost |\n")
	b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, res := range r.Results {
		status := "PASS"
		if res.Skipped {
			status = "SKIP"
		} else if !res.Passed {
			status = "FAIL"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %d | %d (%d) | %d / %d | %dms | $%.4f |\n",
			res.ID, res.Category, status, res.Turns, res.ToolCalls, res.ToolErrors,
			res.Usage.InputTokens, res.Usage.OutputTokens, res.DurationMs, res.EstimatedCost)
	}
	var failures []CaseResult
	for _, res := range r.Results {
		if !res.Passed && !res.Skipped {
			failures = append(failures, res)
		}
	}
	if len(failures) > 0 {
		b.WriteString("\n## Failures\n\n")
		for _, f := range failures {
			fmt.Fprintf(&b, "- **`%s`**: %s\n", f.ID, strings.TrimSpace(f.Error))
		}
	}
	return b.String()
}

func fmtSignedPct(delta float64) string {
	sign := "+"
	if delta < 0 {
		sign = ""
	}
	return fmt.Sprintf("%s%.1f%%", sign, delta*100)
}

func fmtSignedFloat(delta float64, unit string) string {
	sign := "+"
	if delta < 0 {
		sign = ""
	}
	return fmt.Sprintf("%s%.2f%s", sign, delta, unit)
}

func FormatComparisonMarkdown(c Comparison) string {
	var b strings.Builder
	verdict := "PASS"
	if c.Regressed {
		verdict = "REGRESSION"
	}
	baseName := c.Baseline.Model
	if c.Baseline.Label != "" {
		baseName = c.Baseline.Label + " (" + c.Baseline.Model + ")"
	}
	candName := c.Candidate.Model
	if c.Candidate.Label != "" {
		candName = c.Candidate.Label + " (" + c.Candidate.Model + ")"
	}
	fmt.Fprintf(&b, "# Cobo Eval Comparison — %s\n\n", verdict)
	fmt.Fprintf(&b, "- **Baseline**: `%s`\n- **Candidate**: `%s`\n\n", baseName, candName)
	b.WriteString("| Metric | Baseline | Candidate | Delta |\n| --- | ---: | ---: | ---: |\n")
	fmt.Fprintf(&b, "| Pass Rate | %.1f%% | %.1f%% | %s |\n",
		c.Baseline.Metrics.PassRate*100, c.Candidate.Metrics.PassRate*100, fmtSignedPct(c.PassRateDelta))
	fmt.Fprintf(&b, "| Avg Turns | %.2f | %.2f | %s |\n",
		c.Baseline.Metrics.AvgTurns, c.Candidate.Metrics.AvgTurns, fmtSignedFloat(c.AvgTurnsDelta, ""))
	fmt.Fprintf(&b, "| Tool Error Rate | %.1f%% | %.1f%% | %s |\n",
		c.Baseline.Metrics.ToolErrorRate*100, c.Candidate.Metrics.ToolErrorRate*100, fmtSignedPct(c.ToolErrorRateDelta))
	fmt.Fprintf(&b, "| Cache Hit Rate | %.1f%% | %.1f%% | %s |\n",
		c.Baseline.Metrics.CacheHitRate*100, c.Candidate.Metrics.CacheHitRate*100, fmtSignedPct(c.CacheHitRateDelta))
	fmt.Fprintf(&b, "| Avg Latency | %.0fms | %.0fms | %s |\n",
		c.Baseline.Metrics.AvgDurationMs, c.Candidate.Metrics.AvgDurationMs, fmtSignedFloat(c.AvgDurationMsDelta, "ms"))
	fmt.Fprintf(&b, "| Estimated Cost | $%.4f | $%.4f | %s |\n\n",
		c.Baseline.Metrics.EstimatedCostUSD, c.Candidate.Metrics.EstimatedCostUSD, fmtSignedFloat(c.CostDeltaUSD, " USD"))

	if len(c.ImprovedCases) > 0 {
		fmt.Fprintf(&b, "- **Improved (%d)**: `%s`\n", len(c.ImprovedCases), strings.Join(c.ImprovedCases, "`, `"))
	}
	if len(c.RegressedCases) > 0 {
		fmt.Fprintf(&b, "- **Regressed (%d)**: `%s`\n", len(c.RegressedCases), strings.Join(c.RegressedCases, "`, `"))
	}
	if len(c.Reasons) > 0 {
		b.WriteString("\n### Gate Reasons\n")
		for _, reason := range c.Reasons {
			fmt.Fprintf(&b, "- %s\n", reason)
		}
	}
	return b.String()
}
