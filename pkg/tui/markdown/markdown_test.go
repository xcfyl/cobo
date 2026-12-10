package markdown

import (
	"fmt"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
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

func lineVisualWidth(ln Line, mode text.WidthMode) int {
	w := ln.Indent
	if ln.Rail != 0 {
		w += 2
	}
	for _, r := range ln.Runs {
		w += text.StringWidth(r.Text, mode)
	}
	return w
}

func assertLinesEqual(t *testing.T, label string, got, want []Line) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: line count mismatch got=%d want=%d\ngot:\n%s\nwant:\n%s",
			label, len(got), len(want), linesText(got), linesText(want))
	}
	for i := range got {
		g, w := got[i], want[i]
		if g.FillBG != w.FillBG || g.Rail != w.Rail || g.RailFG != w.RailFG ||
			g.Indent != w.Indent || g.Wrapped != w.Wrapped ||
			g.CodeBlockID != w.CodeBlockID || g.CopyText != w.CopyText ||
			len(g.Runs) != len(w.Runs) {
			t.Fatalf("%s: line %d metadata mismatch\ngot:  %+v\nwant: %+v", label, i, g, w)
		}
		for ri := range g.Runs {
			if g.Runs[ri] != w.Runs[ri] {
				t.Fatalf("%s: line %d run %d mismatch got=%+v want=%+v", label, i, ri, g.Runs[ri], w.Runs[ri])
			}
		}
	}
}

func TestParseBlocks(t *testing.T) {
	if got := ParseBlocks(""); got != nil {
		t.Fatalf("expected nil for empty input, got %v", got)
	}
	if got := ParseBlocks("   \n\n\t\n"); got != nil {
		t.Fatalf("expected nil for whitespace input, got %v", got)
	}

	src := strings.Join([]string{
		"# Title",
		"",
		"First paragraph line 1",
		"line 2",
		"",
		"```go title=main.go",
		"func main() {}",
		"```",
		"",
		"| Name | Score |",
		"| :--- | ---: |",
		"| Alice | 100 |",
		"",
		"- [x] done",
		"- [ ] todo",
		"",
		"> Plain quote",
		"",
		"> [!warning]",
		"> Watch out",
		"",
		"---",
		"",
		"trailing unclosed",
	}, "\r\n")

	blocks := ParseBlocks(src)
	wantKinds := []BlockKind{
		BlockHeading,
		BlockParagraph,
		BlockCodeFence,
		BlockTable,
		BlockList,
		BlockBlockquote,
		BlockCallout,
		BlockRule,
		BlockParagraph,
	}
	if len(blocks) != len(wantKinds) {
		t.Fatalf("got %d blocks, want %d: %+v", len(blocks), len(wantKinds), blocks)
	}
	for i, wk := range wantKinds {
		if blocks[i].Kind != wk {
			t.Errorf("block[%d].Kind = %s, want %s", i, blocks[i].Kind, wk)
		}
		if blocks[i].Hash == 0 {
			t.Errorf("block[%d].Hash should be non-zero", i)
		}
		if blocks[i].Kind.String() == "unknown" {
			t.Errorf("block[%d].Kind.String() returned unknown", i)
		}
		wantClosed := i < len(wantKinds)-1
		if blocks[i].Closed != wantClosed {
			t.Errorf("block[%d] (%s).Closed = %v, want %v", i, blocks[i].Kind, blocks[i].Closed, wantClosed)
		}
	}
	if blocks[0].Level != 1 {
		t.Errorf("heading level = %d, want 1", blocks[0].Level)
	}
	if blocks[2].Lang != "go" {
		t.Errorf("code fence lang = %q, want %q", blocks[2].Lang, "go")
	}
	if blocks[6].AlertType != "WARNING" {
		t.Errorf("callout AlertType = %q, want %q", blocks[6].AlertType, "WARNING")
	}

	// Deterministic hashing across identical inputs.
	blocks2 := ParseBlocks(strings.ReplaceAll(src, "\r\n", "\n"))
	for i := range blocks {
		if blocks[i].Hash != blocks2[i].Hash {
			t.Fatalf("block[%d] hash mismatch across CRLF normalization", i)
		}
	}

	// Nested 3-backtick fence inside a 4-backtick outer fence stays a single closed block.
	nested := "````markdown\n```go\nx := 1\n```\n````"
	nb := ParseBlocks(nested)
	if len(nb) != 1 || nb[0].Kind != BlockCodeFence || !nb[0].Closed || nb[0].Lang != "markdown" {
		t.Fatalf("unexpected 4-backtick parse result: %+v", nb)
	}

	// Unclosed tilde fence reports Closed=false.
	openTilde := "~~~python\nprint(1)\n"
	tb := ParseBlocks(openTilde)
	if len(tb) != 1 || tb[0].Kind != BlockCodeFence || tb[0].Closed || tb[0].Lang != "python" {
		t.Fatalf("unexpected open tilde fence: %+v", tb)
	}

	// Inline triple backticks on one line are a paragraph, not a code fence.
	inlineBT := ParseBlocks("```inline```")
	if len(inlineBT) != 1 || inlineBT[0].Kind != BlockParagraph {
		t.Fatalf("expected paragraph for inline triple backticks, got %+v", inlineBT)
	}

	// Unknown alert tag falls back to BlockBlockquote.
	unk := ParseBlocks("> [!UNKNOWN]\n> body\n\n")
	if len(unk) != 1 || unk[0].Kind != BlockBlockquote || unk[0].AlertType != "" {
		t.Fatalf("expected plain blockquote for unknown alert, got %+v", unk)
	}
}

