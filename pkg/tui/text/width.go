package text

import (
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// WidthMode controls how ambiguous emoji/VS16 grapheme clusters are measured.
type WidthMode uint8

const (
	// WidthUnicode2027 matches terminals with DEC mode 2027 (extended grapheme clustering).
	WidthUnicode2027 WidthMode = iota
	// WidthLegacy uses conservative width heuristics for terminals without mode 2027.
	WidthLegacy
)

// GraphemeInfo holds the measured terminal column width and whether the host
// terminal's visual cursor advance may diverge (triggering an explicit CUP guardrail).
type GraphemeInfo struct {
	Width     int
	Uncertain bool
}

// MeasureGrapheme measures a single UAX #29 grapheme cluster.
func MeasureGrapheme(cluster string, mode WidthMode) GraphemeInfo {
	if len(cluster) == 0 {
		return GraphemeInfo{}
	}
	if len(cluster) == 1 {
		b := cluster[0]
		if b >= 0x20 && b < 0x7f {
			return GraphemeInfo{Width: 1}
		}
		if b == '\t' {
			return GraphemeInfo{Width: 1}
		}
		return GraphemeInfo{}
	}

	w := uniseg.StringWidth(cluster)
	var hasVS16, hasVS15, hasZWJ, hasRI, hasSkinTone bool
	runeCount := 0
	for _, r := range cluster {
		runeCount++
		switch {
		case r == 0xfe0f:
			hasVS16 = true
		case r == 0xfe0e:
			hasVS15 = true
		case r == 0x200d:
			hasZWJ = true
		case r >= 0x1f1e6 && r <= 0x1f1ff:
			hasRI = true
		case r >= 0x1f3fb && r <= 0x1f3ff:
			hasSkinTone = true
		}
	}

	uncertain := hasVS16 || hasVS15 || hasZWJ || hasRI || hasSkinTone
	if mode == WidthLegacy && hasVS16 && w == 2 {
		// Older terminals (e.g. macOS Terminal.app without mode 2027) frequently render
		// text-default symbols + VS16 in 1 column, or advance erratically.
		r0, _ := utf8.DecodeRuneInString(cluster)
		if r0 < 0x1f000 {
			uncertain = true
		}
	}
	if runeCount > 1 && w == 0 {
		return GraphemeInfo{Width: 0, Uncertain: uncertain}
	}
	if w > 2 {
		w = 2
		uncertain = true
	}
	return GraphemeInfo{Width: w, Uncertain: uncertain}
}

// StringWidth returns the visible terminal column width of a plain (non-ANSI) string.
func StringWidth(s string, mode WidthMode) int {
	if isASCIIPrintable(s) {
		return len(s)
	}
	total := 0
	state := -1
	for len(s) > 0 {
		var cluster string
		cluster, s, _, state = uniseg.FirstGraphemeClusterInString(s, state)
		total += MeasureGrapheme(cluster, mode).Width
	}
	return total
}

// Truncate clips s to at most maxCols visible columns, appending ellipsis when clipped.
func Truncate(s string, maxCols int, ellipsis string, mode WidthMode) string {
	if maxCols <= 0 || s == "" {
		return ""
	}
	if StringWidth(s, mode) <= maxCols {
		return s
	}
	ellW := StringWidth(ellipsis, mode)
	if ellW >= maxCols {
		if ellipsis == "" {
			return ""
		}
		return slicePrefix(ellipsis, maxCols, mode)
	}
	return slicePrefix(s, maxCols-ellW, mode) + ellipsis
}

func slicePrefix(s string, budget int, mode WidthMode) string {
	var b strings.Builder
	used := 0
	state := -1
	for len(s) > 0 {
		var cluster string
		cluster, s, _, state = uniseg.FirstGraphemeClusterInString(s, state)
		w := MeasureGrapheme(cluster, mode).Width
		if used+w > budget {
			break
		}
		b.WriteString(cluster)
		used += w
	}
	return b.String()
}

// WindowedText describes a single-line horizontal viewport over an editable string
// that keeps the cursor visible and indicates left/right clipping with subtle cues.
type WindowedText struct {
	Text         string
	CursorX      int
	ClippedLeft  bool
	ClippedRight bool
}

// VisibleWindow extracts a grapheme-safe horizontal slice of s that fits within
// maxCols display columns while guaranteeing that cursorCol (the display width of
// text preceding the cursor) stays visible inside [0, maxCols-1].
func VisibleWindow(s string, cursorCol, maxCols int, mode WidthMode) WindowedText {
	if maxCols <= 0 {
		return WindowedText{}
	}
	type gspan struct {
		s     string
		start int
		w     int
	}
	var spans []gspan
	totalW := 0
	rem := s
	state := -1
	for len(rem) > 0 {
		var cluster string
		cluster, rem, _, state = uniseg.FirstGraphemeClusterInString(rem, state)
		w := MeasureGrapheme(cluster, mode).Width
		spans = append(spans, gspan{s: cluster, start: totalW, w: w})
		totalW += w
	}
	if cursorCol < 0 {
		cursorCol = 0
	}
	if cursorCol > totalW {
		cursorCol = totalW
	}
	if totalW < maxCols || (totalW == maxCols && cursorCol < maxCols) {
		return WindowedText{Text: s, CursorX: cursorCol}
	}
	if maxCols <= 2 {
		// Degenerate ultra-narrow well: show at most maxCols ending at cursor.
		var b strings.Builder
		used := 0
		for _, sp := range spans {
			if sp.start+sp.w <= cursorCol && cursorCol-sp.start > maxCols {
				continue
			}
			if used+sp.w > maxCols {
				break
			}
			b.WriteString(sp.s)
			used += sp.w
		}
		return WindowedText{
			Text:         b.String(),
			CursorX:      min(maxCols-1, used),
			ClippedLeft:  cursorCol >= maxCols,
			ClippedRight: totalW > maxCols,
		}
	}

	// Case 1: cursor fits before the right cue without scrolling left.
	if cursorCol < maxCols-1 {
		budget := maxCols - 1
		var b strings.Builder
		used := 0
		for _, sp := range spans {
			if used+sp.w > budget {
				break
			}
			b.WriteString(sp.s)
			used += sp.w
		}
		b.WriteRune('›')
		return WindowedText{
			Text:         b.String(),
			CursorX:      min(used, cursorCol),
			ClippedLeft:  false,
			ClippedRight: true,
		}
	}

	// Case 2: scrolled left — check if suffix to end fits without right cue.
	suffixBudget := maxCols - 1 // col 0 reserved for '‹'
	if cursorCol == totalW {
		suffixBudget = maxCols - 2 // also keep final col free for trailing cursor
	}
	if suffixBudget > 0 {
		startIdx := len(spans)
		used := 0
		for i := len(spans) - 1; i >= 0; i-- {
			if used+spans[i].w > suffixBudget {
				break
			}
			used += spans[i].w
			startIdx = i
		}
		startCol := totalW
		if startIdx < len(spans) {
			startCol = spans[startIdx].start
		}
		if startCol <= cursorCol {
			var b strings.Builder
			b.WriteRune('‹')
			for i := startIdx; i < len(spans); i++ {
				b.WriteString(spans[i].s)
			}
			return WindowedText{
				Text:         b.String(),
				CursorX:      min(maxCols-1, 1+(cursorCol-startCol)),
				ClippedLeft:  startIdx > 0,
				ClippedRight: false,
			}
		}
	}

	// Case 3: clipped on both left ('‹') and right ('›').
	innerBudget := maxCols - 2
	// Locate the first span starting at or after cursorCol so the cursor stays visible inside innerBudget.
	curIdx := len(spans)
	for i, sp := range spans {
		if sp.start >= cursorCol {
			curIdx = i
			break
		}
	}
	// Anchor backwards from curIdx so we show as much context before the cursor as fits,
	// leaving room for the cluster under the cursor (if any).
	reserveCur := 0
	if curIdx < len(spans) && spans[curIdx].w <= innerBudget {
		reserveCur = spans[curIdx].w
	}
	leftBudget := max(0, innerBudget-reserveCur)
	startIdx := curIdx
	leftUsed := 0
	for i := curIdx - 1; i >= 0; i-- {
		if leftUsed+spans[i].w > leftBudget {
			break
		}
		leftUsed += spans[i].w
		startIdx = i
	}
	var b strings.Builder
	b.WriteRune('‹')
	used := 0
	for i := startIdx; i < len(spans); i++ {
		if used+spans[i].w > innerBudget {
			break
		}
		b.WriteString(spans[i].s)
		used += spans[i].w
	}
	b.WriteRune('›')
	startCol := cursorCol
	if startIdx < len(spans) {
		startCol = spans[startIdx].start
	}
	return WindowedText{
		Text:         b.String(),
		CursorX:      min(maxCols-2, max(1, 1+(cursorCol-startCol))),
		ClippedLeft:  startIdx > 0,
		ClippedRight: true,
	}
}

// WrappedLine describes a single display row after wrapping a paragraph.
// Wrapped is true when the line broke automatically due to width (not '\n'),
// allowing pane selection copy to rejoin logical lines seamlessly.
type WrappedLine struct {
	Text    string
	Width   int
	Wrapped bool
}

// Wrap hard-wraps plain text to maxCols on grapheme cluster boundaries,
// preserving explicit newlines and preferring whitespace breaks for ASCII words.
func Wrap(s string, maxCols int, mode WidthMode) []WrappedLine {
	if maxCols <= 0 {
		return nil
	}
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", "\n")
	}
	if strings.IndexByte(s, '\n') < 0 {
		if strings.IndexByte(s, '\t') >= 0 {
			s = strings.ReplaceAll(s, "\t", "    ")
		}
		if s == "" {
			return []WrappedLine{{}}
		}
		return wrapSingleLine(s, maxCols, mode)
	}
	rawLines := strings.Split(s, "\n")
	out := make([]WrappedLine, 0, len(rawLines))
	for _, raw := range rawLines {
		if strings.IndexByte(raw, '\t') >= 0 {
			raw = strings.ReplaceAll(raw, "\t", "    ")
		}
		if raw == "" {
			out = append(out, WrappedLine{})
			continue
		}
		out = append(out, wrapSingleLine(raw, maxCols, mode)...)
	}
	return out
}

