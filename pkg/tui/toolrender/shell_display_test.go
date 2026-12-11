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

	// Without description, strips redundant leading `cd ... && ` and `cd ...; ` cleanly.
	lbl2, hasDesc2 := reg.ShellHeadline(CallInfo{
		Name: "shell",
		Args: map[string]any{
			"command": "cd /Users/dql/cobo && go test -race ./pkg/tui/render",
		},
	})
	if hasDesc2 || lbl2 != "$ go test -race ./pkg/tui/render" {
		t.Fatalf("expected trimmed && command fallback, got (%q, %v)", lbl2, hasDesc2)
	}
	lbl3, hasDesc3 := reg.ShellHeadline(CallInfo{
		Name: "shell",
		Args: map[string]any{
			"command": "cd /Users/dql/Try/openagent; go test ./internal/cli/ -count=1",
		},
	})
	if hasDesc3 || lbl3 != "$ go test ./internal/cli/ -count=1" {
		t.Fatalf("expected trimmed ; command fallback, got (%q, %v)", lbl3, hasDesc3)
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

func TestOutcomeEchoLinesMultiLineAndWriteCreate(t *testing.T) {
	reg := NewDefaultRegistry()

	// 1..3 short lines stay intact with 0 omitted.
	lines, omitted := reg.OutcomeEchoLines(CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "git status -s"},
		Result: " M pkg/tui/widget/dialog.go\n M pkg/tui/buffer/draw.go\n",
	}, 3)
	if omitted != 0 || len(lines) != 2 || lines[0] != "M pkg/tui/widget/dialog.go" {
		t.Fatalf("expected 2 intact lines, got lines=%v omitted=%d", lines, omitted)
	}

	// >3 lines keep the last 3 and report exact omitted count.
	lines, omitted = reg.OutcomeEchoLines(CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "ls"},
		Result: "line1\nline2\nline3\nline4\nline5\n",
	}, 3)
	if omitted != 2 || len(lines) != 3 || lines[0] != "line3" || lines[2] != "line5" {
		t.Fatalf("expected tail 3 lines + 2 omitted, got lines=%v omitted=%d", lines, omitted)
	}

	// write_file reports created line count cleanly.
	created := reg.OutcomeEcho(CallInfo{
		Name: "write_file",
		Args: map[string]any{"path": "pkg/demo/hello.go", "content": "package demo\n\nfunc Hi() {}\n"},
	})
	if !strings.Contains(created, "hello.go") || !strings.Contains(created, "+3") {
		t.Fatalf("expected created file echo, got %q", created)
	}

	// Internal engine steering notes ([note] ...) must be filtered from Telemetry Well echo.
	filtered, omit := reg.OutcomeEchoLines(CallInfo{
		Name: "shell",
		Args: map[string]any{"command": "go test ./internal/tui"},
		Result: "Error Trace: /tmp/composer_test.go:148\n" +
			"Error Trace: /tmp/composer_test.go:157\n\n" +
			"[note] Verification family \"go:test\" already passed 2 times with no intervening edits.\n",
	}, 3)
	if omit != 0 || len(filtered) != 2 {
		t.Fatalf("expected [note] harness line stripped cleanly, got lines=%v omit=%d", filtered, omit)
	}
	for _, ln := range filtered {
		if strings.Contains(ln, "[note]") {
			t.Fatalf("machine note leaked into user-facing echo: %q", ln)
		}
	}
}
