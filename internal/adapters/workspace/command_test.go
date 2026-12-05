package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"cobo.local/agent/internal/agent"
)

func TestCaptureBoundsEachStreamAndPreservesSplitUTF8(t *testing.T) {
	capture := &commandCapture{}
	stdout := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stdout}}
	stderr := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stderr}}
	character := []byte("中")
	_, _ = stdout.Write(character[:1])
	_, _ = stdout.Write(character[1:])
	_, _ = stdout.Write([]byte(strings.Repeat("文", outputLimitPerStream)))
	_, _ = stderr.Write([]byte("stderr remains visible\n"))
	var stored []agent.OutputChunk
	if err := capture.flush(func(chunks []agent.OutputChunk, truncated bool) error {
		if !truncated {
			t.Fatal("expected a truncation event")
		}
		stored = chunks
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || !strings.HasPrefix(stored[0].Text, "中文") ||
		!utf8.ValidString(stored[0].Text) || len(stored[0].Text) > outputLimitPerStream ||
		stored[1].Stream != agent.Stderr || stored[1].Text != "stderr remains visible\n" {
		t.Fatal("capture did not retain valid text and independent stderr")
	}
}

func TestStreamCancellationAndTimeout(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gotOutput := make(chan struct{}, 1)
	result := make(chan *agent.Execution, 1)
	errs := make(chan error, 1)
	dir := t.TempDir()
	go func() {
		_, info, err := StreamCommand(ctx, dir, "sh", []string{"-c", "printf 'working\\n'; sleep 60"}, func(chunks []agent.OutputChunk, _ bool) error {
			for _, chunk := range chunks {
				if strings.Contains(chunk.Text, "working") {
					gotOutput <- struct{}{}
				}
			}
			return nil
		})
		result <- info
		errs <- err
	}()
	select {
	case <-gotOutput:
	case <-time.After(5 * time.Second):
		t.Fatal("command output did not arrive before exit")
	}
	cancel()
	select {
	case info := <-result:
		if err := <-errs; !errors.Is(err, context.Canceled) || info.Outcome != "cancelled" {
			t.Fatalf("cancellation outcome = %+v, %v", info, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled process did not stop")
	}
	deadline, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer stop()
	_, info, err := StreamCommand(deadline, t.TempDir(), "sleep", []string{"10"}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || info.Outcome != "timed_out" {
		t.Fatalf("timeout outcome = %+v, %v", info, err)
	}
}

func TestCancellingCommandStopsItsChild(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := RunCommand(ctx, dir, "sh", "-c", "(sleep 2; printf stale > late.txt) & touch started.txt; wait")
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command did not reach its fixture")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("command cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled command did not return promptly")
	}
	time.Sleep(2100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("child process outlived cancellation: %v", err)
	}
}
