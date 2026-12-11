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
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/adapters/credentials"
	"github.com/xcfyl/cobo/internal/adapters/localtool"
	"github.com/xcfyl/cobo/internal/adapters/provider"
	"github.com/xcfyl/cobo/internal/adapters/sqlite"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/httpapi"
)

type daemonEndpoint struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

func startRealDaemon(t *testing.T, bin, dataDir string) (*exec.Cmd, daemonEndpoint) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	epPath := filepath.Join(dataDir, "endpoint.json")
	_ = os.Remove(epPath)
	cmd := exec.Command(bin, "-data", dataDir)
	var logs bytes.Buffer
	cmd.Stdout = &logs
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start cobod: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(epPath)
		if err == nil {
			var ep daemonEndpoint
			if err := json.Unmarshal(raw, &ep); err == nil && ep.URL != "" && ep.Token != "" {
				return cmd, ep
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	t.Fatalf("cobod did not publish endpoint.json:\n%s", logs.String())
	return nil, daemonEndpoint{}
}

func callWithToken(t *testing.T, ep daemonEndpoint, method, route string, input, out any) {
	t.Helper()
	var body io.Reader
	if input != nil {
		raw, _ := json.Marshal(input)
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, ep.URL+"/v1"+route, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+ep.Token)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("%s %s: %d %s", method, route, res.StatusCode, raw)
	}
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRealSIGKILLDaemonRecoveryAndPolicy(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "cobod")
	build := exec.Command("go", "build", "-o", bin, "../../cmd/cobod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cobod: %v\n%s", err, out)
	}
	dataDir := filepath.Join(t.TempDir(), "cobo-data")
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "target.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}

	var reqs atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if strings.Contains(string(raw), `"git_diff"`) {
			t.Errorf("disabled tool git_diff was exposed to model: %s", raw)
		}
		switch reqs.Add(1) {
		case 1:
			// Trigger retry so SSE partial phase=retrying is observable.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `{"error":{"message":"slow down"}}`)
		case 2:
			w.Header().Set("Content-Type", "text/event-stream")
			args, _ := json.Marshal(map[string]any{
				"command": "echo ran >> runs.log; touch started; sleep 30",
			})
			streamCall(w, "shell", string(args))
		case 3:
			if !strings.Contains(string(raw), "effect is unknown") {
				t.Errorf("resumed turn missing unknown marker for killed command: %s", raw)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			streamCall(w, "read_file", `{"path":"target.txt"}`)
		case 4:
			w.Header().Set("Content-Type", "text/event-stream")
			streamCall(w, "edit_file", `{"path":"target.txt","old":"v1","new":"v2"}`)
		case 5:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered cleanly\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected model call #%d", reqs.Load())
		}
	}))
	defer cloud.Close()

	// Daemon #1: configure tool policy (disable git_diff, require approval on edit_file) and start run.
	proc1, ep1 := startRealDaemon(t, bin, dataDir)
	callWithToken(t, ep1, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{
			"policy.disabled":        []string{"git_diff"},
			"policy.requireApproval": []string{"edit_file"},
		},
	}, nil)
	var profile app.Profile
	callWithToken(t, ep1, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)
	var session app.Session
	callWithToken(t, ep1, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": profile.ID}, &session)
	base := "/sessions/" + session.ID

	// Watch SSE partial frames on Daemon #1 to verify phase=requesting/retrying travel over HTTP SSE.
	var mu sync.Mutex
	phases := map[string]bool{}
	sseDone := make(chan struct{})
	go func() {
		defer close(sseDone)
		req, _ := http.NewRequest("GET", ep1.URL+"/v1"+base+"/events?after=0", nil)
		req.Header.Set("Authorization", "Bearer "+ep1.Token)
		resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
		if err != nil {
			return
		}
		defer resp.Body.Close()
		scanner := bufio.NewScanner(resp.Body)
		isPartial := false
		for scanner.Scan() {
			line := scanner.Text()
			if line == "event: partial" {
				isPartial = true
				continue
			}
			if payload, ok := strings.CutPrefix(line, "data: "); ok && isPartial {
				var p app.Partial
				if json.Unmarshal([]byte(payload), &p) == nil && p.Phase != "" {
					mu.Lock()
					phases[p.Phase] = true
					mu.Unlock()
				}
				isPartial = false
			}
		}
	}()

	callWithToken(t, ep1, "POST", base+"/runs", map[string]string{"submissionId": "s1", "input": "run and edit"}, nil)

	// Wait until the command is running, then SIGKILL daemon #1!
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(ws, "started")); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(ws, "started")); err != nil {
		_ = proc1.Process.Kill()
		t.Fatal("command did not start before SIGKILL")
	}
	if err := proc1.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = proc1.Process.Wait()
	<-sseDone

	mu.Lock()
	sawRetryPhase := phases["retrying"]
	mu.Unlock()
	if !sawRetryPhase {
		t.Fatalf("expected SSE partial phase=retrying before SIGKILL, saw %+v", phases)
	}

	// Daemon #2: recovers run, marks killed command unknown without re-running, then pauses on edit_file approval!
	proc2, ep2 := startRealDaemon(t, bin, dataDir)
	var apprID string
	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		var snap app.Snapshot
		callWithToken(t, ep2, "GET", base, nil, &snap)
		if len(snap.Runs) == 1 && snap.Runs[0].State == "waiting" && len(snap.Approvals) == 1 {
			apprID = snap.Approvals[0].ID
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if apprID == "" {
		_ = proc2.Process.Kill()
		t.Fatal("resumed daemon did not pause for edit_file approval")
	}
	// SIGKILL daemon #2 while waiting for approval!
	if err := proc2.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_, _ = proc2.Process.Wait()

	// Daemon #3: waiting state survives SIGKILL; approving completes the run!
	proc3, ep3 := startRealDaemon(t, bin, dataDir)
	defer func() {
		_ = proc3.Process.Signal(syscall.SIGTERM)
		_, _ = proc3.Process.Wait()
	}()
	callWithToken(t, ep3, "POST", "/approvals/"+apprID, map[string]any{"approve": true, "note": "ok"}, nil)

	deadline = time.Now().Add(8 * time.Second)
	var final app.Snapshot
	for time.Now().Before(deadline) {
		callWithToken(t, ep3, "GET", base, nil, &final)
		if final.Runs[0].State == "completed" {
			break
		}
		if final.Runs[0].State == "failed" || final.Runs[0].State == "interrupted" {
			t.Fatalf("run ended in %s: %s", final.Runs[0].State, final.Runs[0].Error)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if final.Runs[0].State != "completed" {
		t.Fatalf("run did not complete after approval: %+v", final.Runs[0])
	}
	runsLog, err := os.ReadFile(filepath.Join(ws, "runs.log"))
	if err != nil || strings.Count(string(runsLog), "ran\n") != 1 {
		t.Fatalf("killed external command must not rerun; runs.log=%q (%v)", runsLog, err)
	}
	target, err := os.ReadFile(filepath.Join(ws, "target.txt"))
	if err != nil || string(target) != "v2\n" {
		t.Fatalf("approved edit did not apply: %q (%v)", target, err)
	}
}

// TestLongTaskTwoProvidersDisconnectCompactFollowUpAndRestart verifies the
// Batch 3 acceptance scenario: two configurable providers, read/edit/test/fix,
// SSE disconnect/reconnect, compaction, follow-up input, and backend restart.
func TestLongTaskTwoProvidersDisconnectCompactFollowUpAndRestart(t *testing.T) {
	db := filepath.Join(t.TempDir(), "state.sqlite")
	ws := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":       "module example.org/batch3\n\ngo 1.25.0\n",
		"calc.go":      "package calc\n\nfunc Add(a, b int) int {\n\treturn a - b\n}\n",
		"calc_test.go": "package calc\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(2, 3) != 5 { t.Fatal(\"wrong sum\") }\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	var chatTurns atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")
		if r.URL.Path == "/v1/messages" {
			// Provider 2 (Anthropic): verify compacted history + prior tool evidence reached it.
			if r.Header.Get("x-api-key") != "anthropic-key" || !strings.Contains(body, "Prior conversation summary") {
				t.Errorf("Provider 2 missing credential or compacted summary: %s", body)
			}
			fmt.Fprint(w,
				"data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Confirmed: Add was fixed and go test passed.\"}}\n\n",
				"data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n",
				"data: {\"type\":\"message_stop\"}\n\n",
			)
			return
		}
		// Compaction request has no tools and starts with Summarize system prompt.
		if strings.Contains(body, "Summarize prior work faithfully") {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Summary: inspected calc.go (uses a - b) and reproduced failing TestAdd.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		switch chatTurns.Add(1) {
		case 1:
			streamCall(w, "read_file", `{"path":"calc.go"}`)
		case 2:
			// Run failing test with enough stdout noise to genuinely exceed the 10240-token window.
			args, _ := json.Marshal(map[string]any{
				"command": "go test ./...; i=0; while [ $i -lt 520 ]; do echo 'verbose-test-diagnostic-line-padding-0123456789'; i=$((i+1)); done; exit 1",
			})
			streamCall(w, "shell", string(args))
		case 3:
			// After compaction, verify summary + follow-up instruction are present!
			if !strings.Contains(body, "Prior conversation summary") || !strings.Contains(body, "keep the change minimal") {
				t.Errorf("turn 3 missing compaction summary or follow-up input: %s", body)
			}
			streamCall(w, "edit_file", `{"path":"calc.go","old":"return a - b","new":"return a + b"}`)
		case 4:
			streamCall(w, "shell", `{"command":"go test ./..."}`)
		case 5:
			if !strings.Contains(body, "ok  \texample.org/batch3") && !strings.Contains(body, "ok") {
				t.Errorf("turn 5 missing passing test result: %s", body)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Fixed calc.go and tests now pass.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected chat turn #%d", chatTurns.Load())
		}
	}))
	defer cloud.Close()

	// Backend #1: configure both providers + approval policy on edit_file using real persisted credentials.
	dataDir := t.TempDir()
	db = filepath.Join(dataDir, "state.sqlite")
	credPath := filepath.Join(dataDir, "credentials.json")
	startPersistent := func() (*httptest.Server, func()) {
		store, err := sqlite.Open(db)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Recover(); err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
		creds, err := credentials.Open(credPath)
		if err != nil {
			_ = store.Close()
			t.Fatal(err)
		}
		svc := app.New(store, provider.New(), creds, localtool.Factory{HomeDir: dataDir})
		svc.SetHomeDir(dataDir)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); svc.Worker(ctx) }()
		srv := httptest.NewServer(httpapi.New(svc, "test-token"))
		return srv, func() {
			srv.Close()
			cancel()
			<-done
			_ = store.Close()
		}
	}

	api1, stop1 := startPersistent()
	call(t, api1.URL, "PATCH", "/config", map[string]any{
		"scope": "global",
		"patch": map[string]any{"policy.requireApproval": []string{"edit_file"}},
	}, nil)
	var p1, p2 app.Profile
	call(t, api1.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "OpenAI-compat", Protocol: "chat-completions", URL: cloud.URL + "/v1", Model: "coder-1", Context: 10240, Output: 512,
	}}, &p1)
	call(t, api1.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "Anthropic", Protocol: "anthropic", URL: cloud.URL, Model: "claude-coder", Context: 32768, Output: 1024,
	}, "key": "anthropic-key"}, &p2)

	var session app.Session
	call(t, api1.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": p1.ID}, &session)
	base := "/sessions/" + session.ID

	var run1 app.Run
	call(t, api1.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-1", "input": "Fix the failing Add test."}, &run1)

	// SSE client connects, observes the first read_file finish, sends follow-up input, and disconnects.
	var disconnectAt int64
	readEvents(t, api1.URL, base, 0, func(ev app.Event) bool {
		disconnectAt = ev.ID
		return ev.Type == "tool.finished"
	})
	call(t, api1.URL, "POST", "/runs/"+run1.ID+"/inputs", map[string]string{
		"submissionId": "in-1",
		"input":        "Please keep the change minimal.",
	}, nil)

	// Wait until compaction happens and edit_file pauses for approval.
	var apprID string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var snap app.Snapshot
		call(t, api1.URL, "GET", base, nil, &snap)
		if len(snap.Runs) == 1 && snap.Runs[0].State == "waiting" && len(snap.Approvals) == 1 {
			apprID = snap.Approvals[0].ID
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if apprID == "" {
		stop1()
		t.Fatal("did not reach waiting approval after compaction")
	}

	// Restart backend cleanly while waiting!
	stop1()
	api2, stop2 := startPersistent()
	defer stop2()

	// Approve edit_file on restarted backend and reconnect SSE from disconnectAt cursor.
	call(t, api2.URL, "POST", "/approvals/"+apprID, map[string]any{"approve": true, "note": "approved"}, nil)
	var sawCompact, sawCompleted bool
	readEvents(t, api2.URL, base, disconnectAt, func(ev app.Event) bool {
		if ev.Type == "context.compacted" {
			sawCompact = true
		}
		if ev.Type == "run.completed" {
			sawCompleted = true
			return true
		}
		return false
	})
	if !sawCompact || !sawCompleted {
		t.Fatalf("reconnected SSE missed events: compact=%v completed=%v", sawCompact, sawCompleted)
	}

	// Switch session model to Provider 2 (Anthropic) and confirm prior work.
	call(t, api2.URL, "PUT", base+"/model", map[string]string{"profileId": p2.ID}, nil)
	call(t, api2.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-2", "input": "Confirm what was changed and verified."}, nil)
	final := wait(t, api2.URL, base)
	if len(final.Runs) != 2 || final.Runs[1].Provider != "Anthropic" || len(final.Compactions) == 0 ||
		!strings.Contains(final.Messages[len(final.Messages)-1].Text, "Confirmed: Add was fixed") {
		t.Fatalf("unexpected final state after provider switch: runs=%+v compactions=%+v last=%+v",
			final.Runs, final.Compactions, final.Messages[len(final.Messages)-1])
	}
}
