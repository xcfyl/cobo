package render

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/text"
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

	// Mutating 1 cell emits only that cell with ZERO redundant cursor hide/show/DECSCUSR!
	out.Reset()
	b.SetRune(10, 1, '⠋', color.RGB(124, 196, 250), color.None, 0)
	st3, err := r.Render(&out, b, cur)
	if err != nil {
		t.Fatal(err)
	}
	s3 := out.String()
	if st3.Full || st3.ChangedCells != 1 || st3.Bytes > 96 {
		t.Fatalf("expected tiny 1-cell delta, got %+v (%q)", st3, s3)
	}
	if !st3.Sync2026 || st3.CursorReset {
		t.Fatalf("expected Sync2026=true and CursorReset=false on steady delta: %+v", st3)
	}
	if strings.Contains(s3, "\x1b[?25l") || strings.Contains(s3, "\x1b[?25h") || strings.Contains(s3, " q") {
		t.Fatalf("steady ?2026 delta must not emit redundant cursor hide/show or DECSCUSR: %q", s3)
	}

	// Queued control sequence (e.g. OSC 2 title) flushes atomically inside ?2026h ... ?2026l.
	out.Reset()
	r.QueueControl([]byte("\x1b]2;cobo · test\x07"))
	b.SetRune(10, 1, '⠙', color.RGB(124, 196, 250), color.None, 0)
	st4, err := r.Render(&out, b, cur)
	if err != nil {
		t.Fatal(err)
	}
	s4 := out.String()
	if st4.ControlsSent != 1 || !strings.HasPrefix(s4, "\x1b[?2026h\x1b]2;cobo · test\x07") || !strings.HasSuffix(s4, "\x1b[?2026l") {
		t.Fatalf("expected OSC 2 merged inside ?2026 sync frame, st=%+v out=%q", st4, s4)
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

func TestDiffRendererSteadyHiddenZeroCursorChurn(t *testing.T) {
	r := New(term.Capabilities{SyncOutput2026: true, TrueColor: true})
	buf := buffer.New(40, 6, nil)
	var out bytes.Buffer

	// Frame 1: visible cursor.
	buf.Clear(color.RGB(10, 12, 11))
	buf.DrawText(0, 0, 20, "frame-1", color.RGB(220, 220, 220), color.None, 0)
	if _, err := r.Render(&out, buf, CursorSpec{X: 4, Y: 1, Visible: true, Style: CursorBar}); err != nil {
		t.Fatal(err)
	}

	// Frame 2: transition visible -> hidden emits ?25l exactly once.
	out.Reset()
	buf.DrawText(0, 0, 20, "frame-2", color.RGB(220, 220, 220), color.None, 0)
	if _, err := r.Render(&out, buf, CursorSpec{Visible: false}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "\x1b[?25l") != 1 {
		t.Fatalf("expected single ?25l on visible->hidden transition, got %q", out.String())
	}

	// Frame 3: steady hidden (false -> false) must emit ZERO ?25l / ?25h / DECSCUSR.
	out.Reset()
	buf.DrawText(0, 0, 20, "frame-3", color.RGB(220, 220, 220), color.None, 0)
	st, err := r.Render(&out, buf, CursorSpec{Visible: false})
	if err != nil {
		t.Fatal(err)
	}
	wire := out.String()
	if strings.Contains(wire, "\x1b[?25l") || strings.Contains(wire, "\x1b[?25h") || strings.Contains(wire, " q") || st.CursorReset {
		t.Fatalf("steady hidden frame must emit zero cursor control churn, stats=%+v wire=%q", st, wire)
	}
}

// miniVT102 is a strict VT102+BCE+TrueColor terminal screen emulator used to verify
// cell-for-cell visual equivalence of EL (\x1b[K) and DECSTBM+DL/IL hardware scrolling.
type miniVT102 struct {
	w, h     int
	cx, cy   int
	top, bot int
	curBG    color.RGBA
	runes    []rune
	bgs      []color.RGBA
}

func newMiniVT102(w, h int) *miniVT102 {
	vt := &miniVT102{
		w: w, h: h, top: 0, bot: h - 1,
		runes: make([]rune, w*h),
		bgs:   make([]color.RGBA, w*h),
	}
	for i := range vt.runes {
		vt.runes[i] = ' '
		vt.bgs[i] = color.None
	}
	return vt
}

func (vt *miniVT102) feed(s string) {
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		ch := rs[i]
		if ch == '\x1b' && i+1 < len(rs) {
			next := rs[i+1]
			if next == '[' {
				// CSI sequence
				j := i + 2
				for j < len(rs) && (rs[j] < 0x40 || rs[j] > 0x7e) {
					j++
				}
				if j < len(rs) {
					vt.handleCSI(string(rs[i+2:j]), rs[j])
					i = j
					continue
				}
			} else if next == ']' {
				// OSC sequence terminated by BEL or ST
				j := i + 2
				for j < len(rs) && rs[j] != '\x07' {
					if rs[j] == '\x1b' && j+1 < len(rs) && rs[j+1] == '\\' {
						j++
						break
					}
					j++
				}
				i = j
				continue
			}
		}
		switch ch {
		case '\r':
			vt.cx = 0
		case '\n':
			if vt.cy < vt.h-1 {
				vt.cy++
			}
		default:
			if vt.cy >= 0 && vt.cy < vt.h && vt.cx >= 0 && vt.cx < vt.w {
				cw := max(1, text.MeasureGrapheme(string(ch), text.WidthUnicode2027).Width)
				idx := vt.cy*vt.w + vt.cx
				vt.runes[idx] = ch
				vt.bgs[idx] = vt.curBG
				if cw == 2 && vt.cx+1 < vt.w {
					vt.runes[idx+1] = 0
					vt.bgs[idx+1] = vt.curBG
				}
				vt.cx += cw
			}
		}
	}
}

