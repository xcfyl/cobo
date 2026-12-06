package markdown

import (
	"hash/fnv"
	"strconv"
	"strings"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/syntax"
	"cobo.local/agent/pkg/tui/text"
	"cobo.local/agent/pkg/tui/theme"
)

// Run is a single styled text slice inside a rendered Markdown line.
type Run struct {
	Text string
	FG   color.RGBA
	BG   color.RGBA
	Attr buffer.Attr
	Link string // OSC 8 hyperlink URL when non-empty
}

// Line is a pre-laid-out, cacheable visual row painted directly onto buffer.Buffer.
type Line struct {
	Runs    []Run
	FillBG  color.RGBA // optional surface fill (e.g. frameless code well)
	Rail    rune       // optional left vertical bar (│)
	RailFG  color.RGBA
	Indent  int
	Wrapped bool
}

// PaintLine draws ln directly into b without any ANSI encode/decode round-trip.
func PaintLine(b *buffer.Buffer, x, y, w int, ln Line) {
	if w <= 0 {
		return
	}
	if !ln.FillBG.IsNone() {
		b.FillRect(buffer.Rect{X: x + ln.Indent, Y: y, W: max(0, w-ln.Indent), H: 1}, ln.FillBG)
	}
	cx := x + ln.Indent
	if ln.Rail != 0 && cx < x+w {
		b.SetRune(cx, y, ln.Rail, ln.RailFG, color.None, 0)
		cx += 2
	}
	rem := x + w - cx
	for _, r := range ln.Runs {
		if rem <= 0 {
			break
		}
		n := b.DrawLinkedText(cx, y, rem, r.Text, r.FG, r.BG, r.Attr, r.Link)
		cx += n
		rem -= n
	}
}

// BlockCache memoizes rendered Markdown lines per block/width/theme/mode so scrolling
// or toggling focus in a 100-turn transcript stays O(1).
type BlockCache struct {
	max     int
	entries map[cacheKey][]Line
	order   []cacheKey
}

type cacheKey struct {
	id      string
	hash    uint64
	width   int
	themeID string
	mode    text.WidthMode
	stream  bool
}

// NewBlockCache creates a bounded cache (default 512 blocks).
func NewBlockCache(maxEntries int) *BlockCache {
	if maxEntries <= 0 {
		maxEntries = 512
	}
	return &BlockCache{
		max:     maxEntries,
		entries: make(map[cacheKey][]Line, min(maxEntries, 128)),
	}
}

// RenderCached returns cached lines when (id, src, width, th.ID, mode, streaming) matches.
func (c *BlockCache) RenderCached(id, src string, width int, th theme.Theme, mode text.WidthMode, streaming bool) []Line {
	h := fnv64(src)
	key := cacheKey{id: id, hash: h, width: width, themeID: th.ID, mode: mode, stream: streaming}
	if lines, ok := c.entries[key]; ok {
		return lines
	}
	var lines []Line
	if streaming {
		lines = RenderStreaming(src, width, th, mode)
	} else {
		lines = Render(src, width, th, mode)
	}
	if len(c.order) >= c.max {
		evict := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, evict)
	}
	c.entries[key] = lines
	c.order = append(c.order, key)
	return lines
}

// Len returns the number of cached entries.
func (c *BlockCache) Len() int { return len(c.entries) }

