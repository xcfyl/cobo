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
	ro, err := SeatbeltPolicy(ws, ModeReadOnly, "/private/tmp/cobo-ro", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ro, "(deny file-write*)") || !strings.Contains(ro, ws) || !strings.Contains(ro, "(deny network*)") ||
		!strings.Contains(ro, `(subpath "/private/tmp/cobo-ro")`) || strings.Contains(ro, `(subpath "/private/tmp")`) ||
		!strings.Contains(ro, `(literal "/opt/homebrew/etc/gitconfig")`) || !strings.Contains(ro, `(literal "/usr/local/etc/gitconfig")`) {
		t.Fatalf("unexpected read-only policy:\n%s", ro)
	}

	ww, err := SeatbeltPolicy(ws, ModeWorkspaceWrite, "/private/tmp/cobo-test", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ww, "(deny file-write*)") || !strings.Contains(ww, `(subpath "/private/tmp")`) ||
		!strings.Contains(ww, `(subpath "/private/var/tmp")`) || !strings.Contains(ww, `(subpath "/private/tmp/cobo-test")`) ||
		!strings.Contains(ww, "(deny network*)") {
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

func TestSandboxGitHeredocTmpAndLiveModeSwitch(t *testing.T) {
	if !SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	ws := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "dynamic.txt")
	scratch := t.TempDir()

	// Initialize a tiny git repo inside ws (outside sandbox).
	if _, err := RunCommand(context.Background(), ws, "git", "init", "-q"); err != nil {
		t.Skipf("git unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("hello\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. Both read-only and workspace-write run git cleanly without xcrun_db or .gitconfig errors,
	//    and support zsh/sh heredocs via private writable $TMPDIR + TMPPREFIX.
	for _, mode := range []string{ModeReadOnly, ModeWorkspaceWrite} {
		out, info, err := StreamShellWithOptions(context.Background(), ws, "",
			"git --version && git status --short && cat <<'EOF'\nheredoc-ok\nEOF",
			CommandOptions{Sandbox: mode, ScratchDir: scratch}, nil)
		if strings.Contains(out, "sandbox_apply") {
			t.Skip("nested sandbox-exec disallowed by parent sandbox")
		}
		if err != nil {
			t.Fatalf("mode=%s git+heredoc failed: err=%v info=%+v out=%q", mode, err, info, out)
		}
		if !strings.Contains(out, "hello.txt") || !strings.Contains(out, "heredoc-ok") {
			t.Fatalf("mode=%s missing expected git/heredoc output: %q", mode, out)
		}
		if strings.Contains(out, "xcrun_db") || strings.Contains(out, "Operation not permitted") {
			t.Fatalf("mode=%s leaked sandbox warnings in git output: %q", mode, out)
		}
	}

	// 2. Run-scoped ScratchDir persists $TMPDIR files across consecutive shell calls.
	out, _, err := StreamShellWithOptions(context.Background(), ws, "",
		`printf persisted > "$TMPDIR/cross-turn.txt"`,
		CommandOptions{Sandbox: ModeWorkspaceWrite, ScratchDir: scratch}, nil)
	if err != nil {
		t.Fatalf("write to run-scoped $TMPDIR failed: %v (%q)", err, out)
	}
	out, _, err = StreamShellWithOptions(context.Background(), ws, "",
		`cat "$TMPDIR/cross-turn.txt"`,
		CommandOptions{Sandbox: ModeWorkspaceWrite, ScratchDir: scratch}, nil)
	if err != nil || strings.TrimSpace(out) != "persisted" {
		t.Fatalf("read back run-scoped $TMPDIR failed: out=%q err=%v", out, err)
	}

	// 3. /tmp writes succeed in workspace-write and are denied in read-only.
	tmpMarker := filepath.Join("/tmp", "cobo-sb-test-"+filepath.Base(ws))
	defer os.Remove(tmpMarker)
	out, info, err := StreamShellWithOptions(context.Background(), ws, "",
		"echo blocked > "+tmpMarker,
		CommandOptions{Sandbox: ModeReadOnly, ScratchDir: scratch}, nil)
	if err == nil || info == nil || !info.SandboxDenied {
		t.Fatalf("read-only should block /tmp write: out=%q info=%+v err=%v", out, info, err)
	}
	out, info, err = StreamShellWithOptions(context.Background(), ws, "",
		"echo allowed > "+tmpMarker+" && cat "+tmpMarker,
		CommandOptions{Sandbox: ModeWorkspaceWrite, ScratchDir: scratch}, nil)
	if err != nil || !strings.Contains(out, "allowed") {
		t.Fatalf("workspace-write should allow /tmp write: out=%q info=%+v err=%v", out, info, err)
	}

	// 4. Live ModeFunc switching to ModeFullAccess immediately unlocks outside writes & cwd.
	currentMode := ModeReadOnly
	opts := CommandOptions{
		Sandbox:    ModeReadOnly,
		ModeFunc:   func() string { return currentMode },
		ScratchDir: scratch,
	}
	_, info, err = StreamShellWithOptions(context.Background(), ws, "", "echo nope > inside.txt", opts, nil)
	if err == nil || info == nil || !info.SandboxDenied {
		t.Fatalf("expected initial read-only ModeFunc to deny write: info=%+v err=%v", info, err)
	}
	currentMode = ModeFullAccess
	out, info, err = StreamShellWithOptions(context.Background(), ws, outsideDir, "echo full-ok > "+outsideFile+" && pwd", opts, nil)
	if err != nil || info == nil || info.Sandbox != ModeFullAccess {
		t.Fatalf("expected live ModeFunc switch to full-access to succeed: out=%q info=%+v err=%v", out, info, err)
	}
	if data, rErr := os.ReadFile(outsideFile); rErr != nil || strings.TrimSpace(string(data)) != "full-ok" {
		t.Fatalf("outside file content = %q (%v)", string(data), rErr)
	}
}

func TestFullAccessExternalFileToolsAndGuardrails(t *testing.T) {
	wsDir := t.TempDir()
	extDir := t.TempDir()
	coboHome := t.TempDir()

	extFile := filepath.Join(extDir, "hello.go")
	if err := os.WriteFile(extFile, []byte("package ext\n\nconst V = 1\nconst W = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(extDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	extGitCfg := filepath.Join(extDir, ".git", "config")
	if err := os.WriteFile(extGitCfg, []byte("[core]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	credFile := filepath.Join(coboHome, "credentials.json")
	if err := os.WriteFile(credFile, []byte(`{"secret":"nope"}`), 0600); err != nil {
		t.Fatal(err)
	}
	credLink := filepath.Join(extDir, "sneaky-cred.json")
	if err := os.Symlink(credFile, credLink); err != nil {
		t.Fatal(err)
	}

	ws, err := Open(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	full := false
	ws.SetFullAccess(func() bool { return full }, coboHome)

	// 1. In workspace-write (full=false), external paths are rejected everywhere.
	if _, err := ws.ReadFile(extFile, 0, 0, 0); err == nil {
		t.Fatal("expected ReadFile outside workspace to fail when full=false")
	}
	if _, err := ws.WriteFile(context.Background(), WriteOptions{Path: filepath.Join(extDir, "new.txt"), Content: "hi"}); err == nil {
		t.Fatal("expected WriteFile outside workspace to fail when full=false")
	}

	// 2. Flip live full-access predicate to true -> external read/write/edit/patch all work!
	full = true
	dirListing, err := ws.ReadFile(extDir, 0, 0, 0)
	if err != nil || !strings.Contains(dirListing.Text, "hello.go") {
		t.Fatalf("full-access external directory read failed: %v\n%s", err, dirListing.Text)
	}
	// RequireRead still enforced on external existing file before reading.
	if _, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path: extFile, Old: "const V = 1", New: "const V = 2", RequireRead: true,
	}); err == nil || !strings.Contains(err.Error(), "read before edit") {
		t.Fatalf("expected RequireRead on external file before reading, got %v", err)
	}
	readRes, err := ws.ReadFile(extFile, 0, 0, 0)
	if err != nil || !strings.Contains(readRes.Text, "3|const V = 1") {
		t.Fatalf("full-access external ReadFile failed: %v\n%s", err, readRes.Text)
	}
	if _, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path:        extFile,
		Edits:       []EditChange{{Old: "const V = 1", New: "const V = 10"}, {Old: "const W = 2", New: "const W = 20"}},
		RequireRead: true,
	}); err != nil {
		t.Fatalf("full-access external multi-edit failed: %v", err)
	}
	createdPath := filepath.Join(extDir, "sub", "created.txt")
	if _, err := ws.WriteFile(context.Background(), WriteOptions{Path: createdPath, Content: "created\n", RequireRead: true}); err != nil {
		t.Fatalf("full-access external WriteFile failed: %v", err)
	}
	if _, err := ws.ApplyPatchWithOptions(context.Background(), []FilePatch{{
		Path:  createdPath,
		Hunks: []PatchHunk{{Old: "created", New: "patched"}},
	}}, true); err != nil {
		t.Fatalf("full-access external ApplyPatch failed: %v", err)
	}
	if got, err := os.ReadFile(createdPath); err != nil || string(got) != "patched\n" {
		t.Fatalf("patched external content = %q (%v)", string(got), err)
	}

	// 3. Guardrails still strictly block .git metadata and Cobo data/credentials (including symlinks).
	for _, forbidden := range []string{extGitCfg, credFile, credLink} {
		if _, err := ws.ReadFile(forbidden, 0, 0, 0); err == nil {
			t.Fatalf("full-access ReadFile should block %s", forbidden)
		}
		if _, err := ws.WriteFile(context.Background(), WriteOptions{Path: forbidden, Content: "pwn"}); err == nil {
			t.Fatalf("full-access WriteFile should block %s", forbidden)
		}
	}
}
