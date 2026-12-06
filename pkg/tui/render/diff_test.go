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
