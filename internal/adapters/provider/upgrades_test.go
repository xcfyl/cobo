package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

func TestFactoryTransportConfigAndStreamIdleTimeout(t *testing.T) {
	f := New()
	if f.client.Timeout != 0 {
		t.Fatalf("expected no hard total http.Client.Timeout, got %v", f.client.Timeout)
	}
	tr, ok := f.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", f.client.Transport)
	}
	if tr.ResponseHeaderTimeout != 90*time.Second {
		t.Fatalf("ResponseHeaderTimeout = %v, want 90s", tr.ResponseHeaderTimeout)
	}
	if f.idleTimeout() != 120*time.Second {
		t.Fatalf("default idleTimeout = %v, want 120s", f.idleTimeout())
	}

	t.Run("active stream exceeding single idle window completes", func(t *testing.T) {
		pr, pw := io.Pipe()
		go func() {
			defer pw.Close()
			chunks := []string{
				`data: {"choices":[{"delta":{"content":"a"}}]}`,
				`data: {"choices":[{"delta":{"content":"b"}}]}`,
				`data: {"choices":[{"delta":{"content":"c"}}]}`,
				`data: {"choices":[{"delta":{"content":"d"},"finish_reason":"stop"}]}`,
				`data: [DONE]`,
			}
			for _, c := range chunks {
				time.Sleep(20 * time.Millisecond)
				if _, err := fmt.Fprintf(pw, "%s\n\n", c); err != nil {
					return
				}
			}
		}()
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       pr,
			}, nil
		})
		factory := Factory{
			client:            &http.Client{Transport: transport},
			streamIdleTimeout: 65 * time.Millisecond,
		}
		m, err := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://gateway.example/v1", Model: "m", Output: 1024}, "")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
		if err != nil || reply.Text != "abcd" {
			t.Fatalf("active stream failed: reply=%+v err=%v", reply, err)
		}
	})

	t.Run("stalled stream aborts with ErrTimeout and DeadlineExceeded", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()
		go func() {
			_, _ = fmt.Fprint(pw, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			// Stall without closing pw; idleTimeoutReadCloser should close pr.
		}()
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       pr,
			}, nil
		})
		factory := Factory{
			client:            &http.Client{Transport: transport},
			streamIdleTimeout: 45 * time.Millisecond,
		}
		m, err := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://gateway.example/v1", Model: "m", Output: 1024}, "")
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
		var me *agent.ModelError
		if !errors.As(err, &me) || me.Kind != agent.ErrTimeout {
			t.Fatalf("expected *agent.ModelError{Kind: ErrTimeout}, got %#v (%v)", me, err)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected errors.Is(err, context.DeadlineExceeded), got %v", err)
		}
	})
}

