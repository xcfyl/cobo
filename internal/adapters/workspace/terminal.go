package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"cobo.local/agent/internal/agent"
)

const (
	maxActiveTerminals    = 4
	maxTerminalBufferSize = 256 << 10
)

type TerminalSnapshot struct {
	ID        string `json:"id"`
	Running   bool   `json:"running"`
	ExitCode  *int   `json:"exitCode,omitempty"`
	PTY       bool   `json:"pty"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated,omitempty"`
}

type terminalSession struct {
	id        string
	cmd       *exec.Cmd
	pid       int
	pty       bool
	stdin     io.WriteCloser
	master    *os.File
	cmdTmpDir string

	mu        sync.Mutex
	buf       []byte
	truncated bool
	exited    bool
	exitCode  *int
	closed    bool
	notify    chan struct{}
	done      chan struct{}
	waitDone  chan struct{}
}

// TerminalManager manages persistent interactive PTY/background command
// sessions scoped to one agent Run and guarantees process-group cleanup.
type TerminalManager struct {
	dir  string
	opts CommandOptions

	mu       sync.Mutex
	sessions map[string]*terminalSession
	closed   bool
}

func NewTerminalManager(dir string, opts CommandOptions) *TerminalManager {
	return &TerminalManager{
		dir:      dir,
		opts:     opts,
		sessions: make(map[string]*terminalSession),
	}
}

func (m *TerminalManager) Start(ctx context.Context, program string, args []string, cols, rows int) (TerminalSnapshot, error) {
	if strings.TrimSpace(program) == "" || len(args) > 128 {
		return TerminalSnapshot{}, errors.New("provide a program and a bounded argument list")
	}
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 32
	}
	cols = min(cols, 400)
	rows = min(rows, 200)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return TerminalSnapshot{}, errors.New("terminal manager is closed")
	}
	active := 0
	for _, s := range m.sessions {
		s.mu.Lock()
		if !s.exited {
			active++
		}
		s.mu.Unlock()
	}
	if active >= maxActiveTerminals {
		m.mu.Unlock()
		return TerminalSnapshot{}, fmt.Errorf("too many active terminal sessions (limit %d); close one first", maxActiveTerminals)
	}
	m.mu.Unlock()

	var cmd *exec.Cmd
	var cmdTmpDir string
	sandboxMode := m.opts.Sandbox
	if sandboxMode == ModeReadOnly || sandboxMode == ModeWorkspaceWrite {
		if !SandboxAvailable() {
			return TerminalSnapshot{}, errSandboxUnavailable
		}
		if sandboxMode == ModeWorkspaceWrite {
			if tmp, err := os.MkdirTemp("/private/tmp", "cobo-term-*"); err == nil {
				cmdTmpDir = tmp
			}
		}
		policy, err := SeatbeltPolicy(m.dir, sandboxMode, cmdTmpDir, m.opts.AllowNetwork)
		if err != nil {
			if cmdTmpDir != "" {
				_ = os.RemoveAll(cmdTmpDir)
			}
			return TerminalSnapshot{}, err
		}
		sbArgs := make([]string, 0, len(args)+4)
		sbArgs = append(sbArgs, "-p", policy, "--", program)
		sbArgs = append(sbArgs, args...)
		cmd = exec.Command("/usr/bin/sandbox-exec", sbArgs...)
		cmd.Dir, cmd.Env = m.dir, Environment()
		if cmdTmpDir != "" {
			cmd.Env = withEnvOverride(cmd.Env, "TMPDIR", cmdTmpDir)
		}
	} else {
		cmd = exec.Command(program, args...)
		cmd.Dir, cmd.Env = m.dir, Environment()
	}

	var (
		master, slave *os.File
		stdinPipe     io.WriteCloser
		outReader     io.ReadCloser
		outWriter     *os.File
		isPTY         bool
	)
	if mFile, sFile, err := openPTY(cols, rows); err == nil {
		master, slave, isPTY = mFile, sFile, true
		cmd.Stdin = slave
		cmd.Stdout = slave
		cmd.Stderr = slave
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	} else {
		var rPipe *os.File
		rPipe, outWriter, err = os.Pipe()
		if err != nil {
			if cmdTmpDir != "" {
				_ = os.RemoveAll(cmdTmpDir)
			}
			return TerminalSnapshot{}, err
		}
		stdinPipe, err = cmd.StdinPipe()
		if err != nil {
			_ = rPipe.Close()
			_ = outWriter.Close()
			if cmdTmpDir != "" {
				_ = os.RemoveAll(cmdTmpDir)
			}
			return TerminalSnapshot{}, err
		}
		outReader = rPipe
		cmd.Stdout = outWriter
		cmd.Stderr = outWriter
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}

	if err := cmd.Start(); err != nil {
		if slave != nil {
			_ = slave.Close()
		}
		if master != nil {
			_ = master.Close()
		}
		if outWriter != nil {
			_ = outWriter.Close()
		}
		if outReader != nil {
			_ = outReader.Close()
		}
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		if cmdTmpDir != "" {
			_ = os.RemoveAll(cmdTmpDir)
		}
		return TerminalSnapshot{}, err
	}

	if slave != nil {
		_ = slave.Close()
	}
	if outWriter != nil {
		_ = outWriter.Close()
	}

	reader := outReader
	writer := stdinPipe
	if isPTY {
		reader = master
		writer = master
	}

	sess := &terminalSession{
		id:        "term_" + agent.ID()[:12],
		cmd:       cmd,
		pid:       cmd.Process.Pid,
		pty:       isPTY,
		stdin:     writer,
		master:    master,
		cmdTmpDir: cmdTmpDir,
		notify:    make(chan struct{}, 1),
		done:      make(chan struct{}),
		waitDone:  make(chan struct{}),
	}

	go sess.readLoop(reader)
	go sess.waitLoop()

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		sess.terminate()
		return TerminalSnapshot{}, errors.New("terminal manager is closed")
	}
	m.sessions[sess.id] = sess
	m.mu.Unlock()

	// Brief initial wait so quick commands or startup banners appear immediately.
	return sess.readIncremental(ctx, 150*time.Millisecond), nil
}

