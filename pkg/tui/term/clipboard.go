package term

import (
	"encoding/base64"
	"io"
	"os"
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

type clipboardTool struct {
	name string
	args []string
}

func nativeClipboardTools(goos string, lookup func(string) string) []clipboardTool {
	switch goos {
	case "darwin":
		return []clipboardTool{{name: "pbcopy"}}
	case "windows":
		return []clipboardTool{{name: "clip.exe"}, {name: "clip"}}
	case "linux", "freebsd", "openbsd", "netbsd":
		var list []clipboardTool
		if lookup != nil && lookup("WAYLAND_DISPLAY") != "" {
			list = append(list, clipboardTool{name: "wl-copy"})
		}
		list = append(list,
			clipboardTool{name: "xclip", args: []string{"-selection", "clipboard"}},
			clipboardTool{name: "xsel", args: []string{"--clipboard", "--input"}},
		)
		return list
	default:
		return nil
	}
}

func runNativeClipboard(text string) (string, bool) {
	for _, tool := range nativeClipboardTools(runtime.GOOS, os.Getenv) {
		path, err := exec.LookPath(tool.name)
		if err != nil {
			continue
		}
		cmd := exec.Command(path, tool.args...)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err == nil {
			return tool.name, true
		}
	}
	return "", false
}

// CopyClipboard writes text using a dual-channel cross-platform strategy:
//   - Local sessions prefer the OS clipboard helper (pbcopy on macOS, wl-copy / xclip /
//     xsel on Linux, clip.exe on Windows) so tmux without allow-passthrough never drops copies.
//   - Remote SSH sessions (or when no native helper exists) emit OSC 52 to out.
//
// Returns a short telemetry label (e.g. "pbcopy", "wl-copy", "osc52", "osc52(tmux)").
func CopyClipboard(out io.Writer, text string, caps Capabilities) (string, error) {
	if text == "" {
		return "", nil
	}
	nativeMethod := ""
	copiedNative := false
	if !caps.InSSH {
		nativeMethod, copiedNative = runNativeClipboard(text)
	}
	if out != nil && (!copiedNative || caps.InSSH) {
		seq := FormatOSC52(text, caps.InTmux)
		if _, err := out.Write(seq); err != nil {
			if copiedNative {
				return nativeMethod, nil
			}
			return "", err
		}
		if copiedNative {
			return nativeMethod + "+osc52", nil
		}
		if caps.InTmux {
			return "osc52(tmux)", nil
		}
		return "osc52", nil
	}
	if copiedNative {
		return nativeMethod, nil
	}
	return "", nil
}
