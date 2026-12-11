package httpapi_test

import (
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

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/protocol"
)

func TestUnifiedWorkbenchEndpoints(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("# Repo Rules\nAlways run make test.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seenBodies []string
	var callNum atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		seenBodies = append(seenBodies, body)
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(body, "side question (/btw)") {
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Side answer: use go test -race.\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20}}\n\ndata: [DONE]\n\n")
			return
		}
		n := callNum.Add(1)
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Reply #%d.\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":500,\"completion_tokens\":80,\"prompt_tokens_details\":{\"cached_tokens\":250}}}\n\ndata: [DONE]\n\n", n)
	}))
	defer cloud.Close()

	_, api, stop := startHomeBackend(t, home)
	defer stop()

	// 1. Daemon health endpoint under /v1/daemon/health
	var health map[string]any
	call(t, api.URL, "GET", "/daemon/health", nil, &health)
	if ready, _ := health["ready"].(bool); !ready {
		t.Fatalf("expected daemon ready=true, got %+v", health)
	}

	// 2. Provider profile + POST /v1/providers/probe
	var prof app.Profile
	call(t, api.URL, "PUT", "/providers", map[string]any{
		"profile": app.Profile{Name: "p1", Protocol: "chat-completions", URL: cloud.URL, Model: "gpt-5", Context: 64000, Output: 4096},
	}, &prof)
	var probe app.Probe
	call(t, api.URL, "POST", "/providers/probe", map[string]any{"profile": prof}, &probe)
	if !probe.Text {
		t.Fatalf("expected probe.Text=true, got %+v", probe)
	}

	// 3. Create session, set /effort, set /goal, run turn 1 and verify both propagate
	var sess app.Session
	call(t, api.URL, "POST", "/sessions", map[string]string{"workspace": ws, "profileId": prof.ID}, &sess)
	base := "/sessions/" + sess.ID

	call(t, api.URL, "PUT", base+"/effort", map[string]string{"effort": "high"}, nil)
	var updatedSess app.Session
	call(t, api.URL, "PUT", base+"/goal", map[string]string{
		"text":      "Make all tests pass",
		"verifyCmd": "go test ./...",
	}, &updatedSess)
	if updatedSess.Goal != "Make all tests pass" || updatedSess.GoalVerify != "go test ./..." || updatedSess.Effort != "high" {
		t.Fatalf("unexpected updated session controls: %+v", updatedSess)
	}

	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-1", "input": "first question"}, nil)
	snap := wait(t, api.URL, base)
	if len(snap.Messages) != 2 {
		t.Fatalf("expected 2 messages after turn 1, got %d", len(snap.Messages))
	}
	mu.Lock()
	turn1Body := seenBodies[len(seenBodies)-1]
	mu.Unlock()
	if !strings.Contains(turn1Body, "Make all tests pass") || !strings.Contains(turn1Body, "go test ./...") {
		t.Fatalf("expected active goal injected into model request, got: %s", turn1Body)
	}
	if !strings.Contains(turn1Body, `"reasoning_effort":"high"`) {
		t.Fatalf("expected session effort=high in model request, got: %s", turn1Body)
	}

	// 4. /btw side question must NOT persist messages into session history
	var btw app.SideAnswer
	call(t, api.URL, "POST", base+"/btw", map[string]string{"question": "what test flag detects races?"}, &btw)
	if !strings.Contains(btw.Answer, "go test -race") {
		t.Fatalf("unexpected /btw answer: %+v", btw)
	}
	call(t, api.URL, "GET", base, nil, &snap)
	if len(snap.Messages) != 2 {
		t.Fatalf("/btw polluted session messages: got %d, want 2", len(snap.Messages))
	}

	// 5. /context breakdown & /cost report
	var ctxBD app.ContextBreakdown
	call(t, api.URL, "GET", base+"/context", nil, &ctxBD)
	if ctxBD.Window != 64000 || len(ctxBD.Segments) < 6 {
		t.Fatalf("unexpected context breakdown: %+v", ctxBD)
	}
	var costRep app.CostReport
	call(t, api.URL, "GET", "/cost?workspace="+ws+"&session="+sess.ID, nil, &costRep)
	if costRep.Session == nil || costRep.Session.Runs != 1 || costRep.Session.InputTokens != 500 || costRep.Session.CacheHitPct != 50 {
		t.Fatalf("unexpected cost report: %+v", costRep)
	}

	// 6. Run turn 2, then /rewind conversation back to turn 1
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-2", "input": "second question"}, nil)
	snap = wait(t, api.URL, base)
	if len(snap.Messages) != 4 {
		t.Fatalf("expected 4 messages after turn 2, got %d", len(snap.Messages))
	}
	var rewindRes app.RewindResult
	call(t, api.URL, "POST", base+"/rewind", map[string]any{
		"target":     "conversation",
		"throughSeq": snap.Messages[1].Seq,
	}, &rewindRes)
	if rewindRes.DeletedMessages != 2 || rewindRes.RestoredPrompt != "second question" {
		t.Fatalf("unexpected conversation rewind result: %+v", rewindRes)
	}
	call(t, api.URL, "GET", base, nil, &snap)
	if len(snap.Messages) != 2 {
		t.Fatalf("expected 2 messages after conversation rewind, got %d", len(snap.Messages))
	}

	// 7. /clear resets context in-place while preserving session ID and goal!
	var clearRes app.ClearResult
	call(t, api.URL, "POST", base+"/clear", nil, &clearRes)
	if clearRes.ClearedThrough != snap.Messages[1].Seq {
		t.Fatalf("unexpected clear boundary: %+v (last seq=%d)", clearRes, snap.Messages[1].Seq)
	}
	call(t, api.URL, "POST", base+"/runs", map[string]string{"submissionId": "sub-3", "input": "fresh start"}, nil)
	snap = wait(t, api.URL, base)
	mu.Lock()
	turn3Body := seenBodies[len(seenBodies)-1]
	mu.Unlock()
	if strings.Contains(turn3Body, "first question") {
		t.Fatalf("cleared conversation leaked old message into post-clear run: %s", turn3Body)
	}
	if !strings.Contains(turn3Body, "Make all tests pass") {
		t.Fatalf("goal should survive /clear: %s", turn3Body)
	}
	if snap.ClearedThrough != clearRes.ClearedThrough {
		t.Fatalf("snapshot missing ClearedThrough: got %d, want %d", snap.ClearedThrough, clearRes.ClearedThrough)
	}

	// Clear goal via DELETE /v1/sessions/{session}/goal
	var clearedSess app.Session
	call(t, api.URL, "DELETE", base+"/goal", nil, &clearedSess)
	if clearedSess.Goal != "" || clearedSess.GoalVerify != "" {
		t.Fatalf("expected goal cleared, got %+v", clearedSess)
	}

	// 8. /memory GET & POST, /agents/roles, /doctor
	var memOv app.MemoryOverview
	call(t, api.URL, "GET", "/memory?workspace="+ws+"&session="+sess.ID, nil, &memOv)
	foundInst := false
	for _, e := range memOv.Entries {
		if e.Kind == "instruction" && strings.Contains(e.Name, "AGENTS.md") {
			foundInst = true
		}
	}
	if !foundInst {
		t.Fatalf("expected AGENTS.md in /memory overview, got %+v", memOv.Entries)
	}
	var savedMem app.MemoryEntry
	call(t, api.URL, "POST", "/memory", app.MemorySaveInput{
		Workspace: ws, Scope: "project", File: "MEMORY.md", Content: "Always prefer pure Go.", Append: true,
	}, &savedMem)
	if !savedMem.Exists || !strings.Contains(savedMem.Preview, "Always prefer pure Go.") {
		t.Fatalf("unexpected saved memory entry: %+v", savedMem)
	}

	var roles []app.AgentRoleInfo
	call(t, api.URL, "GET", "/agents/roles?workspace="+ws+"&session="+sess.ID, nil, &roles)
	if len(roles) < 3 {
		t.Fatalf("expected at least 3 built-in agent roles, got %+v", roles)
	}

	var doc app.DoctorReport
	call(t, api.URL, "GET", "/doctor?workspace="+ws+"&session="+sess.ID, nil, &doc)
	if len(doc.Checks) < 5 {
		t.Fatalf("expected doctor checks, got %+v", doc)
	}

	// Verify protocol headers are emitted on both 200 and 404 responses.
	for _, path := range []string{"/v1/daemon/health", "/v1/does-not-exist"} {
		req, err := http.NewRequest(http.MethodGet, api.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer test-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		info, ok := protocol.FromHeaders(resp.Header)
		if !ok || info.Protocol != protocol.Version || info.Schema != protocol.SchemaHash {
			t.Fatalf("GET %s missing/mismatched protocol headers: ok=%v info=%+v", path, ok, info)
		}
	}
}