func (vt *miniVT102) handleCSI(params string, final rune) {
	if strings.HasPrefix(params, "?") || strings.HasSuffix(params, " ") {
		return // DEC private mode (?2026, ?25) or DECSCUSR
	}
	parseInts := func() []int {
		if params == "" {
			return nil
		}
		parts := strings.Split(params, ";")
		out := make([]int, len(parts))
		for k, p := range parts {
			v, _ := strconv.Atoi(p)
			out[k] = v
		}
		return out
	}
	switch final {
	case 'H', 'f':
		ps := parseInts()
		r, c := 1, 1
		if len(ps) >= 1 && ps[0] > 0 {
			r = ps[0]
		}
		if len(ps) >= 2 && ps[1] > 0 {
			c = ps[1]
		}
		vt.cy = max(0, min(vt.h-1, r-1))
		vt.cx = max(0, min(vt.w-1, c-1))
	case 'C':
		n := 1
		if ps := parseInts(); len(ps) > 0 && ps[0] > 0 {
			n = ps[0]
		}
		vt.cx = min(vt.w-1, vt.cx+n)
	case 'D':
		n := 1
		if ps := parseInts(); len(ps) > 0 && ps[0] > 0 {
			n = ps[0]
		}
		vt.cx = max(0, vt.cx-n)
	case 'B':
		n := 1
		if ps := parseInts(); len(ps) > 0 && ps[0] > 0 {
			n = ps[0]
		}
		vt.cy = min(vt.h-1, vt.cy+n)
	case 'A':
		n := 1
		if ps := parseInts(); len(ps) > 0 && ps[0] > 0 {
			n = ps[0]
		}
		vt.cy = max(0, vt.cy-n)
	case 'K': // EL with BCE
		for x := vt.cx; x < vt.w; x++ {
			idx := vt.cy*vt.w + x
			vt.runes[idx] = ' '
			vt.bgs[idx] = vt.curBG
		}
	case 'r': // DECSTBM
		ps := parseInts()
		if len(ps) == 0 {
			vt.top, vt.bot = 0, vt.h-1
		} else {
			t := max(1, ps[0]) - 1
			b := vt.h - 1
			if len(ps) >= 2 && ps[1] > 0 {
				b = min(vt.h-1, ps[1]-1)
			}
			vt.top, vt.bot = t, b
		}
		vt.cx, vt.cy = 0, 0
	case 'M': // DL inside [top..bot]
		n := 1
		if ps := parseInts(); len(ps) > 0 && ps[0] > 0 {
			n = ps[0]
		}
		if vt.cy < vt.top || vt.cy > vt.bot {
			return
		}
		for y := vt.cy; y <= vt.bot; y++ {
			dst := y * vt.w
			if y+n <= vt.bot {
				src := (y + n) * vt.w
				copy(vt.runes[dst:dst+vt.w], vt.runes[src:src+vt.w])
				copy(vt.bgs[dst:dst+vt.w], vt.bgs[src:src+vt.w])
			} else {
				for x := 0; x < vt.w; x++ {
					vt.runes[dst+x] = ' '
					vt.bgs[dst+x] = vt.curBG
				}
			}
		}
	case 'L': // IL inside [top..bot]
		n := 1
		if ps := parseInts(); len(ps) > 0 && ps[0] > 0 {
			n = ps[0]
		}
		if vt.cy < vt.top || vt.cy > vt.bot {
			return
		}
		for y := vt.bot; y >= vt.cy; y-- {
			dst := y * vt.w
			if y-n >= vt.cy {
				src := (y - n) * vt.w
				copy(vt.runes[dst:dst+vt.w], vt.runes[src:src+vt.w])
				copy(vt.bgs[dst:dst+vt.w], vt.bgs[src:src+vt.w])
			} else {
				for x := 0; x < vt.w; x++ {
					vt.runes[dst+x] = ' '
					vt.bgs[dst+x] = vt.curBG
				}
			}
		}
	case 'm': // SGR (track BG for BCE accuracy)
		ps := parseInts()
		if len(ps) == 0 {
			vt.curBG = color.None
			return
		}
		for k := 0; k < len(ps); k++ {
			switch ps[k] {
			case 0, 49:
				vt.curBG = color.None
			case 48:
				if k+4 < len(ps) && ps[k+1] == 2 {
					vt.curBG = color.RGB(uint8(ps[k+2]), uint8(ps[k+3]), uint8(ps[k+4]))
					k += 4
				} else if k+2 < len(ps) && ps[k+1] == 5 {
					k += 2
				}
			case 38:
				if k+4 < len(ps) && ps[k+1] == 2 {
					k += 4
				} else if k+2 < len(ps) && ps[k+1] == 5 {
					k += 2
				}
			}
		}
	}
}

