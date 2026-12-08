package term

import (
	"fmt"
	"io"
	"strings"
)

func sanitizeOSC(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(min(len(s), maxRunes*3))
	n := 0
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x9c {
			if r == '\n' || r == '\r' || r == '\t' {
				r = ' '
			} else {
				continue
			}
		}
		if r == ';' {
			r = '·'
		}
		b.WriteRune(r)
		n++
		if maxRunes > 0 && n >= maxRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func wrapTmuxOSC(seq string, inTmux bool) []byte {
	if !inTmux {
		return []byte(seq)
	}
	doubled := strings.ReplaceAll(seq, "\x1b", "\x1b\x1b")
	return []byte("\x1bPtmux;" + doubled + "\x1b\\")
}

// FormatOSC2Title builds a sanitized OSC 2 terminal window/tab title sequence.
func FormatOSC2Title(title string, inTmux bool) []byte {
	clean := sanitizeOSC(title, 96)
	return wrapTmuxOSC(fmt.Sprintf("\x1b]2;%s\x07", clean), inTmux)
}

// FormatDesktopNotification builds a sanitized terminal desktop notification
// sequence (OSC 777 on Ghostty/WezTerm/rxvt, OSC 9 on iTerm2/Kitty/VSCode/Warp).
func FormatDesktopNotification(title, body string, caps Capabilities) []byte {
	t := sanitizeOSC(title, 64)
	b := sanitizeOSC(body, 160)
	if t == "" && b == "" {
		return nil
	}
	prog := strings.ToLower(strings.TrimSpace(caps.TermProgram))
	var seq string
	switch {
	case strings.Contains(prog, "ghostty"), strings.Contains(prog, "wezterm"), strings.Contains(prog, "rxvt"):
		if t == "" {
			t = "Notification"
		}
		seq = fmt.Sprintf("\x1b]777;notify;%s;%s\x07", t, b)
	case strings.Contains(prog, "apple_terminal"):
		seq = "\x07"
	default:
		msg := b
		if t != "" && b != "" {
			msg = t + ": " + b
		} else if t != "" {
			msg = t
		}
		seq = fmt.Sprintf("\x1b]9;%s\x07", msg)
	}
	return wrapTmuxOSC(seq, caps.InTmux)
}

// WriteTitle emits an OSC 2 title update to out when non-nil.
func WriteTitle(out io.Writer, title string, caps Capabilities) {
	if out == nil {
		return
	}
	_, _ = out.Write(FormatOSC2Title(title, caps.InTmux))
}

// WriteNotification emits a native terminal notification to out when non-nil.
func WriteNotification(out io.Writer, title, body string, caps Capabilities) {
	if out == nil {
		return
	}
	if seq := FormatDesktopNotification(title, body, caps); len(seq) > 0 {
		_, _ = out.Write(seq)
	}
}
