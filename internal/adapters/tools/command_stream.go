package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"cobo.local/agent/internal/agent"
)

const outputLimitPerStream = 64 << 10

type commandTool struct{ dir string }

func (t commandTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "run_command",
		Description: "Run a program with explicit arguments in the selected workspace. Use it for project builds and tests.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"program":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"timeoutSeconds":{"type":"integer","minimum":1,"maximum":300}},"required":["program","args"],"additionalProperties":false}`),
	}
}

func (t commandTool) Run(ctx context.Context, data json.RawMessage) (string, error) {
	output, _, err := t.RunStreaming(ctx, data, nil)
	return output, err
}

func (t commandTool) RunStreaming(ctx context.Context, data json.RawMessage, sink agent.OutputSink) (string, *agent.Execution, error) {
	var args struct {
		Program        string
		Args           []string
		TimeoutSeconds int
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return "", nil, fmt.Errorf("arguments: %w", err)
	}
	if args.Program == "" || len(args.Args) > 128 {
		return "", nil, errors.New("provide a program and a bounded argument list")
	}
	timeout := args.TimeoutSeconds
	if timeout == 0 {
		timeout = 90
	}
	if timeout < 1 || timeout > 300 {
		return "", nil, errors.New("timeout must be 1–300 seconds")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	return streamCommand(ctx, t.dir, args.Program, args.Args, sink)
}

type capturedStream struct {
	name      agent.OutputStream
	bytes     int
	pending   []byte
	truncated bool
}

type commandCapture struct {
	mu          sync.Mutex
	chunks      []agent.OutputChunk
	truncated   bool
	reported    bool
	modelOutput bounded
}

type captureWriter struct {
	capture *commandCapture
	stream  capturedStream
}

func (w *captureWriter) Write(data []byte) (int, error) {
	c := w.capture
	c.mu.Lock()
	defer c.mu.Unlock()
	if !w.stream.truncated {
		w.captureText(append(w.stream.pending, data...), false)
	}
	return len(data), nil
}

// os/exec reads bytes, so a UTF-8 rune can straddle two writes of the same pipe.
func (w *captureWriter) captureText(data []byte, final bool) {
	stream, c := &w.stream, w.capture
	stream.pending = nil
	if !final && len(data) > 0 {
		i := len(data) - 1
		for i > 0 && len(data)-i < utf8.UTFMax && !utf8.RuneStart(data[i]) {
			i--
		}
		if !utf8.FullRune(data[i:]) {
			stream.pending = append([]byte(nil), data[i:]...)
			data = data[:i]
		}
	}
	text := strings.ToValidUTF8(string(data), "\uFFFD")
	left := outputLimitPerStream - stream.bytes
	if len(text) > left {
		c.truncated, stream.truncated = true, true
		stream.pending = nil
		for left > 0 && !utf8.RuneStart(text[left]) {
			left--
		}
		text = text[:left]
	}
	if text == "" {
		return
	}
	stream.bytes += len(text)
	_, _ = c.modelOutput.Write([]byte(text))
	if last := len(c.chunks) - 1; last >= 0 && c.chunks[last].Stream == stream.name {
		c.chunks[last].Text += text
	} else {
		c.chunks = append(c.chunks, agent.OutputChunk{Stream: stream.name, Text: text})
	}
}

func (c *commandCapture) flush(sink agent.OutputSink) error {
	c.mu.Lock()
	chunks, truncated := c.chunks, c.truncated
	changed := len(chunks) > 0 || c.reported != truncated
	c.chunks, c.reported = nil, truncated
	c.mu.Unlock()
	if sink == nil || !changed {
		return nil
	}
	return sink(chunks, truncated)
}

func streamCommand(ctx context.Context, dir, program string, args []string, sink agent.OutputSink) (string, *agent.Execution, error) {
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := newCommand(execCtx, dir, program, args...)
	capture := &commandCapture{}
	out := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stdout}}
	stderr := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stderr}}
	cmd.Stdout, cmd.Stderr = out, stderr
	started := time.Now()
	if err := cmd.Start(); err != nil {
		result := &agent.Execution{DurationMs: time.Since(started).Milliseconds(), Outcome: "start_failed", Error: err.Error()}
		if ctx.Err() != nil {
			result.Outcome, result.Error = cancelledOutcome(ctx.Err()), ctx.Err().Error()
			err = ctx.Err()
		}
		return "", result, err
	}

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var runErr, outputErr error
wait:
	for {
		select {
		case runErr = <-waited:
			break wait
		case <-tick.C:
			if outputErr = capture.flush(sink); outputErr != nil {
				cancel()
				runErr = <-waited
				break wait
			}
		}
	}
	duration := time.Since(started).Milliseconds()
	// Wait joins the pipe-copy goroutines. There are no concurrent writes below.
	out.captureText(out.stream.pending, true)
	stderr.captureText(stderr.stream.pending, true)
	if outputErr == nil {
		outputErr = capture.flush(sink)
	}
	info := &agent.Execution{DurationMs: duration, Outcome: "exited", Truncated: capture.truncated}
	if cmd.ProcessState != nil {
		if code := cmd.ProcessState.ExitCode(); code >= 0 {
			info.ExitCode = &code
		} else {
			info.Outcome = "signaled"
		}
	}
	switch {
	case outputErr != nil:
		info.Outcome = "output_error"
		runErr = fmt.Errorf("record command output: %w", outputErr)
	case runErr != nil && ctx.Err() != nil:
		runErr, info.Outcome = ctx.Err(), cancelledOutcome(ctx.Err())
	case errors.Is(runErr, exec.ErrWaitDelay):
		info.Outcome = "output_error"
	}
	if runErr != nil {
		info.Error = runErr.Error()
	}
	if capture.truncated {
		capture.modelOutput.discarded = true
	}
	return capture.modelOutput.text(), info, runErr
}

func cancelledOutcome(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed_out"
	}
	return "cancelled"
}
