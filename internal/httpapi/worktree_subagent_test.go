package httpapi_test

import (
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
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

func initTestGitRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}
	runGit("init")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	for name, content := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	runGit("add", ".")
	runGit("commit", "--no-gpg-sign", "-m", "initial")
	return dir
}

// TestM4CrossWorkspaceConcurrencyAndWorktreeParallelism verifies M4.1 + M4.2:
// - Distinct workspaces execute concurrently without head-of-line blocking
// - Two sessions on the same workspace serialize by default
// - Enabling Git Worktree on the same repo lets sessions execute in parallel,
//   then merge changes back into the main repo and clean up the worktree/branch.
func TestM4CrossWorkspaceConcurrencyAndWorktreeParallelism(t *testing.T) {
	repoA := initTestGitRepo(t, map[string]string{"README.md": "repo A\n"})
	repoB := initTestGitRepo(t, map[string]string{"README.md": "repo B\n"})

	var (
		mu             sync.Mutex
		phase          = "cross" // "cross", "same", "worktree"
		crossEntered   = make(chan string, 4)
		crossRelease   = make(chan struct{})
		sameActive     atomic.Int32
		sameMaxActive  atomic.Int32
		wtEntered      = make(chan string, 4)
		wtRelease      = make(chan struct{})
		wtEditIssued   atomic.Bool
	)

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		curPhase := phase
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		switch curPhase {
		case "cross":
			crossEntered <- body
			select {
			case <-crossRelease:
			case <-r.Context().Done():
				return
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"cross done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case "same":
			n := sameActive.Add(1)
			for {
				prev := sameMaxActive.Load()
				if n <= prev || sameMaxActive.CompareAndSwap(prev, n) {
					break
				}
			}
			time.Sleep(120 * time.Millisecond)
			sameActive.Add(-1)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"same done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		case "worktree":
			if strings.Contains(body, "wt-task") && !strings.Contains(body, "wt.txt") && wtEditIssued.CompareAndSwap(false, true) {
				wtEntered <- "wt"
				select {
				case <-wtRelease:
				case <-r.Context().Done():
					return
				}
				streamCall(w, "edit_file", `{"path":"wt.txt","new":"from worktree\n","create":true}`)
				return
			}
			if strings.Contains(body, "main-task") {
				wtEntered <- "main"
				select {
				case <-wtRelease:
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"wt phase done\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer cloud.Close()

	_, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()

	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)

	var sessA, sessB, sessA2 app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": repoA, "title": "A", "profileId": profile.ID}, &sessA)
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": repoB, "title": "B", "profileId": profile.ID}, &sessB)
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": repoA, "title": "A2", "profileId": profile.ID}, &sessA2)

	// Part A: repoA and repoB run concurrently.
	call(t, api.URL, "POST", "/sessions/"+sessA.ID+"/runs", map[string]string{"submissionId": "c1", "input": "task-A"}, nil)
	call(t, api.URL, "POST", "/sessions/"+sessB.ID+"/runs", map[string]string{"submissionId": "c2", "input": "task-B"}, nil)
	for i := 0; i < 2; i++ {
		select {
		case <-crossEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("expected both repoA and repoB runs to execute concurrently, only %d entered", i)
		}
	}
	close(crossRelease)
	wait(t, api.URL, "/sessions/"+sessA.ID)
	wait(t, api.URL, "/sessions/"+sessB.ID)

	// Part B: two sessions on repoA serialize.
	mu.Lock()
	phase = "same"
	mu.Unlock()
	call(t, api.URL, "POST", "/sessions/"+sessA.ID+"/runs", map[string]string{"submissionId": "s1", "input": "same-1"}, nil)
	call(t, api.URL, "POST", "/sessions/"+sessA2.ID+"/runs", map[string]string{"submissionId": "s2", "input": "same-2"}, nil)
	wait(t, api.URL, "/sessions/"+sessA.ID)
	wait(t, api.URL, "/sessions/"+sessA2.ID)
	if got := sameMaxActive.Load(); got != 1 {
		t.Fatalf("same-workspace sessions overlapped: max concurrent=%d, want 1", got)
	}

	// Part C: worktree session on repoA runs in parallel with main repoA session, then merges & cleans up.
	var sessWT app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{
		"workspace": repoA, "title": "WT Feature", "profileId": profile.ID, "worktree": true,
	}, &sessWT)
	if sessWT.WorktreeRepo == "" || sessWT.WorktreeBranch == "" || sessWT.Workspace == sessA.Workspace {
		t.Fatalf("expected isolated worktree session, got %+v", sessWT)
	}

	mu.Lock()
	phase = "worktree"
	mu.Unlock()
	call(t, api.URL, "POST", "/sessions/"+sessA.ID+"/runs", map[string]string{"submissionId": "w1", "input": "main-task"}, nil)
	call(t, api.URL, "POST", "/sessions/"+sessWT.ID+"/runs", map[string]string{"submissionId": "w2", "input": "wt-task"}, nil)
	for i := 0; i < 2; i++ {
		select {
		case <-wtEntered:
		case <-time.After(3 * time.Second):
			t.Fatalf("expected main repo and worktree session to execute concurrently, only %d entered", i)
		}
	}
	close(wtRelease)
	wait(t, api.URL, "/sessions/"+sessA.ID)
	wtSnap := wait(t, api.URL, "/sessions/"+sessWT.ID)
	if wtSnap.Runs[len(wtSnap.Runs)-1].State != "completed" {
		t.Fatalf("worktree run did not complete: %+v", wtSnap.Runs)
	}

	// File exists in worktree, not yet in main repo.
	if _, err := os.Stat(filepath.Join(sessWT.Workspace, "wt.txt")); err != nil {
		t.Fatalf("wt.txt missing in worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(repoA, "wt.txt")); !os.IsNotExist(err) {
		t.Fatalf("wt.txt should not exist in main repo before merge")
	}

	// Merge worktree back into main repo.
	var merged map[string]string
	call(t, api.URL, "POST", "/sessions/"+sessWT.ID+"/worktree/merge", nil, &merged)
	data, err := os.ReadFile(filepath.Join(repoA, "wt.txt"))
	if err != nil || string(data) != "from worktree\n" {
		t.Fatalf("main repo wt.txt after merge = %q (%v)", data, err)
	}

	// Cleanup worktree & branch.
	var cleaned app.Session
	call(t, api.URL, "DELETE", "/sessions/"+sessWT.ID+"/worktree", nil, &cleaned)
	if !cleaned.Archived {
		t.Fatalf("expected cleaned worktree session to be archived: %+v", cleaned)
	}
	if _, err := os.Stat(sessWT.Workspace); !os.IsNotExist(err) {
		t.Fatalf("worktree directory still exists after cleanup: %s", sessWT.Workspace)
	}
}

// TestM4SubagentExploreCompactSummaryAndCascadeCancel verifies M4.3:
// - Parent delegates an explore subagent using a lighter model profile
// - Intermediate verbose file reads stay inside the subagent's own context
// - Parent receives only the concise summary + structured subagent.updated events
// - Cancelling the parent run terminates the running subagent within < 1 second.
func TestM4SubagentExploreCompactSummaryAndCascadeCancel(t *testing.T) {
	ws := t.TempDir()
	verboseNoise := strings.Repeat("VERBOSE_SECRET_NOISE_DO_NOT_LEAK_TO_PARENT_CONTEXT\n", 200)
	if err := os.MkdirAll(filepath.Join(ws, "auth"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "auth", "oauth.go"), []byte("package auth\nfunc HandleOAuthCallback() {}\n"+verboseNoise), 0644); err != nil {
		t.Fatal(err)
	}

	var (
		subTurn        atomic.Int32
		parentTurn     atomic.Int32
		cancelSubStart = make(chan struct{}, 1)
		cancelSubDone  = make(chan struct{}, 1)
	)
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		var req struct {
			Model string            `json:"model"`
			Tools []json.RawMessage `json:"tools"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "text/event-stream")

		if strings.Contains(body, "CANCEL_SUBAGENT_TEST") {
			if req.Model == "mini-model" {
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Review in progress\"}}]}\n\n")
				w.(http.Flusher).Flush()
				select {
				case cancelSubStart <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				select {
				case cancelSubDone <- struct{}{}:
				default:
				}
				return
			}
			streamCall(w, "run_subagent", `{"role":"explore","task":"CANCEL_SUBAGENT_TEST wait forever","profileId":"mini"}`)
			return
		}

		if req.Model == "mini-model" {
			// Subagent turns: search + read huge file, then emit compact summary.
			switch subTurn.Add(1) {
			case 1:
				streamCall(w, "read_file", `{"path":"auth/oauth.go"}`)
			case 2:
				if len(req.Tools) != 0 || !strings.Contains(body, "This is your final turn") {
					t.Error("the final budgeted reply should summarize the work without tools")
				}
				if !strings.Contains(body, "VERBOSE_SECRET_NOISE") {
					t.Errorf("subagent did not read full file in its isolated context")
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"HandleOAuthCallback is defined at auth/oauth.go:2.\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2400,\"completion_tokens\":20}}\n\ndata: [DONE]\n\n")
			default:
				t.Errorf("unexpected subagent turn %d", subTurn.Load())
			}
			return
		}

		// Parent turns.
		switch parentTurn.Add(1) {
		case 1:
			streamCall(w, "run_subagent", `{"role":"explore","task":"Find HandleOAuthCallback","profileId":"mini","maxTurns":2}`)
		case 2:
			if !strings.Contains(body, "HandleOAuthCallback is defined at auth/oauth.go:2.") {
				t.Errorf("parent did not receive subagent concise summary: %s", body)
			}
			if !strings.Contains(body, "The final report may be incomplete.") {
				t.Error("parent did not receive the budget notice with the report")
			}
			if strings.Contains(body, "VERBOSE_SECRET_NOISE") {
				t.Errorf("subagent raw file read leaked into parent context!")
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Found it at auth/oauth.go:2.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			t.Errorf("unexpected parent turn %d", parentTurn.Load())
		}
	}))
	defer cloud.Close()

	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	_, api, stop := startBackend(t, dbPath, nil)
	stop = sync.OnceFunc(stop)
	defer stop()

	var mainProfile, miniProfile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "main", Protocol: "chat-completions", URL: cloud.URL, Model: "smart-model",
	}}, &mainProfile)
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "mini", Protocol: "chat-completions", URL: cloud.URL, Model: "mini-model",
	}}, &miniProfile)

	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": ws, "profileId": mainProfile.ID}, &sess)
	base := "/sessions/" + sess.ID

	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-1", "input": "locate oauth callback"}, nil)
	snap := wait(t, api.URL, base)
	if snap.Runs[0].State != "completed" {
		t.Fatalf("parent run failed: %+v", snap.Runs[0])
	}
	if len(snap.Subagents) != 1 || snap.Subagents[0].Phase != "completed" || snap.Subagents[0].Model != "mini-model" || snap.Subagents[0].Role != "explore" {
		t.Fatalf("unexpected subagent state in snapshot: %+v", snap.Subagents)
	}
	for _, msg := range snap.Messages {
		if strings.Contains(msg.Text, "VERBOSE_SECRET_NOISE") {
			t.Fatalf("parent history should not contain raw verbose reads from subagent")
		}
	}
	historyPath := base + "/subagents/" + snap.Subagents[0].ID
	var history app.SubagentSnapshot
	call(t, api.URL, "GET", historyPath, nil, &history)
	if history.Agent.ID != snap.Subagents[0].ID || history.Agent.Task != "Find HandleOAuthCallback" ||
		history.Agent.Phase != "completed" || history.Agent.Turn != 2 || history.Agent.Detail == "" ||
		history.After == 0 || history.Partial.Text != "" {
		t.Fatalf("unexpected child history metadata: %+v", history.Agent)
	}
	var seenTask, seenTool, seenReply bool
	for _, event := range history.Events {
		if event.Type != "message.added" {
			continue
		}
		var entry agent.Entry
		if err := json.Unmarshal(event.Data, &entry); err != nil {
			t.Fatal(err)
		}
		seenTask = seenTask || (entry.Role == "user" && entry.Text == history.Agent.Task)
		seenTool = seenTool || (entry.Role == "tool" && strings.Contains(entry.Text, "VERBOSE_SECRET_NOISE"))
		seenReply = seenReply || (entry.Role == "assistant" && entry.Text == history.Agent.Summary)
	}
	if !seenTask || !seenTool || !seenReply {
		t.Fatal("child history did not contain the delegated task, tool result and final reply")
	}
	var other app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": ws, "profileId": mainProfile.ID}, &other)
	for _, suffix := range []string{"", "/events"} {
		req, err := http.NewRequest("GET", api.URL+"/v1/sessions/"+other.ID+"/subagents/"+history.Agent.ID+suffix, nil)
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
			t.Fatalf("child record escaped its session: %d", res.StatusCode)
		}
	}

	// Part B: Cancel parent run while subagent is running -> subagent stops in < 1s.
	var cancelRun app.Run
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-cancel", "input": "CANCEL_SUBAGENT_TEST"}, &cancelRun)
	select {
	case <-cancelSubStart:
	case <-time.After(3 * time.Second):
		t.Fatal("subagent did not start")
	}
	var during app.Snapshot
	call(t, api.URL, "GET", base, nil, &during)
	if len(during.Subagents) != 2 || during.Partial.Text != "" {
		t.Fatal("child stream appeared in the parent partial")
	}
	livePath := base + "/subagents/" + during.Subagents[1].ID
	var live app.SubagentSnapshot
	call(t, api.URL, "GET", livePath, nil, &live)
	if live.Agent.Phase != "running" || live.After == 0 {
		t.Fatalf("child unavailable while running: %+v", live.Agent)
	}
	readEventFrames(t, api.URL, livePath, live.After, func(payload []byte) bool {
		var p app.Partial
		if err := json.Unmarshal(payload, &p); err != nil {
			t.Fatal(err)
		}
		return p.RunID == live.Agent.ID && p.Text == "Review in progress" && p.Phase == "streaming"
	})
	start := time.Now()
	call(t, api.URL, "POST", "/runs/"+cancelRun.ID+"/cancel", nil, nil)
	select {
	case <-cancelSubDone:
	case <-time.After(time.Second):
		t.Fatal("subagent did not cascade-cancel within 1 second")
	}
	var cancelSnap app.Snapshot
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		call(t, api.URL, "GET", base, nil, &cancelSnap)
		if len(cancelSnap.Runs) >= 2 && cancelSnap.Runs[1].State == "cancelled" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	elapsed := time.Since(start)
	if elapsed >= time.Second {
		t.Fatalf("cascade cancellation took %v, want < 1s", elapsed)
	}
	if len(cancelSnap.Runs) < 2 || cancelSnap.Runs[1].State != "cancelled" {
		t.Fatalf("expected cancelled parent run, got %+v", cancelSnap.Runs)
	}
	if len(cancelSnap.Subagents) < 2 || cancelSnap.Subagents[1].Phase != "cancelled" {
		t.Fatalf("expected cancelled subagent event, got %+v", cancelSnap.Subagents)
	}
	readEvents(t, api.URL, livePath, live.After, func(event app.Event) bool {
		var status app.SubagentEvent
		if event.Type != "subagent.updated" || event.ID <= live.After {
			t.Fatalf("unexpected resumed child event: %+v", event)
		}
		if err := json.Unmarshal(event.Data, &status); err != nil || status.Phase != "cancelled" {
			t.Fatalf("child terminal event: %+v (%v)", status, err)
		}
		return true
	})

	stop()
	_, reopened, stopReopened := startBackend(t, dbPath, nil)
	defer stopReopened()
	var replay app.SubagentSnapshot
	call(t, reopened.URL, "GET", historyPath, nil, &replay)
	if replay.After != history.After || len(replay.Events) != len(history.Events) || replay.Agent.Summary != history.Agent.Summary {
		t.Fatal("child history changed after restarting the daemon")
	}
}

// TestM4ForkIndependentBranchesAndSteeringSkipsRemainingCalls verifies M4.4:
// - /fork from a historical message seq creates an independent branch with shared prefix
// - Subsequent turns on original and forked sessions diverge cleanly
// - Steering input skips remaining unstarted tool calls in the current turn and
//   immediately reaches the next model turn.
func TestM4ForkIndependentBranchesAndSteeringSkipsRemainingCalls(t *testing.T) {
	ws := t.TempDir()
	var (
		steerHitFirst = make(chan struct{}, 1)
		steerSent     = make(chan struct{})
		steerTurn     atomic.Int32
	)

	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		w.Header().Set("Content-Type", "text/event-stream")

		if strings.Contains(body, "STEER_TEST") {
			switch steerTurn.Add(1) {
			case 1:
				// Emit TWO write calls in one turn!
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":["+
					"{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"first.txt\\\",\\\"new\\\":\\\"one\\\\n\\\",\\\"create\\\":true}\"}},"+
					"{\"index\":1,\"id\":\"c2\",\"type\":\"function\",\"function\":{\"name\":\"edit_file\",\"arguments\":\"{\\\"path\\\":\\\"second.txt\\\",\\\"new\\\":\\\"two\\\\n\\\",\\\"create\\\":true}\"}}"+
					"]},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
			case 2:
				if !strings.Contains(body, "STOP and write steered.txt") {
					t.Errorf("turn 2 did not receive steering instruction: %s", body)
				}
				if !strings.Contains(body, "steering instruction") {
					t.Errorf("turn 2 did not receive not_started skip result for call 2: %s", body)
				}
				streamCall(w, "edit_file", `{"path":"steered.txt","new":"steered\n","create":true}`)
			case 3:
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"steered ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			default:
				t.Errorf("unexpected steer turn %d", steerTurn.Load())
			}
			return
		}

		// Simple echo replies for fork test turns.
		reply := "reply-default"
		switch {
		case strings.Contains(body, "branch-B-next"):
			reply = "reply-B"
		case strings.Contains(body, "branch-A-next"):
			reply = "reply-A"
		case strings.Contains(body, "turn-3"):
			reply = "reply-3"
		case strings.Contains(body, "turn-2"):
			reply = "reply-2"
		case strings.Contains(body, "turn-1"):
			reply = "reply-1"
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n", reply)
	}))
	defer cloud.Close()

	svc, api, stop := startBackend(t, filepath.Join(t.TempDir(), "state.sqlite"), nil)
	defer stop()

	// Synchronize steering submission while call 1 (first.txt) is in progress.
	svc.SetBeforeToolCall(func(ctx context.Context, ch agent.Check) (agent.Decision, error) {
		if ch.Call.Name == "edit_file" && strings.Contains(string(ch.Call.Args), "first.txt") {
			select {
			case steerHitFirst <- struct{}{}:
			default:
			}
			select {
			case <-steerSent:
			case <-ctx.Done():
				return agent.Decision{}, ctx.Err()
			}
		}
		return agent.Decision{Verdict: agent.Allow}, nil
	})

	var profile app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{"profile": app.Profile{
		Name: "p", Protocol: "chat-completions", URL: cloud.URL, Model: "m",
	}}, &profile)

	// Part A: Fork from turn 2 after 3 turns.
	var sessA app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": ws, "title": "Main", "profileId": profile.ID}, &sessA)
	for i := 1; i <= 3; i++ {
		call(t, api.URL, "POST", "/sessions/"+sessA.ID+"/runs", map[string]string{
			"submissionId": fmt.Sprintf("t%d", i),
			"input":        fmt.Sprintf("turn-%d", i),
		}, nil)
		wait(t, api.URL, "/sessions/"+sessA.ID)
	}
	snapA := wait(t, api.URL, "/sessions/"+sessA.ID)
	var turn2Seq int64
	for _, msg := range snapA.Messages {
		if msg.Role == "assistant" && msg.Text == "reply-2" {
			turn2Seq = msg.Seq
		}
	}
	if turn2Seq == 0 {
		t.Fatalf("could not find turn 2 reply in %+v", snapA.Messages)
	}

	var sessB app.Session
	call(t, api.URL, "POST", "/sessions/"+sessA.ID+"/fork", map[string]any{
		"throughSeq": turn2Seq, "title": "Branch B",
	}, &sessB)
	if sessB.ParentID != sessA.ID || sessB.ForkSeq != turn2Seq || sessB.Title != "Branch B" {
		t.Fatalf("unexpected forked session metadata: %+v", sessB)
	}

	// Advance both sessions along divergent paths.
	call(t, api.URL, "POST", "/sessions/"+sessA.ID+"/runs", map[string]string{"submissionId": "a4", "input": "branch-A-next"}, nil)
	call(t, api.URL, "POST", "/sessions/"+sessB.ID+"/runs", map[string]string{"submissionId": "b3", "input": "branch-B-next"}, nil)
	snapAFinal := wait(t, api.URL, "/sessions/"+sessA.ID)
	snapBFinal := wait(t, api.URL, "/sessions/"+sessB.ID)

	var textsA, textsB []string
	for _, m := range snapAFinal.Messages {
		textsA = append(textsA, m.Text)
	}
	for _, m := range snapBFinal.Messages {
		textsB = append(textsB, m.Text)
	}
	joinedA, joinedB := strings.Join(textsA, "|"), strings.Join(textsB, "|")
	if !strings.Contains(joinedA, "turn-3") || !strings.Contains(joinedA, "branch-A-next") || strings.Contains(joinedA, "branch-B-next") {
		t.Fatalf("original session history corrupted: %s", joinedA)
	}
	if !strings.Contains(joinedB, "turn-1") || !strings.Contains(joinedB, "reply-2") || !strings.Contains(joinedB, "branch-B-next") || strings.Contains(joinedB, "turn-3") || strings.Contains(joinedB, "branch-A-next") {
		t.Fatalf("forked session history not independent: %s", joinedB)
	}

	// Part B: Steering skips call 2 (second.txt) and steers turn 2 immediately.
	var steerSess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]any{"workspace": ws, "title": "Steer", "profileId": profile.ID}, &steerSess)
	var steerRun app.Run
	call(t, api.URL, "POST", "/sessions/"+steerSess.ID+"/runs", map[string]string{"submissionId": "st-1", "input": "STEER_TEST"}, &steerRun)
	select {
	case <-steerHitFirst:
	case <-time.After(3 * time.Second):
		t.Fatal("call 1 did not start")
	}
	var accepted app.RunInput
	call(t, api.URL, "POST", "/runs/"+steerRun.ID+"/inputs", map[string]string{
		"submissionId": "steer-in-1",
		"input":        "STOP and write steered.txt",
		"kind":         "steering",
	}, &accepted)
	if accepted.Kind != "steering" {
		t.Fatalf("accepted input kind = %q, want steering", accepted.Kind)
	}
	close(steerSent)

	steerSnap := wait(t, api.URL, "/sessions/"+steerSess.ID)
	if steerSnap.Runs[0].State != "completed" {
		t.Fatalf("steered run failed: %+v", steerSnap.Runs[0])
	}
	if _, err := os.Stat(filepath.Join(ws, "first.txt")); err != nil {
		t.Fatalf("first.txt should exist: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "second.txt")); !os.IsNotExist(err) {
		t.Fatalf("second.txt should have been skipped by steering!")
	}
	if _, err := os.Stat(filepath.Join(ws, "steered.txt")); err != nil {
		t.Fatalf("steered.txt should exist: %v", err)
	}
	if len(steerSnap.Tools) != 3 || steerSnap.Tools[0].State != "completed" || steerSnap.Tools[1].State != "not_started" || steerSnap.Tools[2].State != "completed" {
		t.Fatalf("unexpected tool states after steering: %+v", steerSnap.Tools)
	}
}
