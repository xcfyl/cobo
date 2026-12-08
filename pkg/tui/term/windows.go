//go:build windows

package term

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	xterm "golang.org/x/term"
)

// WindowsTerminal is a pure-Go Windows Console / ConPTY VT Backend using
// ENABLE_VIRTUAL_TERMINAL_PROCESSING and ENABLE_VIRTUAL_TERMINAL_INPUT with
// crash-safe synchronous Restore.
type WindowsTerminal struct {
	in  *os.File
	out *os.File

	mu           sync.Mutex
	inHandle     windows.Handle
	outHandle    windows.Handle
	oldInMode    uint32
	oldOutMode   uint32
	entered      bool
	opts         Options
	caps         Capabilities
	enabled2027  bool
	enabled2048  bool
	enabled2031  bool
	enabledKitty bool
	closedRead   bool

	restoreOnce sync.Once
	resizeCh    chan Size
	stopResize  chan struct{}
}

// Open creates the platform-native TTY Backend (Windows ConPTY VT backend on Windows).
func Open(in, out *os.File) (Backend, error) {
	return NewWindows(in, out)
}

// NewWindows creates a Windows ConPTY VT Backend attached to in and out.
func NewWindows(in, out *os.File) (*WindowsTerminal, error) {
	if !xterm.IsTerminal(int(in.Fd())) || !xterm.IsTerminal(int(out.Fd())) {
		return nil, fmt.Errorf("interactive console TTY required")
	}
	return &WindowsTerminal{
		in:        in,
		out:       out,
		inHandle:  windows.Handle(in.Fd()),
		outHandle: windows.Handle(out.Fd()),
		resizeCh:  make(chan Size, 4),
	}, nil
}

// Enter enables Windows virtual terminal input/output modes and requested DEC protocols.
func (t *WindowsTerminal) Enter(opts Options) (Capabilities, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.entered {
		return t.caps, nil
	}
	var oldIn, oldOut uint32
	if err := windows.GetConsoleMode(t.inHandle, &oldIn); err != nil {
		return Capabilities{}, fmt.Errorf("get console input mode: %w", err)
	}
	if err := windows.GetConsoleMode(t.outHandle, &oldOut); err != nil {
		return Capabilities{}, fmt.Errorf("get console output mode: %w", err)
	}

	rawIn := (oldIn &^ (windows.ENABLE_ECHO_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT | windows.ENABLE_QUICK_EDIT_MODE)) |
		windows.ENABLE_VIRTUAL_TERMINAL_INPUT | windows.ENABLE_WINDOW_INPUT | windows.ENABLE_EXTENDED_FLAGS
	if err := windows.SetConsoleMode(t.inHandle, rawIn); err != nil {
		return Capabilities{}, fmt.Errorf("set console VT input mode: %w", err)
	}

	rawOut := oldOut | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING | windows.DISABLE_NEWLINE_AUTO_RETURN
	if err := windows.SetConsoleMode(t.outHandle, rawOut); err != nil {
		_ = windows.SetConsoleMode(t.inHandle, oldIn)
		return Capabilities{}, fmt.Errorf("set console VT output mode: %w", err)
	}

	t.oldInMode = oldIn
	t.oldOutMode = oldOut
	t.entered = true
	t.closedRead = false
	t.opts = opts
	t.restoreOnce = sync.Once{}

	caps := DetectEnvCapabilities(os.Getenv)
	if os.Getenv("WT_SESSION") != "" {
		caps.TrueColor = true
		caps.SyncOutput2026 = true
	}
	t.caps = caps

	var seq strings.Builder
	if opts.Mode == ScreenAlt {
		seq.WriteString("\x1b[?1049h\x1b[2J\x1b[H")
	}
	seq.WriteString("\x1b[?25l")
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
	if opts.KittyKeyboard && caps.KittyKeyboard {
		seq.WriteString("\x1b[>1u")
		t.enabledKitty = true
	}
	if _, err := t.out.WriteString(seq.String()); err != nil {
		_ = windows.SetConsoleMode(t.inHandle, oldIn)
		_ = windows.SetConsoleMode(t.outHandle, oldOut)
		t.entered = false
		return Capabilities{}, err
	}

	t.stopResize = make(chan struct{})
	go t.pollResize(t.stopResize)
	return caps, nil
}

func (t *WindowsTerminal) pollResize(stop <-chan struct{}) {
	prev, _ := t.Size()
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			cur, err := t.Size()
			if err == nil && cur != prev && cur.Cols > 0 && cur.Rows > 0 {
				prev = cur
				select {
				case t.resizeCh <- cur:
				default:
				}
			}
		}
	}
}

func (t *WindowsTerminal) Size() (Size, error) {
	var info windows.ConsoleScreenBufferInfo
	if err := windows.GetConsoleScreenBufferInfo(t.outHandle, &info); err != nil {
		return Size{}, err
	}
	cols := int(info.Window.Right-info.Window.Left) + 1
	rows := int(info.Window.Bottom-info.Window.Top) + 1
	return Size{Cols: max(1, cols), Rows: max(1, rows)}, nil
}

func (t *WindowsTerminal) Capabilities() Capabilities {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.caps
}

func (t *WindowsTerminal) ResizeCh() <-chan Size { return t.resizeCh }

func (t *WindowsTerminal) SetMouse(enabled bool, hover bool) error {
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
	_, err := t.out.WriteString(seq)
	return err
}

func (t *WindowsTerminal) Restore() error {
	var firstErr error
	t.restoreOnce.Do(func() {
		t.mu.Lock()
		entered := t.entered
		oldIn := t.oldInMode
		oldOut := t.oldOutMode
		opts := t.opts
		e2027 := t.enabled2027
		e2048 := t.enabled2048
		e2031 := t.enabled2031
		eKitty := t.enabledKitty
		stop := t.stopResize
		t.entered = false
		t.enabled2027 = false
		t.enabled2048 = false
		t.enabled2031 = false
		t.enabledKitty = false
		t.stopResize = nil
		t.closedRead = true
		t.mu.Unlock()

		if stop != nil {
			close(stop)
		}
		if !entered {
			return
		}
		var seq strings.Builder
		seq.WriteString("\x1b[?2026l\x1b[?1003l\x1b[?1002l\x1b[?1000l\x1b[?1006l\x1b[?1004l\x1b[?2004l")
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
		seq.WriteString("\x1b]8;;\x07\x1b[0m\x1b[0 q\x1b[?25h")
		if opts.Mode == ScreenAlt {
			seq.WriteString("\x1b[?1049l")
		}
		if _, err := t.out.WriteString(seq.String()); err != nil {
			firstErr = err
		}
		if err := windows.SetConsoleMode(t.outHandle, oldOut); err != nil && firstErr == nil {
			firstErr = err
		}
		if err := windows.SetConsoleMode(t.inHandle, oldIn); err != nil && firstErr == nil {
			firstErr = err
		}
	})
	return firstErr
}

func (t *WindowsTerminal) Read(p []byte) (int, error) {
	t.mu.Lock()
	closed := t.closedRead
	t.mu.Unlock()
	if closed {
		return 0, io.EOF
	}
	return t.in.Read(p)
}

func (t *WindowsTerminal) Write(p []byte) (int, error) {
	return t.out.Write(p)
}

func (t *WindowsTerminal) Close() error {
	return t.Restore()
}