func assertVTEqualsBuffer(t *testing.T, vt *miniVT102, b *buffer.Buffer, label string) {
	t.Helper()
	w, h := b.Width(), b.Height()
	for y := range h {
		for x := range w {
			c := b.CellAt(x, y)
			if c.Width == 0 {
				continue
			}
			wantR := ' '
			for _, r := range c.Text {
				wantR = r
				break
			}
			idx := y*w + x
			if vt.runes[idx] != wantR || vt.bgs[idx] != c.BG {
				t.Fatalf("%s mismatch at (%d,%d): vt=(%q,%v) want=(%q,%v)",
					label, x, y, vt.runes[idx], vt.bgs[idx], wantR, c.BG)
			}
		}
	}
}

func paintScrollFrame(b *buffer.Buffer, offset int, bg, chromeBG color.RGBA) {
	w, h := b.Width(), b.Height()
	fg := color.RGB(220, 230, 224)
	muted := color.RGB(130, 145, 136)
	b.Clear(bg)
	// Stationary TopBar (rows 0..1)
	b.FillRect(buffer.Rect{X: 0, Y: 0, W: w, H: 1}, chromeBG)
	b.DrawText(2, 0, w-4, "cobo · ~/cobo (main)                                  write", fg, color.None, 0)
	b.DrawHLine(0, 1, w, '─', muted, color.None)
	// Scrollable transcript band (rows 2..h-5) with realistic varied code/prose content.
	samples := []string{
		"func (r *DiffRenderer) detectScroll(back *Buffer, dmg *Damage) (int, int, int, bool)",
		"  ▸ 勘察 diff.go, scene.go · 读 2 · 搜 1 · 跑 3 · 1 处已绕过 · 107ms",
		"  1. 默认启用 DEC ?2026 同步输出：现代终端不再因 60ms 探针超时降级为非原子刷帧。",
		"  ▸ 测试 · go test -race ./pkg/tui/render ./pkg/tui/term ./pkg/tui/scene · 1.1s",
		"     ⎿  3 个包通过",
		"  + SyncOutput2026: isModernSyncTerminal(env), // zero-flicker atomic frame boundary",
		"  ◆ 硬件光标幂等化 + 控制序列合批，稳态帧彻底消除冗余 ?25l/?25h 与 DECSCUSR。",
	}
	bodyH := h - 6
	for i := range bodyH {
		y := 2 + i
		lineNo := offset + i
		if lineNo%6 == 5 {
			continue // blank separator row
		}
		b.DrawText(4, y, w-8, fmt.Sprintf("%03d  %s", lineNo, samples[lineNo%len(samples)]), fg, color.None, 0)
	}
	// Moving 1-col right-edge overlay scrollbar thumb at x = w-1!
	thumbY := 2 + (offset % max(1, bodyH-2))
	b.SetRune(w-1, thumbY, '┃', fg, bg, 0)
	b.SetRune(w-1, thumbY+1, '┃', fg, bg, 0)
	// Stationary Composer + Footer (rows h-4..h-1)
	b.FillRect(buffer.Rect{X: 0, Y: h - 3, W: w, H: 2}, chromeBG)
	b.DrawText(4, h-3, w-8, "> input prompt docked at bottom", fg, color.None, 0)
	b.DrawText(2, h-1, w-4, "● deepseek-flash · write · 14% ctx", muted, color.None, 0)
}

