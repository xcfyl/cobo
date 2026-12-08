package render

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/term"
)

func TestDiffRendererMinimalDeltaSyncOutputAndEmojiGuardrail(t *testing.T) {
	caps := term.Capabilities{SyncOutput2026: true, Grapheme2027: false, TrueColor: true}
	r := New(caps)
	b := buffer.New(40, 4, nil)
	b.Clear(color.RGB(13, 17, 23))
	b.DrawText(0, 0, 20, "hi ✍️ |border", color.RGB(230, 235, 245), color.None, 0)

	var out bytes.Buffer
	cur := CursorSpec{X: 5, Y: 2, Visible: true, Style: CursorBar}
	st1, err := r.Render(&out, b, cur)
	if err != nil {
		t.Fatal(err)
	}
	s1 := out.String()
	if !strings.HasPrefix(s1, "\x1b[?2026h") || !strings.HasSuffix(s1, "\x1b[?2026l") {
		t.Fatalf("expected CSI 2026 sync frame wrap, got %q", s1)
	}
	if !strings.Contains(s1, "\x1b[3;6H\x1b[6 q\x1b[?25h") {
		t.Fatalf("expected hardware cursor positioned at row 3 col 6 bar shape")
	}
	// After uncertain VS16 emoji ✍️, next cell must emit explicit CUP guardrail.
	if !strings.Contains(s1, "✍️\x1b[1;") {
		t.Fatalf("expected explicit CUP guardrail immediately after uncertain emoji, output=%q", s1)
	}
	if !st1.Full || st1.ChangedCells == 0 {
		t.Fatalf("expected initial full frame: %+v", st1)
	}

	// Identical frame emits 0 bytes!
	out.Reset()
	st2, err := r.Render(&out, b, cur)
	if err != nil {
		t.Fatal(err)
	}
	if st2.Bytes != 0 || st2.ChangedCells != 0 {
		t.Fatalf("expected 0 bytes for unchanged frame, got %+v", st2)
	}

	// Mutating 1 cell emits only that cell!
	out.Reset()
	b.SetRune(10, 1, '⠋', color.RGB(124, 196, 250), color.None, 0)
	st3, err := r.Render(&out, b, cur)
	if err != nil {
		t.Fatal(err)
	}
	if st3.Full || st3.ChangedCells != 1 || st3.Bytes > 96 {
		t.Fatalf("expected tiny 1-cell delta, got %+v (%q)", st3, out.String())
	}
}

func TestDiffRendererHyperlinkURLChangeSameText(t *testing.T) {
	caps := term.Capabilities{SyncOutput2026: true, TrueColor: true}
	r := New(caps)
	b := buffer.New(20, 2, nil)
	fg := color.RGB(100, 180, 255)
	bg := color.RGB(10, 12, 16)

	b.Clear(bg)
	b.DrawLinkedText(0, 0, 10, "open", fg, color.None, buffer.AttrUnderline, "https://example.com/old")
	var out bytes.Buffer
	if _, err := r.Render(&out, b, CursorSpec{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "\x1b]8;;https://example.com/old\x07") {
		t.Fatalf("missing initial OSC 8 URL: %q", out.String())
	}

	// Same visible text, only hyperlink URL changes after Clear (regression test for LinkID collision).
	b.Clear(bg)
	b.DrawLinkedText(0, 0, 10, "open", fg, color.None, buffer.AttrUnderline, "https://example.com/new")
	out.Reset()
	st, err := r.Render(&out, b, CursorSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if st.ChangedCells != 4 {
		t.Fatalf("expected 4 changed hyperlink cells, got %+v (%q)", st, out.String())
	}
	if !strings.Contains(out.String(), "\x1b]8;;https://example.com/new\x07") {
		t.Fatalf("missing updated OSC 8 URL: %q", out.String())
	}
	if got := b.Links().ActiveCount(); got != 1 {
		t.Fatalf("expected old URL reclaimed after syncFront, active=%d", got)
	}

	// Switching to a distinct Buffer/LinkPool must seamlessly re-sync.
	other := buffer.New(20, 2, nil)
	other.Clear(bg)
	other.DrawLinkedText(0, 0, 10, "open", fg, color.None, buffer.AttrUnderline, "https://example.com/other")
	out.Reset()
	stOther, err := r.Render(&out, other, CursorSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if !stOther.Full || !strings.Contains(out.String(), "\x1b]8;;https://example.com/other\x07") {
		t.Fatalf("expected full resync on LinkPool swap: %+v (%q)", stOther, out.String())
	}

	b.Release()
	other.Release()
	r.Release()
	if b.Links().ActiveCount() != 0 || other.Links().ActiveCount() != 0 {
		t.Fatalf("expected all links released: b=%d other=%d", b.Links().ActiveCount(), other.Links().ActiveCount())
	}
}

func TestDiffRendererCurlyUnderlineAndColorSGR(t *testing.T) {
	caps := term.Capabilities{TrueColor: true}
	r := New(caps)
	b := buffer.New(16, 1, nil)
	fg := color.RGB(230, 230, 230)
	errCol := color.RGB(255, 80, 90)
	b.DrawText(0, 0, 4, "err", fg, color.None, buffer.AttrCurlUnderline)
	for x := range 3 {
		b.SetUnderlineColor(x, 0, errCol)
	}
	b.DrawText(3, 0, 4, "ok", fg, color.None, buffer.AttrCurlUnderline)

	var out bytes.Buffer
	if _, err := r.Render(&out, b, CursorSpec{}); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	if !strings.Contains(s, "4:3") {
		t.Fatalf("expected curly underline SGR 4:3, got %q", s)
	}
	if !strings.Contains(s, "58:2::255:80:90") {
		t.Fatalf("expected ITU colon underline color SGR 58:2::255:80:90, got %q", s)
	}
	if !strings.Contains(s, "\x1b[59m") {
		t.Fatalf("expected underline color reset SGR 59, got %q", s)
	}

	// Updating only the underline color must be detected on incremental diff.
	warnCol := color.RGB(240, 200, 60)
	b.SetUnderlineColor(0, 0, warnCol)
	out.Reset()
	st, err := r.Render(&out, b, CursorSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if st.ChangedCells != 1 || !strings.Contains(out.String(), "58:2::240:200:60") {
		t.Fatalf("expected 1-cell underline color delta, got %+v (%q)", st, out.String())
	}

	// ANSI256 fallback uses 58:5:<idx>.
	r256 := New(term.Capabilities{TrueColor: false})
	out.Reset()
	if _, err := r256.Render(&out, b, CursorSpec{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "58:5:") {
		t.Fatalf("expected 256-color underline SGR 58:5:, got %q", out.String())
	}
}

func BenchmarkDiff200x60SteadySingleSpinner(b *testing.B) {
	caps := term.Capabilities{SyncOutput2026: true, Grapheme2027: true, TrueColor: true}
	r := New(caps)
	buf := buffer.New(200, 60, nil)
	bg := color.RGB(13, 17, 23)
	fg := color.RGB(228, 235, 245)
	buf.Clear(bg)
	for y := range 60 {
		buf.DrawText(2, y, 180, "func sanitizeLocalPath(raw string) (string, bool) // 中文注释测试性能", fg, color.None, 0)
	}
	cur := CursorSpec{X: 10, Y: 58, Visible: true, Style: CursorBar}
	_, _ = r.Render(io.Discard, buf, cur)

	frames := []rune{'⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		buf.SetRune(2, 57, frames[i%len(frames)], color.RGB(124, 196, 250), bg, 0)
		_, _ = r.Render(io.Discard, buf, cur)
	}
}
