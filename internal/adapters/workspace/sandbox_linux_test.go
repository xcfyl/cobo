package workspace

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requireLinuxSandbox(t *testing.T) {
	t.Helper()
	if err := probeBubblewrap(); err != nil {
		if os.Getenv("COBO_REQUIRE_LINUX_SANDBOX") == "1" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
}

func TestLinuxSandboxAvailabilityFailsClosed(t *testing.T) {
	if err := probeBubblewrap(); err == nil {
		t.Skip("Bubblewrap is usable on this host")
	}
	ws := t.TempDir()
	for _, mode := range []string{ModeReadOnly, ModeWorkspaceWrite} {
		opts := CommandOptions{Sandbox: mode}
		out, info, err := StreamShellWithOptions(t.Context(), ws, "", "printf ran > marker", opts, nil)
		if err == nil || info.Outcome != "start_failed" {
			t.Fatalf("shell mode %s did not report a launch failure: %q, %+v, %v", mode, out, info, err)
		}
		mgr := NewTerminalManager(ws, opts)
		_, _ = mgr.Start(t.Context(), "/bin/sh", []string{"-c", "printf ran > marker"}, 80, 24)
		mgr.CloseAll()
		if _, err := os.Stat(filepath.Join(ws, "marker")); !os.IsNotExist(err) {
			t.Fatalf("mode %s ran without a sandbox: %v", mode, err)
		}
	}
}

func TestLinuxSandboxMounts(t *testing.T) {
	base := t.TempDir()
	data := filepath.Join(base, "cobo")
	ws := filepath.Join(data, "worktrees", "one")
	gitdir := filepath.Join(ws, ".git")
	sibling := filepath.Join(data, "worktrees", "two")
	for _, dir := range []string{gitdir, sibling} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(gitdir, "hooks"), 0700); err != nil {
		t.Fatal(err)
	}
	mounts, err := linuxSandboxMounts(ws, filepath.Join(base, "scratch"), CommandOptions{
		Sandbox:       ModeWorkspaceWrite,
		HomeDir:       data,
		WritablePaths: []string{sibling, ".git/hooks"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var selected []linuxMount
	for _, m := range mounts {
		if pathWithin(m.path, data) {
			selected = append(selected, m)
		}
	}
	want := []linuxMount{{path: data, kind: linuxMaskedCoboRoot}, {path: ws, kind: linuxWritable}, {path: gitdir, kind: linuxReadOnly}}
	if len(selected) != len(want) {
		t.Fatalf("mounts = %v, want %v", selected, want)
	}
	for i, mount := range selected {
		if mount != want[i] {
			t.Fatalf("mounts = %v, want %v", selected, want)
		}
	}

	t.Run("hide data inside read-only metadata", func(t *testing.T) {
		data := filepath.Join(ws, ".cobo", "data")
		if err := os.MkdirAll(data, 0700); err != nil {
			t.Fatal(err)
		}
		mounts, err := linuxSandboxMounts(ws, filepath.Join(base, "scratch"), CommandOptions{
			Sandbox: ModeWorkspaceWrite,
			HomeDir: data,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range mounts {
			if m.path == data && m.kind == linuxHiddenDir {
				return
			}
		}
		t.Fatalf("Cobo data mask missing from %v", mounts)
	})

	t.Run("metadata symlinks cannot grant access to outside paths", func(t *testing.T) {
		root, outside := t.TempDir(), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, ".git")); err != nil {
			t.Fatal(err)
		}
		if _, err := linuxSandboxMounts(root, "", CommandOptions{Sandbox: ModeWorkspaceWrite}); err == nil {
			t.Fatal("an external metadata symlink should not produce a mount plan")
		}
	})
}

func TestLinuxSandboxNetwork(t *testing.T) {
	if len(os.Args) >= 2 && os.Args[len(os.Args)-2] == "--" {
		c, err := net.DialTimeout("tcp4", os.Args[len(os.Args)-1], time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		return
	}
	requireLinuxSandbox(t)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	for _, allow := range []bool{true, false} {
		out, info, err := StreamCommandWithOptions(t.Context(), ws, executable,
			[]string{"-test.run=^TestLinuxSandboxNetwork$", "--", l.Addr().String()},
			CommandOptions{Sandbox: ModeReadOnly, AllowNetwork: allow, ExtraReadDirs: []string{filepath.Dir(executable)}}, nil)
		if info.Outcome != "exited" || (err == nil) != allow {
			t.Fatalf("allowNetwork=%v: %q, %+v, %v", allow, out, info, err)
		}
	}
}

func TestLinuxSandboxPTY(t *testing.T) {
	requireLinuxSandbox(t)
	ws := t.TempDir()
	mgr := NewTerminalManager(ws, CommandOptions{Sandbox: ModeWorkspaceWrite})
	defer mgr.CloseAll()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	snap, err := mgr.Start(ctx, "/bin/sh", []string{"-c",
		`set -e; test -t 0; test -t 1; stty -echo; stty size < /dev/tty; IFS= read -r line; printf 'input=<%s>\n' "$line"; printf ok > "$TMPDIR/result"; printf done > ./result`,
	}, 83, 29)
	if err != nil || !snap.PTY {
		t.Fatalf("start Linux PTY: %+v, %v", snap, err)
	}
	out := snap.Output
	for snap.Running && !strings.Contains(out, "29 83") && ctx.Err() == nil {
		snap, err = mgr.Read(ctx, snap.ID, 200)
		if err != nil {
			t.Fatal(err)
		}
		out += snap.Output
	}
	if !snap.Running || !strings.Contains(out, "29 83") {
		t.Fatalf("missing PTY size or controlling terminal: %+v, %q", snap, out)
	}
	snap, err = mgr.Write(ctx, snap.ID, "hello\n")
	if err != nil {
		t.Fatal(err)
	}
	out += snap.Output
	for snap.Running && ctx.Err() == nil {
		snap, err = mgr.Read(ctx, snap.ID, 200)
		if err != nil {
			t.Fatal(err)
		}
		out += snap.Output
	}
	if !strings.Contains(out, "input=<hello>") || snap.ExitCode == nil || *snap.ExitCode != 0 {
		t.Fatalf("PTY round trip failed: %+v, %q", snap, out)
	}
	if data, err := os.ReadFile(filepath.Join(ws, "result")); err != nil || string(data) != "done" {
		t.Fatalf("PTY workspace write = %q, %v", data, err)
	}
}
