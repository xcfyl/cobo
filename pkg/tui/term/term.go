package term

import (
	"io"
	"os"
	"strconv"
	"strings"
)

// ScreenMode selects how the TUI occupies the terminal buffer.
type ScreenMode uint8

const (
	// ScreenAlt uses the alternate screen buffer (?1049h) for full IDE apps.
	ScreenAlt ScreenMode = iota
	// ScreenInline keeps the main terminal scrollback intact (reserved for hybrid flows).
	ScreenInline
)

// Options configures terminal activation flags.
type Options struct {
	Mode          ScreenMode
	Mouse         bool // SGR mouse click, wheel, and button-drag (?1000h ?1002h ?1006h)
	MouseHover    bool // Also report all-motion hover events (?1003h)
	Paste         bool // Bracketed paste (?2004h)
	Focus         bool // Focus in/out events (?1004h)
	Probe         bool // Run DECRQM (?2026/?2027/?2048) + DA1 capability probe
	KittyKeyboard bool // Opt-in conservative CJK-IME-safe Kitty CSI-u disambiguation
}

// DefaultOptions returns standard IDE terminal settings tuned for macOS/Unix and CJK IME.
func DefaultOptions() Options {
	return Options{
		Mode:          ScreenAlt,
		Mouse:         true,
		MouseHover:    false,
		Paste:         true,
		Focus:         true,
		Probe:         true,
		KittyKeyboard: false, // Enabled conservatively when probed + COBO_KITTY_KEYS != "0"
	}
}

// Capabilities captures detected host terminal features and environment signals.
type Capabilities struct {
	SyncOutput2026   bool // DEC mode 2026 synchronized updates
	Grapheme2027     bool // DEC mode 2027 extended grapheme clustering (VS16/ZWJ)
	InBandResize2048 bool // DEC mode 2048 in-band window resize notifications
	KittyKeyboard    bool // Kitty CSI-u progressive keyboard protocol detected
	TrueColor        bool // 24-bit RGB SGR support
	InTmux           bool // Running inside tmux multiplexer
	InSSH            bool // Running over remote SSH session
	LightTheme       bool // Terminal reports light background via COBO_THEME / COLORFGBG
	TermProgram      string
}

// Size holds terminal dimensions in character cells.
type Size struct {
	Cols int
	Rows int
}

// Backend abstracts physical PTYs and deterministic headless test terminals.
type Backend interface {
	io.ReadWriteCloser
	Enter(opts Options) (Capabilities, error)
	Restore() error
	Size() (Size, error)
	Capabilities() Capabilities
	ResizeCh() <-chan Size
	SetMouse(enabled bool, hover bool) error
}

// DetectEnvCapabilities extracts baseline capabilities from environment variables.
func DetectEnvCapabilities(lookup func(string) string) Capabilities {
	if lookup == nil {
		lookup = os.Getenv
	}
	termProg := lookup("TERM_PROGRAM")
	colorTerm := strings.ToLower(lookup("COLORTERM"))
	termName := strings.ToLower(lookup("TERM"))

	trueColor := colorTerm == "truecolor" || colorTerm == "24bit" ||
		strings.Contains(termName, "direct") ||
		termProg == "ghostty" || termProg == "iTerm.app" || termProg == "WezTerm" ||
		termProg == "Apple_Terminal" || termProg == "vscode" || termProg == "WarpTerminal" ||
		lookup("KITTY_WINDOW_ID") != ""
	// Note: macOS Terminal.app supports 256-color historically and truecolor on newer versions;
	// keep explicit COLORTERM / modern terminals true, downgrade Apple_Terminal only if needed.
	if termProg == "Apple_Terminal" && colorTerm == "" {
		trueColor = false
	}

	return Capabilities{
		TrueColor:   trueColor,
		InTmux:      lookup("TMUX") != "",
		InSSH:       lookup("SSH_CONNECTION") != "" || lookup("SSH_TTY") != "" || lookup("SSH_CLIENT") != "",
		LightTheme:  DetectLightTheme(lookup),
		TermProgram: termProg,
	}
}

// DetectLightTheme inspects COBO_THEME and COLORFGBG for light terminal backgrounds.
func DetectLightTheme(lookup func(string) string) bool {
	if lookup == nil {
		lookup = os.Getenv
	}
	switch strings.ToLower(strings.TrimSpace(lookup("COBO_THEME"))) {
	case "light":
		return true
	case "dark":
		return false
	}
	fgbg := strings.TrimSpace(lookup("COLORFGBG"))
	if fgbg == "" {
		return false
	}
	parts := strings.Split(fgbg, ";")
	bg, err := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
	if err != nil {
		return false
	}
	return bg == 7 || (bg >= 9 && bg <= 15)
}