func TestIncrementalStreamingBlockCacheReuse(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027
	cache := NewBlockCache(64)

	prefix := strings.Join([]string{
		"# Architecture",
		"",
		"First completed paragraph with **bold** and `inline` styling.",
		"",
		"```go",
		"func alpha() int { return 42 }",
		"```",
		"",
		"> [!NOTE]",
		"> Cached closed callout block.",
		"",
	}, "\n") + "\n"

	// Initial streaming render closes the 4 prefix blocks and leaves the trailing paragraph open.
	s1 := prefix + "Streaming tail word"
	l1 := cache.RenderCached("live", s1, 72, th, mode, true)
	assertLinesEqual(t, "s1", l1, RenderStreaming(s1, 72, th, mode))
	if cache.blockMisses != 4 || cache.blockHits != 0 {
		t.Fatalf("after s1: hits=%d misses=%d, want hits=0 misses=4", cache.blockHits, cache.blockMisses)
	}

	// Appending tokens to the trailing paragraph must NOT re-render any closed prefix block
	// and must ONLY parse the short trailing suffix.
	parsedBefore := cache.parsedBytes
	missesBefore := cache.blockMisses
	for i := 1; i <= 5; i++ {
		tail := fmt.Sprintf("Streaming tail word token-%d", i)
		cur := prefix + tail
		got := cache.RenderCached("live", cur, 72, th, mode, true)
		assertLinesEqual(t, fmt.Sprintf("step-%d", i), got, RenderStreaming(cur, 72, th, mode))
	}
	if cache.blockMisses != missesBefore {
		t.Fatalf("closed prefix blocks were unexpectedly re-rendered: misses went %d -> %d", missesBefore, cache.blockMisses)
	}
	if cache.blockHits != 4*5 {
		t.Fatalf("expected 20 per-block cache hits across 5 streaming updates, got %d", cache.blockHits)
	}
	deltaParsed := cache.parsedBytes - parsedBefore
	if deltaParsed >= len(prefix) {
		t.Fatalf("expected incremental parsing of tail only (< %d bytes), parsed %d bytes", len(prefix), deltaParsed)
	}

	// Resize mid-stream reuses AST prefix and populates new width in per-block cache.
	sResize := prefix + "Streaming tail resized"
	gotNarrow := cache.RenderCached("live", sResize, 44, th, mode, true)
	assertLinesEqual(t, "resize-44", gotNarrow, RenderStreaming(sResize, 44, th, mode))
	// Switching back to width 72 hits the original cached block lines again.
	missesAt72 := cache.blockMisses
	sBack := prefix + "Streaming tail back"
	gotBack := cache.RenderCached("live", sBack, 72, th, mode, true)
	assertLinesEqual(t, "resize-back-72", gotBack, RenderStreaming(sBack, 72, th, mode))
	if cache.blockMisses != missesAt72 {
		t.Fatalf("expected cache hits when returning to width 72, misses went %d -> %d", missesAt72, cache.blockMisses)
	}

	// Transitioning to streaming=false reuses the 4 cached closed blocks and drops stream state.
	finalSrc := prefix + "Final paragraph."
	missesBeforeFinal := cache.blockMisses
	gotFinal := cache.RenderCached("live", finalSrc, 72, th, mode, false)
	assertLinesEqual(t, "final", gotFinal, Render(finalSrc, 72, th, mode))
	if cache.blockMisses != missesBeforeFinal {
		t.Fatalf("expected final commit to reuse closed blocks, misses went %d -> %d", missesBeforeFinal, cache.blockMisses)
	}
	if _, exists := cache.streams["live"]; exists {
		t.Fatal("expected stream cursor to be dropped on streaming=false")
	}

	// Duplicate identical code fences hit per-block cache yet receive distinct CodeBlockIDs.
	dup := "```go\nx := 1\n```\n\n```go\nx := 1\n```\n\ntail"
	dupCache := NewBlockCache(16)
	dupLines := dupCache.RenderCached("dup", dup, 60, th, mode, true)
	var headerIDs []int
	for _, ln := range dupLines {
		if ln.CopyText != "" {
			headerIDs = append(headerIDs, ln.CodeBlockID)
		}
	}
	if len(headerIDs) != 2 || headerIDs[0] != 1 || headerIDs[1] != 2 {
		t.Fatalf("expected distinct CodeBlockIDs [1 2] for cached duplicate fences, got %v", headerIDs)
	}
	if dupCache.blockHits < 1 {
		t.Fatalf("expected second identical code fence to hit per-block cache, hits=%d", dupCache.blockHits)
	}

	// Rewinding a stream ID to non-prefix text resets cleanly.
	rewind := NewBlockCache(16)
	rewind.RenderCached("r1", "first\n\nsecond", 60, th, mode, true)
	gotRewind := rewind.RenderCached("r1", "brand new content", 60, th, mode, true)
	assertLinesEqual(t, "rewind", gotRewind, RenderStreaming("brand new content", 60, th, mode))
}

