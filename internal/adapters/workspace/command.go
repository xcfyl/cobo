package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/xcfyl/cobo/internal/agent"
)

const (
	outputLimitPerStream = 64 << 10
	defaultHeadLimit     = 14400 // 30% of 48,000
	defaultTailLimit     = 33600 // 70% of 48,000
	modelHeadLimit       = 16 << 10
	modelTailLimit       = 32 << 10
	spillThresholdBytes  = 24000
	spillMaxBytes        = 16 << 20
)

func countLines(text string) int64 {
	if text == "" {
		return 0
	}
	n := int64(strings.Count(text, "\n"))
	if text[len(text)-1] != '\n' {
		n++
	}
	return n
}

func formatTruncationMarker(omitted, totalLines int64, spillRef string) string {
	if spillRef != "" {
		return fmt.Sprintf("\n... [truncated %d bytes / %d total lines; showing head+tail — read full output via read_file(path=%q)] ...\n", omitted, totalLines, spillRef)
	}
	return fmt.Sprintf("\n... [truncated %d bytes / %d total lines; showing head+tail] ...\n", omitted, totalLines)
}

func trimIncompleteUTF8End(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	i := len(b) - 1
	for i > 0 && len(b)-i < utf8.UTFMax && !utf8.RuneStart(b[i]) {
		i--
	}
	if !utf8.FullRune(b[i:]) {
		return b[:i]
	}
	return b
}

func trimIncompleteUTF8Start(b []byte) []byte {
	i := 0
	for i < len(b) && i < utf8.UTFMax && !utf8.RuneStart(b[i]) {
		i++
	}
	return b[i:]
}

func snapHeadNewline(b []byte) []byte {
	win := min(256, len(b)/4)
	if win <= 0 {
		return b
	}
	start := len(b) - win
	if nl := bytes.LastIndexByte(b[start:], '\n'); nl >= 0 && start+nl > 0 {
		return b[:start+nl]
	}
	return b
}

func snapTailNewline(b []byte) []byte {
	win := min(256, len(b)/4)
	if win <= 0 {
		return b
	}
	if nl := bytes.IndexByte(b[:win], '\n'); nl >= 0 && nl+1 < len(b) {
		return b[nl+1:]
	}
	return b
}

// FormatHeadTail keeps ~30% head and ~70% tail of text on valid UTF-8 (and nearby
// newline) boundaries whenever len(text) exceeds maxBytes, inserting a clear
// truncation marker with an optional read_file spill hint.
func FormatHeadTail(text string, maxBytes int, spillRef string) string {
	if len(text) <= maxBytes {
		return text
	}
	totalLines := countLines(text)
	if maxBytes <= 0 {
		if text == "" {
			return ""
		}
		return formatTruncationMarker(int64(len(text)), totalLines, spillRef)
	}
	worstMarker := formatTruncationMarker(int64(len(text)), totalLines, spillRef)
	avail := maxBytes
	if maxBytes > len(worstMarker)+10 {
		avail = maxBytes - len(worstMarker)
	}
	headBudget := avail * 30 / 100
	tailBudget := avail - headBudget

	headEnd := min(headBudget, len(text))
	for headEnd > 0 && !utf8.RuneStart(text[headEnd]) {
		headEnd--
	}
	headEnd = len(trimIncompleteUTF8End([]byte(text[:headEnd])))
	if win := min(256, headEnd/4); win > 0 {
		start := headEnd - win
		if nl := strings.LastIndexByte(text[start:headEnd], '\n'); nl >= 0 && start+nl > 0 {
			headEnd = start + nl
		}
	}

	tailStart := max(0, len(text)-tailBudget)
	for tailStart < len(text) && !utf8.RuneStart(text[tailStart]) {
		tailStart++
	}
	if win := min(256, (len(text)-tailStart)/4); win > 0 {
		if nl := strings.IndexByte(text[tailStart:tailStart+win], '\n'); nl >= 0 && tailStart+nl+1 < len(text) {
			tailStart = tailStart + nl + 1
		}
	}

	if headEnd >= tailStart {
		return text
	}
	omitted := int64(tailStart - headEnd)
	return text[:headEnd] + formatTruncationMarker(omitted, totalLines, spillRef) + text[tailStart:]
}