func TestAnthropicReasoningEffortBudgetAndFallback(t *testing.T) {
	cases := []struct {
		name       string
		url        string
		model      string
		effort     string
		budget     int
		output     int
		wantType   string
		wantBudget int
		wantNone   bool
	}{
		{"off", "https://api.anthropic.com", "claude-sonnet-4", "off", 0, 16384, "disabled", 0, false},
		{"off ignores budget", "https://api.anthropic.com", "claude-sonnet-4", "off", 8000, 16384, "disabled", 0, false},
		{"low", "https://api.anthropic.com", "claude-sonnet-4", "low", 0, 16384, "enabled", 2048, false},
		{"medium", "https://api.anthropic.com", "claude-sonnet-4", "medium", 0, 16384, "enabled", 8192, false},
		{"high clamped below output", "https://api.anthropic.com", "claude-sonnet-4", "high", 0, 16384, "enabled", 16383, false},
		{"max", "https://api.anthropic.com", "claude-sonnet-4", "max", 0, 65536, "enabled", 32768, false},
		{"explicit budget overrides preset", "https://api.anthropic.com", "claude-sonnet-4", "low", 12000, 16384, "enabled", 12000, false},
		{"explicit budget floored at 1024", "https://api.anthropic.com", "claude-sonnet-4", "low", 256, 4096, "enabled", 1024, false},
		{"explicit budget without effort", "https://api.anthropic.com", "claude-sonnet-4", "", 5000, 8192, "enabled", 5000, false},
		{"output <= 1024 skips thinking", "https://api.anthropic.com", "claude-sonnet-4", "high", 0, 1024, "", 0, true},
		{"minimax default disabled", "https://api.minimax.io/anthropic", "MiniMax-M3", "", 0, 16384, "disabled", 0, false},
		{"minimax explicit effort overrides default", "https://api.minimax.io/anthropic", "MiniMax-M3", "low", 0, 16384, "enabled", 2048, false},
		{"empty default omits thinking", "https://api.anthropic.com", "claude-sonnet-4", "", 0, 16384, "", 0, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got struct {
				Thinking *struct {
					Type         string `json:"type"`
					BudgetTokens int    `json:"budget_tokens"`
				} `json:"thinking"`
			}
			transport := transportFunc(func(r *http.Request) (*http.Response, error) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Fatal(err)
				}
				body := `{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			factory := Factory{client: &http.Client{Transport: transport}}
			m, err := factory.New(appmodel.Profile{
				Protocol:        "anthropic",
				URL:             tc.url,
				Model:           tc.model,
				Output:          tc.output,
				ReasoningEffort: tc.effort,
				ThinkingBudget:  tc.budget,
			}, "test-api-key")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if tc.wantNone {
				if got.Thinking != nil {
					t.Fatalf("expected no thinking field, got %+v", got.Thinking)
				}
				return
			}
			if got.Thinking == nil || got.Thinking.Type != tc.wantType || got.Thinking.BudgetTokens != tc.wantBudget {
				t.Fatalf("thinking = %+v, want type=%q budget=%d", got.Thinking, tc.wantType, tc.wantBudget)
			}
		})
	}

	t.Run("retries stripping both cache_control and thinking on sequential 400s", func(t *testing.T) {
		attempts := 0
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			raw, _ := io.ReadAll(r.Body)
			bodyStr := string(raw)
			switch attempts {
			case 1:
				if !strings.Contains(bodyStr, "cache_control") || !strings.Contains(bodyStr, `"budget_tokens":8192`) {
					t.Fatalf("attempt 1 missing expected fields: %s", bodyStr)
				}
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unsupported cache_control"}}`))}, nil
			case 2:
				if strings.Contains(bodyStr, "cache_control") || !strings.Contains(bodyStr, `"thinking"`) {
					t.Fatalf("attempt 2 unexpected fields: %s", bodyStr)
				}
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"invalid field: budget_tokens"}}`))}, nil
			default:
				if strings.Contains(bodyStr, `"thinking"`) || strings.Contains(bodyStr, "cache_control") {
					t.Fatalf("attempt 3 should have stripped both: %s", bodyStr)
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`))}, nil
			}
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "anthropic", URL: "https://gateway.example", Model: "claude-compat", Output: 16384, ReasoningEffort: "medium"}, "test-api-key")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
		if err != nil || attempts != 3 || reply.Text != "ok" {
			t.Fatalf("reply=%+v attempts=%d err=%v", reply, attempts, err)
		}
	})
}

