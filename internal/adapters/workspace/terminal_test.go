package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTerminalManagerInteractiveAndCleanupReapsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	mgr := NewTerminalManager(dir, CommandOptions{})
	defer mgr.CloseAll()

	// 1) Interactive session: start `cat`, write stdin, read incremental output, close.
	started, err := mgr.Start(context.Background(), "cat", nil, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if !started.Running || started.ID == "" {
		t.Fatalf("expected running terminal, got %+v", started)
	}
	afterWrite, err := mgr.Write(context.Background(), started.ID, "hello pty\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(afterWrite.Output, "hello pty") {
		more, err := mgr.Read(context.Background(), started.ID, 500)
		if err != nil || !strings.Contains(afterWrite.Output+more.Output, "hello pty") {
			t.Fatalf("expected echoed output, got %q / %q (%v)", afterWrite.Output, more.Output, err)
		}
	}
	closed, err := mgr.Close(started.ID)
	if err != nil || closed.Running {
		t.Fatalf("close terminal = %+v, %v", closed, err)
	}

	// 2) Background child process tree: verify CloseAll kills child processes with zero orphans.
	bg, err := mgr.Start(context.Background(), "sh", []string{
		"-c", "sleep 60 & echo $! > child.pid; wait",
	}, 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var childPID int
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(filepath.Join(dir, "child.pid"))
		if err == nil {
			if n, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && n > 0 {
				childPID = n
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if childPID == 0 {
		t.Fatalf("background child did not record pid (term=%+v)", bg)
	}

	mgr.CloseAll()

	// Verify child PID no longer exists (ESRCH).
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(childPID, 0); err == syscall.ESRCH {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("orphan child process %d survived TerminalManager.CloseAll()", childPID)
}
