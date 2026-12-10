package term

import (
	"bytes"
	"strings"
	"testing"
)

func TestParseProbeResponsePreservesUserKeys(t *testing.T) {
	raw := []byte("x\x1b[?2026;2$y\x1b[?2027;1$y\x1b[?2048;4$y\x1b[?0u\x1b[?62;22cy")
	var caps Capabilities
	done, leftover := ParseProbeResponse(raw, &caps)
	if !done {
		t.Fatal("expected DA1 barrier to complete probe")
	}
	if !caps.SyncOutput2026 || !caps.Grapheme2027 || caps.InBandResize2048 || !caps.KittyKeyboard {
		t.Fatalf("unexpected caps: %+v", caps)
	}
	if string(leftover) != "xy" {
		t.Fatalf("expected preserved user bytes %q, got %q", "xy", string(leftover))
	}
}

func TestFormatOSC52TmuxPassthrough(t *testing.T) {
	plain := string(FormatOSC52("你好", false))
	if !strings.HasPrefix(plain, "\x1b]52;c;") || !strings.HasSuffix(plain, "\x07") {
		t.Fatalf("unexpected plain OSC 52: %q", plain)
	}
	wrapped := FormatOSC52("你好", true)
	if !bytes.HasPrefix(wrapped, []byte("\x1bPtmux;\x1b\x1b]52;c;")) || !bytes.HasSuffix(wrapped, []byte("\x07\x1b\\")) {
		t.Fatalf("unexpected tmux DCS OSC 52: %q", string(wrapped))
	}
}

func TestDetectLightTheme(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	// pkg/tui/term stays brand-agnostic and ignores host-specific env variables.
	if DetectLightTheme(env(map[string]string{"COBO_THEME": "light", "COLORFGBG": "15;0"})) {
		t.Fatal("pkg/tui/term must not inspect COBO_THEME directly")
	}
	if !DetectLightTheme(env(map[string]string{"COLORFGBG": "0;15"})) {
		t.Fatal("COLORFGBG 0;15 should detect light")
	}
	if !DetectLightTheme(env(map[string]string{"COLORFGBG": "0;7"})) {
		t.Fatal("COLORFGBG 0;7 should detect light")
	}
	if DetectLightTheme(env(map[string]string{"COLORFGBG": "15;0"})) {
		t.Fatal("COLORFGBG 15;0 should detect dark")
	}
	if DetectLightTheme(env(map[string]string{})) {
		t.Fatal("empty env should default to dark")
	}
}

func TestParseProbeResponseOSC11AndDEC2031(t *testing.T) {
	// Light background via OSC 11 (BEL terminated) + mode 2031 supported.
	raw := []byte("\x1b[?2031;2$y\x1b]11;rgb:f4f4/f1f1/eaea\x07\x1b[?62;22c")
	var caps Capabilities
	done, left := ParseProbeResponse(raw, &caps)
	if !done || len(left) != 0 || !caps.ColorScheme2031 || !caps.LightTheme {
		t.Fatalf("expected 2031+light via OSC 11, done=%v left=%q caps=%+v", done, left, caps)
	}

	// Dark background via OSC 11 (ST terminated) split across two reads.
	part1 := []byte("a\x1b]11;rgb:09/0c/")
	part2 := []byte("0a\x1b\\\x1b[?62cb")
	done1, rest1 := ParseProbeResponse(part1, &caps)
	if done1 {
		t.Fatal("incomplete OSC read must not report done")
	}
	done2, rest2 := ParseProbeResponse(append(rest1, part2...), &caps)
	if !done2 || caps.LightTheme || string(rest2) != "ab" {
		t.Fatalf("expected dark OSC 11 + preserved keys 'ab', done=%v light=%v left=%q", done2, caps.LightTheme, rest2)
	}

	// DEC 2031 DSR ?997;2n toggles light.
	_, _ = ParseProbeResponse([]byte("\x1b[?997;2n"), &caps)
	if !caps.LightTheme {
		t.Fatal("expected ?997;2n to mark LightTheme=true")
	}
}

func TestNativeClipboardToolSelection(t *testing.T) {
	wl := nativeClipboardTools("linux", func(k string) string {
		if k == "WAYLAND_DISPLAY" {
			return "wayland-0"
		}
		return ""
	})
	if len(wl) == 0 || wl[0].name != "wl-copy" {
		t.Fatalf("expected wl-copy first on Wayland, got %+v", wl)
	}
	x11 := nativeClipboardTools("linux", func(string) string { return "" })
	if len(x11) == 0 || x11[0].name != "xclip" {
		t.Fatalf("expected xclip first on X11, got %+v", x11)
	}
	win := nativeClipboardTools("windows", nil)
	if len(win) == 0 || win[0].name != "clip.exe" {
		t.Fatalf("expected clip.exe on Windows, got %+v", win)
	}
}

func TestDetectEnvCapabilitiesSync2026ModernTerminals(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	for _, prog := range []string{"iTerm.app", "ghostty", "WezTerm", "vscode", "WarpTerminal"} {
		caps := DetectEnvCapabilities(env(map[string]string{"TERM_PROGRAM": prog, "TERM": "xterm-256color"}))
		if !caps.SyncOutput2026 {
			t.Fatalf("expected SyncOutput2026=true for %s, got %+v", prog, caps)
		}
	}
	dumb := DetectEnvCapabilities(env(map[string]string{"TERM_PROGRAM": "iTerm.app", "TERM": "dumb"}))
	if dumb.SyncOutput2026 || dumb.EraseLine || dumb.ScrollRegion {
		t.Fatalf("TERM=dumb must disable SyncOutput2026/EraseLine/ScrollRegion: %+v", dumb)
	}
	apple := DetectEnvCapabilities(env(map[string]string{"TERM_PROGRAM": "Apple_Terminal", "TERM": "xterm-256color"}))
	if apple.SyncOutput2026 {
		t.Fatalf("Apple_Terminal must stay SyncOutput2026=false without DECRQM confirmation: %+v", apple)
	}
	if !apple.EraseLine || !apple.ScrollRegion {
		t.Fatalf("Apple_Terminal must enable VT102 EraseLine and ScrollRegion: %+v", apple)
	}
}
