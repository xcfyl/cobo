package term

import (
	"encoding/base64"
	"io"
	"os/exec"
	"runtime"
	"strings"
)

// FormatOSC52 builds an OSC 52 clipboard write sequence.
// When inTmux is true, the sequence is wrapped in a tmux DCS passthrough envelope
// with inner ESC bytes doubled (ESC Ptmux; ... ESC \).
func FormatOSC52(text string, inTmux bool) []byte {
	encoded := base64.StdEncoding.EncodeToString([]byte(text))
	if !inTmux {
		return []byte("\x1b]52;c;" + encoded + "\x07")
	}
	return []byte("\x1bPtmux;\x1b\x1b]52;c;" + encoded + "\x07\x1b\\")
}

// CopyClipboard writes text using a dual-channel strategy that avoids silent tmux
// drops when allow-passthrough is disabled:
//   - Local macOS sessions run pbcopy first (100% reliable even inside tmux).
//   - Remote SSH sessions (or when pbcopy is unavailable) emit OSC 52 to out.
//
// Returns the method label ("pbcopy", "osc52", "pbcopy+osc52") for toast telemetry.
func CopyClipboard(out io.Writer, text string, caps Capabilities) (string, error) {
	if text == "" {
		return "", nil
	}
	copiedNative := false
	if runtime.GOOS == "darwin" && !caps.InSSH {
		if path, err := exec.LookPath("pbcopy"); err == nil {
			cmd := exec.Command(path)
			cmd.Stdin = strings.NewReader(text)
			if err := cmd.Run(); err == nil {
				copiedNative = true
			}
		}
	}
	if out != nil && (!copiedNative || caps.InSSH) {
		seq := FormatOSC52(text, caps.InTmux)
		if _, err := out.Write(seq); err != nil {
			if copiedNative {
				return "pbcopy", nil
			}
			return "", err
		}
		if copiedNative {
			return "pbcopy+osc52", nil
		}
		if caps.InTmux {
			return "osc52(tmux)", nil
		}
		return "osc52", nil
	}
	if copiedNative {
		return "pbcopy", nil
	}
	return "", nil
}