func TestIncrementalStreamingEquivalenceCharByChar(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027
	cache := NewBlockCache(32)
	doc := strings.Join([]string{
		"# Heading",
		"Immediate para",
		"",
		"| A | B |",
		"| :--- | ---: |",
		"| 1 | 2 |",
		"",
		"```go",
		"func f() {}",
		"```",
		"",
		"> [!TIP]",
		"> Nested **bold**",
		"",
		"- [x] one",
		"- [ ] two",
		"",
		"---",
		"",
		"Done.",
	}, "\n")

	for i := 1; i <= len(doc); i++ {
		prefix := doc[:i]
		got := cache.RenderCached("char", prefix, 50, th, mode, true)
		want := RenderStreaming(prefix, 50, th, mode)
		assertLinesEqual(t, fmt.Sprintf("byte-%d", i), got, want)
	}
}

func TestGitHubCalloutAlerts(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027

	cases := []struct {
		rawTag    string
		wantTitle string
		wantColor color.RGBA
	}{
		{"[!note]", "NOTE", th.Accent},
		{"[!Tip]", "TIP", th.Success},
		{"[!iMpOrTaNt]", "IMPORTANT", th.BrandMid},
		{"[!WARNING]", "WARNING", th.Warning},
		{"[!caution]", "CAUTION", th.Danger},
	}

	for _, tc := range cases {
		t.Run(tc.wantTitle, func(t *testing.T) {
			src := fmt.Sprintf("> %s\n> Body line with **emphasis** that wraps cleanly inside the callout.\n> - [x] nested check", tc.rawTag)
			lines := Render(src, 42, th, mode)
			if len(lines) < 3 {
				t.Fatalf("expected badge + body lines, got %d: %q", len(lines), linesText(lines))
			}
			badge := lines[0]
			if badge.Rail != '┃' || badge.RailFG != tc.wantColor {
				t.Fatalf("badge rail=(%q, %v), want ('┃', %v)", badge.Rail, badge.RailFG, tc.wantColor)
			}
			if len(badge.Runs) == 0 || badge.Runs[0].Attr&buffer.AttrBold == 0 || badge.Runs[0].FG != tc.wantColor {
				t.Fatalf("expected bold semantic badge run, got %+v", badge.Runs)
			}
			if !strings.Contains(badge.Runs[0].Text, tc.wantTitle) {
				t.Fatalf("badge text %q missing %q", badge.Runs[0].Text, tc.wantTitle)
			}
			for i, ln := range lines {
				if ln.Rail != '┃' || ln.RailFG != tc.wantColor {
					t.Errorf("line %d lost callout rail: (%q, %v)", i, ln.Rail, ln.RailFG)
				}
				if ln.Indent != 0 {
					t.Errorf("line %d should keep flush rail (Indent=0), got Indent=%d", i, ln.Indent)
				}
				if i > 0 && len(ln.Runs) > 0 && !strings.HasPrefix(ln.Runs[0].Text, "  ") {
					t.Errorf("body line %d expected 2-space indent inside rail, got %q", i, ln.Runs[0].Text)
				}
				if vw := lineVisualWidth(ln, mode); vw > 42 {
					t.Errorf("line %d visual width %d overflows 42: %q", i, vw, linesText([]Line{ln}))
				}
			}
		})
	}

	// Inline rest on alert header renders as first body line.
	inline := Render("> [!NOTE] Quick summary", 50, th, mode)
	if len(inline) != 2 || !strings.Contains(linesText(inline[1:]), "Quick summary") {
		t.Fatalf("expected inline callout body line, got %q", linesText(inline))
	}

	// Header-only callout renders just the badge line.
	onlyBadge := Render("> [!TIP]", 40, th, mode)
	if len(onlyBadge) != 1 || !strings.Contains(linesText(onlyBadge), "TIP") {
		t.Fatalf("expected single badge line, got %q", linesText(onlyBadge))
	}

	// Link starting with [!NOTE](...) must remain a plain blockquote.
	linkQuote := Render("> [!NOTE](https://example.com)", 50, th, mode)
	if len(linkQuote) != 1 || linkQuote[0].Rail != '│' || linkQuote[0].RailFG != th.Rail {
		t.Fatalf("link misclassified as callout: %+v", linkQuote)
	}
}

