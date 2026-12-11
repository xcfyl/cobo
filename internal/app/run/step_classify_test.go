package run

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
)

func TestClassifyShellCommand(t *testing.T) {
	cases := []struct {
		cmd    string
		kind   agent.StepKind
		family string
		label  string
		piped  bool
	}{
		{"go test ./...", agent.StepCheck, "go:test", "test", false},
		{"go test -v -cover ./... | tail -n 20", agent.StepCheck, "go:test", "test", true},
		{"go test ./... 2>&1 | grep -E 'PASS|FAIL|coverage'", agent.StepCheck, "go:test", "test", true},
		{"go test ./... > out.log", agent.StepWrite, "go:test", "test", false},
		{"go vet ./...", agent.StepCheck, "go:vet", "lint_vet", false},
		{"go build ./...", agent.StepCheck, "go:build", "build", false},
		{"gofmt -l .", agent.StepCheck, "go:fmt", "format", false},
		{"gofmt -w duration_test.go", agent.StepWrite, "", "format", false},
		{"go version", agent.StepRead, "", "inspect", false},
		{"pytest -q", agent.StepCheck, "python:test", "test", false},
		{"python3 -m pytest tests/", agent.StepCheck, "python:test", "test", false},
		{"node --test pipeline.test.mjs", agent.StepCheck, "node:test", "test", false},
		{"cargo clippy --all-targets", agent.StepCheck, "cargo:clippy", "lint_vet", false},
		{"git status --short", agent.StepRead, "", "git", false},
		{"git checkout -- a.go", agent.StepWrite, "", "git", false},
		{"ls -la", agent.StepRead, "", "inspect", false},
		{"sed -n '1,20p' a.go", agent.StepRead, "", "inspect", false},
		{"sed -i '' 's/a/b/' a.go", agent.StepWrite, "", "other", false},
		{"echo hi > note.txt", agent.StepWrite, "", "other", false},
		{"python3 scripts/custom.py", agent.StepOther, "", "other", false},
	}
	for _, tc := range cases {
		got := ClassifyShellCommand(tc.cmd)
		if got.Kind != tc.kind || got.Family != tc.family || got.Label != tc.label || got.Piped != tc.piped {
			t.Errorf("ClassifyShellCommand(%q) = %+v, want kind=%v family=%q label=%q piped=%v",
				tc.cmd, got, tc.kind, tc.family, tc.label, tc.piped)
		}
	}
}

func TestUpdateWorkLedgerTracksReadsWritesAndCheckStaleness(t *testing.T) {
	entries := []agent.Entry{
		{Seq: 1, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
			{ID: "c1", Name: "read_file", Args: json.RawMessage(`{"path":"duration.go"}`)},
			{ID: "c2", Name: "read_file", Args: json.RawMessage(`{"path":"@spill/out.log"}`)},
			{ID: "c3", Name: "read_file", Args: json.RawMessage(`{"path":"missing.go"}`)},
		}}},
		{Seq: 2, Message: agent.Message{Role: "tool", CallID: "c1", Text: "package dur"}},
		{Seq: 3, Message: agent.Message{Role: "tool", CallID: "c2", Text: "log"}},
		{Seq: 4, Message: agent.Message{Role: "tool", CallID: "c3", Text: "not found", Failed: true}},
		{Seq: 5, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
			{ID: "c4", Name: "shell", Args: json.RawMessage(`{"command":"go test ./..."}`)},
		}}},
		{Seq: 6, Message: agent.Message{Role: "tool", CallID: "c4", Text: "PASS"}},
		{Seq: 7, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
			{ID: "c5", Name: "apply_patch", Args: json.RawMessage(`{"patch":"*** Begin Patch\n*** Add File: duration_test.go\n+package dur\n*** End Patch"}`)},
		}}},
		{Seq: 8, Message: agent.Message{Role: "tool", CallID: "c5", Text: "Applied"}},
	}

	ledger := UpdateWorkLedger(nil, entries)
	if ledger == nil {
		t.Fatal("expected non-nil ledger")
	}
	if !slices.Equal(ledger.Read, []string{"duration.go"}) {
		t.Fatalf("Read = %v, want [duration.go]", ledger.Read)
	}
	if !slices.Equal(ledger.Modified, []string{"duration_test.go"}) {
		t.Fatalf("Modified = %v, want [duration_test.go]", ledger.Modified)
	}
	if len(ledger.Checks) != 1 || ledger.Checks[0] != (agent.CheckRecord{Family: "go:test", Passed: true, Stale: true}) {
		t.Fatalf("Checks after later write = %+v, want stale=true", ledger.Checks)
	}

	// Next compaction with a fresh passing piped test clears stale flag.
	next := UpdateWorkLedger(ledger, []agent.Entry{
		{Seq: 9, Message: agent.Message{Role: "assistant", Calls: []agent.Call{
			{ID: "c6", Name: "shell", Args: json.RawMessage(`{"command":"go test -cover ./... | tail -n 5"}`)},
		}}},
		{Seq: 10, Message: agent.Message{Role: "tool", CallID: "c6", Text: "ok"}},
	})
	if len(next.Checks) != 1 || next.Checks[0] != (agent.CheckRecord{Family: "go:test", Passed: true, Stale: false}) {
		t.Fatalf("Checks after re-verify = %+v, want stale=false", next.Checks)
	}
}