type headTailBuffer struct {
	headCap      int
	tailCap      int
	head         []byte
	tail         []byte
	tailPos      int
	tailFull     bool
	totalBytes   int64
	newlineCount int64
	lastByte     byte
	hasBytes     bool
}

func (b *headTailBuffer) initDefaults() {
	if b.headCap == 0 && b.tailCap == 0 {
		b.headCap = defaultHeadLimit
		b.tailCap = defaultTailLimit
	}
}

func (b *headTailBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.initDefaults()
	b.totalBytes += int64(len(p))
	b.newlineCount += int64(bytes.Count(p, []byte{'\n'}))
	b.lastByte = p[len(p)-1]
	b.hasBytes = true

	rem := p
	if len(b.head) < b.headCap {
		take := min(len(rem), b.headCap-len(b.head))
		b.head = append(b.head, rem[:take]...)
		rem = rem[take:]
	}
	if len(rem) == 0 || b.tailCap == 0 {
		return len(p), nil
	}
	if len(rem) >= b.tailCap {
		if len(b.tail) != b.tailCap {
			b.tail = make([]byte, b.tailCap)
		}
		copy(b.tail, rem[len(rem)-b.tailCap:])
		b.tailPos = 0
		b.tailFull = true
		return len(p), nil
	}
	if !b.tailFull && len(b.tail)+len(rem) <= b.tailCap {
		b.tail = append(b.tail, rem...)
		if len(b.tail) == b.tailCap {
			b.tailFull = true
			b.tailPos = 0
		}
		return len(p), nil
	}
	if !b.tailFull {
		oldLen := len(b.tail)
		grown := make([]byte, b.tailCap)
		copy(grown, b.tail)
		b.tail = grown
		b.tailPos = oldLen
		b.tailFull = true
	}
	first := min(len(rem), b.tailCap-b.tailPos)
	copy(b.tail[b.tailPos:], rem[:first])
	if first < len(rem) {
		copy(b.tail, rem[first:])
	}
	b.tailPos = (b.tailPos + len(rem)) % b.tailCap
	return len(p), nil
}

func (b *headTailBuffer) tailBytes() []byte {
	if !b.tailFull {
		return b.tail
	}
	out := make([]byte, len(b.tail))
	n := copy(out, b.tail[b.tailPos:])
	copy(out[n:], b.tail[:b.tailPos])
	return out
}

func (b *headTailBuffer) rawJoined() []byte {
	tail := b.tailBytes()
	out := make([]byte, 0, len(b.head)+len(tail))
	out = append(out, b.head...)
	out = append(out, tail...)
	return out
}

func (b *headTailBuffer) overflowed() bool {
	b.initDefaults()
	return b.totalBytes > int64(b.headCap+b.tailCap)
}

func (b *headTailBuffer) totalLines() int64 {
	if !b.hasBytes {
		return 0
	}
	if b.lastByte == '\n' {
		return b.newlineCount
	}
	return b.newlineCount + 1
}

func (b *headTailBuffer) format(spillRef string) string {
	if !b.overflowed() {
		full := strings.ToValidUTF8(string(b.rawJoined()), "")
		if spillRef != "" && len(full) > spillThresholdBytes {
			return FormatHeadTail(full, spillThresholdBytes, spillRef)
		}
		return full
	}
	headRaw := snapHeadNewline(trimIncompleteUTF8End(b.head))
	tailRaw := snapTailNewline(trimIncompleteUTF8Start(b.tailBytes()))
	omitted := b.totalBytes - int64(len(headRaw)) - int64(len(tailRaw))
	if omitted < 0 {
		omitted = 0
	}
	headStr := strings.ToValidUTF8(string(headRaw), "")
	tailStr := strings.ToValidUTF8(string(tailRaw), "")
	return headStr + formatTruncationMarker(omitted, b.totalLines(), spillRef) + tailStr
}