func TestGFMTaskLists(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027
	src := strings.Join([]string{
		"- [x] lower done",
		"- [X] upper done",
		"- [ ] pending item",
		"* [x] star done",
		"+ [ ] plus pending",
		"- [x]",
		"- [ ]",
	}, "\n")
	lines := Render(src, 60, th, mode)
	if len(lines) != 7 {
		t.Fatalf("expected 7 task lines, got %d:\n%s", len(lines), linesText(lines))
	}
	wantChecked := []bool{true, true, false, true, false, true, false}
	for i, checked := range wantChecked {
		if len(lines[i].Runs) == 0 {
			t.Fatalf("line %d empty", i)
		}
		mr := lines[i].Runs[0]
		if checked {
			if mr.Text != "☑ " || mr.FG != th.Success {
				t.Errorf("line %d marker=(%q, %v), want (\"☑ \", Success)", i, mr.Text, mr.FG)
			}
		} else {
			if mr.Text != "☐ " || mr.FG != th.TextMuted {
				t.Errorf("line %d marker=(%q, %v), want (\"☐ \", TextMuted)", i, mr.Text, mr.FG)
			}
		}
	}
}

func TestGFMTablesCJKAndAlignment(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027
	src := strings.Join([]string{
		"| 项目名称 | 状态 | 耗时ms |",
		"| :--- | :---: | ---: |",
		"| 编译 | 通过 | 12 |",
		"| 集成测试 | 运行中 | 1234 |",
		`| a \| b | OK | 5 |`,
	}, "\n")

	lines := Render(src, 60, th, mode)
	if len(lines) != 5 {
		t.Fatalf("expected header + sep + 3 data rows = 5 lines, got %d:\n%s", len(lines), linesText(lines))
	}
	// Verify every row has identical rendered column width matching the separator.
	sepW := lineVisualWidth(lines[1], mode)
	for i, ln := range lines {
		if vw := lineVisualWidth(ln, mode); vw != sepW || vw > 60 {
			t.Errorf("row %d width=%d, want %d (<=60): %q", i, vw, sepW, linesText([]Line{ln}))
		}
	}
	// Data row 0 ("编译" | "通过" | "12"):
	// Col 0 width=8 (:---): "编译    " (starts with CJK, trailing spaces)
	// Col 1 width=6 (:---:): " 通过 " (1 space left, 1 space right)
	// Col 2 width=6 (---:): "    12" (leading spaces, ends with "12")
	r0 := lines[2].Runs
	if r0[0].Text != "编译    " {
		t.Errorf("left-aligned CJK col = %q, want %q", r0[0].Text, "编译    ")
	}
	if r0[2].Text != " 通过 " {
		t.Errorf("center-aligned CJK col = %q, want %q", r0[2].Text, " 通过 ")
	}
	if r0[4].Text != "    12" {
		t.Errorf("right-aligned col = %q, want %q", r0[4].Text, "    12")
	}
	// Escaped pipe cell unescapes cleanly to "a | b".
	if !strings.HasPrefix(lines[4].Runs[0].Text, "a | b") {
		t.Errorf("escaped pipe cell = %q, want prefix %q", lines[4].Runs[0].Text, "a | b")
	}

	// Never overflow width across widths 1..90 (including narrow card fallback and tight CJK truncation).
	wideTable := strings.Join([]string{
		"| 模块名称说明 | 负责人 | 详细状态描述信息 | 耗时 |",
		"| :--- | :---: | :--- | ---: |",
		"| 增量解析引擎核心 | 张三 | 支持中文宽字符精确对齐与截断 | 12345 |",
		"| 渲染缓存管线 | 李四 | 零分配快速路径验证通过 | 9 |",
	}, "\n")
	for w := 1; w <= 90; w++ {
		out := Render(wideTable, w, th, mode)
		if len(out) == 0 {
			t.Fatalf("width=%d produced empty output", w)
		}
		for li, ln := range out {
			if vw := lineVisualWidth(ln, mode); vw > w {
				t.Fatalf("width=%d row=%d overflowed (%d > %d): %q", w, li, vw, w, linesText([]Line{ln}))
			}
		}
	}

	// Header-only streaming table renders cleanly in both normal and narrow widths.
	hdrOnly := "| 列一 | 列二 |\n| --- | --- |"
	if len(Render(hdrOnly, 40, th, mode)) != 2 {
		t.Fatalf("expected 2 lines for normal header-only table")
	}
	if len(Render(hdrOnly, 10, th, mode)) == 0 {
		t.Fatalf("expected non-empty fallback for narrow header-only table")
	}
}

