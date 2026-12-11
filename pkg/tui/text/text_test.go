package text

import (
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/color"
)

func TestGraphemePoolZeroLeakAndReuse(t *testing.T) {
	p := NewGraphemePool()
	ascii := p.Intern("A")
	if ascii.IsPooled() || ascii.Rune() != 'A' {
		t.Fatalf("expected inline ASCII glyph, got %v", ascii)
	}
	cjk := p.Intern("中")
	if cjk.IsPooled() || cjk.Rune() != '中' {
		t.Fatalf("expected inline CJK glyph, got %v", cjk)
	}
	if p.LiveCount() != 0 {
		t.Fatalf("single runes should not consume pool slots, got %d", p.LiveCount())
	}

	fam := "👨‍👩‍👧"
	g1 := p.Intern(fam)
	g2 := p.Intern(fam)
	if !g1.IsPooled() || g1 != g2 {
		t.Fatalf("expected pooled deduped glyph: g1=%v g2=%v", g1, g2)
	}
	if p.LiveCount() != 1 || p.String(g1) != fam {
		t.Fatalf("unexpected pool state: count=%d str=%q", p.LiveCount(), p.String(g1))
	}
	p.Release(g1)
	if p.LiveCount() != 1 {
		t.Fatalf("expected refcount 1 after first release, live=%d", p.LiveCount())
	}
	p.Release(g2)
	if p.LiveCount() != 0 {
		t.Fatalf("expected pool reclaimed after last release, live=%d", p.LiveCount())
	}
	// Slot reuse check.
	g3 := p.Intern("✍️")
	if g3 != g1 {
		t.Fatalf("expected freed slot %v to be reused, got %v", g1, g3)
	}
	p.Release(g3)
}

func TestWidthUncertaintyAndWrap(t *testing.T) {
	if info := MeasureGrapheme("中", WidthUnicode2027); info.Width != 2 || info.Uncertain {
		t.Fatalf("unexpected CJK measure: %+v", info)
	}
	if info := MeasureGrapheme("✍️", WidthUnicode2027); !info.Uncertain {
		t.Fatalf("VS16 emoji should be flagged uncertain for CUP guardrail: %+v", info)
	}
	if info := MeasureGrapheme("👨‍👩‍👧", WidthUnicode2027); info.Width != 2 || !info.Uncertain {
		t.Fatalf("ZWJ emoji should be width 2 and uncertain: %+v", info)
	}
	lines := Wrap("你好世界测试换行", 8, WidthUnicode2027)
	if len(lines) != 2 || lines[0].Text != "你好世界" || !lines[0].Wrapped || lines[1].Text != "测试换行" || lines[1].Wrapped {
		t.Fatalf("unexpected wrap: %+v", lines)
	}
	if got := Truncate("你好世界abc", 6, "…", WidthUnicode2027); StringWidth(got, WidthUnicode2027) > 6 {
		t.Fatalf("truncate overflowed 6 cols: %q", got)
	}
}

func TestParseANSIAndOSC8(t *testing.T) {
	in := "\x1b[1;38;2;124;196;250m\x1b]8;;https://cobo.local\x07hi\x1b]8;;\x07\x1b[0m ok"
	spans := ParseANSI(in, color.None, color.None)
	if len(spans) != 2 {
		t.Fatalf("expected 2 spans, got %+v", spans)
	}
	if spans[0].Text != "hi" || spans[0].Attr&StyleBold == 0 || spans[0].FG != color.RGB(124, 196, 250) || spans[0].Link != "https://cobo.local" {
		t.Fatalf("unexpected first span: %+v", spans[0])
	}
	if spans[1].Text != " ok" || spans[1].Link != "" || spans[1].Attr != 0 {
		t.Fatalf("unexpected second span: %+v", spans[1])
	}
}

func TestVisibleWindowKeepsCursorInsideViewport(t *testing.T) {
	url := "https://api.deepseek.com/v1/chat/completions"
	for _, cur := range []int{0, 5, 11, 12, 24, len(url)} {
		w := VisibleWindow(url, cur, 16, WidthUnicode2027)
		if gotW := StringWidth(w.Text, WidthUnicode2027); gotW > 16 {
			t.Fatalf("cur=%d: width %d > 16 (%q)", cur, gotW, w.Text)
		}
		if w.CursorX < 0 || w.CursorX >= 16 {
			t.Fatalf("cur=%d: CursorX %d out of [0,15] (%q)", cur, w.CursorX, w.Text)
		}
	}
	end := VisibleWindow(url, len(url), 16, WidthUnicode2027)
	if !end.ClippedLeft || end.ClippedRight || !strings.HasSuffix(end.Text, "completions") {
		t.Fatalf("end window should reveal tail of URL: %+v", end)
	}
	zh := "配置自定义模型接口地址与密钥验证"
	zhW := StringWidth(zh, WidthUnicode2027)
	for _, cur := range []int{0, 6, 14, zhW} {
		w := VisibleWindow(zh, cur, 12, WidthUnicode2027)
		if gotW := StringWidth(w.Text, WidthUnicode2027); gotW > 12 {
			t.Fatalf("zh cur=%d: width %d > 12 (%q)", cur, gotW, w.Text)
		}
	}
}