func fnv64(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

// StableBoundary returns the byte offset of the last completely closed paragraph or
// fenced code block so streaming updates never reflow or jitter earlier output.
func StableBoundary(src string) int {
	end := 0
	stable := 0
	var fenceChar byte
	fenceLen := 0
	for len(src) > end {
		nl := strings.IndexByte(src[end:], '\n')
		if nl < 0 {
			break
		}
		line := src[end : end+nl]
		end += nl + 1
		ch, ln, rest := parseFenceMarker(line)
		if fenceLen > 0 {
			if ch == fenceChar && ln >= fenceLen && strings.TrimSpace(rest) == "" {
				fenceLen = 0
				stable = end
			}
			continue
		}
		if ln >= 3 {
			fenceChar, fenceLen = ch, ln
		} else if strings.TrimSpace(line) == "" {
			stable = end
		}
	}
	return stable
}

// RenderStreaming renders closed blocks via Render and handles an unfinished trailing
// open code fence cleanly without leaking raw fence markers.
func RenderStreaming(src string, width int, th theme.Theme, mode text.WidthMode) []Line {
	norm := strings.ReplaceAll(src, "\r\n", "\n")
	cut := StableBoundary(norm)
	out := Render(norm[:cut], width, th, mode)
	tail := norm[cut:]
	if tail == "" {
		return out
	}
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 {
		if _, ln, lang := parseFenceMarker(tail[:nl]); ln >= 3 {
			codeBody := strings.TrimSuffix(tail[nl+1:], "\n")
			if len(out) > 0 && !isBlankLine(out[len(out)-1]) {
				out = append(out, Line{})
			}
			return append(out, renderCodeBlock(lang, codeBody, width, th, mode)...)
		}
	}
	for _, wl := range text.Wrap(tail, max(1, width), mode) {
		out = append(out, Line{
			Runs:    []Run{{Text: wl.Text, FG: th.TextPrimary}},
			Wrapped: wl.Wrapped,
		})
	}
	return out
}

// Render parses and lays out Markdown into Cobo's quiet editorial aesthetic:
// frameless Plane-backed code wells, subtle H1 rules, OSC 8 links, GFM tables, lists, quotes.
func Render(src string, width int, th theme.Theme, mode text.WidthMode) []Line {
	if width <= 0 || src == "" {
		return nil
	}
	rawLines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	var out []Line
	ensureGap := func() {
		if len(out) > 0 && !isBlankLine(out[len(out)-1]) {
			out = append(out, Line{})
		}
	}

	for i := 0; i < len(rawLines); {
		line := rawLines[i]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			ensureGap()
			i++
			continue
		}

		// Fenced code block (``` or ~~~)
		if fch, fln, lang := parseFenceMarker(line); fln >= 3 {
			ensureGap()
			i++
			var body []string
			for i < len(rawLines) {
				c2, l2, r2 := parseFenceMarker(rawLines[i])
				if c2 == fch && l2 >= fln && strings.TrimSpace(r2) == "" {
					i++
					break
				}
				body = append(body, rawLines[i])
				i++
			}
			out = append(out, renderCodeBlock(lang, strings.Join(body, "\n"), width, th, mode)...)
			continue
		}

		// Horizontal rule
		if isHR(trimmed) {
			ensureGap()
			out = append(out, Line{Runs: []Run{{Text: strings.Repeat("─", min(width, 24)), FG: th.Hairline}}})
			i++
			continue
		}

		// ATX heading (# / ## / ###)
		if depth, body, ok := parseHeading(line); ok {
			ensureGap()
			out = append(out, renderHeading(depth, body, width, th, mode)...)
			i++
			continue
		}

		// GFM table (header | row + | --- | separator)
		if i+1 < len(rawLines) && strings.Contains(line, "|") && isTableSep(rawLines[i+1]) {
			ensureGap()
			var tLines []string
			tLines = append(tLines, line)
			i += 2
			for i < len(rawLines) && strings.Contains(rawLines[i], "|") && strings.TrimSpace(rawLines[i]) != "" {
				tLines = append(tLines, rawLines[i])
				i++
			}
			out = append(out, renderTable(tLines, width, th, mode)...)
			continue
		}

		// Blockquote (> ...)
		if strings.HasPrefix(trimmed, ">") {
			ensureGap()
			var qLines []string
			for i < len(rawLines) && strings.HasPrefix(strings.TrimSpace(rawLines[i]), ">") {
				s := strings.TrimPrefix(strings.TrimSpace(rawLines[i]), ">")
				qLines = append(qLines, strings.TrimPrefix(s, " "))
				i++
			}
			inner := Render(strings.Join(qLines, "\n"), max(4, width-2), th, mode)
			for _, il := range inner {
				il.Rail = '│'
				il.RailFG = th.Rail
				for ri := range il.Runs {
					if il.Runs[ri].FG == th.TextPrimary {
						il.Runs[ri].FG = th.TextSecondary
					}
				}
				out = append(out, il)
			}
			continue
		}

		// Bullet / Task / Ordered list item
		if marker, mColor, body, ok := parseListItem(line, th); ok {
			mw := text.StringWidth(marker, mode)
			wrapped := wrapRuns(parseInline(body, th.TextPrimary, 0, th), max(4, width-mw), mode)
			for wi, wl := range wrapped {
				if wi == 0 {
					wl.Runs = append([]Run{{Text: marker, FG: mColor}}, wl.Runs...)
				} else {
					wl.Indent += mw
				}
				out = append(out, wl)
			}
			i++
			continue
		}

		// Regular paragraph (join consecutive plain lines until blank/block start)
		var para []string
		for i < len(rawLines) {
			cur := rawLines[i]
			ct := strings.TrimSpace(cur)
			if ct == "" || isHR(ct) || strings.HasPrefix(ct, ">") {
				break
			}
			if _, fln, _ := parseFenceMarker(cur); fln >= 3 {
				break
			}
			if _, _, ok := parseHeading(cur); ok {
				break
			}
			if _, _, _, ok := parseListItem(cur, th); ok {
				break
			}
			if i+1 < len(rawLines) && strings.Contains(cur, "|") && isTableSep(rawLines[i+1]) {
				break
			}
			para = append(para, cur)
			i++
		}
		joined := strings.Join(para, " ")
		out = append(out, wrapRuns(parseInline(joined, th.TextPrimary, 0, th), width, mode)...)
	}

	for len(out) > 0 && isBlankLine(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	return out
}

func renderCodeBlock(langRaw, body string, width int, th theme.Theme, mode text.WidthMode) []Line {
	label := strings.TrimSpace(langRaw)
	if sp := strings.IndexAny(label, " \t"); sp >= 0 {
		label = label[:sp]
	}
	if label == "" {
		label = "code"
	}
	innerW := max(4, width-2)
	lines := []Line{{
		FillBG: th.Plane,
		Rail:   '│',
		RailFG: th.Rail,
		Runs:   []Run{{Text: text.Truncate(label, innerW, "…", mode), FG: th.TextMuted}},
	}}
	for _, raw := range strings.Split(body, "\n") {
		raw = strings.ReplaceAll(raw, "\t", "    ")
		toks := syntax.Tokenize(raw, label)
		runs := make([]Run, 0, len(toks))
		for _, tok := range toks {
			fg, bg := syntax.ColorFor(tok.Kind, th)
			runs = append(runs, Run{Text: tok.Text, FG: fg, BG: bg})
		}
		wrapped := wrapRuns(runs, innerW, mode)
		if len(wrapped) == 0 {
			wrapped = []Line{{}}
		}
		for _, wl := range wrapped {
			wl.FillBG = th.Plane
			wl.Rail = '│'
			wl.RailFG = th.Rail
			lines = append(lines, wl)
		}
	}
	return lines
}

func renderHeading(depth int, body string, width int, th theme.Theme, mode text.WidthMode) []Line {
	fg := th.TextPrimary
	attr := buffer.AttrBold
	if depth == 1 {
		fg = th.AccentSoft
	} else if depth >= 3 {
		fg = th.TextSecondary
	}
	lines := wrapRuns(parseInline(body, fg, attr, th), width, mode)
	if depth == 1 && len(lines) > 0 {
		maxW := 6
		for _, ln := range lines {
			w := 0
			for _, r := range ln.Runs {
				w += text.StringWidth(r.Text, mode)
			}
			maxW = max(maxW, w)
		}
		lines = append(lines, Line{Runs: []Run{{Text: strings.Repeat("─", min(width, maxW)), FG: th.Hairline}}})
	}
	return lines
}

func renderTable(tLines []string, width int, th theme.Theme, mode text.WidthMode) []Line {
	grid := make([][]string, len(tLines))
	cols := 0
	for i, raw := range tLines {
		grid[i] = splitTableRow(raw)
		cols = max(cols, len(grid[i]))
	}
	if cols == 0 {
		return nil
	}
	avail := width - (cols-1)*3
	if avail < cols*5 {
		// Narrow card fallback
		var out []Line
		for r := 1; r < len(grid); r++ {
			if r > 1 {
				out = append(out, Line{})
			}
			for c := range cols {
				hv := cellAt(grid[0], c)
				vv := cellAt(grid[r], c)
				runs := append([]Run{{Text: hv + "  ", FG: th.TextPrimary, Attr: buffer.AttrBold}},
					parseInline(vv, th.TextSecondary, 0, th)...)
				out = append(out, wrapRuns(runs, width, mode)...)
			}
		}
		return out
	}

	natural := make([]int, cols)
	for _, row := range grid {
		for c := range cols {
			plain := inlinePlain(cellAt(row, c))
			natural[c] = max(natural[c], max(1, text.StringWidth(plain, mode)))
		}
	}
	widths := make([]int, cols)
	used := 0
	for c := range cols {
		widths[c] = min(natural[c], max(4, avail/cols))
		used += widths[c]
	}
	spare := avail - used
	for spare > 0 {
		grew := false
		for c := range cols {
			if spare > 0 && widths[c] < natural[c] {
				widths[c]++
				spare--
				grew = true
			}
		}
		if !grew {
			break
		}
	}

	var out []Line
	for ri, row := range grid {
		var runs []Run
		for c := range cols {
			if c > 0 {
				runs = append(runs, Run{Text: " │ ", FG: th.Hairline})
			}
			cell := inlinePlain(cellAt(row, c))
			trunc := text.Truncate(cell, widths[c], "…", mode)
			pad := max(0, widths[c]-text.StringWidth(trunc, mode))
			var attr buffer.Attr
			if ri == 0 {
				attr = buffer.AttrBold
			}
			runs = append(runs, Run{Text: trunc + strings.Repeat(" ", pad), FG: th.TextPrimary, Attr: attr})
		}
		out = append(out, Line{Runs: runs})
		if ri == 0 {
			segs := make([]string, cols)
			for c := range cols {
				segs[c] = strings.Repeat("─", widths[c])
			}
			out = append(out, Line{Runs: []Run{{Text: strings.Join(segs, "─┼─"), FG: th.Hairline}}})
		}
	}
	return out
}

// parseInline parses **bold**, *italic*, ~~strike~~, `code`, and [label](url).
func parseInline(s string, baseFG color.RGBA, baseAttr buffer.Attr, th theme.Theme) []Run {
	var out []Run
	emit := func(txt string, fg color.RGBA, bg color.RGBA, attr buffer.Attr, link string) {
		if txt == "" {
			return
		}
		out = append(out, Run{Text: txt, FG: fg, BG: bg, Attr: attr, Link: link})
	}
	n := len(s)
	plainStart := 0
	flushPlain := func(end int) {
		if end > plainStart {
			emit(s[plainStart:end], baseFG, color.None, baseAttr, "")
		}
	}

	for i := 0; i < n; {
		// Inline code `...`
		if s[i] == '`' {
			if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
				flushPlain(i)
				emit(s[i+1:i+1+end], th.Accent, color.None, baseAttr, "")
				i = i + 2 + end
				plainStart = i
				continue
			}
		}
		// Bold **...**
		if i+1 < n && s[i] == '*' && s[i+1] == '*' {
			if end := strings.Index(s[i+2:], "**"); end > 0 {
				flushPlain(i)
				out = append(out, parseInline(s[i+2:i+2+end], baseFG, baseAttr|buffer.AttrBold, th)...)
				i = i + 4 + end
				plainStart = i
				continue
			}
		}
		// Strikethrough ~~...~~
		if i+1 < n && s[i] == '~' && s[i+1] == '~' {
			if end := strings.Index(s[i+2:], "~~"); end > 0 {
				flushPlain(i)
				emit(s[i+2:i+2+end], th.TextMuted, color.None, baseAttr|buffer.AttrStrike, "")
				i = i + 4 + end
				plainStart = i
				continue
			}
		}
		// Italic *...*
		if s[i] == '*' && (i+1 < n && s[i+1] != ' ' && s[i+1] != '*') {
			if end := strings.IndexByte(s[i+1:], '*'); end > 0 {
				flushPlain(i)
				emit(s[i+1:i+1+end], baseFG, color.None, baseAttr|buffer.AttrItalic, "")
				i = i + 2 + end
				plainStart = i
				continue
			}
		}
		// Link [label](url) -> real OSC 8 hyperlink!
		if s[i] == '[' {
			if closeB := strings.IndexByte(s[i+1:], ']'); closeB > 0 {
				after := i + 2 + closeB
				if after < n && s[after] == '(' {
					if closeP := strings.IndexByte(s[after+1:], ')'); closeP >= 0 {
						label := s[i+1 : i+1+closeB]
						url := strings.TrimSpace(s[after+1 : after+1+closeP])
						flushPlain(i)
						emit(label, th.Accent, color.None, baseAttr|buffer.AttrUnderline, url)
						i = after + 2 + closeP
						plainStart = i
						continue
					}
				}
			}
		}
		i++
	}
	flushPlain(n)
	return out
}

