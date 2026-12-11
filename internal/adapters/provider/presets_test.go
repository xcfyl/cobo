package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestPresetToolRounds(t *testing.T) {
	const chatTool = `{"choices":[{"message":{"tool_calls":[{"id":"call_1","function":{"name":"fixture","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
	const chatToolReasoning = `{"choices":[{"message":{"reasoning_content":"inspect the fixture","tool_calls":[{"id":"call_1","function":{"name":"fixture","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
	const chatText = `{"choices":[{"message":{"content":"done"},"finish_reason":"stop"}]}`
	const anthropicTool = `{"type":"message","content":[{"type":"tool_use","id":"toolu_1","name":"fixture","input":{}}],"stop_reason":"tool_use"}`
	const anthropicText = `{"type":"message","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`
	for _, tc := range []struct {
		name, protocol, url, model, route, authHeader, authValue, toolReply, textReply, resultMarker string
		thinking, reasoning                                                                          string
	}{
		{"deepseek", "chat-completions", "https://api.deepseek.com", "deepseek-flash", "/chat/completions", "Authorization", "Bearer fixture-key", chatToolReasoning, chatText, "tool_call_id", "enabled", "inspect the fixture"},
		{"minimax-cn", "anthropic", "https://api.minimax.cn/anthropic", "MiniMax-M3", "/anthropic/v1/messages", "x-api-key", "fixture-key", anthropicTool, anthropicText, "tool_use_id", "disabled", ""},
		{"minimax-global", "anthropic", "https://api.minimax.io/anthropic", "MiniMax-M3", "/anthropic/v1/messages", "x-api-key", "fixture-key", anthropicTool, anthropicText, "tool_use_id", "disabled", ""},
		{"custom gateway", "chat-completions", "https://gateway.example/v1", "deepseek-flash", "/v1/chat/completions", "Authorization", "Bearer fixture-key", chatTool, chatText, "tool_call_id", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			transport := transportFunc(func(r *http.Request) (*http.Response, error) {
				count++
				if r.URL.Path != tc.route || r.Header.Get(tc.authHeader) != tc.authValue {
					t.Fatalf("unexpected endpoint or authorization on %s", r.URL.Path)
				}
				var request struct {
					Model    string
					Thinking *struct{ Type string }
					Messages json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				if request.Model != tc.model {
					t.Fatalf("wrong model: %s", request.Model)
				}
				if tc.thinking == "" {
					if request.Thinking != nil {
						t.Fatal("provider option leaked into a custom endpoint")
					}
				} else if request.Thinking == nil || request.Thinking.Type != tc.thinking {
					t.Fatalf("expected thinking mode %q, got %+v", tc.thinking, request.Thinking)
				}
				reply := tc.toolReply
				if count == 2 {
					if tc.reasoning != "" && !strings.Contains(string(request.Messages), `"reasoning_content":"`+tc.reasoning+`"`) {
						t.Fatalf("reasoning was not replayed: %s", request.Messages)
					}
					if !strings.Contains(string(request.Messages), tc.resultMarker) || !strings.Contains(string(request.Messages), "fixture-result") {
						t.Fatalf("tool result did not reach the follow-up: %s", request.Messages)
					}
					reply = tc.textReply
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
			})
			factory := Factory{client: &http.Client{Transport: transport}}
			model, err := factory.New(appmodel.Profile{Protocol: tc.protocol, URL: tc.url, Model: tc.model, Output: 4096}, "fixture-key")
			if err != nil {
				t.Fatal(err)
			}
			input := []agent.Message{{Role: "user", Text: "Run the fixture."}}
			tools := []agent.Spec{{Name: "fixture", Schema: json.RawMessage(`{"type":"object"}`)}}
			first, err := model.Generate(context.Background(), "Test the provider", input, tools, nil)
			if err != nil || len(first.Calls) != 1 {
				t.Fatalf("first round: %+v, %v", first, err)
			}
			if first.Reasoning != tc.reasoning {
				t.Fatalf("reasoning: %q", first.Reasoning)
			}
			input = append(input, agent.Message{Role: "assistant", Reasoning: first.Reasoning, Calls: first.Calls},
				agent.Message{Role: "tool", CallID: first.Calls[0].ID, Text: "fixture-result"})
			second, err := model.Generate(context.Background(), "Test the provider", input, tools, nil)
			if err != nil || second.Text != "done" || count != 2 {
				t.Fatalf("second round: %+v, %v", second, err)
			}
		})
	}
}

func TestReasoningStreamAndSignatureReplay(t *testing.T) {
	chat := transportFunc(func(r *http.Request) (*http.Response, error) {
		body := strings.Join([]string{
			`data: {"choices":[{"delta":{"reasoning_content":"思"}}]}`,
			`data: {"choices":[{"delta":{"reasoning_content":"考"}}]}`,
			`data: {"choices":[{"delta":{"content":"答案"},"finish_reason":"stop"}]}`,
			`data: [DONE]`,
		}, "\n\n")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	factory := Factory{client: &http.Client{Transport: chat}}
	model, err := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://gateway.example/v1", Model: "reasoner", Output: 4096}, "")
	if err != nil {
		t.Fatal(err)
	}
	var fragments []agent.Fragment
	reply, err := model.Generate(context.Background(), "Test", nil, nil, func(f agent.Fragment) { fragments = append(fragments, f) })
	if err != nil || reply.Reasoning != "思考" || reply.Text != "答案" {
		t.Fatalf("reply: %+v, %v", reply, err)
	}
	want := []agent.Fragment{{Reasoning: true, Text: "思"}, {Reasoning: true, Text: "考"}, {Text: "答案"}}
	if len(fragments) != len(want) {
		t.Fatalf("fragments: %+v", fragments)
	}
	for i := range want {
		if fragments[i] != want[i] {
			t.Fatalf("fragment %d: %+v", i, fragments[i])
		}
	}

	round := 0
	anthropic := transportFunc(func(r *http.Request) (*http.Response, error) {
		round++
		if round == 2 {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"type":"thinking"`) || !strings.Contains(string(raw), `"signature":"sig-1"`) ||
				!strings.Contains(string(raw), `"thinking":"推理"`) {
				t.Fatalf("thinking block was not replayed: %s", raw)
			}
			body := `{"type":"message","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
		body := strings.Join([]string{
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"推理"}}`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}`,
			`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
			`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"答案"}}`,
			`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}`,
			`data: {"type":"message_stop"}`,
		}, "\n\n")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	factory = Factory{client: &http.Client{Transport: anthropic}}
	model, err = factory.New(appmodel.Profile{Protocol: "anthropic", URL: "https://api.anthropic.com", Model: "claude-test", Output: 4096}, "")
	if err != nil {
		t.Fatal(err)
	}
	first, err := model.Generate(context.Background(), "Test", nil, nil, nil)
	if err != nil || first.Reasoning != "推理" || first.ReasoningSignature != "sig-1" || first.Text != "答案" {
		t.Fatalf("anthropic reply: %+v, %v", first, err)
	}
	_, err = model.Generate(context.Background(), "Test", []agent.Message{
		{Role: "assistant", Text: first.Text, Reasoning: first.Reasoning, ReasoningSignature: first.ReasoningSignature},
		{Role: "user", Text: "continue"},
	}, nil, nil)
	if err != nil || round != 2 {
		t.Fatalf("anthropic replay: %v, rounds %d", err, round)
	}
}

func TestModelErrorClassification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		header     http.Header
		body       string
		wantKind   agent.ErrorKind
		retryAfter time.Duration
	}{
		{"auth", 401, nil, `{"error":{"message":"invalid key"}}`, agent.ErrAuth, 0},
		{"not found", 404, nil, `{"error":{"message":"unknown model"}}`, agent.ErrNotFound, 0},
		{"rate limit", 429, http.Header{"Retry-After": {"3"}}, `{"error":{"message":"too many requests"}}`, agent.ErrRateLimit, 3 * time.Second},
		{"server error", 503, nil, `{"error":{"message":"overloaded"}}`, agent.ErrUnavailable, 0},
		{"context overflow", 400, nil, `{"error":{"message":"maximum context length exceeded"}}`, agent.ErrContextOverflow, 0},
		{"protocol error", 400, nil, `{"error":{"message":"malformed parameter"}}`, agent.ErrProtocol, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			transport := transportFunc(func(r *http.Request) (*http.Response, error) {
				h := tc.header
				if h == nil {
					h = http.Header{}
				}
				return &http.Response{StatusCode: tc.status, Header: h, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			factory := Factory{client: &http.Client{Transport: transport}}
			model, err := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://gateway.example/v1", Model: "m", Output: 1024}, "secret-key")
			if err != nil {
				t.Fatal(err)
			}
			_, err = model.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
			var me *agent.ModelError
			if !errors.As(err, &me) || me.Kind != tc.wantKind || me.Status != tc.status || me.RetryAfter != tc.retryAfter {
				t.Fatalf("got %#v (%v), want kind=%s status=%d retry=%v", me, err, tc.wantKind, tc.status, tc.retryAfter)
			}
		})
	}
}

func TestPromptCachingAndNormalizedUsage(t *testing.T) {
	t.Run("anthropic injects cache breakpoints and normalizes input tokens", func(t *testing.T) {
		var captured map[string]any
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			if err := json.NewDecoder(r.Body).Decode(&captured); err != nil {
				t.Fatal(err)
			}
			body := strings.Join([]string{
				`data: {"type":"message_start","message":{"usage":{"input_tokens":120,"cache_creation_input_tokens":300,"cache_read_input_tokens":1580}}}`,
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"cached answer"}}`,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":45}}`,
				`data: {"type":"message_stop"}`,
			}, "\n\n")
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "anthropic", URL: "https://api.anthropic.com", Model: "claude-test", Output: 1024}, "key")
		if err != nil {
			t.Fatal(err)
		}
		history := []agent.Message{
			{Role: "user", Text: "first"},
			{Role: "assistant", Text: "reply", Reasoning: "thought", ReasoningSignature: "sig-1"},
			{Role: "user", Text: "follow up"},
		}
		specs := []agent.Spec{
			{Name: "t1", Description: "first", Schema: json.RawMessage(`{"type":"object"}`)},
			{Name: "t2", Description: "second", Schema: json.RawMessage(`{"type":"object"}`)},
		}
		reply, err := m.Generate(context.Background(), "system prompt", history, specs, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := agent.Usage{InputTokens: 2000, OutputTokens: 45, CacheReadTokens: 1580, CacheWriteTokens: 300}
		if reply.Usage != want {
			t.Fatalf("anthropic usage = %+v, want %+v", reply.Usage, want)
		}
		rawReq, _ := json.Marshal(captured)
		if strings.Count(string(rawReq), `"cache_control":{"type":"ephemeral"}`) != 3 {
			t.Fatalf("expected 3 cache_control breakpoints (system, last tool, last message), got %s", rawReq)
		}
	})

	t.Run("anthropic retries without cache_control when gateway rejects it", func(t *testing.T) {
		attempts := 0
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			raw, _ := io.ReadAll(r.Body)
			if attempts == 1 {
				if !strings.Contains(string(raw), "cache_control") {
					t.Fatalf("first attempt should include cache_control: %s", raw)
				}
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"cache_control is not supported"}}`))}, nil
			}
			if strings.Contains(string(raw), "cache_control") {
				t.Fatalf("retry should strip cache_control: %s", raw)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "anthropic", URL: "https://gateway.example", Model: "claude-compat", Output: 1024}, "key")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
		if err != nil || attempts != 2 || reply.Text != "ok" || reply.Usage.InputTokens != 10 {
			t.Fatalf("fallback reply=%+v attempts=%d err=%v", reply, attempts, err)
		}
	})

	t.Run("chat completions sends include_usage, parses cached/reasoning tokens, and falls back on 400", func(t *testing.T) {
		attempts := 0
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			raw, _ := io.ReadAll(r.Body)
			if attempts == 1 {
				if !strings.Contains(string(raw), `"include_usage":true`) {
					t.Fatalf("expected stream_options.include_usage: %s", raw)
				}
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unknown parameter: stream_options"}}`))}, nil
			}
			if strings.Contains(string(raw), "stream_options") {
				t.Fatalf("retry should omit stream_options: %s", raw)
			}
			body := strings.Join([]string{
				`data: {"choices":[{"delta":{"content":"hello"},"finish_reason":"stop"}]}`,
				`data: {"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":200,"prompt_tokens_details":{"cached_tokens":800},"completion_tokens_details":{"reasoning_tokens":120}}}`,
				`data: [DONE]`,
			}, "\n\n")
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "chat-completions", URL: "https://gateway.example/v1", Model: "gpt", Output: 1024}, "key")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := m.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
		if err != nil || attempts != 2 {
			t.Fatalf("chat fallback: reply=%+v attempts=%d err=%v", reply, attempts, err)
		}
		want := agent.Usage{InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 800, ReasoningTokens: 120}
		if reply.Usage != want {
			t.Fatalf("chat usage = %+v, want %+v", reply.Usage, want)
		}
	})
}

