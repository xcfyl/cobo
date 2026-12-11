package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

func boolPtr(v bool) *bool { return &v }

func TestProtocolRegistryAndCodecIsolation(t *testing.T) {
	supported := SupportedProtocols()
	for _, want := range []string{"anthropic", "chat-completions", "responses"} {
		if !slices.Contains(supported, want) {
			t.Fatalf("expected protocol %q in SupportedProtocols(), got %v", want, supported)
		}
	}

	f := New()

	// Anthropic (Claude) and OpenAI Responses must NOT be wrapped with DSML codec middleware.
	claude, err := f.New(appmodel.Profile{
		Protocol: "anthropic",
		URL:      "https://api.anthropic.com",
		Model:    "claude-sonnet-4-5",
		Output:   4096,
	}, "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, wrapped := claude.(*dsmlCodecModel); wrapped {
		t.Fatal("anthropic model must not be wrapped with DSML codec middleware")
	}

	openai, err := f.New(appmodel.Profile{
		Protocol: "responses",
		URL:      "https://api.openai.com/v1",
		Model:    "gpt-5",
		Output:   4096,
	}, "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, wrapped := openai.(*dsmlCodecModel); wrapped {
		t.Fatal("responses model must not be wrapped with DSML codec middleware")
	}

	// DeepSeek preset automatically attaches DSML codec middleware.
	ds, err := f.New(appmodel.Profile{
		Protocol: "chat-completions",
		URL:      "https://api.deepseek.com/v1",
		Model:    "deepseek-chat",
		Output:   4096,
	}, "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, wrapped := ds.(*dsmlCodecModel); !wrapped {
		t.Fatal("deepseek preset should attach DSML codec middleware")
	}

	// Explicit compat.toolCallCodec="none" disables DSML codec even for DeepSeek.
	dsOff, err := f.New(appmodel.Profile{
		Protocol: "chat-completions",
		URL:      "https://api.deepseek.com/v1",
		Model:    "deepseek-chat",
		Output:   4096,
		Compat:   &appmodel.ProviderCompat{ToolCallCodec: "none"},
	}, "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, wrapped := dsOff.(*dsmlCodecModel); wrapped {
		t.Fatal("compat.toolCallCodec=none must disable DSML middleware")
	}
}

func TestDeclarativeCompatOverridesAndFallbackCache(t *testing.T) {
	var seenReq map[string]any
	var seenHeader string
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		seenHeader = r.Header.Get("X-Custom-Tenant")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		seenReq = body

		// Reject stream_options on the very first attempt so the fallback cache learns it.
		if body["stream_options"] != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"unknown parameter: stream_options"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"content":"ok-%d"},"finish_reason":"stop"}]}`, n)
	}))
	defer srv.Close()

	f := New()
	profile := appmodel.Profile{
		Protocol: "chat-completions",
		URL:      srv.URL,
		Model:    "custom-model",
		Output:   2048,
		Compat: &appmodel.ProviderCompat{
			MaxTokensField: "max_completion_tokens",
			SystemRole:     "developer",
			ExtraHeaders:   map[string]string{"X-Custom-Tenant": "acme"},
		},
	}

	// Turn 1: sends stream_options, gets 400, retries without stream_options -> 2 HTTP hits.
	m1, err := f.New(profile, "secret")
	if err != nil {
		t.Fatal(err)
	}
	r1, err := m1.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "hi"}}, nil, nil)
	if err != nil || r1.Text != "ok-2" {
		t.Fatalf("turn 1: reply=%+v err=%v", r1, err)
	}
	if seenHeader != "acme" {
		t.Fatalf("expected X-Custom-Tenant=acme, got %q", seenHeader)
	}
	if seenReq["max_completion_tokens"] != float64(2048) || seenReq["max_tokens"] != nil {
		t.Fatalf("expected max_completion_tokens=2048, got %+v", seenReq)
	}
	msgs, _ := seenReq["messages"].([]any)
	firstMsg, _ := msgs[0].(map[string]any)
	if firstMsg["role"] != "developer" {
		t.Fatalf("expected developer system role, got %+v", firstMsg)
	}

	// Turn 2: learned cache remembers stream_options rejection -> succeeds in 1 HTTP hit (total 3)!
	m2, err := f.New(profile, "secret")
	if err != nil {
		t.Fatal(err)
	}
	r2, err := m2.Generate(context.Background(), "sys", []agent.Message{{Role: "user", Text: "again"}}, nil, nil)
	if err != nil || r2.Text != "ok-3" {
		t.Fatalf("turn 2: reply=%+v err=%v", r2, err)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected learned compat cache to avoid second 400 (total hits=3), got %d", hits.Load())
	}
}

func TestChatStreamToolCallIndexCollisionAndMissingIndex(t *testing.T) {
	// Gateway repeats index:0 for two distinct tool call IDs AND omits index on a third call.
	sse := strings.Join([]string{
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"read_file","arguments":"{\"path\":"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_b","function":{"name":"read_file","arguments":"{\"path\":\"b.go\"}"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"id":"call_c","function":{"name":"glob","arguments":"{\"pattern\":"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"function":{"arguments":"\"*.go\"}"}}]}}]}`,
		`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: [DONE]`,
	}, "\n\n") + "\n\n"

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sse)),
	}
	reply, err := decodeChatReply(resp, nil)
	if err != nil {
		t.Fatalf("decodeChatReply error: %v", err)
	}
	if len(reply.Calls) != 3 {
		t.Fatalf("expected 3 separate calls, got %d: %+v", len(reply.Calls), reply.Calls)
	}
	want := []struct {
		id, name, args string
	}{
		{"call_a", "read_file", `{"path":"a.go"}`},
		{"call_b", "read_file", `{"path":"b.go"}`},
		{"call_c", "glob", `{"pattern":"*.go"}`},
	}
	for i, w := range want {
		got := reply.Calls[i]
		if got.ID != w.id || got.Name != w.name || string(got.Args) != w.args {
			t.Fatalf("call[%d]: got (%q, %q, %s), want (%q, %q, %s)", i, got.ID, got.Name, string(got.Args), w.id, w.name, w.args)
		}
	}
}
