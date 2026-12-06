package toolrender

import (
	"strings"
	"testing"
)

type customRenderer struct{}

func (customRenderer) Category() Category               { return CatOther }
func (customRenderer) Describe(c CallInfo) string       { return "自定义 " + c.Name }
func (customRenderer) ApprovalHeadline(CallInfo) string { return "确认自定义" }
func (customRenderer) Badge(CallInfo) string            { return "v2" }

func TestDefaultRegistryDescribeBadgeAndApproval(t *testing.T) {
	reg := NewDefaultRegistry()

	editCall := CallInfo{
		Name: "edit_file",
		Args: map[string]any{"path": "auth/session.go", "old": "a\nb\n", "new": "a\nc\nd\n"},
	}
	if got := reg.Describe(editCall); got != "修改 auth/session.go" {
		t.Fatalf("edit describe got %q", got)
	}
	if got := reg.Badge(editCall); got != "+2 -1" {
		t.Fatalf("edit badge got %q", got)
	}
	if got := reg.ApprovalHeadline(editCall); !strings.Contains(got, "修改") {
		t.Fatalf("edit approval got %q", got)
	}

	cmdCall := CallInfo{
		Name:   "run_command",
		Args:   map[string]any{"program": "go", "args": []any{"test", "./..."}},
		Result: "ok 1\nok 2\n",
	}
	if got := reg.Describe(cmdCall); !strings.Contains(got, "go test ./...") {
		t.Fatalf("cmd describe got %q", got)
	}
	if got := reg.Badge(cmdCall); !strings.Contains(got, "2") {
		t.Fatalf("cmd badge got %q", got)
	}

	wrappedShell := CallInfo{
		Name: "run_command",
		Args: map[string]any{"program": "bash", "args": []any{"-lc", "grep -n 'Scrim' -r pkg/tui | head -20"}},
	}
	if got := reg.Describe(wrappedShell); got != "grep -n 'Scrim' -r pkg/tui | head -20" {
		t.Fatalf("expected unwrapped shell script without escaped quotes, got %q", got)
	}

	// Failed calls hide positive stat badges.
	failed := editCall
	failed.Failed = true
	if got := reg.Badge(failed); got != "" {
		t.Fatalf("failed badge should be empty, got %q", got)
	}
}

func TestMCPAndExtensionFallbackAndOverride(t *testing.T) {
	reg := NewDefaultRegistry()
	mcp := CallInfo{Name: "mcp_github_list_prs"}
	if got := reg.Describe(mcp); !strings.Contains(strings.ToLower(got), "github") {
		t.Fatalf("mcp describe got %q", got)
	}
	ext := CallInfo{Name: "ext_lint_check"}
	if got := reg.Describe(ext); got == "" {
		t.Fatal("expected non-empty ext describe")
	}

	reg.Register("ext_lint_check", customRenderer{})
	if got := reg.Describe(ext); got != "自定义 ext_lint_check" {
		t.Fatalf("override describe got %q", got)
	}
	if got := reg.Badge(ext); got != "v2" {
		t.Fatalf("override badge got %q", got)
	}
}

func TestNarrativeSummaryVariants(t *testing.T) {
	reg := NewDefaultRegistry()

	if reg.NarrativeSummary(nil, false) != "" {
		t.Fatal("empty calls should produce empty summary")
	}

	single := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "main.go"}, Result: "a\nb\nc\n", DurationMs: 250},
	}
	s1 := reg.NarrativeSummary(single, false)
	if !strings.Contains(s1, "main.go") || !strings.Contains(s1, "250ms") {
		t.Fatalf("single summary got %q", s1)
	}

	allCmd := []CallInfo{
		{Name: "run_command", Args: map[string]any{"program": "gofmt", "args": []any{"-w", "."}}, DurationMs: 120},
		{Name: "run_command", Args: map[string]any{"program": "go", "args": []any{"vet", "./..."}}, DurationMs: 900},
	}
	s2 := reg.NarrativeSummary(allCmd, false)
	if !strings.Contains(s2, "1.0s") {
		t.Fatalf("all-command summary missing duration: %q", s2)
	}

	mixed := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "a.go"}, DurationMs: 20},
		{Name: "read_file", Args: map[string]any{"path": "b.go"}, DurationMs: 30},
		{Name: "edit_file", Args: map[string]any{"path": "a.go", "old": "1", "new": "2\n3"}, DurationMs: 50},
		{Name: "run_command", Args: map[string]any{"program": "go", "args": []any{"test"}}, DurationMs: 700},
	}
	s3 := reg.NarrativeSummary(mixed, true)
	if !strings.Contains(s3, "2") || !strings.Contains(s3, "a.go") || !strings.Contains(s3, "800ms") {
		t.Fatalf("mixed summary got %q", s3)
	}
}