func TestCodeFenceMetadataAndCopyText(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027
	code1 := "func main() {\n\tfmt.Println(\"very long line that should wrap inside narrow viewport without altering CopyText\")\n}"
	code2 := "echo hello"
	code3 := "SELECT 1;"
	src := fmt.Sprintf("# Intro\n\nPlain paragraph.\n\n```go\n%s\n```\n\n> [!NOTE]\n> ```sh\n> %s\n> ```\n\n~~~sql\n%s\n~~~", code1, code2, code3)

	lines := Render(src, 40, th, mode)
	headers := make(map[int]string)
	bodyCounts := make(map[int]int)
	for i, ln := range lines {
		txt := linesText([]Line{ln})
		if ln.CodeBlockID == 0 {
			if ln.CopyText != "" {
				t.Fatalf("non-code line %d (%q) has CopyText=%q", i, txt, ln.CopyText)
			}
			continue
		}
		if ln.CopyText != "" {
			if _, dup := headers[ln.CodeBlockID]; dup {
				t.Fatalf("CodeBlockID %d attached CopyText to multiple lines", ln.CodeBlockID)
			}
			headers[ln.CodeBlockID] = ln.CopyText
		} else {
			bodyCounts[ln.CodeBlockID]++
		}
	}
	if len(headers) != 3 {
		t.Fatalf("expected 3 code block headers, got %d: %v", len(headers), headers)
	}
	if headers[1] != code1 {
		t.Errorf("block 1 CopyText mismatch:\ngot:  %q\nwant: %q", headers[1], code1)
	}
	if headers[2] != code2 {
		t.Errorf("block 2 (nested in callout) CopyText = %q, want %q", headers[2], code2)
	}
	if headers[3] != code3 {
		t.Errorf("block 3 CopyText = %q, want %q", headers[3], code3)
	}
	if bodyCounts[1] < 3 || bodyCounts[2] != 1 || bodyCounts[3] != 1 {
		t.Errorf("unexpected body line counts: %v", bodyCounts)
	}

	// Single opening fence line mid-stream hides raw backticks without dangling body line.
	openOnly := RenderStreaming("```rust", 40, th, mode)
	if len(openOnly) != 1 || strings.Contains(linesText(openOnly), "```") || openOnly[0].CodeBlockID != 1 {
		t.Fatalf("unexpected open-only fence render: %+v", openOnly)
	}
}

