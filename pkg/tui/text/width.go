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
