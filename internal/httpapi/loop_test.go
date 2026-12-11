package httpapi_test

import (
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

func startBackend(t *testing.T, dbPath string, hook agent.BeforeToolCall) (*app.Service, *httptest.Server, func()) {
	t.Helper()
	store, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	home := filepath.Dir(dbPath)
	svc := app.New(store, provider.New(), secrets{}, localtool.Factory{HomeDir: home})
	svc.SetHomeDir(home)
	if hook != nil {
		svc.SetBeforeToolCall(hook)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); svc.Worker(ctx) }()
	srv := httptest.NewServer(httpapi.New(svc, "test-token"))
	stop := func() {
		srv.Close()
		cancel()
		<-done
		_ = store.Close()
	}
	return svc, srv, stop
}

func TestTwoSSEClientsReceiveIdenticalToolEventIDs(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "hello.txt"), []byte("world\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var turn atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if turn.Add(1) == 1 {
			streamCall(w, "list_files", `{}`)
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"listed\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()

	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var session app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": workspace, "profileId": profile.ID}, &session)
	base := "/sessions/" + session.ID

	// Connect SSE client A before submitting.
	clientA := make(chan []app.Event, 1)
	go func() {
		var collected []app.Event
		readEvents(t, api.URL, base, 0, func(ev app.Event) bool {
			collected = append(collected, ev)
			return ev.Type == "run.completed"
		})
		clientA <- collected
	}()

	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "s1", "input": "list files"}, nil)
	eventsA := <-clientA

	// Client B connects partway through (after first event) and catches up to the exact same IDs.
	var firstToolID int64
	var toolIDsA []int64
	for _, ev := range eventsA {
		if strings.HasPrefix(ev.Type, "tool.") {
			if firstToolID == 0 {
				firstToolID = ev.ID
			}
			toolIDsA = append(toolIDsA, ev.ID)
		}
	}
	if len(toolIDsA) < 3 {
		t.Fatalf("expected tool.pending, tool.started, tool.finished; got %+v", eventsA)
	}
	var eventsB []app.Event
	readEvents(t, api.URL, base, firstToolID-1, func(ev app.Event) bool {
		eventsB = append(eventsB, ev)
		return ev.Type == "run.completed"
	})
	var toolIDsB []int64
	for _, ev := range eventsB {
		if strings.HasPrefix(ev.Type, "tool.") {
			toolIDsB = append(toolIDsB, ev.ID)
		}
	}
	if fmt.Sprint(toolIDsA) != fmt.Sprint(toolIDsB) {
		t.Fatalf("SSE tool event IDs diverged: A=%v B=%v", toolIDsA, toolIDsB)
	}
}

