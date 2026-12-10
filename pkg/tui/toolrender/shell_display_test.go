package toolrender

import (
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

func TestShellHeadlinePrefersDescriptionAndTrimsLeadingCd(t *testing.T) {
	reg := NewLocalizedRegistry(i18n.ZhCN)

	// Model-provided intent description takes priority (OpenCode / Claude Code pattern).
	lbl, hasDesc := reg.ShellHeadline(CallInfo{
		Name: "shell",
		Args: map[string]any{
			"command":     "cd /Users/dql/cobo && go test -race ./pkg/tui/...",
			"description": "运行 TUI 竞态测试",
		},
	})
	if !hasDesc || lbl != "运行 TUI 竞态测试" {
		t.Fatalf("expected explicit description headline, got (%q, %v)", lbl, hasDesc)
	}

	// Without description, strips redundant leading `cd ... && ` cleanly.
	lbl2, hasDesc2 := reg.ShellHeadline(CallInfo{
		Name: "shell",
		Args: map[string]any{
			"command": "cd /Users/dql/cobo && go test -race ./pkg/tui/render",
		},
	})
	if hasDesc2 || lbl2 != "$ go test -race ./pkg/tui/render" {
		t.Fatalf("expected trimmed command fallback, got (%q, %v)", lbl2, hasDesc2)
	}
}

func TestIsTypedReadOnlyNeverGuessesShell(t *testing.T) {
	reg := NewLocalizedRegistry(i18n.ZhCN)

	for _, name := range []string{"read_file", "search", "grep", "glob", "list_files", "git_diff", "todo"} {
		if !reg.IsTypedReadOnly(CallInfo{Name: name}) {
			t.Fatalf("expected typed read-only tool %q to return true", name)
		}
	}
	for _, name := range []string{"shell", "bash", "edit_file", "apply_patch", "run_subagent"} {
		if reg.IsTypedReadOnly(CallInfo{Name: name, Args: map[string]any{"command": "ls -la"}}) {
			t.Fatalf("expected %q NOT to be guessed as typed read-only", name)
		}
	}
}

func TestOutcomeEchoFromActualOutput(t *testing.T) {
	reg := NewLocalizedRegistry(i18n.ZhCN)

	testCall := CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "go test ./pkg/tui/..."},
		Result: "ok  \tgithub.com/xcfyl/cobo/pkg/tui/render\t0.14s\nok  \tgithub.com/xcfyl/cobo/pkg/tui/scene\t0.21s\n",
	}
	if echo := reg.OutcomeEcho(testCall); !strings.Contains(echo, "2 个包通过") {
		t.Fatalf("expected 2 packages passed echo, got %q", echo)
	}

	singleLine := CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "git rev-parse --short HEAD"},
		Result: "746743b\n",
	}
	if echo := reg.OutcomeEcho(singleLine); echo != "746743b" {
		t.Fatalf("expected single-line echo, got %q", echo)
	}

	failCall := CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "ls /Users/dql"},
		Result: "ls: /Users/dql: Operation not permitted\n",
		Failed: true,
	}
	if echo := reg.OutcomeEcho(failCall); !strings.Contains(echo, "Operation not permitted") {
		t.Fatalf("expected failure error echo, got %q", echo)
	}
}
