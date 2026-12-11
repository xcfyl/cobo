package sqlite

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
)

func TestM65FTS5TodosRatioAndQuestionApproval(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sess := app.Session{ID: "s1", Title: "FTS Test", Workspace: "/tmp/proj", Mode: "workspace-write"}
	if err := st.Create(sess); err != nil {
		t.Fatal(err)
	}
	r, err := st.Submit(sess.ID, "sub1", "Fix ErrOutputLimit during 审批规则 validation", nil, app.Profile{ID: "p1", Name: "mock", Model: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Reply(r, agent.Message{
		Role:  "assistant",
		Text:  "Investigating ringbuffer wrap-around and 沙箱策略.",
		Calls: []agent.Call{{ID: "c1", Name: "ask_user", Args: []byte(`{"questions":[{"question":"Target?"}]}`)}},
	}); err != nil {
		t.Fatal(err)
	}

	// English FTS5 hit
	hits, err := st.SearchMessages("ringbuffer", "", 5)
	if err != nil || len(hits) != 1 || !strings.Contains(hits[0].Snippet, "ringbuffer") {
		t.Fatalf("english FTS5 search failed: %+v (%v)", hits, err)
	}
	// Chinese substring search fallback
	zhHits, err := st.SearchMessages("审批", "", 5)
	if err != nil || len(zhHits) != 1 || !strings.Contains(zhHits[0].Snippet, "审批") {
		t.Fatalf("chinese search failed: %+v (%v)", zhHits, err)
	}
	// Workspace filter
	none, err := st.SearchMessages("ringbuffer", "/tmp/other", 5)
	if err != nil || len(none) != 0 {
		t.Fatalf("expected 0 hits for other workspace, got %+v (%v)", none, err)
	}

	// Todos persistence + snapshot hydration
	todos := []app.TodoItem{
		{ID: "1", Content: "Audit sandbox", Status: "completed"},
		{ID: "2", Content: "Run tests", Status: "in_progress"},
	}
	if err := st.SaveTodos(r, todos); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveTokenRatio(sess.ID, 1.35); err != nil {
		t.Fatal(err)
	}
	ratio, err := st.TokenRatio(sess.ID)
	if err != nil || ratio != 1.35 {
		t.Fatalf("ratio = %v (%v), want 1.35", ratio, err)
	}

	// Question-kind approval
	if _, err := st.Claim(nil); err != nil {
		t.Fatal(err)
	}
	apprID, err := st.Await(r, agent.Call{ID: "c1", Name: "ask_user", Args: []byte(`{}`)}, agent.ApprovalRequest{
		Reason: "Clarification needed",
		Kind:   "question",
	})
	if err != nil || apprID == "" {
		t.Fatalf("Await failed: %q %v", apprID, err)
	}
	snap, err := st.Snapshot(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Todos) != 2 || snap.Todos[1].Status != "in_progress" {
		t.Fatalf("snapshot todos: %+v", snap.Todos)
	}
	if len(snap.Approvals) != 1 || snap.Approvals[0].Kind != "question" {
		t.Fatalf("snapshot approval kind: %+v", snap.Approvals)
	}
	// Roll up subagent usage
	if err := st.AddRunUsage(r, agent.Usage{InputTokens: 500, OutputTokens: 120}); err != nil {
		t.Fatal(err)
	}
	updatedRun, err := st.Run(r.ID)
	if err != nil || updatedRun.Usage == nil || updatedRun.Usage.InputTokens != 500 {
		t.Fatalf("AddRunUsage failed: %+v (%v)", updatedRun.Usage, err)
	}
}