func TestRestartRecoveryAcrossThreeBoundaries(t *testing.T) {
	t.Run("pending call runs after restart", func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "state.sqlite")
		ws := t.TempDir()
		if err := os.WriteFile(filepath.Join(ws, "note.txt"), []byte("before\n"), 0644); err != nil {
			t.Fatal(err)
		}
		cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), "Updated note.txt") {
				t.Errorf("resumed model call missing edit result: %s", raw)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"resumed ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer cloud.Close()

		// Simulate daemon dying right after Reply committed a pending call.
		store, err := sqlite.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Create(app.Session{ID: "s1", Workspace: ws}); err != nil {
			t.Fatal(err)
		}
		r, err := store.Submit("s1", "sub-1", "update note", nil, app.Profile{
			Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m", Context: 16384, Output: 1024,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Claim(nil); err != nil {
			t.Fatal(err)
		}
		rc := agent.Call{ID: "call_0", Name: "read_file", Args: json.RawMessage(`{"path":"note.txt"}`)}
		if _, err := store.Reply(r, agent.Message{Role: "assistant", Calls: []agent.Call{rc}}); err != nil {
			t.Fatal(err)
		}
		if err := store.Begin(r, rc); err != nil {
			t.Fatal(err)
		}
		if _, err := store.FinishCall(r, rc, agent.Result{Status: agent.Completed, Text: "before\n"}); err != nil {
			t.Fatal(err)
		}
		c := agent.Call{ID: "call_1", Name: "edit_file", Args: json.RawMessage(`{"path":"note.txt","old":"before","new":"after"}`)}
		if _, err := store.Reply(r, agent.Message{Role: "assistant", Calls: []agent.Call{c}}); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		// Restart backend: Recover re-queues run, Worker executes pending edit_file and completes.
		_, api, stop := startBackend(t, db, nil)
		defer stop()
		snap := wait(t, api.URL, "/sessions/s1")
		data, err := os.ReadFile(filepath.Join(ws, "note.txt"))
		if err != nil || string(data) != "after\n" {
			t.Fatalf("pending edit did not run on resume: %q (%v)", data, err)
		}
		if snap.Tools[0].State != "completed" || snap.Messages[len(snap.Messages)-1].Text != "resumed ok" {
			t.Fatalf("unexpected resumed snapshot: %+v", snap)
		}
	})

	t.Run("running write marked unknown and finished call reused after restart", func(t *testing.T) {
		db := filepath.Join(t.TempDir(), "state.sqlite")
		ws := t.TempDir()
		if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("v1\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "b.txt"), []byte("hello\n"), 0644); err != nil {
			t.Fatal(err)
		}
		cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), "already-done") ||
				!strings.Contains(string(raw), "effect is unknown") ||
				!strings.Contains(string(raw), "hello") {
				t.Errorf("model did not receive reused + unknown + readonly rerun results: %s", raw)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"all settled\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}))
		defer cloud.Close()

		store, err := sqlite.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Create(app.Session{ID: "s1", Workspace: ws}); err != nil {
			t.Fatal(err)
		}
		r, err := store.Submit("s1", "sub-1", "multi", nil, app.Profile{
			Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m", Context: 16384, Output: 1024,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Claim(nil); err != nil {
			t.Fatal(err)
		}
		cDone := agent.Call{ID: "c_done", Name: "edit_file", Args: json.RawMessage(`{"path":"a.txt","old":"v1","new":"v2"}`)}
		cWrite := agent.Call{ID: "c_write", Name: "edit_file", Args: json.RawMessage(`{"path":"a.txt","old":"v1","new":"should-not-rerun"}`)}
		cRead := agent.Call{ID: "c_read", Name: "read_file", Args: json.RawMessage(`{"path":"b.txt"}`)}
		if _, err := store.Reply(r, agent.Message{Role: "assistant", Calls: []agent.Call{cDone, cWrite, cRead}}); err != nil {
			t.Fatal(err)
		}
		// c_done completed before crash; c_write and c_read were running at crash.
		if err := store.Begin(r, cDone); err != nil {
			t.Fatal(err)
		}
		if _, err := store.FinishCall(r, cDone, agent.Result{Status: agent.Completed, Text: "already-done"}); err != nil {
			t.Fatal(err)
		}
		if err := store.Begin(r, cWrite); err != nil {
			t.Fatal(err)
		}
		if err := store.Begin(r, cRead); err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}

		_, api, stop := startBackend(t, db, nil)
		defer stop()
		snap := wait(t, api.URL, "/sessions/s1")
		// a.txt must still be untouched ("v1\n") because c_done was reused and c_write was marked unknown (not re-run).
		body, _ := os.ReadFile(filepath.Join(ws, "a.txt"))
		if string(body) != "v1\n" {
			t.Fatalf("a.txt unexpectedly modified: %q", body)
		}
		states := map[string]string{}
		for _, tool := range snap.Tools {
			states[tool.ID] = tool.State
		}
		if states["c_done"] != "completed" || states["c_write"] != "unknown" || states["c_read"] != "completed" {
			t.Fatalf("unexpected tool states after restart: %+v", states)
		}
	})
}

