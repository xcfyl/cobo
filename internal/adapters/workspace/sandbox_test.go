package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltPolicyGeneration(t *testing.T) {
	ws := t.TempDir()
	ro, err := SeatbeltPolicy(ws, ModeReadOnly, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ro, "(deny file-write*)") || !strings.Contains(ro, ws) || !strings.Contains(ro, "(deny network*)") {
		t.Fatalf("unexpected read-only policy:\n%s", ro)
	}

	ww, err := SeatbeltPolicy(ws, ModeWorkspaceWrite, "/private/tmp/cobo-test", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ww, "(deny file-write*)") || strings.Contains(ww, "(subpath \"/private/tmp\")") ||
		!strings.Contains(ww, "(subpath \"/private/tmp/cobo-test\")") || !strings.Contains(ww, "(deny network*)") {
		t.Fatalf("unexpected workspace-write policy:\n%s", ww)
	}

	netOn, err := SeatbeltPolicy(ws, ModeWorkspaceWrite, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(netOn, "(deny network*)") {
		t.Fatalf("network-enabled policy should not deny network:\n%s", netOn)
	}
}

func TestSandboxBlocksHostWriteAndAllowsWorkspaceBuild(t *testing.T) {
	if !SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	// Put workspace and an outside target in distinct directories.
	ws := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "blocked.txt")

	// 1) Attempting to write to the outside target must be denied.
	out, info, err := StreamCommandWithOptions(context.Background(), ws, "sh", []string{"-c", "echo evil > " + outsideFile}, CommandOptions{
		Sandbox: ModeWorkspaceWrite,
	}, nil)
	if strings.Contains(out, "sandbox_apply") {
		t.Skip("nested sandbox-exec disallowed by parent sandbox")
	}
	if err == nil || info == nil || info.Sandbox != ModeWorkspaceWrite || info.Outcome != "exited" {
		t.Fatalf("expected sandbox denial: out=%q info=%+v err=%v", out, info, err)
	}
	if _, statErr := os.Stat(outsideFile); !os.IsNotExist(statErr) {
		t.Fatalf("host file outside workspace should not have been created: %v", statErr)
	}

	// 2) Writing inside workspace and running `go test ./...` must succeed under workspace-write.
	for name, body := range map[string]string{
		"go.mod":      "module example.org/sbtest\n\ngo 1.25.0\n",
		"sum.go":      "package sbtest\n\nfunc Sum(a, b int) int { return a + b }\n",
		"sum_test.go": "package sbtest\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) { if Sum(2, 3) != 5 { t.Fatal(\"bad\") } }\n",
	} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	out, info, err = StreamCommandWithOptions(context.Background(), ws, "go", []string{"test", "./..."}, CommandOptions{
		Sandbox: ModeWorkspaceWrite,
	}, nil)
	if err != nil || info == nil || info.Sandbox != ModeWorkspaceWrite || info.SandboxDenied || !strings.Contains(out, "ok") {
		t.Fatalf("workspace go test failed under sandbox: out=%q info=%+v err=%v", out, info, err)
	}

	// 3) read-only mode denies writing even inside the workspace.
	out, info, err = StreamCommandWithOptions(context.Background(), ws, "sh", []string{"-c", "echo no > inside.txt"}, CommandOptions{
		Sandbox: ModeReadOnly,
	}, nil)
	if err == nil || info == nil || info.Sandbox != ModeReadOnly || !info.SandboxDenied {
		t.Fatalf("read-only mode should block workspace writes: out=%q info=%+v err=%v", out, info, err)
	}
}

