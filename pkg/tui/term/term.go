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
		KittyKeyboard: false, // Opt-in via Options.KittyKeyboard after probing
	}
}

// Capabilities captures detected host terminal features and environment signals.
type Capabilities struct {
	SyncOutput2026   bool // DEC mode 2026 synchronized updates
	Grapheme2027     bool // DEC mode 2027 extended grapheme clustering (VS16/ZWJ)
	InBandResize2048 bool // DEC mode 2048 in-band window resize notifications
	ColorScheme2031  bool // DEC mode 2031 reactive dark/light color scheme notifications
	KittyKeyboard    bool // Kitty CSI-u progressive keyboard protocol detected
	KittyGraphics    bool // Kitty APC graphics protocol supported
	ITermImages      bool // iTerm2 OSC 1337 inline images supported
	Sixel            bool // DEC SIXEL graphics supported
	RepeatChar       bool // ECMA-48 REP (CSI Pn b) repeat-character compression safe
	EraseLine        bool // VT100 EL (CSI K) with Background Color Erase (BCE) safe
	ScrollRegion     bool // VT102 DECSTBM (CSI t;b r) + DL/IL hardware scroll safe
	TrueColor        bool // 24-bit RGB SGR support
	InTmux           bool // Running inside tmux multiplexer
	InSSH            bool // Running over remote SSH session
	LightTheme       bool // Terminal reports light background via OSC 11 / 2031 / COLORFGBG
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

	kittyWin := lookup("KITTY_WINDOW_ID") != ""
	wezWin := termProg == "WezTerm" || lookup("WEZTERM_PANE") != ""
	ghostty := strings.EqualFold(termProg, "ghostty")
	iterm := termProg == "iTerm.app"
	foot := strings.HasPrefix(termName, "foot")
	wt := lookup("WT_SESSION") != ""
	alacritty := strings.EqualFold(termProg, "alacritty") || strings.HasPrefix(termName, "alacritty")
	vscode := termProg == "vscode"
	warp := termProg == "WarpTerminal"
	rio := strings.EqualFold(termProg, "rio") || strings.HasPrefix(termName, "rio")
	contour := strings.EqualFold(termProg, "contour") || strings.HasPrefix(termName, "contour")
	inTmux := lookup("TMUX") != ""
	dumbTerm := termName == "dumb" || termName == "linux" || termName == "vt100"

	// Known modern terminals implement DEC Mode 2026 synchronized output natively.
	// Enabling it directly from environment capabilities ensures a startup probe
	// timeout can never silently degrade frame writes into unsynchronized tearing.
	sync2026 := !dumbTerm && (ghostty || kittyWin || wezWin || iterm || foot || wt || alacritty || vscode || warp || rio || contour)

	return Capabilities{
		SyncOutput2026: sync2026,
		KittyGraphics:  ghostty || kittyWin || wezWin,
		ITermImages:    iterm || wezWin,
		Sixel:          foot || wezWin || wt,
		RepeatChar:     !dumbTerm && (ghostty || kittyWin || wezWin || iterm || foot || wt || alacritty || vscode || warp || rio || contour),
		EraseLine:      !dumbTerm && termName != "vt100",
		ScrollRegion:   !dumbTerm,
		TrueColor:      trueColor,
		InTmux:         inTmux,
		InSSH:          lookup("SSH_CONNECTION") != "" || lookup("SSH_TTY") != "" || lookup("SSH_CLIENT") != "",
		LightTheme:     DetectLightTheme(lookup),
		TermProgram:    termProg,
	}
}

// DetectLightTheme inspects standard COLORFGBG for light terminal backgrounds.
func DetectLightTheme(lookup func(string) string) bool {
	if lookup == nil {
		lookup = os.Getenv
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
