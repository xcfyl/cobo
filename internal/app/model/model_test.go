package model

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/config"
)

type readCountingCredentials struct{ reads int }

func (c *readCountingCredentials) Get(string) (string, error) { c.reads++; return "secret", nil }
func (c *readCountingCredentials) Set(string, string) error   { return nil }

func TestCredentialReadIsCachedPerReference(t *testing.T) {
	store := &readCountingCredentials{}
	service := &Service{credentials: store}
	for range 3 {
		value, err := service.Credential("one")
		if err != nil || value != "secret" {
			t.Fatalf("credential = %q, %v", value, err)
		}
	}
	if store.reads != 1 {
		t.Fatalf("reads = %d, want 1", store.reads)
	}
	if _, err := service.Credential("two"); err != nil {
		t.Fatal(err)
	}
	if store.reads != 2 {
		t.Fatalf("reads = %d, want 2", store.reads)
	}
}

func TestNormalizeDefaultsAndReasoningValidation(t *testing.T) {
	base := Profile{
		Name:     "Anthropic",
		Protocol: "anthropic",
		URL:      "https://api.anthropic.com/",
		Model:    "claude-sonnet-4",
	}

	got, err := normalize(base, true)
	if err != nil {
		t.Fatalf("normalize default profile: %v", err)
	}
	if got.Context != 128000 || got.Output != 16384 {
		t.Fatalf("defaults = (%d, %d), want (128000, 16384)", got.Context, got.Output)
	}

	// Small explicit context with omitted output clamps default output safely.
	small := base
	small.Context = 8192
	got, err = normalize(small, true)
	if err != nil {
		t.Fatalf("normalize small context: %v", err)
	}
	if got.Output != 6144 {
		t.Fatalf("small context default output = %d, want 6144", got.Output)
	}

	// Valid reasoning effort values normalize case-insensitively to lowercase.
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", ""},
		{" OFF ", "off"},
		{"Low", "low"},
		{"MEDIUM", "medium"},
		{"High", "high"},
		{"MaX", "max"},
	} {
		p := base
		p.ReasoningEffort = tc.in
		got, err := normalize(p, true)
		if err != nil {
			t.Fatalf("effort %q rejected: %v", tc.in, err)
		}
		if got.ReasoningEffort != tc.want {
			t.Fatalf("effort %q normalized to %q, want %q", tc.in, got.ReasoningEffort, tc.want)
		}
	}

	// Unknown non-empty reasoning effort fails validation.
	for _, bad := range []string{"ultra", "xhigh", "none", "minimal"} {
		p := base
		p.ReasoningEffort = bad
		if _, err := normalize(p, true); err == nil {
			t.Fatalf("expected error for unknown reasoning effort %q", bad)
		}
	}

	// Thinking budget range: 0..200000.
	for _, valid := range []int{0, 1024, 32768, 200000} {
		p := base
		p.ThinkingBudget = valid
		if _, err := normalize(p, true); err != nil {
			t.Fatalf("budget %d rejected: %v", valid, err)
		}
	}
	for _, invalid := range []int{-1, -100, 200001} {
		p := base
		p.ThinkingBudget = invalid
		if _, err := normalize(p, true); err == nil {
			t.Fatalf("expected error for invalid thinking budget %d", invalid)
		}
	}

	// JSON tags serialize properly and omit zero values.
	raw, err := json.Marshal(Profile{ID: "1", ReasoningEffort: "high", ThinkingBudget: 8192})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m["reasoningEffort"] != "high" || m["thinkingBudget"] != float64(8192) {
		t.Fatalf("unexpected json fields: %s", raw)
	}
}

