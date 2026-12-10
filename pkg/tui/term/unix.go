//go:build unix

package term

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	xterm "golang.org/x/term"
)

// UnixTerminal is a crash-safe POSIX TTY Backend with DECRQM capability probing,
// SIGWINCH forwarding, and atomic synchronous Restore via direct syscall.Write.
type UnixTerminal struct {
	in  *os.File
	out *os.File

	mu           sync.Mutex
	oldState     *xterm.State
	entered      bool
	opts         Options
	caps         Capabilities
	enabled2027  bool
	enabled2048  bool
	enabled2031  bool
	enabledKitty bool
	pending      []byte

	restoreOnce sync.Once
	resizeCh    chan Size
	sigCh       chan os.Signal
	stopSig     chan struct{}
	wakeR       *os.File
	wakeW       *os.File
	closedRead  bool
}

// Open creates the platform-native TTY Backend (POSIX Unix PTY on Unix builds).
func Open(in, out *os.File) (Backend, error) {
	return NewUnix(in, out)
}

// NewUnix creates a Backend attached to in (stdin) and out (stdout).
func NewUnix(in, out *os.File) (*UnixTerminal, error) {
	if !xterm.IsTerminal(int(in.Fd())) || !xterm.IsTerminal(int(out.Fd())) {
		return nil, fmt.Errorf("interactive TTY required")
	}
	wr, ww, _ := os.Pipe()
	return &UnixTerminal{
		in:       in,
		out:      out,
		resizeCh: make(chan Size, 4),
		wakeR:    wr,
		wakeW:    ww,
	}, nil
}

// Enter switches the terminal into raw mode, runs optional DECRQM+DA1 probing,
// activates requested modes, and registers SIGWINCH forwarding.
func (t *UnixTerminal) Enter(opts Options) (Capabilities, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.entered {
		return t.caps, nil
	}
	fd := int(t.in.Fd())
	old, err := xterm.MakeRaw(fd)
	if err != nil {
		return Capabilities{}, fmt.Errorf("enter raw mode: %w", err)
	}
	t.oldState = old
	t.entered = true
	t.opts = opts
	t.restoreOnce = sync.Once{}

	caps := DetectEnvCapabilities(os.Getenv)
	if opts.Probe {
		// Generous 150ms ceiling for SSH/tmux/loaded host startup; DA1 barrier
		// completes in ~1–2ms on healthy local terminals.
		t.probeLocked(&caps, 150*time.Millisecond)
	}
	t.caps = caps

	var seq strings.Builder
	if opts.Mode == ScreenAlt {
		seq.WriteString("\x1b[?1049h\x1b[2J\x1b[H")
	}
	seq.WriteString("\x1b[?25l") // Hide cursor until first frame places it.
	if opts.Paste {
		seq.WriteString("\x1b[?2004h")
	}
	if opts.Focus {
		seq.WriteString("\x1b[?1004h")
	}
	if opts.Mouse {
		seq.WriteString("\x1b[?1000h\x1b[?1002h\x1b[?1006h")
		if opts.MouseHover {
			seq.WriteString("\x1b[?1003h")
		}
	}
	if caps.Grapheme2027 {
		seq.WriteString("\x1b[?2027h")
		t.enabled2027 = true
	}
	if caps.InBandResize2048 {
		seq.WriteString("\x1b[?2048h")
		t.enabled2048 = true
	}
	if caps.ColorScheme2031 {
		seq.WriteString("\x1b[?2031h")
		t.enabled2031 = true
	}
	// Conservative Kitty keyboard disambiguation (flag 1 only — keeps CJK IME composition
	// and normal text commits flowing cleanly across Ghostty, Kitty, and WezTerm).
	if opts.KittyKeyboard && caps.KittyKeyboard {
		seq.WriteString("\x1b[>1u")
		t.enabledKitty = true
	}
	if _, err := writeAll(int(t.out.Fd()), []byte(seq.String())); err != nil {
		_ = xterm.Restore(fd, old)
		t.entered = false
		return Capabilities{}, err
	}

	t.sigCh = make(chan os.Signal, 4)
	t.stopSig = make(chan struct{})
	signal.Notify(t.sigCh, syscall.SIGWINCH)
	go t.watchResize(t.sigCh, t.stopSig)

	return caps, nil
}

func (t *UnixTerminal) probeLocked(caps *Capabilities, timeout time.Duration) {
	if _, err := writeAll(int(t.out.Fd()), []byte(ProbeQuery)); err != nil {
		return
	}
	deadline := time.Now().Add(timeout)
	inFD := int(t.in.Fd())
	var buf []byte
	tmp := make([]byte, 256)
	for {
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		ms := int(rem.Milliseconds())
		if ms < 1 {
			ms = 1
		}
		fds := []unix.PollFd{{Fd: int32(inFD), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, ms)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n <= 0 || fds[0].Revents&unix.POLLIN == 0 {
			break
		}
		nr, rerr := syscall.Read(inFD, tmp)
		if nr > 0 {
			buf = append(buf, tmp[:nr]...)
			done, rest := ParseProbeResponse(buf, caps)
			buf = rest
			if done {
				break
			}
		}
		if rerr != nil {
			break
		}
	}
	if len(buf) > 0 {
		_, rest := ParseProbeResponse(buf, caps)
		if len(rest) > 0 {
			t.pending = append(t.pending, rest...)
		}
	}
}

func (t *UnixTerminal) watchResize(sigCh chan os.Signal, stop chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-sigCh:
			if sz, err := t.Size(); err == nil {
				select {
				case t.resizeCh <- sz:
				default:
					select {
					case <-t.resizeCh:
					default:
					}
					select {
					case t.resizeCh <- sz:
					default:
					}
				}
			}
		}
	}
}

