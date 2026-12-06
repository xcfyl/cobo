package input

import (
	"testing"
	"time"
)

func TestStreamingUTF8EscPasteResizeMouseAndKitty(t *testing.T) {
	p := NewParser()
	p.SetEscTimeout(20 * time.Millisecond)
	t0 := time.Unix(100, 0)

	// Fragmented 3-byte UTF-8 Chinese rune '中' (E4 B8 AD)
	if evs := p.Feed([]byte{0xe4, 0xb8}, t0); len(evs) != 0 {
		t.Fatalf("expected wait for complete UTF-8, got %+v", evs)
	}
	evs := p.Feed([]byte{0xad}, t0)
	if len(evs) != 1 || evs[0].(KeyEvent).Text != "中" {
		t.Fatalf("expected '中', got %+v", evs)
	}

	// Bare ESC disambiguation
	if evs := p.Feed([]byte{'\x1b'}, t0); len(evs) != 0 || !p.HasPending() {
		t.Fatalf("expected pending bare ESC, got %+v", evs)
	}
	if evs := p.FlushExpired(t0.Add(10 * time.Millisecond)); len(evs) != 0 {
		t.Fatalf("flushed too early: %+v", evs)
	}
	evs = p.FlushExpired(t0.Add(25 * time.Millisecond))
	if len(evs) != 1 || evs[0].(KeyEvent).Code != KeyEscape {
		t.Fatalf("expected KeyEscape after timeout, got %+v", evs)
	}

	// Split Bracketed Paste
	evs = p.Feed([]byte("\x1b[200~line1\r\nline"), t0)
	if len(evs) != 0 {
		t.Fatalf("expected incomplete paste buffered, got %+v", evs)
	}
	evs = p.Feed([]byte("2\x1b[201~"), t0)
	if len(evs) != 1 || evs[0].(PasteEvent).Text != "line1\nline2" {
		t.Fatalf("unexpected paste event: %+v", evs)
	}

	// In-Band Resize (mode 2048): CSI 48 ; rows ; cols ; hpx ; wpx t
	evs = p.Feed([]byte("\x1b[48;42;140;840;1120t"), t0)
	if len(evs) != 1 || evs[0].(ResizeEvent) != (ResizeEvent{Cols: 140, Rows: 42, WidthPx: 1120, HeightPx: 840}) {
		t.Fatalf("unexpected resize event: %+v", evs)
	}

	// SGR mouse press + double-click + drag + wheel
	evs = p.Feed([]byte("\x1b[<0;10;5M\x1b[<0;10;5m\x1b[<0;10;5M\x1b[<32;12;5M\x1b[<64;12;5M"), t0.Add(50*time.Millisecond))
	if len(evs) != 5 {
		t.Fatalf("expected 5 mouse events, got %d: %+v", len(evs), evs)
	}
	if m := evs[0].(MouseEvent); m.Kind != MousePress || m.X != 9 || m.Y != 4 || m.ClickCount != 1 {
		t.Fatalf("bad click 1: %+v", m)
	}
	if m := evs[2].(MouseEvent); m.Kind != MousePress || m.ClickCount != 2 {
		t.Fatalf("bad double click: %+v", m)
	}
	if m := evs[3].(MouseEvent); m.Kind != MouseDrag || m.X != 11 {
		t.Fatalf("bad drag: %+v", m)
	}
	if m := evs[4].(MouseEvent); m.Kind != MouseWheelUp {
		t.Fatalf("bad wheel: %+v", m)
	}

	// Kitty CSI-u Shift+Enter & release ignored
	evs = p.Feed([]byte("\x1b[13;2u\x1b[13;2:3u"), t0)
	if len(evs) != 1 || evs[0].(KeyEvent).String() != "shift+enter" {
		t.Fatalf("unexpected kitty events: %+v", evs)
	}
}

func TestKeymapLeaderChords(t *testing.T) {
	km := NewKeymap("ctrl+x", 500*time.Millisecond)
	km.Bind("ctrl+p", "palette")
	km.BindChord("b", "sidebar")
	t0 := time.Unix(10, 0)

	if act, ok := km.Match(KeyEvent{Code: KeyText, Text: "p", Mod: ModCtrl}, t0); !ok || act != "palette" {
		t.Fatalf("direct bind failed: act=%q ok=%v", act, ok)
	}
	if act, ok := km.Match(KeyEvent{Code: KeyText, Text: "x", Mod: ModCtrl}, t0); !ok || act != "" || !km.LeaderArmed(t0) {
		t.Fatalf("leader arm failed: act=%q ok=%v", act, ok)
	}
	if act, ok := km.Match(KeyEvent{Code: KeyText, Text: "b"}, t0.Add(100*time.Millisecond)); !ok || act != "sidebar" {
		t.Fatalf("chord failed: act=%q ok=%v", act, ok)
	}
	if km.LeaderArmed(t0.Add(100 * time.Millisecond)) {
		t.Fatal("leader should disarm after chord")
	}
}
