package httpapi_test

import (
	"bufio"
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
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/httpapi"
)

type secrets map[string]string

func (k secrets) Get(id string) (string, error) { return k[id], nil }
func (k secrets) Set(id, value string) error    { k[id] = value; return nil }

func TestCodingAcrossProviders(t *testing.T) {
	workspace := t.TempDir()
	file := filepath.Join(workspace, "status.txt")
	if err := os.WriteFile(file, []byte("broken\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "check.sh"), []byte("#!/bin/sh\ngrep -qx ready status.txt\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var turns atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"test-coder"}]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Path == "/v1/messages" {
			if r.Header.Get("x-api-key") != "alpha-key" || !bytes.Contains(raw, []byte(`"tool_result"`)) ||
				!bytes.Contains(raw, []byte(`fix the status and run the test`)) {
				t.Error("Anthropic request did not carry credential or portable history")
			}
			fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Switched successfully.\"}}\n\n",
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n",
				"data: {\"type\":\"message_stop\"}\n\n")
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		switch next := turns.Add(1); next {
		case 1:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"inspect status\"}}]}\n\n")
			streamCall(w, "read_file", `{"path":"status.txt"}`)
		case 2:
			if !strings.Contains(string(raw), "broken") {
				t.Error("file result missing")
			}
			if !strings.Contains(string(raw), `"reasoning_content":"inspect status"`) {
				t.Error("reasoning was not replayed into the tool round")
			}
			streamCall(w, "edit_file", `{"path":"status.txt","old":"broken","new":"ready"}`)
		case 3:
			streamCall(w, "shell", `{"command":"sh check.sh"}`)
		case 4:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"The test passed.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Error("unexpected Chat Completions turn")
		}
	}))
	defer cloud.Close()

	storage, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	service := app.New(storage, provider.New(), secrets{}, localtool.Factory{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); service.Worker(ctx) }()
	defer func() { cancel(); <-done }()
	api := httptest.NewServer(httpapi.New(service, "test-token"))
	defer api.Close()

	var first, second app.Profile
	profile := app.Profile{Name: "Custom gateway", Protocol: "chat-completions", URL: cloud.URL + "/v1", Model: "test-coder"}
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": profile}, &first)
	call(t, api.URL, "PUT", "/providers/default", map[string]string{"profileId": first.ID}, nil)
	profile.Name, profile.Protocol, profile.URL = "Second", "anthropic", cloud.URL
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": profile, "key": "alpha-key"}, &second)

	var session app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": workspace}, &session)
	base := "/sessions/" + session.ID
	var run, duplicate app.Run
	submit := map[string]string{"submissionId": "submit-1", "input": "fix the status and run the test"}
	call(t, api.URL, "POST", base+"/runs", submit, &run)
	call(t, api.URL, "POST", base+"/runs", submit, &duplicate)
	if duplicate.ID != run.ID {
		t.Fatal("repeated submission created another run")
	}

	req, _ := http.NewRequest("GET", api.URL+"/v1"+base+"/events", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := (&http.Client{Timeout: time.Second * 5}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(res.Body)
	sawEvent := false
	for scanner.Scan() {
		if strings.HasPrefix(scanner.Text(), "id: ") {
			sawEvent = true
			break
		}
	}
	res.Body.Close() // Detaching a client must leave the run active.
	if !sawEvent {
		t.Fatal("no replayable event from the SSE endpoint")
	}

	snap := wait(t, api.URL, base)
	if len(snap.Tools) != 3 || snap.Messages[len(snap.Messages)-1].Text != "The test passed." {
		t.Fatalf("unexpected coding run: %+v", snap)
	}
	sawReasoning := false
	for _, message := range snap.Messages {
		sawReasoning = sawReasoning || message.Reasoning == "inspect status"
	}
	if !sawReasoning {
		t.Fatal("reasoning was not stored in the session history")
	}
	for _, record := range snap.Tools {
		if record.State != "completed" {
			t.Fatalf("tool %s: %s", record.Name, record.State)
		}
		if record.Name == "shell" && (record.Execution == nil || record.Execution.ExitCode == nil || *record.Execution.ExitCode != 0) {
			t.Fatalf("missing successful process exit: %+v", record)
		}
	}
	body, err := os.ReadFile(file)
	if err != nil || string(body) != "ready\n" {
		t.Fatalf("workspace did not change: %q %v", body, err)
	}
	call(t, api.URL, "PUT", base+"/model", map[string]string{"profileId": second.ID}, nil)
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "submit-2", "input": "what changed?"}, nil)
	snap = wait(t, api.URL, base)
	if len(snap.Runs) != 2 || snap.Runs[1].Provider != "Second" || snap.Messages[len(snap.Messages)-1].Text != "Switched successfully." {
		t.Fatalf("switch did not resume the same session: %+v", snap)
	}
}

func TestRestartMarksAnUnconfirmedTool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.sqlite")
	store, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	missingWorkspace := filepath.Join(t.TempDir(), "removed")
	if err := store.Create(app.Session{ID: "session", Workspace: missingWorkspace}); err != nil {
		t.Fatal(err)
	}
	r, err := store.Submit("session", "one", "edit a file", nil, app.Profile{Name: "model"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(nil); err != nil {
		t.Fatal(err)
	}
	c := agent.Call{ID: "pending", Name: "edit_file", Args: json.RawMessage(`{"path":"status.txt"}`)}
	if _, err := store.Reply(r, agent.Message{Role: "assistant", Calls: []agent.Call{c}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Begin(r, c); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(); err != nil {
		t.Fatal(err)
	}
	snap, err := store.Snapshot("session")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Messages) != 2 || len(snap.Tools) != 1 || snap.Tools[0].State != "unknown" || snap.Runs[0].State != "interrupted" {
		t.Fatalf("incorrect recovery when workspace is missing: %+v", snap)
	}
}

func streamCall(w io.Writer, name, args string) {
	halves := []string{args[:len(args)/2], args[len(args)/2:]}
	for i, part := range halves {
		f := map[string]any{"arguments": part}
		tool := map[string]any{"index": 0, "function": f}
		if i == 0 {
			tool["id"] = "wire-call"
			f["name"] = name
		}
		end := ""
		if i == 1 {
			end = "tool_calls"
		}
		choice := map[string]any{"delta": map[string]any{"tool_calls": []any{tool}}, "finish_reason": end}
		raw, _ := json.Marshal(map[string]any{"choices": []any{choice}})
		fmt.Fprintf(w, "data: %s\n\n", raw)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}
func call(t *testing.T, base, method, route string, input, out any) {
	t.Helper()
	var body io.Reader
	if input != nil {
		raw, _ := json.Marshal(input)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, base+"/v1"+route, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: time.Second * 5}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("%s %s: %d %s", method, route, res.StatusCode, raw)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}
func wait(t *testing.T, base, route string) app.Snapshot {
	t.Helper()
	until := time.Now().Add(8 * time.Second)
	for time.Now().Before(until) {
		var s app.Snapshot
		call(t, base, "GET", route, nil, &s)
		r := s.Runs[len(s.Runs)-1]
		switch r.State {
		case "completed":
			return s
		case "failed", "interrupted", "cancelled":
			t.Fatalf("run %s: %s", r.State, r.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timeout waiting for run")
	return app.Snapshot{}
}