func wrapSingleLine(raw string, maxCols int, mode WidthMode) []WrappedLine {
	// Fast path 1: printable ASCII fitting within maxCols needs zero grapheme decoding.
	if len(raw) <= maxCols {
		ascii := true
		for i := 0; i < len(raw); i++ {
			if raw[i] < 0x20 || raw[i] >= 0x7f {
				ascii = false
				break
			}
		}
		if ascii {
			return []WrappedLine{{Text: raw, Width: len(raw)}}
		}
	}
	// Fast path 2: non-wrapping Unicode/CJK lines avoid building intermediate grapheme slices.
	if len(raw) <= maxCols*3 {
		if w := StringWidth(raw, mode); w <= maxCols {
			return []WrappedLine{{Text: raw, Width: w}}
		}
	}
	var out []WrappedLine
	type item struct {
		g string
		w int
	}
	var cur []item
	curW := 0
	lastSpaceIdx := -1
	lastSpaceW := 0

	emit := func(items []item, w int, wrapped bool) {
		var sb strings.Builder
		for _, it := range items {
			sb.WriteString(it.g)
		}
		out = append(out, WrappedLine{Text: sb.String(), Width: w, Wrapped: wrapped})
	}
	recalcSpace := func() {
		lastSpaceIdx = -1
		lastSpaceW = 0
		acc := 0
		for i, it := range cur {
			acc += it.w
			if it.g == " " {
				lastSpaceIdx = i
				lastSpaceW = acc
			}
		}
	}

	state := -1
	rest := raw
	for len(rest) > 0 {
		var cluster string
		cluster, rest, _, state = uniseg.FirstGraphemeClusterInString(rest, state)
		w := MeasureGrapheme(cluster, mode).Width
		if curW > 0 && curW+w > maxCols {
			if lastSpaceIdx > 0 && cluster != " " {
				head := cur[:lastSpaceIdx]
				for len(head) > 0 && head[len(head)-1].g == " " {
					head = head[:len(head)-1]
				}
				hw := 0
				for _, it := range head {
					hw += it.w
				}
				emit(head, hw, true)
				tail := append([]item(nil), cur[lastSpaceIdx+1:]...)
				cur = tail
				curW = curW - lastSpaceW
				recalcSpace()
				if curW > 0 && curW+w > maxCols {
					emit(cur, curW, true)
					cur = nil
					curW = 0
					lastSpaceIdx = -1
					lastSpaceW = 0
				}
			} else if cluster == " " {
				emit(cur, curW, true)
				cur = nil
				curW = 0
				lastSpaceIdx = -1
				lastSpaceW = 0
				continue
			} else if len(cur) >= 2 && IsNoLineStart(cluster) && cur[len(cur)-1].w+w <= maxCols {
				// CJK Kinsoku push-out (oidashi): keep closing punctuation with preceding character.
				carry := cur[len(cur)-1]
				emit(cur[:len(cur)-1], curW-carry.w, true)
				cur = []item{carry}
				curW = carry.w
				recalcSpace()
			} else if len(cur) >= 2 && IsNoLineEnd(cur[len(cur)-1].g) && cur[len(cur)-1].w+w <= maxCols {
				// Keep opening bracket/quote with the following character.
				carry := cur[len(cur)-1]
				emit(cur[:len(cur)-1], curW-carry.w, true)
				cur = []item{carry}
				curW = carry.w
				recalcSpace()
			} else {
				emit(cur, curW, true)
				cur = nil
				curW = 0
				lastSpaceIdx = -1
				lastSpaceW = 0
			}
		}
		if cluster == " " {
			lastSpaceIdx = len(cur)
			lastSpaceW = curW + w
		}
		cur = append(cur, item{g: cluster, w: w})
		curW += w
	}
	if len(cur) > 0 || len(out) == 0 {
		emit(cur, curW, false)
	}
	return out
}

