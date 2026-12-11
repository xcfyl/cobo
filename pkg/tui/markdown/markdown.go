package markdown

import (
	"strconv"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/syntax"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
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
	Runs        []Run
	FillBG      color.RGBA // optional surface fill (e.g. frameless code well)
	Rail        rune       // optional left vertical bar (│ or ┃)
	RailFG      color.RGBA
	Indent      int
	Wrapped     bool
	CodeBlockID int    // 1-based fenced code block index on header/body lines, 0 otherwise
	CopyText    string // optional raw code fence payload attached to the fence header line
}

// BlockRenderer renders a fenced code block for a custom language tag
// (e.g. "mermaid" or "math"). Returning nil falls back to the default syntax-highlighted renderer.
type BlockRenderer func(lang, raw string, width int, th theme.Theme, mode text.WidthMode) []Line

// RenderOptions configures optional Markdown rendering behaviors.
type RenderOptions struct {
	ShowLineNumbers bool
	BlockRenderers  map[string]BlockRenderer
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

// BlockCache memoizes rendered Markdown lines at both document granularity
// (for O(1), 0-alloc transcript scrolling) and closed-block granularity
// (so incremental streaming only re-parses and re-renders the trailing block).
type BlockCache struct {
	max          int
	entries      map[cacheKey][]Line
	order        []cacheKey
	maxBlocks    int
	blockEntries map[blockCacheKey][]Line
	blockOrder   []blockCacheKey
	maxStreams   int
	streams      map[string]*streamCursor
	streamOrder  []string
	opts         RenderOptions

	// Internal counters inspected by package tests to verify incremental reuse.
	blockHits   int
	blockMisses int
	parsedBytes int
}

// SetOptions configures RenderOptions (e.g. ShowLineNumbers) used by RenderCached.
func (c *BlockCache) SetOptions(opts RenderOptions) {
	c.opts = opts
	clear(c.entries)
	c.order = c.order[:0]
	clear(c.blockEntries)
	c.blockOrder = c.blockOrder[:0]
}

type cacheKey struct {
	id      string
	hash    uint64
	width   int
	themeID string
	mode    text.WidthMode
	stream  bool
}

type blockCacheKey struct {
	hash    uint64
	width   int
	themeID string
	mode    text.WidthMode
}

type streamCursor struct {
	prefix    string
	blocks    []parsedBlock
	endsBlank bool
}

// NewBlockCache creates a bounded cache (default 512 document entries).
func NewBlockCache(maxEntries int) *BlockCache {
	if maxEntries <= 0 {
		maxEntries = 512
	}
	maxBlocks := max(maxEntries*8, 256)
	maxStreams := max(min(maxEntries, 32), 4)
	return &BlockCache{
		max:          maxEntries,
		entries:      make(map[cacheKey][]Line, min(maxEntries, 128)),
		maxBlocks:    maxBlocks,
		blockEntries: make(map[blockCacheKey][]Line, min(maxBlocks, 256)),
		maxStreams:   maxStreams,
		streams:      make(map[string]*streamCursor, min(maxStreams, 8)),
	}
}

// RenderCached returns cached lines when (id, src, width, th.ID, mode, streaming) matches.
// For growing streaming inputs, closed prefix blocks are reused by (block.Hash, width, th.ID, mode)
// so only the trailing unclosed or newly closed suffix is parsed and laid out.
func (c *BlockCache) RenderCached(id, src string, width int, th theme.Theme, mode text.WidthMode, streaming bool) []Line {
	h := fnv64(src)
	key := cacheKey{id: id, hash: h, width: width, themeID: th.ID, mode: mode, stream: streaming}
	if lines, ok := c.entries[key]; ok {
		return lines
	}
	var lines []Line
	if width > 0 && src != "" {
		if streaming {
			lines = c.renderStreamingCached(id, src, width, th, mode)
		} else {
			c.dropStream(id)
			lines = c.renderDocumentCached(src, width, th, mode)
		}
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

// Len returns the number of cached document entries.
func (c *BlockCache) Len() int { return len(c.entries) }

func (c *BlockCache) renderDocumentCached(src string, width int, th theme.Theme, mode text.WidthMode) []Line {
	norm := normalizeNewlines(src)
	c.parsedBytes += len(norm)
	blocks := parseInternalBlocks(norm, false)
	var out []Line
	codeOffset := 0
	prevGapAfter := false
	for i := range blocks {
		pb := blocks[i]
		var bl []Line
		if pb.block.Closed {
			bl = c.renderClosedBlock(pb.block, width, th, mode)
		} else {
			localCode := 0
			bl = renderBlock(pb.block, width, th, mode, c.opts, &localCode)
		}
		out = appendBlockLines(out, bl, pb.gapBefore || prevGapAfter, &codeOffset)
		prevGapAfter = pb.gapAfter
	}
	return trimTrailingBlankLines(out)
}

func (c *BlockCache) renderStreamingCached(id, src string, width int, th theme.Theme, mode text.WidthMode) []Line {
	norm := normalizeNewlines(src)
	var prefixBlocks []parsedBlock
	prefixLen := 0
	initBlank := false
	if st, ok := c.streams[id]; ok {
		if strings.HasPrefix(norm, st.prefix) {
			prefixBlocks = st.blocks
			prefixLen = len(st.prefix)
			initBlank = st.endsBlank
		} else {
			c.dropStream(id)
		}
	}

	tail := norm[prefixLen:]
	c.parsedBytes += len(tail)
	tailBlocks := parseInternalBlocks(tail, initBlank)
	if prefixLen > 0 {
		for i := range tailBlocks {
			tailBlocks[i].start += prefixLen
			tailBlocks[i].end += prefixLen
			if tailBlocks[i].streamSafe {
				tailBlocks[i].safeEnd += prefixLen
			}
		}
	}

	nSafe := 0
	for nSafe < len(tailBlocks) && tailBlocks[nSafe].streamSafe {
		nSafe++
	}
	if nSafe > 0 {
		lastSafe := tailBlocks[nSafe-1]
		newPrefix := strings.Clone(norm[:lastSafe.safeEnd])
		combined := make([]parsedBlock, len(prefixBlocks)+nSafe)
		copy(combined, prefixBlocks)
		for i := range prefixBlocks {
			combined[i].block.Raw = newPrefix[combined[i].start:combined[i].end]
		}
		for i := 0; i < nSafe; i++ {
			pb := tailBlocks[i]
			pb.block.Raw = newPrefix[pb.start:pb.end]
			combined[len(prefixBlocks)+i] = pb
		}
		c.putStream(id, &streamCursor{
			prefix:    newPrefix,
			blocks:    combined,
			endsBlank: lastSafe.safeEndsBlank,
		})
		prefixBlocks = combined
		tailBlocks = tailBlocks[nSafe:]
	}

	var out []Line
	codeOffset := 0
	prevGapAfter := false
	for i := range prefixBlocks {
		pb := prefixBlocks[i]
		bl := c.renderClosedBlock(pb.block, width, th, mode)
		out = appendBlockLines(out, bl, pb.gapBefore || prevGapAfter, &codeOffset)
		prevGapAfter = pb.gapAfter
	}
	for i := range tailBlocks {
		pb := tailBlocks[i]
		var bl []Line
		if pb.block.Closed {
			bl = c.renderClosedBlock(pb.block, width, th, mode)
		} else {
			localCode := 0
			bl = renderBlock(pb.block, width, th, mode, c.opts, &localCode)
		}
		out = appendBlockLines(out, bl, pb.gapBefore || prevGapAfter, &codeOffset)
		prevGapAfter = pb.gapAfter
	}
	return trimTrailingBlankLines(out)
}

func (c *BlockCache) renderClosedBlock(b Block, width int, th theme.Theme, mode text.WidthMode) []Line {
	bk := blockCacheKey{hash: b.Hash, width: width, themeID: th.ID, mode: mode}
	if lines, ok := c.blockEntries[bk]; ok {
		c.blockHits++
		return lines
	}
	c.blockMisses++
	localCode := 0
	lines := renderBlock(b, width, th, mode, c.opts, &localCode)
	if len(c.blockOrder) >= c.maxBlocks {
		evict := c.blockOrder[0]
		c.blockOrder = c.blockOrder[1:]
		delete(c.blockEntries, evict)
	}
	c.blockEntries[bk] = lines
	c.blockOrder = append(c.blockOrder, bk)
	return lines
}

func (c *BlockCache) putStream(id string, st *streamCursor) {
	if _, exists := c.streams[id]; exists {
		c.streams[id] = st
		return
	}
	if len(c.streamOrder) >= c.maxStreams {
		evict := c.streamOrder[0]
		c.streamOrder = c.streamOrder[1:]
		delete(c.streams, evict)
	}
	c.streams[id] = st
	c.streamOrder = append(c.streamOrder, id)
}

func (c *BlockCache) dropStream(id string) {
	if _, exists := c.streams[id]; !exists {
		return
	}
	delete(c.streams, id)
	for i, sid := range c.streamOrder {
		if sid == id {
			c.streamOrder = append(c.streamOrder[:i], c.streamOrder[i+1:]...)
			break
		}
	}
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

// RenderStreaming renders closed blocks and handles an unfinished trailing open code
// fence or partial block cleanly without leaking raw fence markers.
func RenderStreaming(src string, width int, th theme.Theme, mode text.WidthMode) []Line {
	return RenderWithOptions(src, width, th, mode, RenderOptions{})
}

// Render parses and lays out Markdown into Cobo's quiet editorial aesthetic:
// frameless Plane-backed code wells, subtle H1 rules, OSC 8 links, GitHub callouts,
// GFM task lists, aligned GFM tables, lists, and blockquotes.
func Render(src string, width int, th theme.Theme, mode text.WidthMode) []Line {
	return RenderWithOptions(src, width, th, mode, RenderOptions{})
}

// RenderWithOptions parses and lays out Markdown using caller-supplied RenderOptions.
func RenderWithOptions(src string, width int, th theme.Theme, mode text.WidthMode, opts RenderOptions) []Line {
	if width <= 0 || src == "" {
		return nil
	}
	norm := normalizeNewlines(src)
	blocks := parseInternalBlocks(norm, false)
	codeBlockID := 0
	return renderBlocks(blocks, width, th, mode, opts, &codeBlockID)
}

func renderBlocks(blocks []parsedBlock, width int, th theme.Theme, mode text.WidthMode, opts RenderOptions, codeBlockID *int) []Line {
	var out []Line
	prevGapAfter := false
	for i := range blocks {
		pb := blocks[i]
		localCode := 0
		bl := renderBlock(pb.block, width, th, mode, opts, &localCode)
		out = appendBlockLines(out, bl, pb.gapBefore || prevGapAfter, codeBlockID)
		prevGapAfter = pb.gapAfter
	}
	return trimTrailingBlankLines(out)
}

func renderBlock(b Block, width int, th theme.Theme, mode text.WidthMode, opts RenderOptions, codeBlockID *int) []Line {
	switch b.Kind {
	case BlockCodeFence:
		*codeBlockID++
		body, hasBody := codeFenceBody(b)
		return renderCodeBlock(b.Lang, body, hasBody, *codeBlockID, width, th, mode, opts)
	case BlockRule:
		return []Line{{Runs: []Run{{Text: strings.Repeat("─", min(width, 24)), FG: th.Hairline}}}}
	case BlockHeading:
		depth, body, ok := parseHeading(b.Raw)
		if !ok {
			return nil
		}
		return renderHeading(depth, body, width, th, mode)
	case BlockTable:
		return renderTable(b.Raw, width, th, mode)
	case BlockCallout:
		return renderCallout(b, width, th, mode, opts, codeBlockID)
	case BlockBlockquote:
		return renderBlockquote(b.Raw, width, th, mode, opts, codeBlockID)
	case BlockList:
		return renderList(b.Raw, width, th, mode)
	default:
		joined := strings.ReplaceAll(b.Raw, "\n", " ")
		return wrapRuns(parseInline(joined, th.TextPrimary, 0, th), width, mode)
	}
}

func appendBlockLines(out, blockLines []Line, gapBefore bool, codeOffset *int) []Line {
	if len(blockLines) == 0 {
		return out
	}
	if gapBefore && len(out) > 0 && !isBlankLine(out[len(out)-1]) {
		out = append(out, Line{})
	}
	base := len(out)
	out = append(out, blockLines...)
	maxLocal := 0
	for i := base; i < len(out); i++ {
		if out[i].CodeBlockID > 0 {
			if out[i].CodeBlockID > maxLocal {
				maxLocal = out[i].CodeBlockID
			}
			out[i].CodeBlockID += *codeOffset
		}
	}
	*codeOffset += maxLocal
	return out
}

func trimTrailingBlankLines(out []Line) []Line {
	for len(out) > 0 && isBlankLine(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	return out
}

func renderBlockquote(raw string, width int, th theme.Theme, mode text.WidthMode, opts RenderOptions, codeBlockID *int) []Line {
	lines := strings.Split(raw, "\n")
	qLines := make([]string, len(lines))
	for i, l := range lines {
		qLines[i] = stripQuotePrefix(l)
	}
	inner := renderBlocks(parseInternalBlocks(strings.Join(qLines, "\n"), false), max(1, width-2), th, mode, opts, codeBlockID)
	out := make([]Line, 0, len(inner))
	for _, il := range inner {
		if il.Indent > 0 && len(il.Runs) > 0 {
			il.Runs = append([]Run{{Text: strings.Repeat(" ", il.Indent), FG: th.TextSecondary}}, il.Runs...)
			il.Indent = 0
		}
		il.Rail = '│'
		il.RailFG = th.Rail
		for ri := range il.Runs {
			if il.Runs[ri].FG == th.TextPrimary {
				il.Runs[ri].FG = th.TextSecondary
			}
			if il.Runs[ri].FG != th.Accent {
				il.Runs[ri].Attr |= buffer.AttrItalic
			}
		}
		out = append(out, il)
	}
	return out
}

func calloutStyle(alertType string, th theme.Theme) (icon string, fg color.RGBA) {
	switch alertType {
	case "NOTE":
		return "ℹ", th.Accent
	case "TIP":
		return "✦", th.Success
	case "IMPORTANT":
		return "◆", th.BrandMid
	case "WARNING":
		return "▲", th.Warning
	case "CAUTION":
		return "✖", th.Danger
	default:
		return "ℹ", th.Accent
	}
}

func renderCallout(b Block, width int, th theme.Theme, mode text.WidthMode, opts RenderOptions, codeBlockID *int) []Line {
	lines := strings.Split(b.Raw, "\n")
	qLines := make([]string, len(lines))
	for i, l := range lines {
		qLines[i] = stripQuotePrefix(l)
	}
	alertType, inlineRest, ok := parseCalloutMarker(qLines[0])
	if !ok {
		return renderBlockquote(b.Raw, width, th, mode, opts, codeBlockID)
	}
	icon, accent := calloutStyle(alertType, th)
	base := th.Float
	if base.IsNone() {
		base = th.Plane
	}
	if base.IsNone() {
		base = th.Canvas
	}
	var tintAlpha uint8 = 34
	if th.Light {
		tintAlpha = 24
	}
	tintBG := accent.WithAlpha(tintAlpha).Over(base)
	badgeW := max(1, width-2)
	badge := text.Truncate(icon+" "+alertType, badgeW, "…", mode)
	out := []Line{{
		Rail:   '┃',
		RailFG: accent,
		FillBG: tintBG,
		Runs:   []Run{{Text: badge, FG: accent, Attr: buffer.AttrBold}},
	}}

	var bodyLines []string
	if inlineRest != "" {
		bodyLines = append(bodyLines, inlineRest)
	}
	bodyLines = append(bodyLines, qLines[1:]...)
	bodySrc := strings.Join(bodyLines, "\n")
	if strings.TrimSpace(bodySrc) == "" {
		return out
	}

	bodyIndent := 2
	if width < 10 {
		bodyIndent = 0
	}
	innerW := max(1, width-2-bodyIndent)
	inner := renderBlocks(parseInternalBlocks(bodySrc, false), innerW, th, mode, opts, codeBlockID)
	padStr := strings.Repeat(" ", bodyIndent)
	for _, il := range inner {
		lead := padStr
		if il.Indent > 0 {
			lead += strings.Repeat(" ", il.Indent)
			il.Indent = 0
		}
		if lead != "" && len(il.Runs) > 0 {
			il.Runs = append([]Run{{Text: lead, FG: th.TextSecondary}}, il.Runs...)
		}
		il.Rail = '┃'
		il.RailFG = accent
		if il.FillBG.IsNone() {
			il.FillBG = tintBG
		}
		out = append(out, il)
	}
	return out
}

func renderList(raw string, width int, th theme.Theme, mode text.WidthMode) []Line {
	var out []Line
	for pos := 0; pos < len(raw); {
		line, _, nextPos, _ := nextLine(raw, pos)
		pos = nextPos
		marker, mColor, body, ok := parseListItem(line, th)
		if !ok {
			continue
		}
		mw := text.StringWidth(marker, mode)
		wrapped := wrapRuns(parseInline(body, th.TextPrimary, 0, th), max(1, width-mw), mode)
		for wi, wl := range wrapped {
			if wi == 0 {
				wl.Runs = append([]Run{{Text: marker, FG: mColor}}, wl.Runs...)
			} else {
				wl.Indent += mw
			}
			out = append(out, wl)
		}
	}
	return out
}

func renderCodeBlock(lang, body string, hasBody bool, blockID int, width int, th theme.Theme, mode text.WidthMode, opts RenderOptions) []Line {
	if len(opts.BlockRenderers) > 0 {
		fn := opts.BlockRenderers[lang]
		if fn == nil {
			fn = opts.BlockRenderers[strings.ToLower(lang)]
		}
		if fn != nil {
			if custom := fn(lang, body, width, th, mode); custom != nil {
				out := make([]Line, len(custom))
				copy(out, custom)
				for i := range out {
					if out[i].CodeBlockID == 0 {
						out[i].CodeBlockID = blockID
					}
				}
				if len(out) > 0 && out[0].CopyText == "" {
					out[0].CopyText = body
				}
				return out
			}
		}
	}

	label := lang
	if label == "" {
		label = "code"
	}
	innerW := max(1, width-2)
	var rawLines []string
	if hasBody {
		rawLines = strings.Split(body, "\n")
	}
	hdrRuns := []Run{{Text: text.Truncate(label, innerW, "…", mode), FG: th.TextSecondary, Attr: buffer.AttrBold}}
	if len(rawLines) > 0 {
		stat := strconv.Itoa(len(rawLines)) + " lines"
		if len(rawLines) == 1 {
			stat = "1 line"
		}
		lw := text.StringWidth(label, mode)
		sw := len(stat)
		if innerW > lw+sw+4 {
			hdrRuns = []Run{
				{Text: label, FG: th.TextSecondary, Attr: buffer.AttrBold},
				{Text: strings.Repeat(" ", innerW-lw-sw-1), FG: th.TextMuted},
				{Text: stat, FG: th.TextMuted},
			}
		}
	}
	lines := []Line{{
		FillBG:      th.Plane,
		Rail:        '┃',
		RailFG:      th.Accent.WithAlpha(165),
		Runs:        hdrRuns,
		CodeBlockID: blockID,
		CopyText:    body,
	}}
	if !hasBody {
		return lines
	}
	bodyBG := th.Recess
	if bodyBG.IsNone() {
		bodyBG = th.Plane
	}
	showNums := opts.ShowLineNumbers && len(rawLines) >= 2
	numW := 0
	gutterW := 0
	contPad := ""
	codeW := innerW
	if showNums {
		numW = len(strconv.Itoa(len(rawLines)))
		gutterW = numW + 2
		if innerW > gutterW+3 {
			codeW = innerW - gutterW
			contPad = strings.Repeat(" ", gutterW)
		} else {
			showNums = false
		}
	}

	var lexState syntax.LexState
	for idx, raw := range rawLines {
		raw = strings.ReplaceAll(raw, "\t", "  ")
		var toks []syntax.Token
		toks, lexState = syntax.TokenizeLine(raw, label, lexState)
		runs := make([]Run, 0, len(toks))
		for _, tok := range toks {
			fg, bg := syntax.ColorFor(tok.Kind, th)
			var attr buffer.Attr
			if tok.Kind == syntax.KindComment {
				attr = buffer.AttrItalic
			}
			runs = append(runs, Run{Text: tok.Text, FG: fg, BG: bg, Attr: attr})
		}
		wrapped := wrapRuns(runs, codeW, mode)
		if len(wrapped) == 0 {
			wrapped = []Line{{}}
		}
		for wi, wl := range wrapped {
			if showNums {
				gutter := contPad
				if wi == 0 {
					ns := strconv.Itoa(idx + 1)
					gutter = strings.Repeat(" ", numW-len(ns)) + ns + "  "
				}
				wl.Runs = append([]Run{{Text: gutter, FG: th.TextMuted}}, wl.Runs...)
			}
			wl.FillBG = bodyBG
			wl.Rail = '│'
			wl.RailFG = th.Rail
			wl.CodeBlockID = blockID
			lines = append(lines, wl)
		}
	}
	// Multi-line code cards receive a subtle 1-row bottom recess cap so closing braces
	// never look cramped against the bottom edge of the surface.
	if len(rawLines) >= 3 {
		lines = append(lines, Line{
			FillBG:      bodyBG,
			Rail:        '│',
			RailFG:      th.Hairline,
			CodeBlockID: blockID,
		})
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

func renderTable(raw string, width int, th theme.Theme, mode text.WidthMode) []Line {
	srcLines := strings.Split(raw, "\n")
	if len(srcLines) < 2 {
		return nil
	}
	sepLine := srcLines[1]
	rowCount := len(srcLines) - 1
	grid := make([][]string, 0, rowCount)
	cols := 0
	for i, line := range srcLines {
		if i == 1 {
			continue
		}
		cells := splitTableRow(line)
		grid = append(grid, cells)
		cols = max(cols, len(cells))
	}
	if cols == 0 {
		return nil
	}
	aligns := parseTableAligns(sepLine, cols)

	avail := width - (cols-1)*3
	if avail < cols*5 {
		return renderTableNarrow(grid, cols, width, th, mode)
	}

	natural := make([]int, cols)
	for _, row := range grid {
		for c := range cols {
			plain := inlinePlain(cellAt(row, c), th)
			natural[c] = max(natural[c], max(1, text.StringWidth(plain, mode)))
		}
	}
	widths := make([]int, cols)
	used := 0
	baseCap := avail / cols
	for c := range cols {
		widths[c] = min(natural[c], baseCap)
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

	out := make([]Line, 0, len(grid)+1)
	for ri, row := range grid {
		runs := make([]Run, 0, cols*2-1)
		var attr buffer.Attr
		rowBG := color.None
		if ri == 0 {
			attr = buffer.AttrBold
			rowBG = th.Plane
		} else if ri%2 == 0 {
			rowBG = th.Recess
		}
		for c := range cols {
			if c > 0 {
				runs = append(runs, Run{Text: "   ", FG: th.Hairline, BG: rowBG})
			}
			rawCell := strings.TrimSpace(cellAt(row, c))
			isCodeCell := len(rawCell) >= 2 && strings.HasPrefix(rawCell, "`") && strings.HasSuffix(rawCell, "`") && !strings.Contains(rawCell[1:len(rawCell)-1], "`")
			cell := inlinePlain(rawCell, th)
			trunc := text.Truncate(cell, widths[c], "…", mode)
			pad := max(0, widths[c]-text.StringWidth(trunc, mode))
			leftPad, rightPad := alignPads(aligns[c], pad)
			cellFG := th.TextPrimary
			if ri > 0 {
				switch {
				case isCodeCell:
					cellFG = th.Accent
				case aligns[c] == alignRight:
					cellFG = th.TextSecondary
				case c > 0:
					cellFG = th.TextSecondary
				}
			}
			runs = append(runs, Run{
				Text: strings.Repeat(" ", leftPad) + trunc + strings.Repeat(" ", rightPad),
				FG:   cellFG,
				BG:   rowBG,
				Attr: attr,
			})
		}
		out = append(out, Line{Runs: runs})
		if ri == 0 {
			segs := make([]string, cols)
			for c := range cols {
				segs[c] = strings.Repeat("─", widths[c])
			}
			out = append(out, Line{Runs: []Run{{Text: strings.Join(segs, "───"), FG: th.Rail}}})
		}
	}
	return out
}

func renderTableNarrow(grid [][]string, cols, width int, th theme.Theme, mode text.WidthMode) []Line {
	if width <= 1 {
		txt := inlinePlain(cellAt(grid[0], 0), th)
		return []Line{{Runs: []Run{{Text: text.Truncate(txt, width, "…", mode), FG: th.TextPrimary, Attr: buffer.AttrBold}}}}
	}
	if len(grid) == 1 {
		hdr := make([]string, cols)
		for c := range cols {
			hdr[c] = inlinePlain(cellAt(grid[0], c), th)
		}
		return wrapRuns([]Run{{Text: strings.Join(hdr, " · "), FG: th.TextPrimary, Attr: buffer.AttrBold}}, width, mode)
	}
	var out []Line
	useRail := width >= 6
	innerW := width
	if useRail {
		innerW = max(1, width-2)
	}
	for r := 1; r < len(grid); r++ {
		if r > 1 {
			out = append(out, Line{})
		}
		for c := range cols {
			hv := inlinePlain(cellAt(grid[0], c), th)
			vv := cellAt(grid[r], c)
			runs := append([]Run{{Text: hv + "  ", FG: th.TextPrimary, Attr: buffer.AttrBold}},
				parseInline(vv, th.TextSecondary, 0, th)...)
			for _, ln := range wrapRuns(runs, innerW, mode) {
				if useRail {
					ln.Rail = '│'
					ln.RailFG = th.Rail
				}
				ln.FillBG = th.Recess
				out = append(out, ln)
			}
		}
	}
	return out
}

func alignPads(a tableAlign, pad int) (left, right int) {
	switch a {
	case alignRight:
		return pad, 0
	case alignCenter:
		left = pad / 2
		return left, pad - left
	default:
		return 0, pad
	}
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
		// Inline code `...` — tactile recessed pill with refined soft accent ink.
		if s[i] == '`' {
			if end := strings.IndexByte(s[i+1:], '`'); end >= 0 {
				flushPlain(i)
				codeFG := th.AccentSoft
				if codeFG.IsNone() {
					codeFG = th.Accent
				}
				emit(s[i+1:i+1+end], codeFG, th.Plane, baseAttr, "")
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
		// Link [label](url) -> real OSC 8 hyperlink.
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

func inlinePlain(s string, th theme.Theme) string {
	var sb strings.Builder
	for _, r := range parseInline(s, color.None, 0, th) {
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
				// CJK Kinsoku shori: push out trailing grapheme (or short ASCII token so English
				// identifiers like `true）` never split mid-word into `tru` / `e）`) so closing
				// fullwidth punctuation never begins a wrapped line.
				var carry []Run
				var carryW int
				if text.IsNoLineStart(g) {
					if popped, pw, ok := popKinsokuTail(&cur, mode, width-gw); ok && col-pw > 0 {
						carry, carryW = popped, pw
					}
				} else if popped, pw, ok := peekPopNoLineEnd(&cur, mode); ok && pw+gw <= width && col-pw > 0 {
					carry, carryW = []Run{popped}, pw
				}
				out = append(out, Line{Runs: cur, Wrapped: true})
				cur = nil
				col = 0
				for _, cr := range carry {
					appendRun(cr)
				}
				col = carryW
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

// popKinsokuTail pops either a single trailing CJK/symbol grapheme or a complete
// short trailing ASCII word (<=16 cols) so CJK closing punctuation like `true）`
// carries cleanly to the next line without splitting an English word mid-letter.
func popKinsokuTail(runs *[]Run, mode text.WidthMode, maxW int) ([]Run, int, bool) {
	if len(*runs) == 0 || maxW <= 0 {
		return nil, 0, false
	}
	last := &(*runs)[len(*runs)-1]
	gs := text.Graphemes(last.Text)
	if len(gs) == 0 {
		return nil, 0, false
	}
	tail := gs[len(gs)-1]
	if tail == " " {
		return nil, 0, false
	}
	isWordByte := func(s string) bool {
		return len(s) == 1 && ((s[0] >= 'a' && s[0] <= 'z') || (s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= '0' && s[0] <= '9') || s[0] == '_')
	}
	if !isWordByte(tail) {
		p, pw, ok := popLastGrapheme(runs, mode)
		if !ok || pw > maxW {
			return nil, 0, false
		}
		return []Run{p}, pw, true
	}
	// Walk backward inside the trailing run to pop the complete ASCII token if short enough.
	i := len(gs) - 1
	wordW := 0
	for i >= 0 && isWordByte(gs[i]) {
		wordW += text.MeasureGrapheme(gs[i], mode).Width
		i--
	}
	start := i + 1
	if wordW > min(maxW, 16) {
		return nil, 0, false
	}
	popped := *last
	popped.Text = strings.Join(gs[start:], "")
	if start == 0 {
		*runs = (*runs)[:len(*runs)-1]
	} else {
		last.Text = strings.Join(gs[:start], "")
	}
	return []Run{popped}, wordW, true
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

func parseListItem(line string, th theme.Theme) (marker string, mColor color.RGBA, body string, ok bool) {
	kind, marker, body, ok := parseListItemRaw(line)
	if !ok {
		return "", color.None, "", false
	}
	if kind == listTaskChecked {
		return marker, th.Success, body, true
	}
	return marker, th.TextMuted, body, true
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