type bounded struct {
	mu  sync.Mutex
	buf headTailBuffer
}

func (b *bounded) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *bounded) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.format("")
}

// Environment returns the curated environment passed to local commands and stdio MCP servers.
func Environment() []string {
	allowed := []string{
		"HOME", "USER", "PATH", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "TERM",
		"JAVA_HOME", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "XDG_CACHE_HOME",
		"CARGO_HOME", "RUSTUP_HOME", "VIRTUAL_ENV", "CONDA_PREFIX", "NVM_DIR",
		"PYENV_ROOT", "PNPM_HOME", "NPM_CONFIG_CACHE", "UV_CACHE_DIR", "PIP_CACHE_DIR",
		"NODE_OPTIONS", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "no_proxy", "DOCKER_HOST", "EDITOR", "CI",
	}
	env := make([]string, 0, len(allowed)+2)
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

// NewCommandWithOptions prepares a non-interactive process inside the workspace
// sandbox. Call cleanup after the process exits or if it fails to start.
func NewCommandWithOptions(ctx context.Context, root, dir, program string, args []string, opts CommandOptions) (*exec.Cmd, func(), error) {
	prepared, err := prepareToolCommand(root, dir, program, args, opts, false)
	if err != nil {
		return nil, nil, err
	}
	cmd := NewCommand(ctx, dir, prepared.program, prepared.args...)
	cmd.Env = prepared.env
	return cmd, prepared.cleanup, nil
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

func safeSpillID(callID string) string {
	var b strings.Builder
	for i := 0; i < len(callID) && b.Len() < 80; i++ {
		c := callID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	id := b.String()
	if id == "" || strings.Trim(id, "_") == "" {
		return "cmd-" + agent.ID()[:12]
	}
	return id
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
	modelOutput headTailBuffer
	spillDir    string
	callID      string
	spillFile   *os.File
	spillRef    string
	spillBytes  int64
	spillFailed bool
}

func newCommandCapture(spillDir, callID string) *commandCapture {
	return &commandCapture{
		modelOutput: headTailBuffer{
			headCap: modelHeadLimit,
			tailCap: modelTailLimit,
		},
		spillDir: strings.TrimSpace(spillDir),
		callID:   callID,
	}
}

func (c *commandCapture) writeSpillChunk(data []byte) {
	if c.spillFile == nil || c.spillBytes >= spillMaxBytes || len(data) == 0 {
		return
	}
	allowed := int(min(int64(len(data)), spillMaxBytes-c.spillBytes))
	n, err := c.spillFile.Write(data[:allowed])
	c.spillBytes += int64(n)
	if err != nil {
		_ = c.spillFile.Close()
		c.spillFile = nil
		c.spillFailed = true
		c.spillRef = ""
	}
}

func (c *commandCapture) recordRaw(data []byte) {
	if len(data) == 0 {
		return
	}
	if c.spillDir != "" && !c.spillFailed {
		if c.spillFile == nil && c.modelOutput.totalBytes+int64(len(data)) > spillThresholdBytes {
			if err := os.MkdirAll(c.spillDir, 0700); err != nil {
				c.spillFailed = true
			} else {
				safeID := safeSpillID(c.callID)
				name := safeID + ".log"
				fullPath := filepath.Join(c.spillDir, name)
				f, err := os.OpenFile(fullPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
				if err != nil {
					c.spillFailed = true
				} else {
					c.spillFile = f
					c.spillRef = "@spill/" + name
					c.writeSpillChunk(c.modelOutput.rawJoined())
				}
			}
		}
		if c.spillFile != nil {
			c.writeSpillChunk(data)
		}
	}
	_, _ = c.modelOutput.Write(data)
}

func (c *commandCapture) closeSpill() {
	c.mu.Lock()
	f := c.spillFile
	c.spillFile = nil
	c.mu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

type captureWriter struct {
	capture *commandCapture
	stream  capturedStream
}

func (w *captureWriter) Write(data []byte) (int, error) {
	c := w.capture
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recordRaw(data)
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
	return streamCommandExec(ctx, dir, dir, program, args, opts, sink)
}

// StreamShellWithOptions runs a non-login shell command rooted at workspaceDir
// (for sandboxing) with optional workspace-relative working directory relCwd.
func StreamShellWithOptions(ctx context.Context, workspaceDir, relCwd, command string, opts CommandOptions, sink agent.OutputSink) (string, *agent.Execution, error) {
	sandboxMode := opts.EffectiveSandbox()
	if strings.TrimSpace(command) == "" {
		err := errors.New("provide a shell command")
		return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}, err
	}
	targetDir := workspaceDir
	if strings.TrimSpace(relCwd) != "" {
		if sandboxMode == ModeFullAccess && (filepath.IsAbs(relCwd) || strings.HasPrefix(relCwd, "~") || !filepath.IsLocal(relCwd)) {
			abs, err := resolveHostPath(workspaceDir, relCwd)
			if err != nil {
				return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}, err
			}
			info, statErr := os.Stat(abs)
			if statErr != nil {
				return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: statErr.Error()}, statErr
			}
			if !info.IsDir() {
				err := fmt.Errorf("cwd %q is not a directory", relCwd)
				return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}, err
			}
			targetDir = abs
		} else {
			clean, err := CleanPath(relCwd)
			if err != nil {
				return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}, err
			}
			root, err := os.OpenRoot(workspaceDir)
			if err != nil {
				return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}, err
			}
			info, statErr := root.Stat(clean)
			_ = root.Close()
			if statErr != nil {
				return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: statErr.Error()}, statErr
			}
			if !info.IsDir() {
				err := fmt.Errorf("cwd %q is not a directory", relCwd)
				return "", &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}, err
			}
			if clean != "." {
				targetDir = filepath.Join(workspaceDir, clean)
			}
		}
	}
	shell := "/bin/sh"
	if runtime.GOOS == "darwin" {
		if info, err := os.Stat("/bin/zsh"); err == nil && !info.IsDir() {
			shell = "/bin/zsh"
		}
	}
	return streamCommandExec(ctx, workspaceDir, targetDir, shell, []string{"-c", command}, opts, sink)
}

