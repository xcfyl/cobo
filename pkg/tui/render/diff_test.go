package render

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/term"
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

func TestDiffRendererRenderSwapTwoFrameDamage(t *testing.T) {
	r := New(term.Capabilities{SyncOutput2026: true, TrueColor: true})
	back := buffer.New(20, 4, nil)
	bg := color.RGB(10, 12, 14)
	fg := color.RGB(230, 235, 240)
	back.Clear(bg)
	back.DrawText(0, 0, 10, "header", fg, color.None, 0)

	var out bytes.Buffer
	origPtr := back
	prev, st1, err := r.RenderSwap(&out, &back, CursorSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if back == origPtr || !st1.Full || !prev.All() {
		t.Fatalf("expected pointer swap and full prevDamage on first frame: swapped=%v st=%+v", back != origPtr, st1)
	}

	// Next frame repaints union(prevDamage, curDamage) — here full since frame 1 was full.
	back.Clear(bg)
	back.DrawText(0, 0, 10, "header", fg, color.None, 0)
	back.SetRune(0, 2, '1', fg, bg, 0)
	out.Reset()
	_, st2, err := r.RenderSwap(&out, &back, CursorSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if st2.ChangedCells != 1 || !strings.Contains(out.String(), "1") {
		t.Fatalf("expected 1 changed cell on frame 2, got %+v (%q)", st2, out.String())
	}

	// Frame 3 touches ONLY row 2 (replaying previous row 2 damage plus new value).
	back.SetRune(0, 2, '2', fg, bg, 0)
	out.Reset()
	prev3, st3, err := r.RenderSwap(&out, &back, CursorSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if st3.ChangedCells != 1 || prev3.DirtyRowCount() != 1 || !prev3.RowDirty(2) {
		t.Fatalf("expected single-row swap damage on row 2, st=%+v dirty=%d", st3, prev3.DirtyRowCount())
	}
}

func TestDiffRendererSelectiveSGRCursorAndREP(t *testing.T) {
	fg := color.RGB(180, 220, 240)
	bg := color.RGB(12, 18, 24)
	// Turning off Bold while keeping TrueColor FG/BG should pick SGR 22 instead of 0;38;2;...;48;2;...
	seq := string(appendSGRDelta(nil, true, buffer.AttrBold, fg, bg, color.None, 0, fg, bg, color.None, true))
	if seq != "\x1b[22m" {
		t.Fatalf("expected selective bold-off \\x1b[22m, got %q", seq)
	}
	// Turning off Bold while keeping Dim must emit 22;2 so Dim survives.
	seqDim := string(appendSGRDelta(nil, true, buffer.AttrBold|buffer.AttrDim, fg, bg, color.None, buffer.AttrDim, fg, bg, color.None, true))
	if seqDim != "\x1b[22;2m" {
		t.Fatalf("expected \\x1b[22;2m, got %q", seqDim)
	}
	// Same-row col 0 uses single-byte CR; short forward jump uses CUF.
	if mv := string(appendMoveCursor(nil, 12, 4, 0, 4)); mv != "\r" {
		t.Fatalf("expected \\r for same-row col 0, got %q", mv)
	}
	if mv := string(appendMoveCursor(nil, 2, 4, 5, 4)); mv != "\x1b[3C" {
		t.Fatalf("expected \\x1b[3C, got %q", mv)
	}

	// REP compresses a 120-column UTF-8 hairline rule dramatically.
	b := buffer.New(120, 1, nil)
	b.DrawHLine(0, 0, 120, '─', fg, bg)
	var outNoRep, outRep bytes.Buffer
	_, _ = New(term.Capabilities{TrueColor: true, RepeatChar: false}).Render(&outNoRep, b, CursorSpec{})
	b.MarkAllDirty()
	_, _ = New(term.Capabilities{TrueColor: true, RepeatChar: true}).Render(&outRep, b, CursorSpec{})
	if !strings.Contains(outRep.String(), "─\x1b[119b") {
		t.Fatalf("expected REP compression ─\\x1b[119b, got %q", outRep.String())
	}
	if outRep.Len() >= outNoRep.Len()/3 {
		t.Fatalf("expected >66%% byte savings with REP: rep=%d raw=%d", outRep.Len(), outNoRep.Len())
	}
}

func TestInlineRendererGrowShrinkFlushAboveAndFinish(t *testing.T) {
	ir := NewInline(term.Capabilities{SyncOutput2026: true, TrueColor: true})
	var out bytes.Buffer

	b1 := buffer.New(20, 2, nil)
	b1.DrawText(0, 0, 20, "line 0", color.RGB(220, 220, 220), color.None, 0)
	b1.DrawText(0, 1, 20, "prompt>", color.RGB(100, 240, 160), color.None, 0)
	st1, err := ir.Render(&out, b1, CursorSpec{X: 7, Y: 1, Visible: true, Style: CursorBar})
	if err != nil {
		t.Fatal(err)
	}
	s1 := out.String()
	if strings.Contains(s1, "\x1b[1;1H") || strings.Contains(s1, "\x1b[H") {
		t.Fatalf("InlineRenderer must never emit absolute CUP: %q", s1)
	}
	if ir.ActiveHeight() != 2 || st1.ChangedCells == 0 {
		t.Fatalf("unexpected inline state: h=%d st=%+v", ir.ActiveHeight(), st1)
	}

	// Grow to 4 rows.
	out.Reset()
	b2 := buffer.New(20, 4, nil)
	b2.DrawText(0, 3, 20, "grown", color.RGB(220, 220, 220), color.None, 0)
	if _, err := ir.Render(&out, b2, CursorSpec{X: 5, Y: 3, Visible: true}); err != nil {
		t.Fatal(err)
	}
	if ir.ActiveHeight() != 4 || !strings.Contains(out.String(), "\r\n\r\n") {
		t.Fatalf("expected inline height growth to 4 with 2 newlines, h=%d out=%q", ir.ActiveHeight(), out.String())
	}

	// Shrink back to 2 rows (must erase trailing lines with CSI J).
	out.Reset()
	if _, err := ir.Render(&out, b1, CursorSpec{X: 7, Y: 1, Visible: true}); err != nil {
		t.Fatal(err)
	}
	if ir.ActiveHeight() != 2 || !strings.Contains(out.String(), "\x1b[J") {
		t.Fatalf("expected CSI J erase on shrink, h=%d out=%q", ir.ActiveHeight(), out.String())
	}

	// FlushAbove commits permanent scrollback lines and resets activeHeight.
	out.Reset()
	if err := ir.FlushAbove(&out, "committed turn 1"); err != nil {
		t.Fatal(err)
	}
	if ir.ActiveHeight() != 0 || !strings.Contains(out.String(), "committed turn 1\r\n") {
		t.Fatalf("unexpected FlushAbove output: h=%d out=%q", ir.ActiveHeight(), out.String())
	}

	// Re-render and Finish(erase=true).
	_, _ = ir.Render(&out, b1, CursorSpec{})
	out.Reset()
	if err := ir.Finish(&out, true); err != nil {
		t.Fatal(err)
	}
	if ir.ActiveHeight() != 0 || !strings.Contains(out.String(), "\x1b[J") || !strings.Contains(out.String(), "\x1b[?25h") {
		t.Fatalf("unexpected Finish output: %q", out.String())
	}
}

func BenchmarkDiff200x60SwapSingleRow(b *testing.B) {
	caps := term.Capabilities{SyncOutput2026: true, Grapheme2027: true, TrueColor: true, RepeatChar: true}
	r := New(caps)
	buf := buffer.New(200, 60, nil)
	bg := color.RGB(13, 17, 23)
	fg := color.RGB(228, 235, 245)
	buf.Clear(bg)
	for y := range 60 {
		buf.DrawText(2, y, 180, "func sanitizeLocalPath(raw string) (string, bool) // 中文注释测试性能", fg, color.None, 0)
	}
	cur := CursorSpec{X: 10, Y: 58, Visible: true, Style: CursorBar}
	_, _, _ = r.RenderSwap(io.Discard, &buf, cur)
	// Seed second frame buffer once.
	buf.Clear(bg)
	for y := range 60 {
		buf.DrawText(2, y, 180, "func sanitizeLocalPath(raw string) (string, bool) // 中文注释测试性能", fg, color.None, 0)
	}
	_, _, _ = r.RenderSwap(io.Discard, &buf, cur)

	frames := []rune{'⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'}
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		buf.SetRune(2, 57, frames[i%len(frames)], color.RGB(124, 196, 250), bg, 0)
		_, _, _ = r.RenderSwap(io.Discard, &buf, cur)
	}
}
