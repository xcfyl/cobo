package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	appmodel "github.com/xcfyl/cobo/internal/app/model"
)

func TestResponsesStreamingReasoningToolsAndReplay(t *testing.T) {
	round := 0
	transport := transportFunc(func(r *http.Request) (*http.Response, error) {
		round++
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer resp-key" {
			t.Fatalf("unexpected request: path=%s auth=%s", r.URL.Path, r.Header.Get("Authorization"))
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if round == 1 {
			if !strings.Contains(string(raw), `"instructions":"system prompt"`) ||
				!strings.Contains(string(raw), `"max_output_tokens":4096`) ||
				!strings.Contains(string(raw), `"type":"function"`) {
				t.Fatalf("unexpected round 1 request: %s", raw)
			}
			sse := strings.Join([]string{
				`event: response.output_item.added` + "\n" + `data: {"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`,
				`event: response.reasoning_summary_text.delta` + "\n" + `data: {"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"plan "}`,
				`event: response.reasoning_summary_text.delta` + "\n" + `data: {"type":"response.reasoning_summary_text.delta","output_index":0,"delta":"first"}`,
				`event: response.output_item.done` + "\n" + `data: {"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[{"type":"summary_text","text":"plan first"}],"encrypted_content":"enc_blob_1"}}`,
				`event: response.output_item.added` + "\n" + `data: {"type":"response.output_item.added","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_abc","name":"read_file","arguments":""}}`,
				`event: response.function_call_arguments.delta` + "\n" + `data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":"{\"path\":"}`,
				`event: response.function_call_arguments.delta` + "\n" + `data: {"type":"response.function_call_arguments.delta","output_index":1,"item_id":"fc_1","delta":"\"main.go\"}"}`,
				`event: response.output_item.done` + "\n" + `data: {"type":"response.output_item.done","output_index":1,"item":{"id":"fc_1","type":"function_call","call_id":"call_abc","name":"read_file","arguments":"{\"path\":\"main.go\"}"}}`,
				`event: response.completed` + "\n" + `data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1200,"input_tokens_details":{"cached_tokens":900},"output_tokens":180,"output_tokens_details":{"reasoning_tokens":70}}}}`,
			}, "\n\n")
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		}

		// Round 2: verify encrypted reasoning, function_call, and function_call_output were replayed cleanly.
		body := string(raw)
		if !strings.Contains(body, `"type":"reasoning"`) || !strings.Contains(body, `"encrypted_content":"enc_blob_1"`) ||
			!strings.Contains(body, `"type":"function_call"`) || !strings.Contains(body, `"call_id":"call_abc"`) ||
			!strings.Contains(body, `"type":"function_call_output"`) || !strings.Contains(body, `"output":"package main"`) {
			t.Fatalf("round 2 missing replayed items: %s", body)
		}
		sse := strings.Join([]string{
			`data: {"type":"response.output_text.delta","output_index":0,"delta":"All "}`,
			`data: {"type":"response.output_text.delta","output_index":0,"delta":"checked."}`,
			`data: {"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":1400,"input_tokens_details":{"cached_tokens":1100},"output_tokens":40}}}`,
		}, "\n\n")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
	})

	factory := Factory{client: &http.Client{Transport: transport}}
	m, err := factory.New(appmodel.Profile{Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Output: 4096}, "resp-key")
	if err != nil {
		t.Fatal(err)
	}
	specs := []agent.Spec{{Name: "read_file", Description: "Read a file", Schema: json.RawMessage(`{"type":"object"}`)}}
	var fragments []agent.Fragment
	first, err := m.Generate(context.Background(), "system prompt", []agent.Message{{Role: "user", Text: "check main.go"}}, specs, func(f agent.Fragment) {
		fragments = append(fragments, f)
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Reasoning != "plan first" || first.ReasoningEncrypted != "enc_blob_1" || len(first.Calls) != 1 ||
		first.Calls[0].ID != "call_abc" || first.Calls[0].Name != "read_file" || string(first.Calls[0].Args) != `{"path":"main.go"}` {
		t.Fatalf("unexpected first reply: %+v", first)
	}
	wantUsage := agent.Usage{InputTokens: 1200, OutputTokens: 180, CacheReadTokens: 900, ReasoningTokens: 70}
	if first.Usage != wantUsage {
		t.Fatalf("usage = %+v, want %+v", first.Usage, wantUsage)
	}
	if len(fragments) != 2 || !fragments[0].Reasoning || fragments[0].Text != "plan " || fragments[1].Text != "first" {
		t.Fatalf("unexpected fragments: %+v", fragments)
	}

	history := []agent.Message{
		{Role: "user", Text: "check main.go"},
		{Role: "assistant", Reasoning: first.Reasoning, ReasoningEncrypted: first.ReasoningEncrypted, Calls: first.Calls},
		{Role: "tool", CallID: "call_abc", Text: "package main"},
	}
	var textFrags []agent.Fragment
	second, err := m.Generate(context.Background(), "system prompt", history, specs, func(f agent.Fragment) {
		textFrags = append(textFrags, f)
	})
	if err != nil || second.Text != "All checked." || second.Usage.CacheReadTokens != 1100 || len(textFrags) != 2 {
		t.Fatalf("unexpected second reply: %+v frags=%+v err=%v", second, textFrags, err)
	}
}

func TestResponsesNonStreamingIncompleteFallbackAndErrors(t *testing.T) {
	t.Run("non-streaming incomplete max_output_tokens sets Truncated and strips unsupported include", func(t *testing.T) {
		attempts := 0
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			attempts++
			raw, _ := io.ReadAll(r.Body)
			if attempts == 1 {
				if !strings.Contains(string(raw), "reasoning.encrypted_content") {
					t.Fatalf("expected include on first try: %s", raw)
				}
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"unsupported parameter: include"}}`))}, nil
			}
			if strings.Contains(string(raw), `"include"`) {
				t.Fatalf("retry should strip include: %s", raw)
			}
			body := `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"partial"}]}],"usage":{"input_tokens":500,"output_tokens":100}}`
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "responses", URL: "https://gateway.example/v1", Model: "o3", Output: 100}, "k")
		if err != nil {
			t.Fatal(err)
		}
		reply, err := m.Generate(context.Background(), "", []agent.Message{{Role: "user", Text: "write"}}, nil, nil)
		if err != nil || attempts != 2 || !reply.Truncated || reply.Text != "partial" || reply.Usage.InputTokens != 500 {
			t.Fatalf("reply=%+v attempts=%d err=%v", reply, attempts, err)
		}
	})

	t.Run("response.failed classifies context overflow", func(t *testing.T) {
		transport := transportFunc(func(r *http.Request) (*http.Response, error) {
			sse := `data: {"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded","message":"input exceeds context window"}}}` + "\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}, nil
		})
		factory := Factory{client: &http.Client{Transport: transport}}
		m, err := factory.New(appmodel.Profile{Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Output: 1024}, "k")
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.Generate(context.Background(), "", []agent.Message{{Role: "user", Text: "big"}}, nil, nil)
		var me *agent.ModelError
		if !errors.As(err, &me) || me.Kind != agent.ErrContextOverflow {
			t.Fatalf("got %#v (%v), want ErrContextOverflow", me, err)
		}
	})
}