func inlinePlain(s string) string {
	var sb strings.Builder
	for _, r := range parseInline(s, color.None, 0, theme.Builtins[0]) {
		sb.WriteString(r.Text)
	}
	return sb.String()
}

func wrapRuns(runs []Run, width int, mode text.WidthMode) []Line {
	if width <= 0 {
		return nil
	}
	var out []Line
	var cur []Run
	col := 0

	appendRun := func(r Run) {
		if r.Text == "" {
			return
		}
		if len(cur) > 0 {
			last := &cur[len(cur)-1]
			if last.FG == r.FG && last.BG == r.BG && last.Attr == r.Attr && last.Link == r.Link {
				last.Text += r.Text
				return
			}
		}
		cur = append(cur, r)
	}

	var word []Run
	wordW := 0
	flushWord := func() {
		if len(word) == 0 {
			return
		}
		if col > 0 && col+wordW > width && wordW <= width {
			out = append(out, Line{Runs: cur, Wrapped: true})
			cur = nil
			col = 0
		}
		for _, wr := range word {
			for _, g := range text.Graphemes(wr.Text) {
				gw := text.MeasureGrapheme(g, mode).Width
				if col > 0 && col+gw > width {
					out = append(out, Line{Runs: cur, Wrapped: true})
					cur = nil
					col = 0
				}
				cp := wr
				cp.Text = g
				appendRun(cp)
				col += gw
			}
		}
		word = word[:0]
		wordW = 0
	}

	for _, r := range runs {
		for _, g := range text.Graphemes(r.Text) {
			if g == "\n" {
				flushWord()
				out = append(out, Line{Runs: cur, Wrapped: false})
				cur = nil
				col = 0
				continue
			}
			isASCIIWord := len(g) == 1 && g[0] > ' ' && g[0] < 0x7f
			if isASCIIWord {
				gw := text.MeasureGrapheme(g, mode).Width
				cp := r
				cp.Text = g
				word = append(word, cp)
				wordW += gw
				continue
			}
			flushWord()
			gw := text.MeasureGrapheme(g, mode).Width
			if col > 0 && col+gw > width {
				if g == " " {
					out = append(out, Line{Runs: cur, Wrapped: true})
					cur = nil
					col = 0
					continue
				}
				// CJK Kinsoku shori: push out trailing grapheme so closing punctuation
				// (，。；：！？）》】…) never begins a wrapped line, and opening brackets never dangle.
				var carry Run
				var carryW int
				if text.IsNoLineStart(g) {
					if popped, pw, ok := popLastGrapheme(&cur, mode); ok && pw+gw <= width && col-pw > 0 {
						carry, carryW = popped, pw
					}
				} else if popped, pw, ok := peekPopNoLineEnd(&cur, mode); ok && pw+gw <= width && col-pw > 0 {
					carry, carryW = popped, pw
				}
				out = append(out, Line{Runs: cur, Wrapped: true})
				cur = nil
				col = 0
				if carry.Text != "" {
					appendRun(carry)
					col = carryW
				}
			}
			cp := r
			cp.Text = g
			appendRun(cp)
			col += gw
		}
	}
	flushWord()
	if len(cur) > 0 || len(out) == 0 {
		out = append(out, Line{Runs: cur, Wrapped: false})
	}
	return out
}