func (s *terminalSession) signalUpdate() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *terminalSession) readLoop(r io.Reader) {
	defer close(s.done)
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.buf = append(s.buf, buf[:n]...)
			if len(s.buf) > maxTerminalBufferSize {
				cut := len(s.buf) - maxTerminalBufferSize
				for cut < len(s.buf) && !utf8.RuneStart(s.buf[cut]) {
					cut++
				}
				s.buf = append([]byte(nil), s.buf[cut:]...)
				s.truncated = true
			}
			s.mu.Unlock()
			s.signalUpdate()
		}
		if err != nil {
			return
		}
	}
}

func (s *terminalSession) waitLoop() {
	defer close(s.waitDone)
	_ = s.cmd.Wait()
	var code *int
	if s.cmd.ProcessState != nil {
		c := s.cmd.ProcessState.ExitCode()
		code = &c
	}
	s.mu.Lock()
	s.exited = true
	s.exitCode = code
	s.mu.Unlock()
	s.signalUpdate()
}

func (s *terminalSession) drain() TerminalSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	text := strings.ToValidUTF8(string(s.buf), "")
	trunc := s.truncated
	s.buf = nil
	s.truncated = false
	var code *int
	if s.exitCode != nil {
		c := *s.exitCode
		code = &c
	}
	return TerminalSnapshot{
		ID:        s.id,
		Running:   !s.exited,
		ExitCode:  code,
		PTY:       s.pty,
		Output:    text,
		Truncated: trunc,
	}
}

func (s *terminalSession) readIncremental(ctx context.Context, wait time.Duration) TerminalSnapshot {
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		for {
			s.mu.Lock()
			ready := len(s.buf) > 0 || s.exited
			s.mu.Unlock()
			if ready {
				break
			}
			select {
			case <-s.notify:
			case <-s.waitDone:
				// Let reader flush remaining pipe/PTY bytes briefly.
				select {
				case <-s.done:
				case <-time.After(50 * time.Millisecond):
				}
				return s.drain()
			case <-ctx.Done():
				return s.drain()
			case <-timer.C:
				return s.drain()
			}
		}
	}
	return s.drain()
}

func (s *terminalSession) writeInput(ctx context.Context, input string) (TerminalSnapshot, error) {
	s.mu.Lock()
	if s.exited || s.closed {
		s.mu.Unlock()
		return s.drain(), errors.New("terminal session is no longer running")
	}
	writer := s.stdin
	s.mu.Unlock()
	if _, err := io.WriteString(writer, input); err != nil {
		return s.drain(), err
	}
	return s.readIncremental(ctx, 80*time.Millisecond), nil
}

func (s *terminalSession) terminate() TerminalSnapshot {
	s.mu.Lock()
	alreadyClosed := s.closed
	s.closed = true
	pid := s.pid
	master := s.master
	stdin := s.stdin
	s.mu.Unlock()

	if !alreadyClosed {
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
		}
		select {
		case <-s.waitDone:
		case <-time.After(400 * time.Millisecond):
			if pid > 0 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			select {
			case <-s.waitDone:
			case <-time.After(2 * time.Second):
			}
		}
		if master != nil {
			_ = master.Close()
		} else if stdin != nil {
			_ = stdin.Close()
		}
		select {
		case <-s.done:
		case <-time.After(500 * time.Millisecond):
		}
		if s.cmdTmpDir != "" {
			_ = os.RemoveAll(s.cmdTmpDir)
		}
	}
	return s.drain()
}

func (m *TerminalManager) lookup(id string) (*terminalSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[strings.TrimSpace(id)]
	if !ok {
		return nil, fmt.Errorf("unknown terminal session %q", id)
	}
	return s, nil
}

func (m *TerminalManager) Read(ctx context.Context, id string, waitMs int) (TerminalSnapshot, error) {
	s, err := m.lookup(id)
	if err != nil {
		return TerminalSnapshot{}, err
	}
	if waitMs < 0 {
		waitMs = 0
	}
	if waitMs > 5000 {
		waitMs = 5000
	}
	return s.readIncremental(ctx, time.Duration(waitMs)*time.Millisecond), nil
}

func (m *TerminalManager) Write(ctx context.Context, id, input string) (TerminalSnapshot, error) {
	s, err := m.lookup(id)
	if err != nil {
		return TerminalSnapshot{}, err
	}
	if len(input) > 64<<10 {
		return TerminalSnapshot{}, errors.New("terminal input exceeds size limit")
	}
	return s.writeInput(ctx, input)
}

func (m *TerminalManager) Close(id string) (TerminalSnapshot, error) {
	m.mu.Lock()
	s, ok := m.sessions[strings.TrimSpace(id)]
	if ok {
		delete(m.sessions, s.id)
	}
	m.mu.Unlock()
	if !ok {
		return TerminalSnapshot{}, fmt.Errorf("unknown terminal session %q", id)
	}
	return s.terminate(), nil
}

func (m *TerminalManager) CloseAll() {
	m.mu.Lock()
	m.closed = true
	all := make([]*terminalSession, 0, len(m.sessions))
	for id, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, s := range all {
		wg.Add(1)
		go func(s *terminalSession) {
			defer wg.Done()
			s.terminate()
		}(s)
	}
	wg.Wait()
}