func TestMultimodalImageEncodingAcrossThreeProtocols(t *testing.T) {
	att := agent.Attachment{Kind: "image", Path: "screen.png", MimeType: "image/png", Data: "iVBORw0KGgo="}
	history := []agent.Message{{Role: "user", Text: "diagnose this UI", Attachments: []agent.Attachment{att}}}

	cases := []struct {
		name     string
		protocol string
		url      string
		want     []string
		reply    string
	}{
		{
			name:     "anthropic",
			protocol: "anthropic",
			url:      "https://api.anthropic.com",
			want:     []string{`"type":"image"`, `"media_type":"image/png"`, `"data":"iVBORw0KGgo="`},
			reply:    `{"type":"message","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`,
		},
		{
			name:     "chat-completions",
			protocol: "chat-completions",
			url:      "https://api.openai.com/v1",
			want:     []string{`"type":"image_url"`, `"url":"data:image/png;base64,iVBORw0KGgo="`},
			reply:    `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`,
		},
		{
			name:     "responses",
			protocol: "responses",
			url:      "https://api.openai.com/v1",
			want:     []string{`"type":"input_image"`, `"image_url":"data:image/png;base64,iVBORw0KGgo="`},
			reply:    `{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotBody string
			transport := transportFunc(func(r *http.Request) (*http.Response, error) {
				raw, _ := io.ReadAll(r.Body)
				gotBody = string(raw)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(tc.reply)),
				}, nil
			})
			factory := Factory{client: &http.Client{Transport: transport}}
			m, err := factory.New(appmodel.Profile{Protocol: tc.protocol, URL: tc.url, Model: "vision-1", Output: 1024}, "key")
			if err != nil {
				t.Fatal(err)
			}
			reply, err := m.Generate(context.Background(), "sys", history, nil, nil)
			if err != nil || reply.Text != "ok" {
				t.Fatalf("reply=%+v err=%v", reply, err)
			}
			for _, needle := range tc.want {
				if !strings.Contains(gotBody, needle) {
					t.Fatalf("%s request missing %s:\n%s", tc.name, needle, gotBody)
				}
			}
		})
	}
}
