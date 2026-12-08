package term

import (
	"strings"
	"testing"
)

func TestFormatOSC2TitleSanitizesAndWrapsTmux(t *testing.T) {
	got := string(FormatOSC2Title("cobo\x1b]9;pwn\x07;repo\nline2", false))
	if strings.Contains(got, "\x1b]9;") || strings.Contains(got, "\n") {
		t.Fatalf("unsafe escape/newline leaked into OSC 2 title: %q", got)
	}
	if !strings.HasPrefix(got, "\x1b]2;") || !strings.HasSuffix(got, "\x07") {
		t.Fatalf("unexpected OSC 2 framing: %q", got)
	}
	tmuxGot := string(FormatOSC2Title("cobo · app", true))
	if !strings.HasPrefix(tmuxGot, "\x1bPtmux;\x1b\x1b]2;") || !strings.HasSuffix(tmuxGot, "\x07\x1b\\") {
		t.Fatalf("unexpected tmux passthrough framing: %q", tmuxGot)
	}
}

func TestFormatDesktopNotificationPerTerminal(t *testing.T) {
	ghostty := string(FormatDesktopNotification("cobo", "done;ok\x1b[31m", Capabilities{TermProgram: "ghostty"}))
	if !strings.HasPrefix(ghostty, "\x1b]777;notify;cobo;done·ok") || !strings.HasSuffix(ghostty, "\x07") {
		t.Fatalf("unexpected ghostty OSC 777: %q", ghostty)
	}
	ghosttyDefault := string(FormatDesktopNotification("", "build ok", Capabilities{TermProgram: "ghostty"}))
	if ghosttyDefault != "\x1b]777;notify;Notification;build ok\x07" {
		t.Fatalf("expected neutral fallback title on OSC 777, got %q", ghosttyDefault)
	}
	iterm := string(FormatDesktopNotification("cobo", "need approval", Capabilities{TermProgram: "iTerm.app"}))
	if iterm != "\x1b]9;cobo: need approval\x07" {
		t.Fatalf("unexpected iTerm2 OSC 9: %q", iterm)
	}
	apple := string(FormatDesktopNotification("cobo", "done", Capabilities{TermProgram: "Apple_Terminal"}))
	if apple != "\x07" {
		t.Fatalf("expected BEL on Apple_Terminal, got %q", apple)
	}
	tmuxIterm := string(FormatDesktopNotification("cobo", "ready", Capabilities{TermProgram: "iTerm.app", InTmux: true}))
	if !strings.HasPrefix(tmuxIterm, "\x1bPtmux;\x1b\x1b]9;") || !strings.HasSuffix(tmuxIterm, "\x1b\\") {
		t.Fatalf("unexpected tmux notification wrap: %q", tmuxIterm)
	}
}