func popLastGrapheme(runs *[]Run, mode text.WidthMode) (Run, int, bool) {
	if len(*runs) == 0 {
		return Run{}, 0, false
	}
	last := &(*runs)[len(*runs)-1]
	gs := text.Graphemes(last.Text)
	if len(gs) == 0 {
		return Run{}, 0, false
	}
	tail := gs[len(gs)-1]
	if tail == " " {
		return Run{}, 0, false
	}
	popped := *last
	popped.Text = tail
	pw := text.MeasureGrapheme(tail, mode).Width
	if len(gs) == 1 {
		*runs = (*runs)[:len(*runs)-1]
	} else {
		last.Text = strings.Join(gs[:len(gs)-1], "")
	}
	return popped, pw, true
}

func peekPopNoLineEnd(runs *[]Run, mode text.WidthMode) (Run, int, bool) {
	if len(*runs) == 0 {
		return Run{}, 0, false
	}
	last := (*runs)[len(*runs)-1]
	gs := text.Graphemes(last.Text)
	if len(gs) == 0 || !text.IsNoLineEnd(gs[len(gs)-1]) {
		return Run{}, 0, false
	}
	return popLastGrapheme(runs, mode)
}

func parseFenceMarker(line string) (byte, int, string) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 {
		return 0, 0, ""
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, ""
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	return ch, n, strings.TrimSpace(trimmed[n:])
}