// IsNoLineStart reports whether grapheme g is forbidden at the start of a wrapped line
// (CJK Kinsoku shori line-start prohibitions + common closing ASCII punctuation).
func IsNoLineStart(g string) bool {
	switch g {
	case "，", "。", "、", "；", "：", "！", "？", "）", "》", "】", "」", "』", "”", "’",
		"·", "…", "—", "～", "％", "‰", "〉", "〕", "〗", "〙", "〛", "．",
		",", ".", "!", "?", ";", ":", ")", "]", "}", "%":
		return true
	}
	return false
}

// IsNoLineEnd reports whether grapheme g is forbidden dangling at the end of a wrapped line
// (CJK Kinsoku shori line-end prohibitions).
func IsNoLineEnd(g string) bool {
	switch g {
	case "（", "《", "【", "「", "『", "“", "‘", "〈", "〔", "〖", "〘", "〚", "(", "[", "{":
		return true
	}
	return false
}

// Graphemes splits s into its UAX #29 grapheme clusters.
func Graphemes(s string) []string {
	if s == "" {
		return nil
	}
	out := make([]string, 0, len(s))
	state := -1
	for len(s) > 0 {
		var cluster string
		cluster, s, _, state = uniseg.FirstGraphemeClusterInString(s, state)
		out = append(out, cluster)
	}
	return out
}

func isASCIIPrintable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}
