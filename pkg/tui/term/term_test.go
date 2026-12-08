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