func parseHeading(line string) (int, string, bool) {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 {
		return 0, "", false
	}
	n := 0
	for n < len(trimmed) && n < 6 && trimmed[n] == '#' {
		n++
	}
	if n == 0 || n >= len(trimmed) || trimmed[n] != ' ' {
		return 0, "", false
	}
	return n, strings.TrimSpace(trimmed[n+1:]), true
}

func parseListItem(line string, th theme.Theme) (marker string, mColor color.RGBA, body string, ok bool) {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	pad := strings.Repeat(" ", min(indent, 6))
	if strings.HasPrefix(trimmed, "- [x] ") || strings.HasPrefix(trimmed, "- [X] ") {
		return pad + "✓ ", th.Success, trimmed[6:], true
	}
	if strings.HasPrefix(trimmed, "- [ ] ") {
		return pad + "○ ", th.TextMuted, trimmed[6:], true
	}
	if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") || strings.HasPrefix(trimmed, "+ ") {
		return pad + "– ", th.TextMuted, trimmed[2:], true
	}
	dot := strings.Index(trimmed, ". ")
	if dot > 0 && dot <= 3 {
		if _, err := strconv.Atoi(trimmed[:dot]); err == nil {
			return pad + trimmed[:dot] + ". ", th.TextMuted, trimmed[dot+2:], true
		}
	}
	return "", color.None, "", false
}

func isHR(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	ch := trimmed[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == ch {
			count++
		} else if trimmed[i] != ' ' {
			return false
		}
	}
	return count >= 3
}

func isTableSep(line string) bool {
	t := strings.TrimSpace(line)
	if !strings.Contains(t, "-") || !strings.Contains(t, "|") {
		return false
	}
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case '|', '-', ':', ' ', '\t':
		default:
			return false
		}
	}
	return true
}

func splitTableRow(raw string) []string {
	t := strings.TrimSpace(raw)
	t = strings.TrimPrefix(t, "|")
	t = strings.TrimSuffix(t, "|")
	parts := strings.Split(t, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

func cellAt(row []string, c int) string {
	if c < len(row) {
		return row[c]
	}
	return ""
}

func isBlankLine(ln Line) bool {
	return len(ln.Runs) == 0 && ln.FillBG.IsNone() && ln.Rail == 0
}
