package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/localtool"
	"github.com/xcfyl/cobo/internal/adapters/provider"
	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/httpapi"
)

func doJSON(t *testing.T, baseURL, method, route string, input any) (int, []byte) {
	t.Helper()
	var body io.Reader
	if input != nil {
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, baseURL+"/v1"+route, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

// TestM1ThreeProtocolsCachingParallelReadsInstructionsAndManualCompact verifies
// the M1 acceptance criteria end-to-end:
// - AGENTS.md auto-discovery reaches all providers
// - Seamless switching across chat-completions, responses, and anthropic in one session
// - Prompt caching breakpoints and normalized RunUsage / run.usage events
// - Parallel ReadOnly tool calls in one reply preserving deterministic order
// - POST /v1/sessions/{session}/compact validation, conflict checks, and summary replay
func TestM1ThreeProtocolsCachingParallelReadsInstructionsAndManualCompact(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "AGENTS.md"), []byte("Global rule: stay concise."), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("Project rule: verify all four files."), 0644); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 4; i++ {
		name := fmt.Sprintf("f%d.txt", i)
		if err := os.WriteFile(filepath.Join(ws, name), []byte(fmt.Sprintf("content-%d\n", i)), 0644); err != nil {
			t.Fatal(err)
		}
	}

	var chatCalls, respCalls, anthCalls atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		switch r.URL.Path {
		case "/v1/chat/completions":
			if !strings.Contains(body, "Global rule: stay concise.") || !strings.Contains(body, "Project rule: verify all four files.") {
				t.Errorf("chat request missing discovered AGENTS.md: %s", body)
			}
			if chatCalls.Add(1) == 1 {
				// Return 4 ReadOnly read_file calls in a single turn to exercise parallel ReadOnly batching.
				for i := 1; i <= 4; i++ {
					fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":%d,\"id\":\"c%d\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"f%d.txt\\\"}\"}}]}}]}\n\n", i-1, i, i)
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
				fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":2000,\"completion_tokens\":80,\"prompt_tokens_details\":{\"cached_tokens\":1000}}}\n\ndata: [DONE]\n\n")
				return
			}
			// Verify all 4 results arrived in strict order f1 -> f2 -> f3 -> f4.
			p1 := strings.Index(body, "content-1")
			p2 := strings.Index(body, "content-2")
			p3 := strings.Index(body, "content-3")
			p4 := strings.Index(body, "content-4")
			if !(p1 > 0 && p1 < p2 && p2 < p3 && p3 < p4) {
				t.Errorf("parallel ReadOnly results out of order: %d,%d,%d,%d", p1, p2, p3, p4)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Read all 4 files via chat.\"},\"finish_reason\":\"stop\"}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":3000,\"completion_tokens\":60,\"prompt_tokens_details\":{\"cached_tokens\":2100}}}\n\ndata: [DONE]\n\n")

		case "/v1/responses":
			if !strings.Contains(body, "Read all 4 files via chat.") {
				t.Errorf("responses request missing prior chat history: %s", body)
			}
			switch respCalls.Add(1) {
			case 1:
				fmt.Fprint(w,
					"data: {\"type\":\"response.reasoning_summary_text.delta\",\"output_index\":0,\"delta\":\"checking via responses\"}\n\n",
					"data: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"checking via responses\"}],\"encrypted_content\":\"enc_resp_1\"}}\n\n",
					"data: {\"type\":\"response.output_item.added\",\"output_index\":1,\"item\":{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"rc_1\",\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"f1.txt\\\"}\"}}\n\n",
					"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":3500,\"input_tokens_details\":{\"cached_tokens\":2800},\"output_tokens\":90,\"output_tokens_details\":{\"reasoning_tokens\":40}}}}\n\n",
				)
			default:
				if !strings.Contains(body, `"encrypted_content":"enc_resp_1"`) || !strings.Contains(body, `"type":"function_call_output"`) {
					t.Errorf("responses turn 2 missing replayed reasoning/output: %s", body)
				}
				fmt.Fprint(w,
					"data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"Verified f1 via responses.\"}\n\n",
					"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":4000,\"input_tokens_details\":{\"cached_tokens\":3400},\"output_tokens\":50}}}\n\n",
				)
			}

		case "/v1/messages":
			if strings.Contains(body, "Summarize prior work faithfully") {
				fmt.Fprint(w,
					"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":500}}}\n\n",
					"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Compacted summary: read f1-f4 via chat and verified f1 via responses.\"}}\n\n",
					"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":40}}\n\n",
					"data: {\"type\":\"message_stop\"}\n\n",
				)
				return
			}
			if !strings.Contains(body, `"cache_control":{"type":"ephemeral"}`) {
				t.Errorf("anthropic request missing prompt cache breakpoints: %s", body)
			}
			n := anthCalls.Add(1)
			if n == 1 && !strings.Contains(body, "Compacted summary: read f1-f4") {
				t.Errorf("anthropic request after manual compact missing summary: %s", body)
			}
			fmt.Fprint(w,
				"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":200,\"cache_creation_input_tokens\":400,\"cache_read_input_tokens\":4400}}}\n\n",
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Continued cleanly on Anthropic.\"}}\n\n",
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":70}}\n\n",
				"data: {\"type\":\"message_stop\"}\n\n",
			)

		default:
			http.NotFound(w, r)
		}
	}))
	defer cloud.Close()

	store, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := app.New(store, provider.New(), secrets{}, localtool.Factory{HomeDir: home})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.Worker(ctx) }()
	defer func() { cancel(); <-done }()
	api := httptest.NewServer(httpapi.New(svc, "test-token"))
	defer api.Close()

	var pChat, pResp, pAnth app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "Chat", Protocol: "chat-completions", URL: cloud.URL + "/v1", Model: "chat-1", Context: 32768, Output: 1024,
	}}, &pChat)
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "Responses", Protocol: "responses", URL: cloud.URL + "/v1", Model: "gpt-5", Context: 65536, Output: 2048,
	}}, &pResp)
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "Anthropic", Protocol: "anthropic", URL: cloud.URL, Model: "claude-4", Context: 100000, Output: 4096,
	}}, &pAnth)

	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": pChat.ID}, &sess)
	base := "/sessions/" + sess.ID

	// Manual compact on an empty session returns 400.
	if status, body := doJSON(t, api.URL, "POST", base+"/compact", nil); status != http.StatusBadRequest {
		t.Fatalf("empty compact = %d %s, want 400", status, body)
	}

	// Run 1: chat-completions with 4 parallel read_file calls.
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "m1-1", "input": "read all four files"}, nil)
	snap := wait(t, api.URL, base)
	if len(snap.Runs) != 1 || snap.Runs[0].Usage == nil ||
		snap.Runs[0].Usage.InputTokens != 5000 || snap.Runs[0].Usage.LastInputTokens != 3000 ||
		snap.Runs[0].Usage.LastCacheReadTokens != 2100 || snap.Runs[0].Usage.ContextWindow != 32768 {
		t.Fatalf("unexpected run 1 usage: %+v", snap.Runs)
	}
	if len(snap.Tools) != 4 {
		t.Fatalf("expected 4 tools in run 1, got %d", len(snap.Tools))
	}

	// Run 2: switch to OpenAI Responses API in the same session.
	call(t, api.URL, "PUT", base+"/model", map[string]string{"profileId": pResp.ID}, nil)
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "m1-2", "input": "verify f1"}, nil)
	snap = wait(t, api.URL, base)
	if len(snap.Runs) != 2 || snap.Runs[1].Usage == nil ||
		snap.Runs[1].Usage.ReasoningTokens != 40 || snap.Runs[1].Usage.LastCacheReadTokens != 3400 ||
		snap.Messages[len(snap.Messages)-1].Text != "Verified f1 via responses." {
		t.Fatalf("unexpected run 2 state: runs=%+v last=%+v", snap.Runs, snap.Messages[len(snap.Messages)-1])
	}

	// Switch to Anthropic and trigger manual /compact via HTTP API.
	call(t, api.URL, "PUT", base+"/model", map[string]string{"profileId": pAnth.ID}, nil)
	status, rawCompact := doJSON(t, api.URL, "POST", base+"/compact", nil)
	if status != http.StatusOK {
		t.Fatalf("manual compact failed: %d %s", status, rawCompact)
	}
	var compacted app.Compaction
	if err := json.Unmarshal(rawCompact, &compacted); err != nil {
		t.Fatal(err)
	}
	if compacted.RunID != snap.Runs[1].ID || compacted.Stats == nil || compacted.Stats.Reason != "manual" || compacted.Through <= 0 {
		t.Fatalf("unexpected compaction result: %+v", compacted)
	}
	// Repeating manual compact immediately with no new messages returns 400.
	if status, body := doJSON(t, api.URL, "POST", base+"/compact", nil); status != http.StatusBadRequest {
		t.Fatalf("repeat compact = %d %s, want 400", status, body)
	}

	// Run 3: continue on Anthropic after manual compaction and check normalized total input tokens (200 + 400 + 4400 = 5000).
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "m1-3", "input": "summarize status"}, nil)
	snap = wait(t, api.URL, base)
	if len(snap.Runs) != 3 || snap.Runs[2].Usage == nil ||
		snap.Runs[2].Usage.InputTokens != 5000 || snap.Runs[2].Usage.CacheReadTokens != 4400 ||
		snap.Runs[2].Usage.CacheWriteTokens != 400 || snap.Runs[2].Usage.ContextWindow != 100000 {
		t.Fatalf("unexpected run 3 anthropic usage: %+v", snap.Runs[2].Usage)
	}
	if len(snap.Compactions) != 1 || snap.Compactions[0].Stats == nil || snap.Compactions[0].Stats.Reason != "manual" {
		t.Fatalf("unexpected compactions in snapshot: %+v", snap.Compactions)
	}
}

func TestManualCompactRejectsActiveRun(t *testing.T) {
	ws := t.TempDir()
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		streamCall(w, "edit_file", `{"path":"a.txt","old":"","new":"hi","create":true}`)
	}))
	defer cloud.Close()

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()
	call(t, api.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"policy.requireApproval": []string{"edit_file"}},
	}, nil)
	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &sess)
	base := "/sessions/" + sess.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-wait", "input": "create a.txt"}, nil)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var snap app.Snapshot
		call(t, api.URL, "GET", base, nil, &snap)
		if len(snap.Runs) == 1 && snap.Runs[0].State == "waiting" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if status, body := doJSON(t, api.URL, "POST", base+"/compact", nil); status != http.StatusConflict {
		t.Fatalf("compact during active run = %d %s, want 409", status, body)
	}
}
