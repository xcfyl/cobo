package tools

import (
	"context"
	"errors"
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
		_, info, err := streamCommand(ctx, dir, "sh", []string{"-c", "printf 'working\\n'; sleep 60"}, func(chunks []agent.OutputChunk, _ bool) error {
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
	_, info, err := streamCommand(deadline, t.TempDir(), "sleep", []string{"10"}, nil)
	if !errors.Is(err, context.DeadlineExceeded) || info.Outcome != "timed_out" {
		t.Fatalf("timeout outcome = %+v, %v", info, err)
	}
}