func TestRenderWithOptionsLineNumbersAndBlockRenderer(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027

	// 10 lines exercise 2-digit right alignment + wrapped continuation gutter alignment.
	var bodyLines []string
	for i := 1; i <= 9; i++ {
		bodyLines = append(bodyLines, fmt.Sprintf("v%d := %d", i, i))
	}
	bodyLines = append(bodyLines, "veryLongVariableName := 10 + 20 + 30 + 40")
	src := "```go\n" + strings.Join(bodyLines, "\n") + "\n```"

	numbered := RenderWithOptions(src, 32, th, mode, RenderOptions{ShowLineNumbers: true})
	if len(numbered) <= 11 {
		t.Fatalf("expected header + 10 lines + wrapped continuation, got %d:\n%s", len(numbered), linesText(numbered))
	}
	if numbered[1].Runs[0].Text != " 1  " || numbered[1].Runs[0].FG != th.TextMuted {
		t.Errorf("line 1 gutter = %+v, want \" 1  \" (TextMuted)", numbered[1].Runs[0])
	}
	if numbered[10].Runs[0].Text != "10  " {
		t.Errorf("line 10 gutter = %q, want \"10  \"", numbered[10].Runs[0].Text)
	}
	if numbered[11].Runs[0].Text != "    " {
		t.Errorf("wrapped continuation gutter = %q, want 4 spaces", numbered[11].Runs[0].Text)
	}
	if numbered[0].CopyText != strings.Join(bodyLines, "\n") {
		t.Errorf("CopyText must not include line numbers")
	}

	// Very narrow width disables gutter cleanly instead of panicking.
	tiny := RenderWithOptions("```go\na := 1\n```", 5, th, mode, RenderOptions{ShowLineNumbers: true})
	if len(tiny) < 2 {
		t.Fatalf("expected safe narrow line-number render, got %d lines", len(tiny))
	}

	// Custom BlockRenderer hook (case-insensitive + nil fallback + nested inside callout).
	var calledLang, calledRaw string
	opts := RenderOptions{
		BlockRenderers: map[string]BlockRenderer{
			"mermaid": func(lang, raw string, width int, th theme.Theme, mode text.WidthMode) []Line {
				calledLang = lang
				calledRaw = raw
				return []Line{
					{Runs: []Run{{Text: "[DIAGRAM] " + strings.ReplaceAll(raw, "\n", " "), FG: th.Accent}}},
				}
			},
			"fallback": func(lang, raw string, width int, th theme.Theme, mode text.WidthMode) []Line {
				return nil
			},
		},
	}
	customSrc := "```Mermaid\ngraph LR\nA-->B\n```\n\n```fallback\nplain code\n```"
	out := RenderWithOptions(customSrc, 60, th, mode, opts)
	if calledLang != "Mermaid" || calledRaw != "graph LR\nA-->B" {
		t.Fatalf("unexpected custom renderer args: lang=%q raw=%q", calledLang, calledRaw)
	}
	if !strings.Contains(linesText(out[:1]), "[DIAGRAM] graph LR A-->B") {
		t.Fatalf("missing custom renderer output:\n%s", linesText(out))
	}
	if out[0].CodeBlockID != 1 || out[0].CopyText != "graph LR\nA-->B" {
		t.Fatalf("expected CodeBlockID=1 and CopyText attached on custom block, got id=%d copy=%q", out[0].CodeBlockID, out[0].CopyText)
	}
	// Fallback block renders via default syntax-highlighted code block with CodeBlockID=2.
	foundFallback := false
	for _, ln := range out {
		if ln.CodeBlockID == 2 && ln.CopyText == "plain code" && ln.FillBG == th.Plane {
			foundFallback = true
		}
	}
	if !foundFallback {
		t.Fatalf("expected nil-returning BlockRenderer to fall back to default renderer:\n%+v", out)
	}
}