func TestDiffRendererELAndDECSTBMScrollRoundTrip(t *testing.T) {
	const W, H = 120, 30
	bg := color.RGB(9, 12, 10)
	chromeBG := color.RGB(16, 22, 18)

	// 1. Compare full-frame EL (\x1b[K) compression against raw spaces.
	capsPlain := term.Capabilities{TrueColor: true}
	capsVT102 := term.Capabilities{TrueColor: true, EraseLine: true, ScrollRegion: true}
	rPlain := New(capsPlain)
	rVT := New(capsVT102)
	bPlain := buffer.New(W, H, nil)
	b := buffer.New(W, H, nil)
	paintScrollFrame(bPlain, 0, bg, chromeBG)
	paintScrollFrame(b, 0, bg, chromeBG)

	var outPlain, outVT bytes.Buffer
	stPlain, _ := rPlain.Render(&outPlain, bPlain, CursorSpec{X: 6, Y: H - 3, Visible: true})
	stVT, _ := rVT.Render(&outVT, b, CursorSpec{X: 6, Y: H - 3, Visible: true})
	if !strings.Contains(outVT.String(), "\x1b[K") {
		t.Fatalf("expected EL (\\x1b[K) compression in full frame")
	}
	if stVT.Bytes*10 >= stPlain.Bytes*7 {
		t.Fatalf("expected EL to cut full-frame bytes by >30%% on dense rows: plain=%d vt=%d", stPlain.Bytes, stVT.Bytes)
	}
	vt := newMiniVT102(W, H)
	vt.feed(outVT.String())
	assertVTEqualsBuffer(t, vt, b, "initial-EL-frame")

	// 2. Scroll UP (+3) and DOWN (-3) using Render (non-swap) and verify VT102 exact match + byte shrinkage.
	paintScrollFrame(bPlain, 3, bg, chromeBG)
	paintScrollFrame(b, 3, bg, chromeBG)
	outPlain.Reset()
	outVT.Reset()
	stPlainUp, _ := rPlain.Render(&outPlain, bPlain, CursorSpec{X: 6, Y: H - 3, Visible: true})
	stVTUp, _ := rVT.Render(&outVT, b, CursorSpec{X: 6, Y: H - 3, Visible: true})
	if !stVTUp.Scrolled || !strings.Contains(outVT.String(), "M\x1b[r") {
		t.Fatalf("expected DECSTBM+DL scroll UP, st=%+v out=%q", stVTUp, outVT.String())
	}
	if stVTUp.Bytes > 900 || stVTUp.Bytes*4 >= stPlainUp.Bytes {
		t.Fatalf("expected >=4x byte drop and <900B scroll UP frame: plain=%d vt=%d", stPlainUp.Bytes, stVTUp.Bytes)
	}
	vt.feed(outVT.String())
	assertVTEqualsBuffer(t, vt, b, "scroll-up-+3")

	paintScrollFrame(b, 0, bg, chromeBG)
	outVT.Reset()
	stVTDown, _ := rVT.Render(&outVT, b, CursorSpec{X: 6, Y: H - 3, Visible: true})
	if !stVTDown.Scrolled || !strings.Contains(outVT.String(), "L\x1b[r") {
		t.Fatalf("expected DECSTBM+IL scroll DOWN, st=%+v", stVTDown)
	}
	vt.feed(outVT.String())
	assertVTEqualsBuffer(t, vt, b, "scroll-down--3")

	// 3. Five consecutive RenderSwap double-buffered scrolls (UP/UP/DOWN/UP/DOWN) must keep 100% pixel parity.
	rSwap := New(capsVT102)
	swapBuf := buffer.New(W, H, nil)
	vtSwap := newMiniVT102(W, H)
	offsets := []int{0, 3, 7, 4, 9, 5}
	for step, off := range offsets {
		paintScrollFrame(swapBuf, off, bg, chromeBG)
		outVT.Reset()
		_, st, err := rSwap.RenderSwap(&outVT, &swapBuf, CursorSpec{X: 6, Y: H - 3, Visible: true})
		if err != nil {
			t.Fatal(err)
		}
		if step > 0 && !st.Scrolled {
			t.Fatalf("step %d (off=%d): expected RenderSwap hardware scroll", step, off)
		}
		vtSwap.feed(outVT.String())
		// rSwap.Front() is the exact buffer just rendered on step.
		assertVTEqualsBuffer(t, vtSwap, rSwap.Front(), fmt.Sprintf("swap-step-%d-off-%d", step, off))
	}
	swapBuf.Release()
	rSwap.Release()
	if swapBuf.Links().ActiveCount() != 0 {
		t.Fatalf("expected 0 leaked links after swap scroll release")
	}
}

func BenchmarkDiff132x32Scroll3Lines(b *testing.B) {
	bg := color.RGB(9, 12, 10)
	chromeBG := color.RGB(16, 22, 18)

	runBench := func(b *testing.B, caps term.Capabilities) {
		r := New(caps)
		buf := buffer.New(132, 32, nil)
		cur := CursorSpec{X: 6, Y: 29, Visible: true, Style: CursorBar}
		paintScrollFrame(buf, 0, bg, chromeBG)
		_, _ = r.Render(io.Discard, buf, cur)

		b.ReportAllocs()
		b.ResetTimer()
		var totalBytes int64
		for i := range b.N {
			off := (i % 2) * 3
			paintScrollFrame(buf, off, bg, chromeBG)
			st, _ := r.Render(io.Discard, buf, cur)
			totalBytes += int64(st.Bytes)
		}
		b.ReportMetric(float64(totalBytes)/float64(b.N), "wireB/op")
	}

	b.Run("NoVT102_Baseline", func(b *testing.B) {
		runBench(b, term.Capabilities{TrueColor: true})
	})
	b.Run("With_EL_And_DECSTBM", func(b *testing.B) {
		runBench(b, term.Capabilities{TrueColor: true, EraseLine: true, ScrollRegion: true})
	})
}
