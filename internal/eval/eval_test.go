package eval

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
)

func TestOfflineReliabilitySuitePasses100Percent(t *testing.T) {
	report := RunOfflineSuite(context.Background(), "", "ci-offline", "abc1234")
	if report.Metrics.Total != 8 || report.Metrics.Passed != 8 || report.Metrics.Failed != 0 {
		t.Fatalf("offline suite did not pass 100%%:\n%s", FormatReportMarkdown(report))
	}
	if report.Metrics.TotalCompactions < 2 {
		t.Fatalf("expected >= 2 compactions in offline suite, got %d", report.Metrics.TotalCompactions)
	}
	md := FormatReportMarkdown(report)
	for _, want := range []string{"# Cobo Eval Report — offline (ci-offline)", "100.0%", "offline-01-crash-recovery", "offline-08-stale-read-and-undo"} {
		if !strings.Contains(md, want) {
			t.Fatalf("report markdown missing %q:\n%s", want, md)
		}
	}
}

func TestBenchmarkInitialStatesFailAndOraclePassesAll24Tasks(t *testing.T) {
	tasksDir := filepath.Join("..", "..", "evals", "tasks")
	tasks, err := LoadBenchmarkTasks(tasksDir)
	if err != nil {
		t.Fatalf("LoadBenchmarkTasks: %v", err)
	}
	if len(tasks) != 24 {
		t.Fatalf("expected 24 benchmark tasks, got %d", len(tasks))
	}

	// Verify all 6 categories are covered.
	cats := map[string]int{}
	for _, task := range tasks {
		cats[task.Category]++
	}
	for _, wantCat := range []string{"bugfix", "refactor", "testing", "debugging", "compaction", "tools"} {
		if cats[wantCat] == 0 {
			t.Fatalf("benchmark tasks missing category %q: %+v", wantCat, cats)
		}
	}

	// Verify every coding task FAILS verify on its unpatched initial workspace (in parallel).
	var wg sync.WaitGroup
	errCh := make(chan error, len(tasks))
	sem := make(chan struct{}, 4)
	for _, task := range tasks {
		wg.Add(1)
		go func(tk BenchmarkTask) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := VerifyTaskInitialState(context.Background(), tk); err != nil {
				errCh <- err
			}
		}(task)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	if t.Failed() {
		return
	}

	// Run all 24 tasks through real agent.Loop + localtool.Factory with mock-oracle!
	report, err := RunBenchmarkSuite(context.Background(), BenchmarkOptions{
		TasksDir:    tasksDir,
		Label:       "oracle-verify",
		Concurrency: 4,
		UseOracle:   true,
	})
	if err != nil {
		t.Fatalf("RunBenchmarkSuite: %v", err)
	}
	if report.Metrics.Total != 24 || report.Metrics.Passed != 24 || report.Metrics.Failed != 0 {
		t.Fatalf("benchmark oracle suite failed:\n%s", FormatReportMarkdown(report))
	}
	if report.Metrics.ToolErrorRate != 0 {
		t.Fatalf("expected 0 tool error rate in oracle suite, got %.4f", report.Metrics.ToolErrorRate)
	}
	if report.Metrics.TotalCompactions < 2 {
		t.Fatalf("expected compaction benchmark tasks to trigger >=2 compactions, got %d", report.Metrics.TotalCompactions)
	}
	if report.Metrics.CacheHitRate <= 0 || report.Metrics.EstimatedCostUSD <= 0 {
		t.Fatalf("expected non-zero cache hit rate and cost estimate, got metrics=%+v", report.Metrics)
	}
}

