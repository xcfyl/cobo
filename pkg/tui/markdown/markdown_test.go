package markdown

import (
	"fmt"
	"strings"
	"testing"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/text"
	"cobo.local/agent/pkg/tui/theme"
)

func linesText(lines []Line) string {
	var sb strings.Builder
	for i, ln := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		for _, r := range ln.Runs {
			sb.WriteString(r.Text)
		}
	}
	return sb.String()
}

func TestStableBoundary(t *testing.T) {
	closed := "first para\n\nsecond para"
	off := StableBoundary(closed)
	if off <= 0 || closed[:off] != "first para\n\n" {
		t.Fatalf("unexpected boundary %d -> %q", off, closed[:off])
	}
	openFence := "intro\n\n```go\nfunc a() {}\n\nfunc b() {}"
	off = StableBoundary(openFence)
	if openFence[:off] != "intro\n\n" {
		t.Fatalf("must not split inside unclosed fence, got %q", openFence[:off])
	}
}

func TestRenderStreamingOpenFenceHidesBackticks(t *testing.T) {
	th := theme.Default(false)
	src := "说明：\n\n```go\nfunc hello() int {\n\treturn 1"
	lines := RenderStreaming(src, 60, th, text.WidthUnicode2027)
	out := linesText(lines)
	if strings.Contains(out, "```") {
		t.Fatalf("streaming render leaked raw fence markers:\n%s", out)
	}
	if !strings.Contains(out, "func hello()") {
		t.Fatalf("missing code body:\n%s", out)
	}
}

func TestRenderRichBlocksAndWordWrap(t *testing.T) {
	th := theme.Default(false)
	src := strings.TrimSpace(`
## 标题 H2

包含 **粗体**、*斜体*、~~删除~~、` + "`code`" + ` 与 [链接](https://example.com) 以及 pooled grapheme 不断词测试。

> 引用段落

- [x] 已完成
- [ ] 待处理

| 列A | 列B |
| --- | --- |
| foo | bar |
`)
	lines := Render(src, 46, th, text.WidthUnicode2027)
	var foundBold, foundItalic, foundStrike, foundLink bool
	for _, ln := range lines {
		for _, r := range ln.Runs {
			if r.Text == "粗体" && r.Attr&buffer.AttrBold != 0 {
				foundBold = true
			}
			if r.Text == "斜体" && r.Attr&buffer.AttrItalic != 0 {
				foundItalic = true
			}
			if r.Text == "删除" && r.Attr&buffer.AttrStrike != 0 {
				foundStrike = true
			}
			if r.Text == "链接" && r.Link == "https://example.com" {
				foundLink = true
			}
		}
	}
	if !foundBold || !foundItalic || !foundStrike || !foundLink {
		t.Fatalf("missing inline attrs: bold=%v italic=%v strike=%v link=%v", foundBold, foundItalic, foundStrike, foundLink)
	}
	out := linesText(lines)
	if !strings.Contains(out, "grapheme") {
		t.Fatalf("expected ASCII word 'grapheme' not split mid-word:\n%s", out)
	}

	// CJK Kinsoku shori: closing punctuation (e.g. ，) must never begin a wrapped line.
	kinsokuSrc := "运行与验证 - 跑测试、构建、装依赖、git 操作；启动开发服务器并观察输出。改完会真的去验证，失败会照实说"
	for w := 24; w <= 96; w++ {
		for _, ln := range Render(kinsokuSrc, w, th, text.WidthUnicode2027) {
			txt := linesText([]Line{ln})
			gs := text.Graphemes(txt)
			if len(gs) > 0 && text.IsNoLineStart(gs[0]) {
				t.Fatalf("width=%d broke Kinsoku rule with leading %q in line %q", w, gs[0], txt)
			}
		}
	}

	// Narrow width triggers compact GFM table card fallback without panic.
	narrow := Render("| HeaderOne | HeaderTwo |\n| --- | --- |\n| val1 | val2 |", 18, th, text.WidthUnicode2027)
	if len(narrow) == 0 {
		t.Fatal("expected narrow table fallback lines")
	}

	// PaintLine writes OSC 8 link directly into buffer.
	pool := text.NewGraphemePool()
	buf := buffer.New(60, len(lines)+1, pool)
	for i, ln := range lines {
		PaintLine(buf, 0, i, 60, ln)
	}
}

func TestBlockCacheHitAndEviction(t *testing.T) {
	c := NewBlockCache(2)
	th := theme.Default(false)
	a1 := c.RenderCached("m1", "hello **world**", 60, th, text.WidthUnicode2027, false)
	a2 := c.RenderCached("m1", "hello **world**", 60, th, text.WidthUnicode2027, false)
	if &a1[0] != &a2[0] {
		t.Fatal("expected cache hit returning same slice")
	}
	c.RenderCached("m2", "second", 60, th, text.WidthUnicode2027, false)
	c.RenderCached("m3", "third", 60, th, text.WidthUnicode2027, false)
	if c.Len() != 2 {
		t.Fatalf("expected bounded eviction len=2, got %d", c.Len())
	}
}

func BenchmarkMarkdown100TurnsCached(b *testing.B) {
	th := theme.Default(false)
	cache := NewBlockCache(256)
	type turn struct {
		id, src string
	}
	turns := make([]turn, 100)
	for i := range turns {
		turns[i] = turn{
			id:  fmt.Sprintf("turn-%d", i),
			src: fmt.Sprintf("### Turn %d\n\n修改 `pkg/tui/render/diff.go` 并验证 **0 allocs**。\n\n```go\nfunc step%d(x int) int { return x + 1 }\n```", i, i),
		}
		cache.RenderCached(turns[i].id, turns[i].src, 80, th, text.WidthUnicode2027, false)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, tn := range turns {
			_ = cache.RenderCached(tn.id, tn.src, 80, th, text.WidthUnicode2027, false)
		}
	}
}