func TestEstimateCostBuiltinAndOverrides(t *testing.T) {
	// Verify all curated built-in models resolve as known.
	curated := []string{
		"claude-opus-4",
		"claude-sonnet-4",
		"claude-haiku-4",
		"gpt-5",
		"gpt-5-mini",
		"gpt-4.1",
		"o3",
		"o4-mini",
		"deepseek-chat",
		"deepseek-reasoner",
		"deepseek-flash",
		"minimax-m3",
		"gemini-2.5-pro",
		"gemini-2.5-flash",
	}
	for _, name := range curated {
		cost, saved, known := EstimateCost(name, agent.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}, nil)
		if !known || cost <= 0 || saved != 0 {
			t.Fatalf("model %q: cost=%v saved=%v known=%v", name, cost, saved, known)
		}
	}

	// Exact arithmetic check on claude-sonnet-4 (with dated suffix & provider prefix):
	// Input=3, Output=15, CacheRead=0.30, CacheWrite=3.75 per 1M.
	// Total input = 1_000_000, cacheRead = 600_000, cacheWrite = 100_000 => uncached = 300_000.
	// Output = 200_000.
	u := agent.Usage{
		InputTokens:      1_000_000,
		OutputTokens:     200_000,
		CacheReadTokens:  600_000,
		CacheWriteTokens: 100_000,
	}
	cost, saved, known := EstimateCost("anthropic/claude-sonnet-4-20250514", u, nil)
	if !known {
		t.Fatal("expected claude-sonnet-4 variant to be known")
	}
	wantCost := 0.3*3.0 + 0.6*0.30 + 0.1*3.75 + 0.2*15.0
	wantSaved := 0.6 * (3.0 - 0.30)
	if math.Abs(cost-wantCost) > 1e-9 {
		t.Fatalf("cost = %.9f, want %.9f", cost, wantCost)
	}
	if math.Abs(saved-wantSaved) > 1e-9 {
		t.Fatalf("saved = %.9f, want %.9f", saved, wantSaved)
	}

	// Longest prefix wins: gpt-5-mini must not match gpt-5.
	miniCost, _, okMini := EstimateCost("openai/gpt-5-mini-2025-08-07", agent.Usage{InputTokens: 1_000_000}, nil)
	fullCost, _, okFull := EstimateCost("gpt-5-2025-08-07", agent.Usage{InputTokens: 1_000_000}, nil)
	if !okMini || !okFull || miniCost >= fullCost {
		t.Fatalf("expected gpt-5-mini (%v) < gpt-5 (%v)", miniCost, fullCost)
	}

	// Boundary-aware matching: "o3" must not match "o300" or "foo3".
	for _, unknown := range []string{"", "o300", "foo3", "local-llama-3"} {
		if _, _, known := EstimateCost(unknown, u, nil); known {
			t.Fatalf("expected %q to be unknown", unknown)
		}
	}

	// Uncached input clamps to 0 when cache read + write exceed InputTokens.
	clampedCost, _, ok := EstimateCost("gpt-4.1", agent.Usage{
		InputTokens:      100,
		CacheReadTokens:  500_000,
		CacheWriteTokens: 500_000,
	}, nil)
	if !ok {
		t.Fatal("expected gpt-4.1 to be known")
	}
	wantClamped := 0.5*0.50 + 0.5*2.0
	if math.Abs(clampedCost-wantClamped) > 1e-9 {
		t.Fatalf("clamped cost = %.9f, want %.9f", clampedCost, wantClamped)
	}

	// Overrides take precedence over built-in prices and support custom models.
	overrides := map[string]config.Price{
		"claude-sonnet-4": {InputPerMillion: 10, OutputPerMillion: 20, CacheReadPerMillion: 2, CacheWritePerMillion: 12},
		"my-custom-model": {InputPerMillion: 1, OutputPerMillion: 4, CacheReadPerMillion: 0.1},
	}
	ovCost, ovSaved, ok := EstimateCost("claude-sonnet-4-5", agent.Usage{
		InputTokens:     1_000_000,
		CacheReadTokens: 500_000,
		OutputTokens:    500_000,
	}, overrides)
	if !ok {
		t.Fatal("expected override match")
	}
	if math.Abs(ovCost-(0.5*10+0.5*2+0.5*20)) > 1e-9 || math.Abs(ovSaved-(0.5*(10-2))) > 1e-9 {
		t.Fatalf("override mismatch: cost=%v saved=%v", ovCost, ovSaved)
	}
	customCost, _, ok := EstimateCost("my-custom-model", agent.Usage{InputTokens: 1_000_000, OutputTokens: 250_000}, overrides)
	if !ok || math.Abs(customCost-2.0) > 1e-9 {
		t.Fatalf("custom override mismatch: cost=%v ok=%v", customCost, ok)
	}

	// Empty usage still reports known=true for known models.
	zCost, zSaved, zKnown := EstimateCost("MiniMax-M3", agent.Usage{}, nil)
	if !zKnown || zCost != 0 || zSaved != 0 {
		t.Fatalf("empty usage = (%v, %v, %v), want (0, 0, true)", zCost, zSaved, zKnown)
	}
}
