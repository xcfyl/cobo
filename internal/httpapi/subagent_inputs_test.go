package httpapi_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/app"
)

func TestSubagentInputsStayInChildAndResumeAfterRestart(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "details.txt"), []byte("child-only-tool-result"), 0644); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var turns atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		reply := func(text string) {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", text)
		}
		if strings.Contains(body, `"model":"parent-model"`) {
			if strings.Contains(body, "child-only-tool-result") || strings.Contains(body, "live-child-message") ||
				strings.Contains(body, "restarted-child-message") {
				t.Error("child-only input or tool output reached the parent model")
			}
			if !strings.Contains(body, "child initial report") {
				streamCall(w, "run_subagent", `{"role":"explore","task":"Read the child fixture","profileId":"child","maxTurns":2}`)
			} else {
				reply("parent finished")
			}
			return
		}
		switch turns.Add(1) {
		case 1:
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			streamCall(w, "read_file", `{"path":"details.txt"}`)
		case 2:
			if strings.Count(body, "live-child-message") != 1 || !strings.Contains(body, "child-only-tool-result") {
				t.Error("running child did not receive its follow-up exactly once with its tool result")
			}
			reply("child initial report")
		case 3:
			for _, want := range []string{"Read the child fixture", "child-only-tool-result", "live-child-message",
				"child initial report", "restarted-child-message"} {
				if !strings.Contains(body, want) {
					t.Errorf("resumed child request lost %q", want)
				}
			}
			if strings.Contains(body, `"name":"edit_file"`) {
				t.Error("resumed exploration child gained a write tool")
			}
			reply("child resumed report")
		default:
			t.Error("unexpected extra child request")
		}
	}))
	defer cloud.Close()
	db := filepath.Join(t.TempDir(), "state.sqlite")
	_, api, stop := startBackend(t, db, nil)
	stop = sync.OnceFunc(stop)
	defer stop()

	var parent, childProfile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "parent", Protocol: "chat-completions", URL: cloud.URL, Model: "parent-model",
	}}, &parent)
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "child", Protocol: "chat-completions", URL: cloud.URL, Model: "child-model",
	}}, &childProfile)
	var session, other app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": parent.ID}, &session)
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": parent.ID}, &other)
	base := "/sessions/" + session.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "start", "input": "Start child"}, nil)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("child did not start")
	}
	var snap app.Snapshot
	call(t, api.URL, "GET", base, nil, &snap)
	if len(snap.Subagents) != 1 {
		t.Fatalf("expected one child, got %d", len(snap.Subagents))
	}
	child := snap.Subagents[0]
	path := base + "/subagents/" + child.ID
	var history app.SubagentSnapshot
	call(t, api.URL, "GET", path, nil, &history)
	if !history.CanSend {
		t.Fatal("running child did not expose its composer capability")
	}
	req, err := http.NewRequest("POST", api.URL+"/v1/sessions/"+other.ID+"/subagents/"+child.ID+"/inputs",
		strings.NewReader(`{"submissionId":"wrong","input":"misdirected input"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("another session could address the child: HTTP %d", res.StatusCode)
	}
	for i := 0; i < 2; i++ {
		call(t, api.URL, "POST", path+"/inputs",
			map[string]string{"submissionId": "live", "input": "live-child-message"}, nil)
	}
	close(release)
	wait(t, api.URL, base)
	call(t, api.URL, "GET", path, nil, &history)
	cursor := history.After
	if history.Agent.Phase != "completed" || history.Agent.Summary != "child initial report" {
		t.Fatalf("unexpected first report: %+v", history.Agent)
	}

	stop()
	_, reopened, stopReopened := startBackend(t, db, nil)
	defer stopReopened()
	call(t, reopened.URL, "POST", path+"/inputs",
		map[string]string{"submissionId": "after-restart", "input": "restarted-child-message"}, nil)
	readEvents(t, reopened.URL, path, cursor, func(event app.Event) bool {
		var status app.SubagentEvent
		if event.Type == "subagent.updated" && json.Unmarshal(event.Data, &status) == nil && status.Phase == "completed" {
			if status.ID != child.ID || status.Summary != "child resumed report" {
				t.Fatalf("resumed child did not produce the new report: %+v", status)
			}
			return true
		}
		return false
	})
	call(t, reopened.URL, "GET", base, nil, &snap)
	if len(snap.Runs) != 1 || len(snap.Subagents) != 1 {
		t.Fatal("resuming a child created another parent run or another child")
	}
}