func streamCommandExec(ctx context.Context, sandboxRoot, workDir, program string, args []string, opts CommandOptions, sink agent.OutputSink) (string, *agent.Execution, error) {
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	sandboxMode := opts.EffectiveSandbox()
	cmd, cleanup, err := NewCommandWithOptions(execCtx, sandboxRoot, workDir, program, args, opts)
	if err != nil {
		info := &agent.Execution{Outcome: "start_failed", Sandbox: sandboxMode, Error: err.Error()}
		return "", info, err
	}
	defer cleanup()

	capture := newCommandCapture(opts.SpillDir, opts.CallID)
	defer capture.closeSpill()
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
	capture.closeSpill()
	if outputErr == nil {
		outputErr = capture.flush(sink)
	}
	modelTruncated := capture.modelOutput.overflowed() || (capture.spillRef != "" && capture.modelOutput.totalBytes > spillThresholdBytes)
	info := &agent.Execution{
		DurationMs: duration,
		Outcome:    "exited",
		Truncated:  capture.truncated || modelTruncated,
		Sandbox:    sandboxMode,
	}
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
	text := capture.modelOutput.format(capture.spillRef)
	if runtime.GOOS == "linux" && sandboxed(sandboxMode) && info.Outcome == "exited" &&
		runErr != nil && strings.HasPrefix(text, "bwrap:") {
		info.Outcome = "start_failed"
		runErr = fmt.Errorf("start Bubblewrap sandbox: %s: %w", strings.TrimSpace(text), runErr)
	}
	if runErr != nil {
		info.Error = runErr.Error()
	}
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
