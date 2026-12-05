package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func TestPresetToolRounds(t *testing.T) {
	const chatTool = `{"choices":[{"message":{"tool_calls":[{"id":"call_1","function":{"name":"fixture","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`
	const chatText = `{"choices":[{"message":{"content":"done"},"finish_reason":"stop"}]}`
	const anthropicTool = `{"type":"message","content":[{"type":"tool_use","id":"toolu_1","name":"fixture","input":{}}],"stop_reason":"tool_use"}`
	const anthropicText = `{"type":"message","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`
	for _, tc := range []struct {
		name, protocol, url, model, route, authHeader, authValue, toolReply, textReply, resultMarker string
		disableThinking                                                                              bool
	}{
		{"deepseek", "chat-completions", "https://api.deepseek.com", "deepseek-flash", "/chat/completions", "Authorization", "Bearer fixture-key", chatTool, chatText, "tool_call_id", true},
		{"minimax-cn", "anthropic", "https://api.minimax.cn/anthropic", "MiniMax-M3", "/anthropic/v1/messages", "x-api-key", "fixture-key", anthropicTool, anthropicText, "tool_use_id", true},
		{"minimax-global", "anthropic", "https://api.minimax.io/anthropic", "MiniMax-M3", "/anthropic/v1/messages", "x-api-key", "fixture-key", anthropicTool, anthropicText, "tool_use_id", true},
		{"custom gateway", "chat-completions", "https://gateway.example/v1", "deepseek-flash", "/v1/chat/completions", "Authorization", "Bearer fixture-key", chatTool, chatText, "tool_call_id", false},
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
				switch {
				case tc.disableThinking && (request.Thinking == nil || request.Thinking.Type != "disabled"):
					t.Fatal("provider tool requests should use non-thinking mode")
				case !tc.disableThinking && request.Thinking != nil:
					t.Fatal("provider option leaked into a custom endpoint")
				}
				reply := tc.toolReply
				if count == 2 {
					if !strings.Contains(string(request.Messages), tc.resultMarker) || !strings.Contains(string(request.Messages), "fixture-result") {
						t.Fatalf("tool result did not reach the follow-up: %s", request.Messages)
					}
					reply = tc.textReply
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
			})
			factory := Factory{client: &http.Client{Transport: transport}}
			model, err := factory.New(app.Profile{Protocol: tc.protocol, URL: tc.url, Model: tc.model, Output: 4096}, "fixture-key")
			if err != nil {
				t.Fatal(err)
			}
			input := []agent.Message{{Role: "user", Text: "Run the fixture."}}
			tools := []agent.Spec{{Name: "fixture", Schema: json.RawMessage(`{"type":"object"}`)}}
			first, err := model.Generate(context.Background(), "Test the provider", input, tools, nil)
			if err != nil || len(first.Calls) != 1 {
				t.Fatalf("first round: %+v, %v", first, err)
			}
			input = append(input, agent.Message{Role: "assistant", Calls: first.Calls},
				agent.Message{Role: "tool", CallID: first.Calls[0].ID, Text: "fixture-result"})
			second, err := model.Generate(context.Background(), "Test the provider", input, tools, nil)
			if err != nil || second.Text != "done" || count != 2 {
				t.Fatalf("second round: %+v, %v", second, err)
			}
		})
	}
}