func TestResponsesReasoningCacheKeyAndFallback(t *testing.T) {
	t.Run("sends reasoning (max -> high) and prompt_cache_key", func(t *testing.T) {
		var captured map[string]any
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
				t.Fatal(err)
			}
			body := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Output: 4096, ReasoningEffort: "max"}, "test-api-key")
		if err != nil {
			t.Fatal(err)
		}
		ctx := agent.WithSessionCacheKey(context.Background(), "sess-123")
		if _, err := m.Generate(ctx, "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil); err != nil {
			t.Fatal(err)
		}
		reasoning, ok := captured["reasoning"].(map[string]any)
		if !ok || reasoning["effort"] != "high" || reasoning["summary"] != "auto" {
			t.Fatalf("unexpected reasoning: %#v", captured["reasoning"])
		}
		if captured["prompt_cache_key"] != "sess-123" {
			t.Fatalf("prompt_cache_key = %#v, want sess-123", captured["prompt_cache_key"])
		}
	})

	t.Run("off omits reasoning and empty cache key clears inherited key", func(t *testing.T) {
		var captured map[string]any
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
				t.Fatal(err)
			}
			body := `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Output: 4096, ReasoningEffort: "off"}, "test-api-key")
		if err != nil {
			t.Fatal(err)
		}
		ctx := agent.WithSessionCacheKey(agent.WithSessionCacheKey(context.Background(), "sess-123"), "")
		if _, err := m.Generate(ctx, "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if _, has := captured["reasoning"]; has {
			t.Fatalf("expected reasoning omitted when off: %#v", captured["reasoning"])
		}
		if _, has := captured["prompt_cache_key"]; has {
			t.Fatalf("expected prompt_cache_key omitted when cleared: %#v", captured["prompt_cache_key"])
		}
	})

	t.Run("strips reasoning and prompt_cache_key on 400 fallback", func(t *testing.T) {
		attempts := 0
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			raw, _ := io.ReadAll(r.Body)
			bodyStr := string(raw)
			switch attempts {
			case 1:
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unknown parameter: include"}}`))}, nil
			case 2:
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unknown parameter: store"}}`))}, nil
			case 3:
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unknown parameter: reasoning"}}`))}, nil
			case 4:
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unknown parameter: prompt_cache_key"}}`))}, nil
			default:
				for _, stripped := range []string{`"include"`, `"store"`, `"reasoning"`, `"prompt_cache_key"`} {
					if strings.Contains(bodyStr, stripped) {
						t.Fatalf("attempt 5 still contains %s: %s", stripped, bodyStr)
					}
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`))}, nil
			}
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "responses", URL: "https://gateway.example/v1", Model: "compat", Output: 1024, ReasoningEffort: "low"}, "test-api-key")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := m.Generate(agent.WithSessionCacheKey(context.Background(), "s1"), "", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
		if err != nil || attempts != 5 || reply.Text != "ok" {
			t.Fatalf("reply=%+v attempts=%d err=%v", reply, attempts, err)
		}
	})
}

func TestChatReasoningEffortDeepSeekAndFallback(t *testing.T) {
	t.Run("non-deepseek sends reasoning_effort and strips on 400", func(t *testing.T) {
		attempts := 0
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if attempts == 1 {
				if payload["reasoning_effort"] != "high" {
					t.Fatalf("reasoning_effort = %#v, want high", payload["reasoning_effort"])
				}
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unknown parameter: reasoning_effort"}}`))}, nil
			}
			if _, has := payload["reasoning_effort"]; has {
				t.Fatalf("retry should strip reasoning_effort: %#v", payload)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://gateway.example/v1", Model: "m", Output: 1024, ReasoningEffort: "max"}, "test-api-key")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
		if err != nil || attempts != 2 || reply.Text != "ok" {
			t.Fatalf("reply=%+v attempts=%d err=%v", reply, attempts, err)
		}
	})

	t.Run("deepseek off forces thinking disabled", func(t *testing.T) {
		var payload struct {
			Thinking        *struct{ Type string } `json:"thinking"`
			ReasoningEffort string                 `json:"reasoning_effort"`
		}
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://api.deepseek.com", Model: "deepseek-chat", Output: 1024, ReasoningEffort: "off"}, "test-api-key")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if payload.Thinking == nil || payload.Thinking.Type != "disabled" || payload.ReasoningEffort != "" {
			t.Fatalf("unexpected deepseek payload: %+v", payload)
		}
	})
}