func TestCompareDetectsRegressionsAndImprovements(t *testing.T) {
	base := NewReport("benchmark", "v1", "anthropic", "claude-sonnet", "anthropic", "aaa", []CaseResult{
		{ID: "t1", Category: "bugfix", Passed: true, Turns: 4, ToolCalls: 5, ToolErrors: 0, DurationMs: 2000, Usage: agent.Usage{InputTokens: 4000, OutputTokens: 300, CacheReadTokens: 2000}, EstimatedCost: 0.015},
		{ID: "t2", Category: "refactor", Passed: false, Turns: 8, ToolCalls: 10, ToolErrors: 2, DurationMs: 4000, Usage: agent.Usage{InputTokens: 8000, OutputTokens: 600, CacheReadTokens: 4000}, EstimatedCost: 0.030},
	})
	improved := NewReport("benchmark", "v2", "anthropic", "claude-sonnet", "anthropic", "bbb", []CaseResult{
		{ID: "t1", Category: "bugfix", Passed: true, Turns: 3, ToolCalls: 4, ToolErrors: 0, DurationMs: 1500, Usage: agent.Usage{InputTokens: 3500, OutputTokens: 250, CacheReadTokens: 2500}, EstimatedCost: 0.012},
		{ID: "t2", Category: "refactor", Passed: true, Turns: 5, ToolCalls: 6, ToolErrors: 0, DurationMs: 2500, Usage: agent.Usage{InputTokens: 5000, OutputTokens: 400, CacheReadTokens: 3500}, EstimatedCost: 0.018},
	})
	regressed := NewReport("benchmark", "v3", "anthropic", "claude-sonnet", "anthropic", "ccc", []CaseResult{
		{ID: "t1", Category: "bugfix", Passed: false, Turns: 6, ToolCalls: 8, ToolErrors: 3, DurationMs: 3000, Usage: agent.Usage{InputTokens: 6000, OutputTokens: 400}, EstimatedCost: 0.025},
		{ID: "t2", Category: "refactor", Passed: false, Turns: 8, ToolCalls: 10, ToolErrors: 2, DurationMs: 4000, Usage: agent.Usage{InputTokens: 8000, OutputTokens: 600}, EstimatedCost: 0.030},
	})

	good := Compare(base, improved, RegressionPolicy{})
	if good.Regressed || len(good.ImprovedCases) != 1 || good.ImprovedCases[0] != "t2" || good.PassRateDelta != 0.5 {
		t.Fatalf("unexpected improved comparison: %+v", good)
	}
	mdGood := FormatComparisonMarkdown(good)
	if !strings.Contains(mdGood, "PASS") || !strings.Contains(mdGood, "+50.0%") {
		t.Fatalf("unexpected improved markdown:\n%s", mdGood)
	}

	bad := Compare(base, regressed, RegressionPolicy{})
	if !bad.Regressed || len(bad.RegressedCases) != 1 || bad.RegressedCases[0] != "t1" {
		t.Fatalf("expected regression detection, got %+v", bad)
	}
	mdBad := FormatComparisonMarkdown(bad)
	if !strings.Contains(mdBad, "REGRESSION") || !strings.Contains(mdBad, "t1") {
		t.Fatalf("unexpected regression markdown:\n%s", mdBad)
	}
}

func TestDefaultPricingDeepSeekAndSuiteBudgetCap(t *testing.T) {
	chat := DefaultPricing("deepseek-chat")
	reasoner := DefaultPricing("deepseek-reasoner")
	flash := DefaultPricing("deepseek-flash")
	if chat.InputPer1M != 0.27 || reasoner.InputPer1M != 0.55 || flash.InputPer1M != 0.14 {
		t.Fatalf("unexpected deepseek pricing split: chat=%+v reasoner=%+v flash=%+v", chat, reasoner, flash)
	}

	tasksDir := filepath.Join("..", "..", "evals", "tasks")
	sub, err := RunBenchmarkSuite(context.Background(), BenchmarkOptions{
		TasksDir:    tasksDir,
		Filter:      "bench-01,bench-19",
		Concurrency: 1,
		UseOracle:   true,
	})
	if err != nil {
		t.Fatalf("RunBenchmarkSuite filter: %v", err)
	}
	if sub.Metrics.Total != 2 || sub.Metrics.Passed != 2 {
		t.Fatalf("expected 2 matched & passed tasks, got %+v", sub.Metrics)
	}

	capped, err := RunBenchmarkSuite(context.Background(), BenchmarkOptions{
		TasksDir:     tasksDir,
		Filter:       "bench-01,bench-02,bench-03",
		Concurrency:  1,
		UseOracle:    true,
		MaxBudgetUSD: 0.005, // smaller than 1 full oracle task (~$0.0093)
	})
	if err != nil {
		t.Fatalf("RunBenchmarkSuite budget cap: %v", err)
	}
	if capped.Metrics.Skipped < 2 {
		t.Fatalf("expected at least 2 tasks skipped after suite budget exhausted, got %+v", capped.Metrics)
	}
}