// SetMouse dynamically toggles SGR mouse tracking (e.g. pausing for native drag copy).
func (t *UnixTerminal) SetMouse(enabled bool, hover bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.entered {
		return nil
	}
	var seq string
	if enabled {
		seq = "\x1b[?1000h\x1b[?1002h\x1b[?1006h"
		if hover {
			seq += "\x1b[?1003h"
		} else {
			seq += "\x1b[?1003l"
		}
	} else {
		seq = "\x1b[?1003l\x1b[?1002l\x1b[?1000l\x1b[?1006l"
	}
	_, err := writeAll(int(t.out.Fd()), []byte(seq))
	return err
}

// Restore synchronously reverts every enabled terminal mode and restores termios.
// Safe to call from panic recover(), signal handlers, or multiple goroutines.
func (t *UnixTerminal) Restore() error {
	var firstErr error
	t.restoreOnce.Do(func() {
		t.mu.Lock()
		entered := t.entered
		old := t.oldState
		opts := t.opts
		e2027 := t.enabled2027
		e2048 := t.enabled2048
		e2031 := t.enabled2031
		eKitty := t.enabledKitty
		sigCh := t.sigCh
		stopSig := t.stopSig
		wakeW := t.wakeW
		t.entered = false
		t.enabled2027 = false
		t.enabled2048 = false
		t.enabled2031 = false
		t.enabledKitty = false
		t.sigCh = nil
		t.stopSig = nil
		t.wakeW = nil
		t.closedRead = true
		t.mu.Unlock()

		if wakeW != nil {
			_ = wakeW.Close()
		}
		if sigCh != nil {
			signal.Stop(sigCh)
		}
		if stopSig != nil {
			close(stopSig)
		}
		if !entered {
			return
		}

		var seq strings.Builder
		seq.WriteString("\x1b[?2026l")                       // End any open sync frame
		seq.WriteString("\x1b[?1003l\x1b[?1002l\x1b[?1000l") // Disable mouse tracking
		seq.WriteString("\x1b[?1006l")                       // Disable SGR mouse
		seq.WriteString("\x1b[?1004l")                       // Disable focus events
		seq.WriteString("\x1b[?2004l")                       // Disable bracketed paste
		if e2031 {
			seq.WriteString("\x1b[?2031l")
		}
		if e2048 {
			seq.WriteString("\x1b[?2048l")
		}
		if e2027 {
			seq.WriteString("\x1b[?2027l")
		}
		if eKitty {
			seq.WriteString("\x1b[<u")
		}
		seq.WriteString("\x1b]8;;\x07") // Close any dangling OSC 8 link
		seq.WriteString("\x1b[0m")      // Reset SGR
		seq.WriteString("\x1b[0 q")     // Reset cursor shape (DECSCUSR)
		seq.WriteString("\x1b[?25h")    // Show hardware cursor
		if opts.Mode == ScreenAlt {
			seq.WriteString("\x1b[?1049l")
		}
		if _, err := writeAll(int(t.out.Fd()), []byte(seq.String())); err != nil {
			firstErr = err
		}
		if old != nil {
			if err := xterm.Restore(int(t.in.Fd()), old); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	})
	return firstErr
}

// Read returns buffered leftover probe bytes first, then waits on stdin alongside
// the internal wake pipe so Restore() unblocks Read immediately without stealing input
// from external child processes such as $EDITOR.
func (t *UnixTerminal) Read(p []byte) (int, error) {
	t.mu.Lock()
	if len(t.pending) > 0 {
		n := copy(p, t.pending)
		t.pending = t.pending[n:]
		t.mu.Unlock()
		return n, nil
	}
	if t.closedRead {
		wr := t.wakeR
		t.wakeR = nil
		t.mu.Unlock()
		if wr != nil {
			_ = wr.Close()
		}
		return 0, io.EOF
	}
	wr := t.wakeR
	t.mu.Unlock()

	if wr != nil {
		fds := []unix.PollFd{
			{Fd: int32(t.in.Fd()), Events: unix.POLLIN},
			{Fd: int32(wr.Fd()), Events: unix.POLLIN},
		}
		for {
			_, err := unix.Poll(fds, -1)
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				return 0, err
			}
			if fds[1].Revents != 0 {
				t.mu.Lock()
				if t.wakeR == wr {
					t.wakeR = nil
				}
				t.mu.Unlock()
				_ = wr.Close()
				return 0, io.EOF
			}
			if fds[0].Revents&(unix.POLLIN|unix.POLLHUP|unix.POLLERR) != 0 {
				break
			}
		}
	}
	return t.in.Read(p)
}

// Write writes all bytes atomically to stdout.
func (t *UnixTerminal) Write(p []byte) (int, error) {
	return writeAll(int(t.out.Fd()), p)
}

// Close restores the terminal state.
func (t *UnixTerminal) Close() error {
	return t.Restore()
}

// Size queries the current TTY column/row dimensions.
func (t *UnixTerminal) Size() (Size, error) {
	w, h, err := xterm.GetSize(int(t.out.Fd()))
	if err != nil {
		w, h, err = xterm.GetSize(int(t.in.Fd()))
		if err != nil {
			return Size{Cols: 80, Rows: 24}, err
		}
	}
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	return Size{Cols: w, Rows: h}, nil
}

// Capabilities returns the detected terminal capabilities.
func (t *UnixTerminal) Capabilities() Capabilities {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.caps
}

// ResizeCh delivers SIGWINCH size updates.
func (t *UnixTerminal) ResizeCh() <-chan Size {
	return t.resizeCh
}

func writeAll(fd int, data []byte) (int, error) {
	written := 0
	for written < len(data) {
		n, err := syscall.Write(fd, data[written:])
		if n > 0 {
			written += n
		}
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return written, err
		}
	}
	return written, nil
}
