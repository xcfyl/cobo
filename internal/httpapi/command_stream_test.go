package httpapi_test

import (
	"bufio"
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

	"cobo.local/agent/internal/adapters/localtool"
	"cobo.local/agent/internal/adapters/provider"
	"cobo.local/agent/internal/adapters/sqlite"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/httpapi"
)

func TestCommandOutputBeforeExitAndAfterReconnect(t *testing.T) {
	workspace := t.TempDir()
	args, err := json.Marshal(map[string]any{
		"program": "sh",
		"args":    []string{"-c", "printf 'first stdout\\n'; printf 'first stderr\\n' >&2; while [ ! -f release ]; do sleep 0.05; done; printf 'last stdout\\n'; exit 7"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var turns atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if turns.Add(1) == 1 {
			streamCall(w, "run_command", string(args))
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()
	store, err := sqlite.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	service := app.New(store, provider.New(), secrets{}, localtool.Factory{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); service.Worker(ctx) }()
	defer func() { cancel(); <-done }()
	server := httptest.NewServer(httpapi.New(service, "test-token"))
	defer server.Close()

	var profile app.Profile
	call(t, server.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "fixture", Protocol: "chat-completions", URL: cloud.URL, Model: "test",
	}}, &profile)
	var session app.Session
	call(t, server.URL, "POST", "/sessions", map[string]string{"workspace": workspace, "profileId": profile.ID}, &session)
	base := "/sessions/" + session.ID
	call(t, server.URL, "POST", base+"/runs", map[string]string{"submissionId": "once", "input": "run the test"}, nil)
	resumeAt := int64(0)
	var callID string
	seen := map[string]bool{}
	readEvents(t, server.URL, base, 0, func(event app.Event) bool {
		if event.Type != "tool.output" {
			return false
		}
		var output app.ToolOutput
		if err := json.Unmarshal(event.Data, &output); err != nil {
			t.Fatal(err)
		}
		for _, chunk := range output.Chunks {
			if strings.Contains(chunk.Text, "first ") {
				seen[string(chunk.Stream)] = true
			}
		}
		resumeAt = event.ID
		callID = output.CallID
		return seen["stdout"] && seen["stderr"]
	})
	var live app.Snapshot
	call(t, server.URL, "GET", base, nil, &live)
	if len(live.Tools) != 1 || live.Tools[0].State != "running" || live.Tools[0].Execution != nil {
		t.Fatal("command output should arrive while the process is still running")
	}
	var partial app.ToolLog
	route := base + "/tools/" + callID + "/output"
	call(t, server.URL, "GET", route, nil, &partial)
	if len(partial.Chunks) < 2 || partial.After != resumeAt || partial.Truncated {
		t.Fatalf("incomplete logs during execution: %+v", partial)
	}
	// The initial SSE subscription is gone. The same run finishes while we reconnect.
	if err := os.WriteFile(filepath.Join(workspace, "release"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	followed := false
	readEvents(t, server.URL, base, resumeAt, func(event app.Event) bool {
		if event.ID <= resumeAt {
			t.Fatal("reconnect replayed an already received event")
		}
		if event.Type == "tool.output" {
			followed = followed || strings.Contains(string(event.Data), "last stdout")
		}
		if event.Type == "tool.finished" {
			var record app.ToolRecord
			if err := json.Unmarshal(event.Data, &record); err != nil {
				t.Fatal(err)
			}
			if record.ID != callID || record.State != "failed" || record.Execution == nil ||
				record.Execution.ExitCode == nil || *record.Execution.ExitCode != 7 || record.Execution.DurationMs <= 0 {
				t.Fatalf("failing command metadata: %+v", record)
			}
			return true
		}
		return false
	})
	if !followed {
		t.Fatal("reconnect lost the final output segment")
	}
	snap := wait(t, server.URL, base)
	if snap.Tools[0].Execution == nil || snap.Tools[0].Execution.DurationMs <= 0 {
		t.Fatal("finish metadata was not persisted")
	}
	var all app.ToolLog
	call(t, server.URL, "GET", route, nil, &all)
	var stdout, stderr strings.Builder
	for _, chunk := range all.Chunks {
		if chunk.Stream == "stdout" {
			stdout.WriteString(chunk.Text)
		} else {
			stderr.WriteString(chunk.Text)
		}
	}
	if all.After <= resumeAt || stdout.String() != "first stdout\nlast stdout\n" || stderr.String() != "first stderr\n" {
		t.Fatalf("persisted logs after reconnect: %+v", all)
	}
}

func TestSubagentCommandOutputIsLiveAndReplayable(t *testing.T) {
	workspace := t.TempDir()
	command, err := json.Marshal(map[string]any{
		"program":        "sh",
		"args":           []string{"-c", "printf 'child stdout\\n'; printf 'child stderr\\n' >&2; while [ ! -f release ]; do sleep 0.05; done; exit 7"},
		"timeoutSeconds": 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	var turns atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		switch turns.Add(1) {
		case 1:
			streamCall(w, "run_subagent", `{"role":"task","task":"Run the fixture command","maxTurns":2}`)
		case 2:
			streamCall(w, "run_command", string(command))
		case 3:
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Child report\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case 4:
			if strings.Contains(string(body), "child stdout") || strings.Contains(string(body), "child stderr") {
				t.Error("child command output reached the parent model")
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Parent report\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Error("unexpected provider request")
		}
	}))
	defer cloud.Close()
	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()
	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "child tool output", Protocol: "chat-completions", URL: cloud.URL, Model: "test",
	}}, &profile)
	var session app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": workspace, "profileId": profile.ID}, &session)
	base := "/sessions/" + session.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "once", "input": "Start child fixture"}, nil)

	var child app.SubagentEvent
	readEvents(t, api.URL, base, 0, func(event app.Event) bool {
		if event.Type != "subagent.updated" {
			return false
		}
		if err := json.Unmarshal(event.Data, &child); err != nil {
			t.Fatal(err)
		}
		return child.ID != ""
	})
	route := base + "/subagents/" + child.ID
	var stdout, stderr bool
	readEvents(t, api.URL, route, 0, func(event app.Event) bool {
		if event.Type != "tool.output" {
			return false
		}
		var output app.ToolOutput
		if err := json.Unmarshal(event.Data, &output); err != nil {
			t.Fatal(err)
		}
		for _, chunk := range output.Chunks {
			stdout = stdout || (chunk.Stream == "stdout" && strings.Contains(chunk.Text, "child stdout"))
			stderr = stderr || (chunk.Stream == "stderr" && strings.Contains(chunk.Text, "child stderr"))
		}
		return stdout && stderr
	})
	if err := os.WriteFile(filepath.Join(workspace, "release"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	wait(t, api.URL, base)

	var replay app.SubagentSnapshot
	call(t, api.URL, "GET", route, nil, &replay)
	var savedOutput string
	var commandResult app.ToolRecord
	for _, e := range replay.Events {
		switch e.Type {
		case "tool.output":
			savedOutput += string(e.Data)
		case "tool.finished":
			if err := json.Unmarshal(e.Data, &commandResult); err != nil {
				t.Fatal(err)
			}
		}
	}
	if !strings.Contains(savedOutput, "child stdout") || !strings.Contains(savedOutput, "child stderr") ||
		commandResult.State != "failed" || commandResult.Execution == nil ||
		commandResult.Execution.ExitCode == nil || *commandResult.Execution.ExitCode != 7 {
		t.Fatalf("child snapshot lost command output or exit status: %+v", commandResult)
	}
}

func readEvents(t *testing.T, base, route string, after int64, done func(app.Event) bool) {
	t.Helper()
	readEventFrames(t, base, route, after, func(payload []byte) bool {
		var event app.Event
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatal(err)
		}
		return event.ID > 0 && done(event)
	})
}

func readEventFrames(t *testing.T, base, route string, after int64, done func([]byte) bool) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/v1%s/events?after=%d", base, route, after), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("stream status: %d", response.StatusCode)
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 8192), 2<<20)
	for scanner.Scan() {
		payload, ok := strings.CutPrefix(scanner.Text(), "data: ")
		if !ok {
			continue
		}
		if done([]byte(payload)) {
			return
		}
	}
	if err := scanner.Err(); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	t.Fatal("event stream ended before expected event")
}