func TestSandboxFilesystemReadAllowlist(t *testing.T) {
	if !SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	ws, allowed, private := t.TempDir(), t.TempDir(), t.TempDir()
	home := filepath.Join(ws, "cobo-home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{ws, allowed, private, home} {
		if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte("visible"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(private, "fixture"), filepath.Join(ws, "outside")); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{ModeReadOnly, ModeWorkspaceWrite} {
		t.Run(mode, func(t *testing.T) {
			command := `set -e
test "$(cat fixture)" = visible
test "$(cat "$1/fixture")" = visible
for file in "$2/fixture" outside "$3/fixture"; do
  if cat "$file" >/dev/null 2>&1; then exit 8; fi
done
if (printf forbidden > "$1/new-file") 2>/dev/null; then exit 9; fi
printf verified`
			out, _, err := StreamCommandWithOptions(t.Context(), ws, "/bin/sh",
				[]string{"-c", command, "probe", allowed, private, home}, CommandOptions{
					Sandbox: mode, HomeDir: home, ExtraReadDirs: []string{allowed, home},
				}, nil)
			if err != nil || out != "verified" {
				t.Fatalf("strict filesystem reads: %q, %v", out, err)
			}
		})
	}
}

func TestSandboxDeniesCredentialsWorktreeAndProtectedDirs(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	wt := filepath.Join(home, "worktrees", "wt-1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	credFile := filepath.Join(home, "credentials.json")
	if err := os.WriteFile(credFile, []byte(`{"secret":"top-secret-token"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Verify generated policies explicitly contain credential & .git/.cobo rules.
	polWS, err := SeatbeltPolicyWithOptions(ws, "", CommandOptions{Sandbox: ModeWorkspaceWrite, HomeDir: home})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(polWS, "(deny file-read*") || !strings.Contains(polWS, ".git") || !strings.Contains(polWS, ".cobo") {
		t.Fatalf("expected credential read deny and .git/.cobo write deny in policy:\n%s", polWS)
	}
	polWT, err := SeatbeltPolicyWithOptions(wt, "", CommandOptions{Sandbox: ModeWorkspaceWrite, HomeDir: home})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(polWT, home) || !strings.Contains(polWT, wt) {
		t.Fatalf("expected managed worktree policy to protect Cobo home and allow the worktree:\n%s", polWT)
	}

	if !SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}

	// 1. Normal workspace cannot read COBO_HOME/credentials.json.
	out, info, err := StreamShellWithOptions(context.Background(), ws, "", "cat "+credFile, CommandOptions{
		Sandbox: ModeWorkspaceWrite,
		HomeDir: home,
	}, nil)
	if strings.Contains(out, "sandbox_apply") {
		t.Skip("nested sandbox-exec disallowed by parent sandbox")
	}
	if err == nil || strings.Contains(out, "top-secret-token") || info == nil || !info.SandboxDenied {
		t.Fatalf("expected credentials.json read blocked from workspace: out=%q info=%+v err=%v", out, info, err)
	}

	// 2. Managed worktree inside COBO_HOME/worktrees/ still cannot read COBO_HOME/credentials.json.
	out, info, err = StreamShellWithOptions(context.Background(), wt, "", "cat "+credFile, CommandOptions{
		Sandbox: ModeWorkspaceWrite,
		HomeDir: home,
	}, nil)
	if err == nil || strings.Contains(out, "top-secret-token") || info == nil || info.Outcome != "exited" {
		t.Fatalf("expected credentials.json read blocked from managed worktree: out=%q info=%+v err=%v", out, info, err)
	}
	out, info, err = StreamShellWithOptions(context.Background(), wt, "", "echo run > visible.txt", CommandOptions{
		Sandbox: ModeWorkspaceWrite,
		HomeDir: home,
	}, nil)
	if err != nil {
		t.Fatalf("expected managed worktree write to succeed: out=%q info=%+v err=%v", out, info, err)
	}

	// 3. Cannot write into <ws>/.git/hooks/evil or <ws>/.cobo/evil.
	for _, rel := range []string{".git/hooks/evil", ".cobo/evil"} {
		out, info, err = StreamShellWithOptions(context.Background(), ws, "", "echo pwn > "+rel, CommandOptions{
			Sandbox: ModeWorkspaceWrite,
			HomeDir: home,
		}, nil)
		if err == nil || info == nil || !info.SandboxDenied {
			t.Fatalf("expected write to %s blocked: out=%q info=%+v err=%v", rel, out, info, err)
		}
		if _, statErr := os.Stat(filepath.Join(ws, rel)); !os.IsNotExist(statErr) {
			t.Fatalf("protected file %s must not exist", rel)
		}
	}

	// 4. Normal write inside workspace still succeeds.
	out, info, err = StreamShellWithOptions(context.Background(), ws, "", "echo ok > ok.txt && cat ok.txt", CommandOptions{
		Sandbox: ModeWorkspaceWrite,
		HomeDir: home,
	}, nil)
	if err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("expected normal workspace write to succeed: out=%q info=%+v err=%v", out, info, err)
	}
}
