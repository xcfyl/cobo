package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"cobo.local/agent/internal/agent"
)

const outputLimitPerStream = 64 << 10

type bounded struct {
	data      []byte
	discarded bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := min(len(p), 48000-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.discarded = b.discarded || n < len(p)
	return len(p), nil
}

func (b *bounded) text() string {
	text := strings.ToValidUTF8(string(b.data), "")
	if b.discarded {
		text += "\n[output truncated]"
	}
	return text
}

// Environment returns the curated environment passed to local commands and stdio MCP servers.
func Environment() []string {
	allowed := []string{"HOME", "USER", "PATH", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "TERM", "JAVA_HOME", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "XDG_CACHE_HOME"}
	env := make([]string, 0, len(allowed))
	for _, key := range allowed {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat")
}

func NewCommand(ctx context.Context, dir, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = dir, Environment()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func RunCommand(ctx context.Context, dir, program string, args ...string) (string, error) {
	cmd := NewCommand(ctx, dir, program, args...)
	var output bounded
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return output.text(), err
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

func StreamCommand(ctx context.Context, dir, program string, args []string, sink agent.OutputSink) (string, *agent.Execution, error) {
	return StreamCommandWithOptions(ctx, dir, program, args, CommandOptions{}, sink)
}

func StreamCommandWithOptions(ctx context.Context, dir, program string, args []string, opts CommandOptions, sink agent.OutputSink) (string, *agent.Execution, error) {
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sandboxMode := opts.Sandbox
	var cmd *exec.Cmd
	var cmdTmpDir string
	if sandboxMode == ModeReadOnly || sandboxMode == ModeWorkspaceWrite {
		if !SandboxAvailable() {
			info := &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: errSandboxUnavailable.Error()}
			return "", info, errSandboxUnavailable
		}
		if sandboxMode == ModeWorkspaceWrite {
			if tmp, err := os.MkdirTemp("/private/tmp", "cobo-cmd-*"); err == nil {
				cmdTmpDir = tmp
				defer os.RemoveAll(cmdTmpDir)
			}
		}
		policy, err := SeatbeltPolicy(dir, sandboxMode, cmdTmpDir, opts.AllowNetwork)
		if err != nil {
			info := &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}
			return "", info, err
		}
		sbArgs := make([]string, 0, len(args)+4)
		sbArgs = append(sbArgs, "-p", policy, "--", program)
		sbArgs = append(sbArgs, args...)
		cmd = NewCommand(execCtx, dir, "/usr/bin/sandbox-exec", sbArgs...)
		if cmdTmpDir != "" {
			cmd.Env = withEnvOverride(cmd.Env, "TMPDIR", cmdTmpDir)
		}
	} else {
		cmd = NewCommand(execCtx, dir, program, args...)
	}

	capture := &commandCapture{}
	out := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stdout}}
	stderr := &captureWriter{capture: capture, stream: capturedStream{name: agent.Stderr}}
	cmd.Stdout, cmd.Stderr = out, stderr
	started := time.Now()
	if err := cmd.Start(); err != nil {
		result := &agent.Execution{DurationMs: time.Since(started).Milliseconds(), Outcome: "start_failed", Error: err.Error(), Sandbox: sandboxMode}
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
	info := &agent.Execution{DurationMs: duration, Outcome: "exited", Truncated: capture.truncated, Sandbox: sandboxMode}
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
	text := capture.modelOutput.text()
	if detectSandboxDenial(sandboxMode, text, runErr) {
		info.SandboxDenied = true
		hint := sandboxErrorHint(sandboxMode, opts.AllowNetwork)
		if text != "" {
			text += "\n" + hint
		} else {
			text = hint
		}
	}
	return text, info, runErr
}

func cancelledOutcome(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timed_out"
	}
	return "cancelled"
}