func TestKinsokuPreservesWholeASCIIWordAndCodeBlockGap(t *testing.T) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027

	// 1. CJK closing parenthesis after ASCII word must carry the whole word `true）`,
	//    never splitting mid-letter into `tru` / `e）`.
	src := "模拟结果返回 `true`）继续后续步骤"
	lines := Render(src, 18, th, mode)
	joined := linesText(lines)
	if strings.Contains(joined, "tru\n") || strings.Contains(joined, "\ne）") {
		t.Fatalf("kinsoku split ASCII word mid-letter:\n%s", joined)
	}
	if !strings.Contains(joined, "true）") {
		t.Fatalf("expected intact `true）` across wrap:\n%s", joined)
	}

	// 2. Prose immediately following a closing code fence with no blank line must still
	//    receive a 1-row Canvas breathing gap.
	md := "```go\nfunc hi() {}\n```\n紧跟在代码块后的正文"
	clines := Render(md, 60, th, mode)
	if len(clines) < 4 || !isBlankLine(clines[2]) {
		t.Fatalf("expected blank breathing line after fenced code block, got %d lines:\n%s", len(clines), linesText(clines))
	}
}

func BenchmarkMarkdownStreamingIncremental(b *testing.B) {
	th := theme.Default(false)
	mode := text.WidthUnicode2027
	var sb strings.Builder
	for i := range 20 {
		fmt.Fprintf(&sb, "### Section %d\n\nParagraph %d with **bold** and `code` tokens.\n\n```go\nfunc fn%d(x int) int { return x + %d }\n```\n\n", i, i, i, i)
	}
	prefix := sb.String()
	steps := make([]string, 20)
	for i := range steps {
		steps[i] = prefix + "Streaming final line " + strings.Repeat("word ", i+1)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		cache := NewBlockCache(64)
		for _, s := range steps {
			_ = cache.RenderCached("stream", s, 80, th, mode, true)
		}
	}
}