func TestMultimodalToolResultEncodingAcrossThreeProtocols(t *testing.T) {
	img1 := agent.Attachment{Kind: "image", Path: "a.png", MimeType: "image/png", Data: "AAAA"}
	img2 := agent.Attachment{Kind: "image", Path: "b.jpg", MimeType: "image/jpeg", Data: "BBBB"}
	history := []agent.Message{
		{Role: "user", Text: "inspect screenshots"},
		{Role: "assistant", Calls: []agent.Call{
			{ID: "call_1", Name: "read_file", Args: json.RawMessage(`{"path":"a.png"}`)},
			{ID: "call_2", Name: "read_file", Args: json.RawMessage(`{"path":"plain.txt"}`)},
			{ID: "call_3", Name: "read_file", Args: json.RawMessage(`{"path":"b.jpg"}`)},
		}},
		{Role: "tool", CallID: "call_1", Text: "image a", Attachments: []agent.Attachment{img1}},
		{Role: "tool", CallID: "call_2", Text: "plain text"},
		{Role: "tool", CallID: "call_3", Text: "", Attachments: []agent.Attachment{img2}},
	}

	t.Run("anthropic", func(t *testing.T) {
		var captured struct {
			Messages []struct {
				Role    string           `json:"role"`
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, _ := factory.New(appmodel.Profile{Protocol: "anthropic", URL: "https://api.anthropic.com", Model: "claude-sonnet-4", Output: 1024}, "test-api-key")
		if _, err := m.Generate(context.Background(), "sys", history, nil, nil); err != nil {
			t.Fatal(err)
		}
		toolBlocks := captured.Messages[2].Content
		if len(toolBlocks) != 3 {
			t.Fatalf("expected 3 merged tool_result blocks, got %d", len(toolBlocks))
		}
		// call_1: text + image array
		c1, ok := toolBlocks[0]["content"].([]any)
		if !ok || len(c1) != 2 {
			t.Fatalf("call_1 content = %#v, want 2-block array", toolBlocks[0]["content"])
		}
		// call_2: plain string
		if s, ok := toolBlocks[1]["content"].(string); !ok || s != "plain text" {
			t.Fatalf("call_2 content = %#v, want plain string", toolBlocks[1]["content"])
		}
		// call_3: empty text omitted, single image block
		c3, ok := toolBlocks[2]["content"].([]any)
		if !ok || len(c3) != 1 {
			t.Fatalf("call_3 content = %#v, want 1-block image array", toolBlocks[2]["content"])
		}
	})

	t.Run("responses", func(t *testing.T) {
		var captured struct {
			Input []map[string]any `json:"input"`
		}
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, _ := factory.New(appmodel.Profile{Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Output: 1024}, "test-api-key")
		if _, err := m.Generate(context.Background(), "sys", history, nil, nil); err != nil {
			t.Fatal(err)
		}
		var outputs []map[string]any
		for _, item := range captured.Input {
			if item["type"] == "function_call_output" {
				outputs = append(outputs, item)
			}
		}
		if len(outputs) != 3 {
			t.Fatalf("expected 3 function_call_output items, got %d", len(outputs))
		}
		o1, ok := outputs[0]["output"].([]any)
		if !ok || len(o1) != 2 {
			t.Fatalf("call_1 output = %#v, want 2-part array", outputs[0]["output"])
		}
		if s, ok := outputs[1]["output"].(string); !ok || s != "plain text" {
			t.Fatalf("call_2 output = %#v, want plain string", outputs[1]["output"])
		}
		o3, ok := outputs[2]["output"].([]any)
		if !ok || len(o3) != 1 {
			t.Fatalf("call_3 output = %#v, want 1-part image array", outputs[2]["output"])
		}
	})

	t.Run("chat-completions preserves contiguous tool pairing and emits synthetic user message", func(t *testing.T) {
		var captured struct {
			Messages []map[string]any `json:"messages"`
		}
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, _ := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://api.openai.com/v1", Model: "gpt-4.1", Output: 1024}, "test-api-key")
		withFollowup := append(append([]agent.Message(nil), history...), agent.Message{Role: "assistant", Text: "saw both"})
		if _, err := m.Generate(context.Background(), "sys", withFollowup, nil, nil); err != nil {
			t.Fatal(err)
		}
		// Expected roles: system, user, assistant, tool, tool, tool, user (synthetic), assistant
		wantRoles := []string{"system", "user", "assistant", "tool", "tool", "tool", "user", "assistant"}
		if len(captured.Messages) != len(wantRoles) {
			t.Fatalf("message count = %d, want %d: %#v", len(captured.Messages), len(wantRoles), captured.Messages)
		}
		for i, wantRole := range wantRoles {
			if captured.Messages[i]["role"] != wantRole {
				t.Fatalf("message[%d].role = %v, want %s", i, captured.Messages[i]["role"], wantRole)
			}
		}
		synth, ok := captured.Messages[6]["content"].([]any)
		if !ok || len(synth) != 3 {
			t.Fatalf("synthetic user content = %#v, want text + 2 image_url parts", captured.Messages[6]["content"])
		}
		rawSynth, _ := json.Marshal(synth)
		if !strings.Contains(string(rawSynth), "[Tool returned image attachment(s)]") ||
			!strings.Contains(string(rawSynth), "data:image/png;base64,AAAA") ||
			!strings.Contains(string(rawSynth), "data:image/jpeg;base64,BBBB") {
			t.Fatalf("unexpected synthetic user message: %s", rawSynth)
		}
	})
}