func TestApprovalPauseRestartAndIdempotentAnswer(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state.sqlite")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "file.txt"), []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var turns atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		switch turns.Add(1) {
		case 1:
			streamCall(w, "read_file", `{"path":"file.txt"}`)
			return
		case 2:
			streamCall(w, "edit_file", `{"path":"file.txt","old":"old","new":"approved"}`)
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"edit applied\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer cloud.Close()

	askOnEdit := func(_ context.Context, ch agent.Check) (agent.Decision, error) {
		if ch.Spec.Effect == agent.Writes {
			return agent.Decision{Verdict: agent.Ask, Reason: "approve file modification"}, nil
		}
		return agent.Decision{Verdict: agent.Allow}, nil
	}

	_, api, stop := startBackend(t, db, askOnEdit)
	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var session app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &session)
	base := "/sessions/" + session.ID
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "s1", "input": "change file"}, nil)

	// Wait until the run pauses in waiting state with an open approval.
	var apprID string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var snap app.Snapshot
		call(t, api.URL, "GET", base, nil, &snap)
		if len(snap.Runs) == 1 && snap.Runs[0].State == "waiting" && len(snap.Approvals) == 1 {
			apprID = snap.Approvals[0].ID
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if apprID == "" {
		t.Fatal("run did not pause for approval")
	}
	// File must not be modified before approval.
	if body, _ := os.ReadFile(filepath.Join(ws, "file.txt")); string(body) != "old\n" {
		t.Fatalf("file changed before approval: %q", body)
	}

	// Restart backend while waiting!
	stop()
	_, api2, stop2 := startBackend(t, db, askOnEdit)
	defer stop2()

	var first, second app.Approval
	call(t, api2.URL, "POST", "/approvals/"+apprID, map[string]any{"approve": true, "note": "looks good"}, &first)
	// Duplicate submission with opposite answer must be idempotent and return approve=true.
	call(t, api2.URL, "POST", "/approvals/"+apprID, map[string]any{"approve": false, "note": "ignored"}, &second)
	if first.Approve == nil || !*first.Approve || second.Approve == nil || !*second.Approve || second.Note != "looks good" {
		t.Fatalf("approval idempotency failed: first=%+v second=%+v", first, second)
	}

	snap := wait(t, api2.URL, base)
	if body, _ := os.ReadFile(filepath.Join(ws, "file.txt")); string(body) != "approved\n" {
		t.Fatalf("approved edit was not applied: %q", body)
	}
	if snap.Messages[len(snap.Messages)-1].Text != "edit applied" {
		t.Fatalf("unexpected final message: %+v", snap.Messages[len(snap.Messages)-1])
	}
}

func TestPolicyDenyFollowUpInputAndRetry(t *testing.T) {
	ws := t.TempDir()
	var reqCount atomic.Int32
	hold := make(chan struct{})
	inTool := make(chan struct{})
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch reqCount.Add(1) {
		case 1:
			// Simulate transient 429 rate limit; loop should retry automatically.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"rate limited"}}`)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			// First call tries to edit .git/config (denied by default policy), second runs a command while user sends follow-up input.
			fmt.Fprint(w,
				`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"edit_file","arguments":"{\"path\":\".git/config\",\"old\":\"a\",\"new\":\"b\"}"}}]}}]}`+"\n\n",
				`data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"c2","function":{"name":"shell","arguments":"{\"command\":\"echo ok\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n",
				"data: [DONE]\n\n",
			)
		case 3:
			if !strings.Contains(string(raw), "not permitted") {
				t.Errorf("policy denial reason missing: %s", raw)
			}
			if !strings.Contains(string(raw), "also summarize") {
				t.Errorf("follow-up user input missing: %s", raw)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"denied and summarized\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected model call %d", reqCount.Load())
		}
	}))
	defer cloud.Close()

	hook := func(_ context.Context, ch agent.Check) (agent.Decision, error) {
		if ch.Call.Name == "shell" {
			close(inTool)
			<-hold
		}
		return agent.Decision{Verdict: agent.Allow}, nil
	}
	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), hook)
	defer stop()

	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var session app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &session)
	base := "/sessions/" + session.ID

	var run app.Run
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "s1", "input": "do task"}, &run)
	<-inTool
	var accepted app.RunInput
	call(t, api.URL, "POST", "/runs/"+run.ID+"/inputs", map[string]string{"submissionId": "in-1", "input": "also summarize"}, &accepted)
	close(hold)

	snap := wait(t, api.URL, base)
	if len(snap.Tools) != 2 || snap.Tools[0].State != "denied" || snap.Tools[1].State != "completed" {
		t.Fatalf("unexpected tools: %+v", snap.Tools)
	}
	if snap.Messages[len(snap.Messages)-1].Text != "denied and summarized" {
		t.Fatalf("unexpected final message: %+v", snap.Messages[len(snap.Messages)-1])
	}
}
