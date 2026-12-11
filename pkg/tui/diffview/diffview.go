package diffview

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/syntax"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

// LineKind classifies a single diff line.
type LineKind uint8

const (
	LineContext LineKind = iota
	LineAdd
	LineDel
)

// Span is a [Start, End) grapheme index interval marking inline word/char changes.
type Span struct {
	Start int
	End   int
}

// Line represents one line inside a diff hunk with optional inline changed spans.
type Line struct {
	Kind    LineKind
	Text    string
	OldLine int
	NewLine int
	Changed Span   // enclosing inline changed span (exact single span when len(Spans) == 1)
	Spans   []Span // fine-grained multi-span intra-line highlights (non-overlapping, sorted)
}

// Hunk groups nearby changed lines with surrounding context lines.
type Hunk struct {
	Header string
	Lines  []Line
}

// Diff holds structured edit differences for a single file or patch.
type Diff struct {
	Path    string
	Added   int
	Removed int
	Hunks   []Hunk
}

// IsPureCreate reports whether d represents a newly created file with no removals
// or context lines (best presented in unified mode without an empty left pane).
func (d Diff) IsPureCreate() bool {
	if d.Removed > 0 || d.Added == 0 {
		return false
	}
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			if ln.Kind != LineAdd {
				return false
			}
		}
	}
	return true
}

// GutterWidth returns the display column width of the widest line number in d.
func (d Diff) GutterWidth() int {
	maxNo := 1
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			if ln.OldLine > maxNo {
				maxNo = ln.OldLine
			}
			if ln.NewLine > maxNo {
				maxNo = ln.NewLine
			}
		}
	}
	return len(strconv.Itoa(maxNo))
}

// MaxLineWidth returns the maximum display column width (tabs expanded to 2 cols)
// across all lines in d, enabling exact horizontal scroll bounds.
func (d Diff) MaxLineWidth(mode text.WidthMode) int {
	best := 0
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			if w := lineDisplayWidth(ln.Text, mode); w > best {
				best = w
			}
		}
	}
	return best
}

// MaxChangedLineWidth returns the maximum display column width across added and
// deleted lines in d, guiding adaptive Unified vs Split layout selection.
func (d Diff) MaxChangedLineWidth(mode text.WidthMode) int {
	best := 0
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			if ln.Kind == LineContext {
				continue
			}
			if w := lineDisplayWidth(ln.Text, mode); w > best {
				best = w
			}
		}
	}
	return best
}

func lineDisplayWidth(s string, mode text.WidthMode) int {
	if s == "" {
		return 0
	}
	// Fast ASCII zero-alloc path.
	w := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			return text.StringWidth(expandTabs(s), mode)
		}
		if c == '\t' {
			w += 2
		} else if c >= 0x20 && c != 0x7f {
			w++
		}
	}
	return w
}

const maxInlineDiffGraphemes = 4096

// Compute builds a structured Patience+Myers diff between oldText and newText with 2 lines
// of context and multi-span intra-line highlights on paired del/add lines.
func Compute(path, oldText, newText string, create bool) Diff {
	var oldLines []string
	if !create {
		oldLines = splitLines(oldText)
	}
	newLines := splitLines(newText)

	var ops []Line
	if create {
		ops = make([]Line, len(newLines))
		for i, s := range newLines {
			ops[i] = Line{Kind: LineAdd, Text: s, NewLine: i + 1}
		}
	} else {
		ops = diffOps(oldLines, newLines)
	}
	added, removed := 0, 0
	for _, op := range ops {
		if op.Kind == LineAdd {
			added++
		} else if op.Kind == LineDel {
			removed++
		}
	}
	hunks := buildHunks(ops, 2)
	for i := range hunks {
		annotateInlineSpans(hunks[i].Lines)
	}
	return Diff{Path: path, Added: added, Removed: removed, Hunks: hunks}
}

func splitLines(raw string) []string {
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	if norm == "" {
		return nil
	}
	lines := strings.Split(norm, "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func buildHunks(ops []Line, ctx int) []Hunk {
	var changed []int
	for i, op := range ops {
		if op.Kind != LineContext {
			changed = append(changed, i)
		}
	}
	if len(changed) == 0 {
		if len(ops) == 0 {
			return nil
		}
		return []Hunk{{Lines: ops}}
	}
	type rng struct{ s, e int }
	var ranges []rng
	for _, idx := range changed {
		s := max(0, idx-ctx)
		e := min(len(ops)-1, idx+ctx)
		if len(ranges) > 0 && s <= ranges[len(ranges)-1].e+1 {
			ranges[len(ranges)-1].e = max(ranges[len(ranges)-1].e, e)
		} else {
			ranges = append(ranges, rng{s, e})
		}
	}
	hunks := make([]Hunk, len(ranges))
	for i, rg := range ranges {
		slice := append([]Line(nil), ops[rg.s:rg.e+1]...)
		hunks[i] = Hunk{Lines: slice}
	}
	return hunks
}

// annotateInlineSpans detects contiguous [dels...][adds...] runs and marks exact
// intra-line changed grapheme spans (both Spans and enclosing Changed) on paired lines.
func annotateInlineSpans(lines []Line) {
	for i := 0; i < len(lines); {
		if lines[i].Kind != LineDel {
			i++
			continue
		}
		dStart := i
		for i < len(lines) && lines[i].Kind == LineDel {
			i++
		}
		dEnd := i
		aStart := i
		for i < len(lines) && lines[i].Kind == LineAdd {
			i++
		}
		aEnd := i
		pairs := min(dEnd-dStart, aEnd-aStart)
		for k := range pairs {
			oldSpans, newSpans, oldChanged, newChanged := diffGraphemeSpans(lines[dStart+k].Text, lines[aStart+k].Text)
			lines[dStart+k].Spans = oldSpans
			lines[dStart+k].Changed = oldChanged
			lines[aStart+k].Spans = newSpans
			lines[aStart+k].Changed = newChanged
		}
	}
}

type wordTok struct {
	text       string
	start, end int // grapheme indices in full line
	whitespace bool
}

func tokenizeGraphemes(gs []string, base int) []wordTok {
	var out []wordTok
	n := len(gs)
	for i := 0; i < n; {
		r, _ := utf8.DecodeRuneInString(gs[i])
		switch {
		case r == ' ' || r == '\t':
			j := i + 1
			for j < n && (gs[j] == " " || gs[j] == "\t") {
				j++
			}
			out = append(out, wordTok{
				text:       strings.Join(gs[i:j], ""),
				start:      base + i,
				end:        base + j,
				whitespace: true,
			})
			i = j
		case isWordRune(r):
			j := i + 1
			for j < n {
				nr, _ := utf8.DecodeRuneInString(gs[j])
				if !isWordRune(nr) {
					break
				}
				j++
			}
			out = append(out, wordTok{
				text:  strings.Join(gs[i:j], ""),
				start: base + i,
				end:   base + j,
			})
			i = j
		default:
			out = append(out, wordTok{
				text:  gs[i],
				start: base + i,
				end:   base + i + 1,
			})
			i++
		}
	}
	return out
}

func isWordRune(r rune) bool {
	if r == '_' {
		return true
	}
	if unicode.IsDigit(r) {
		return true
	}
	if !unicode.IsLetter(r) {
		return false
	}
	// Keep CJK ideographs/kana as individual grapheme tokens for fine-grained diffs.
	return !unicode.Is(unicode.Han, r) && !unicode.Is(unicode.Hiragana, r) && !unicode.Is(unicode.Katakana, r)
}

// leadNoiseEnd returns the grapheme index right past leading indentation and
// common comment prefixes ("//", "/*", "#", "*") so boilerplate prefixes do not
// inflate similarity on completely rewritten lines.
func leadNoiseEnd(gs []string) int {
	i := 0
	for i < len(gs) && (gs[i] == " " || gs[i] == "\t") {
		i++
	}
	if i+1 < len(gs) && gs[i] == "/" && (gs[i+1] == "/" || gs[i+1] == "*") {
		i += 2
	} else if i < len(gs) && (gs[i] == "#" || gs[i] == "*") {
		i++
	}
	for i < len(gs) && (gs[i] == " " || gs[i] == "\t") {
		i++
	}
	return i
}

func spanGraphemeSum(spans []Span) int {
	total := 0
	for _, sp := range spans {
		if sp.End > sp.Start {
			total += sp.End - sp.Start
		}
	}
	return total
}

func diffGraphemeSpans(a, b string) (spansA, spansB []Span, changedA, changedB Span) {
	ga := text.Graphemes(a)
	gb := text.Graphemes(b)
	prefix := 0
	for prefix < len(ga) && prefix < len(gb) && ga[prefix] == gb[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(ga)-prefix && suffix < len(gb)-prefix &&
		ga[len(ga)-1-suffix] == gb[len(gb)-1-suffix] {
		suffix++
	}
	midA := ga[prefix : len(ga)-suffix]
	midB := gb[prefix : len(gb)-suffix]
	if len(midA) == 0 && len(midB) == 0 {
		return nil, nil, Span{}, Span{}
	}

	noiseA := leadNoiseEnd(ga)
	noiseB := leadNoiseEnd(gb)
	bodyPrefix := max(0, prefix-min(noiseA, noiseB))
	bodyMax := max(len(ga)-noiseA, len(gb)-noiseB)

	// Single-sided insertion/deletion or very long lines use exact prefix/suffix span.
	if len(midA) == 0 || len(midB) == 0 || len(ga)+len(gb) > maxInlineDiffGraphemes {
		if bodyPrefix == 0 && suffix == 0 {
			return nil, nil, Span{}, Span{}
		}
		if len(midA) > 0 {
			s := Span{Start: prefix, End: len(ga) - suffix}
			spansA = []Span{s}
			changedA = s
		}
		if len(midB) > 0 {
			s := Span{Start: prefix, End: len(gb) - suffix}
			spansB = []Span{s}
			changedB = s
		}
		return spansA, spansB, changedA, changedB
	}

	toksA := tokenizeGraphemes(midA, prefix)
	toksB := tokenizeGraphemes(midB, prefix)
	if len(toksA) <= 1 && len(toksB) <= 1 {
		if bodyPrefix == 0 && suffix == 0 {
			return nil, nil, Span{}, Span{}
		}
		sa := Span{Start: prefix, End: len(ga) - suffix}
		sb := Span{Start: prefix, End: len(gb) - suffix}
		return []Span{sa}, []Span{sb}, sa, sb
	}

	strA := make([]string, len(toksA))
	for i, tk := range toksA {
		strA[i] = tk.text
	}
	strB := make([]string, len(toksB))
	for j, tk := range toksB {
		strB[j] = tk.text
	}
	idA, idB, _ := internStrings(strA, strB)

	type tokOp struct {
		kind LineKind
		i, j int
	}
	var tops []tokOp
	var sc myersScratch
	myersCompare(idA, idB, 0, 0, &sc, func(kind LineKind, oi, ni int) {
		tops = append(tops, tokOp{kind: kind, i: oi, j: ni})
	})

	matchedMid := 0
	matchedNonWS := 0
	for _, op := range tops {
		if op.kind == LineContext {
			gLen := toksA[op.i].end - toksA[op.i].start
			matchedMid += gLen
			if !toksA[op.i].whitespace {
				matchedNonWS += gLen
			}
		}
	}

	// Suppress noisy full-line highlighting when meaningful line bodies share too little.
	bodyShared := bodyPrefix + suffix + matchedMid
	if bodyMax > 0 && bodyShared*3 < bodyMax {
		return nil, nil, Span{}, Span{}
	}
	if bodyPrefix == 0 && suffix == 0 && matchedNonWS == 0 {
		return nil, nil, Span{}, Span{}
	}

	// If no token in the middle matched, emit the single prefix/suffix-trimmed span.
	if matchedMid == 0 {
		sa := Span{Start: prefix, End: len(ga) - suffix}
		sb := Span{Start: prefix, End: len(gb) - suffix}
		return []Span{sa}, []Span{sb}, sa, sb
	}

	// Build non-overlapping spans per differing token run, trimming shared leading/trailing graphemes.
	for idx := 0; idx < len(tops); {
		if tops[idx].kind == LineContext {
			idx++
			continue
		}
		aStart, aEnd := -1, -1
		bStart, bEnd := -1, -1
		for idx < len(tops) && tops[idx].kind != LineContext {
			op := tops[idx]
			if op.kind == LineDel {
				if aStart < 0 {
					aStart = toksA[op.i].start
				}
				aEnd = toksA[op.i].end
			} else {
				if bStart < 0 {
					bStart = toksB[op.j].start
				}
				bEnd = toksB[op.j].end
			}
			idx++
		}
		if aStart >= 0 && bStart >= 0 {
			for aStart < aEnd && bStart < bEnd && ga[aStart] == gb[bStart] {
				aStart++
				bStart++
			}
			for aEnd > aStart && bEnd > bStart && ga[aEnd-1] == gb[bEnd-1] {
				aEnd--
				bEnd--
			}
		}
		if aStart >= 0 && aEnd > aStart {
			spansA = appendSpan(spansA, Span{Start: aStart, End: aEnd})
		}
		if bStart >= 0 && bEnd > bStart {
			spansB = appendSpan(spansB, Span{Start: bStart, End: bEnd})
		}
	}

	// Anti-confetti guard: suppress fragmented checkerboard highlights on rewritten
	// prose/comments (>3 islands, >42% of meaningful body highlighted across multiple
	// islands, or >65% of a long line rewritten into a giant highlight slab).
	if len(spansA) > 3 || len(spansB) > 3 {
		return nil, nil, Span{}, Span{}
	}
	if bodyMax > 0 {
		changedMax := max(spanGraphemeSum(spansA), spanGraphemeSum(spansB))
		if len(spansA) > 1 || len(spansB) > 1 {
			if changedMax*100 > bodyMax*42 {
				return nil, nil, Span{}, Span{}
			}
		} else if bodyMax > 12 && changedMax*100 > bodyMax*65 {
			return nil, nil, Span{}, Span{}
		}
	}

	if len(spansA) > 0 {
		changedA = Span{Start: spansA[0].Start, End: spansA[len(spansA)-1].End}
	}
	if len(spansB) > 0 {
		changedB = Span{Start: spansB[0].Start, End: spansB[len(spansB)-1].End}
	}
	return spansA, spansB, changedA, changedB
}

func appendSpan(dst []Span, sp Span) []Span {
	if sp.End <= sp.Start {
		return dst
	}
	if n := len(dst); n > 0 && sp.Start <= dst[n-1].End {
		dst[n-1].End = max(dst[n-1].End, sp.End)
		return dst
	}
	return append(dst, sp)
}

func lineSpans(ln Line) []Span {
	if len(ln.Spans) > 0 {
		return ln.Spans
	}
	if ln.Changed.End > ln.Changed.Start {
		return []Span{ln.Changed}
	}
	return nil
}

// ParseUnified parses standard `git diff` output into structured per-file Diffs.
func ParseUnified(raw string) []Diff {
	var files []Diff
	var cur *Diff
	var curHunk *Hunk
	oldNo, newNo := 0, 0

	flushHunk := func() {
		if cur != nil && curHunk != nil {
			annotateInlineSpans(curHunk.Lines)
			cur.Hunks = append(cur.Hunks, *curHunk)
			curHunk = nil
		}
	}
	flushFile := func() {
		flushHunk()
		if cur != nil {
			files = append(files, *cur)
			cur = nil
		}
	}

	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			flushFile()
			parts := strings.Fields(line)
			p := ""
			if len(parts) >= 4 {
				p = strings.TrimPrefix(parts[3], "b/")
			}
			cur = &Diff{Path: p}
		case strings.HasPrefix(line, "+++ "):
			if cur == nil {
				cur = &Diff{}
			}
			p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
			if p != "/dev/null" {
				cur.Path = strings.TrimPrefix(p, "b/")
			}
		case strings.HasPrefix(line, "--- "):
			if curHunk != nil {
				flushFile()
			}
			continue
		case strings.HasPrefix(line, "index "):
			continue
		case strings.HasPrefix(line, "@@ "):
			if cur == nil {
				cur = &Diff{}
			}
			flushHunk()
			oldNo, newNo = parseHunkStarts(line)
			curHunk = &Hunk{Header: line}
		case curHunk != nil && strings.HasPrefix(line, "+"):
			curHunk.Lines = append(curHunk.Lines, Line{Kind: LineAdd, Text: line[1:], NewLine: newNo})
			cur.Added++
			newNo++
		case curHunk != nil && strings.HasPrefix(line, "-"):
			curHunk.Lines = append(curHunk.Lines, Line{Kind: LineDel, Text: line[1:], OldLine: oldNo})
			cur.Removed++
			oldNo++
		case curHunk != nil && strings.HasPrefix(line, " "):
			curHunk.Lines = append(curHunk.Lines, Line{Kind: LineContext, Text: line[1:], OldLine: oldNo, NewLine: newNo})
			oldNo++
			newNo++
		}
	}
	flushFile()
	return files
}

func parseHunkStarts(header string) (int, int) {
	oldNo, newNo := 1, 1
	for _, f := range strings.Fields(header) {
		if strings.HasPrefix(f, "-") {
			num := strings.Split(f[1:], ",")[0]
			if v, err := strconv.Atoi(num); err == nil {
				oldNo = v
			}
		} else if strings.HasPrefix(f, "+") {
			num := strings.Split(f[1:], ",")[0]
			if v, err := strconv.Atoi(num); err == nil {
				newNo = v
			}
		}
	}
	return oldNo, newNo
}

// UnifiedRow represents one paintable row in unified diff mode.
type UnifiedRow struct {
	Sep      bool
	Line     Line
	Gutter   int
	Lang     string // language alias or file path used for syntax-highlighted painting
	lexState syntax.LexState
}

// UnifiedRows flattens a Diff into paintable unified rows (optionally capped at maxLines).
// Lang is auto-populated from d.Path for syntax-highlighted painting.
func (d Diff) UnifiedRows(maxLines int) (rows []UnifiedRow, omitted int) {
	var all []UnifiedRow
	maxNo := 1
	for hi, h := range d.Hunks {
		if hi > 0 {
			all = append(all, UnifiedRow{Sep: true})
		}
		for _, ln := range h.Lines {
			maxNo = max(maxNo, max(ln.OldLine, ln.NewLine))
			all = append(all, UnifiedRow{Line: ln, Lang: d.Path})
		}
	}
	gutter := len(strconv.Itoa(maxNo))
	for i := range all {
		all[i].Gutter = gutter
	}
	if maxLines > 0 && len(all) > maxLines {
		// Jump near the first actual change so compact approval previews are immediately useful.
		first := 0
		for i, r := range all {
			if !r.Sep && r.Line.Kind != LineContext {
				first = max(0, i-1)
				break
			}
		}
		end := min(len(all), first+maxLines)
		slice := all[first:end]
		populateUnifiedLexStates(slice, d.Path)
		return slice, len(all) - (end - first)
	}
	populateUnifiedLexStates(all, d.Path)
	return all, 0
}

func populateUnifiedLexStates(rows []UnifiedRow, lang string) {
	hl := resolveHighlighter(lang)
	if hl == nil {
		return
	}
	var oldSt, newSt syntax.LexState
	for i := range rows {
		if rows[i].Sep {
			oldSt, newSt = 0, 0
			continue
		}
		switch rows[i].Line.Kind {
		case LineDel:
			rows[i].lexState = oldSt
			_, oldSt = hl.TokenizeLine(rows[i].Line.Text, oldSt)
		case LineAdd:
			rows[i].lexState = newSt
			_, newSt = hl.TokenizeLine(rows[i].Line.Text, newSt)
		default:
			rows[i].lexState = newSt
			_, next := hl.TokenizeLine(rows[i].Line.Text, newSt)
			oldSt, newSt = next, next
		}
	}
}

// FindHunkRows returns the starting row index of each hunk containing at least
// one added or deleted line, supporting ]c / [c hunk navigation.
func FindHunkRows(rows []UnifiedRow) []int {
	var out []int
	for i := 0; i < len(rows); {
		if rows[i].Sep {
			i++
			continue
		}
		start := i
		hasChange := false
		for i < len(rows) && !rows[i].Sep {
			if rows[i].Line.Kind != LineContext {
				hasChange = true
			}
			i++
		}
		if hasChange {
			out = append(out, start)
		}
	}
	return out
}

// PaintUnifiedRow draws one unified diff row with optional syntax highlighting and
// multi-span intra-line change highlights directly into b.
func PaintUnifiedRow(b *buffer.Buffer, x, y, w int, row UnifiedRow, th theme.Theme) {
	PaintUnifiedRowAt(b, x, y, w, row, th, 0)
}

// PaintUnifiedRowAt draws one unified diff row with a fixed sticky line-number gutter
// and horizontally panned code viewport at column offset scrollX (>= 0). It reports
// whether content overflows to the left or right of the visible code column.
func PaintUnifiedRowAt(b *buffer.Buffer, x, y, w int, row UnifiedRow, th theme.Theme, scrollX int) (overflowLeft, overflowRight bool) {
	if w <= 0 {
		return false, false
	}
	if scrollX < 0 {
		scrollX = 0
	}
	if row.Sep {
		b.DrawText(x, y, w, "···", th.TextMuted, color.None, 0)
		return false, false
	}
	ln := row.Line
	no := ln.NewLine
	if ln.Kind == LineDel {
		no = ln.OldLine
	}
	gStr := fmt.Sprintf("%*d", row.Gutter, no)
	b.DrawText(x, y, row.Gutter, gStr, th.TextMuted, color.None, 0)
	bx := x + row.Gutter + 1
	bw := max(0, w-row.Gutter-1)
	if bw == 0 {
		return false, false
	}

	var toks []syntax.Token
	if hl := resolveHighlighter(row.Lang); hl != nil && ln.Text != "" {
		toks, _ = hl.TokenizeLine(ln.Text, row.lexState)
	}
	spans := lineSpans(ln)
	textW := max(0, bw-2)

	var baseFG, rowBG, hiBG color.RGBA
	context := false
	switch ln.Kind {
	case LineAdd:
		rowBG = th.DiffAddBG
		baseFG = th.DiffAddFG
		hiBG = th.DiffAddFG.WithAlpha(70).Over(th.DiffAddBG)
		b.FillRect(buffer.Rect{X: bx, Y: y, W: bw, H: 1}, rowBG)
		b.DrawText(bx, y, 2, "+ ", baseFG, color.None, 0)
	case LineDel:
		rowBG = th.DiffDelBG
		baseFG = th.DiffDelFG
		hiBG = th.DiffDelFG.WithAlpha(70).Over(th.DiffDelBG)
		b.FillRect(buffer.Rect{X: bx, Y: y, W: bw, H: 1}, rowBG)
		b.DrawText(bx, y, 2, "- ", baseFG, color.None, 0)
	default:
		context = true
		baseFG = th.TextSecondary
		b.DrawText(bx, y, 2, "  ", th.TextMuted, color.None, 0)
	}

	codeX := bx + 2
	codeW := textW
	effectiveScrollX := scrollX
	if scrollX > 0 && textW >= 2 && lineDisplayWidth(ln.Text, b.WidthMode()) > 0 {
		overflowLeft = true
		b.SetRune(codeX, y, '◂', th.AccentSoft, color.None, 0)
		codeX++
		codeW--
		effectiveScrollX = scrollX + 1
	}
	_, overflowRight = paintHighlightedLineAt(b, codeX, y, codeW, ln.Text, toks, spans, baseFG, rowBG, hiBG, th, context, effectiveScrollX)
	if overflowRight && textW >= 1 {
		chevFG := th.TextMuted
		if scrollX > 0 {
			chevFG = th.AccentSoft
		}
		b.SetRune(bx+2+textW-1, y, '▸', chevFG, color.None, 0)
	}
	return overflowLeft, overflowRight
}

// SplitRow pairs a left (old) and right (new) line for wide side-by-side diff viewing.
type SplitRow struct {
	Sep        bool
	Left       *Line
	Right      *Line
	Gutter     int
	Lang       string // language alias or file path used for syntax-highlighted painting
	leftState  syntax.LexState
	rightState syntax.LexState
}

// SplitRows builds paired side-by-side rows suitable for wide terminals (>= 104 cols).
// Lang is auto-populated from d.Path for syntax-highlighted painting.
func (d Diff) SplitRows() []SplitRow {
	var out []SplitRow
	maxNo := 1
	for hi, h := range d.Hunks {
		if hi > 0 {
			out = append(out, SplitRow{Sep: true})
		}
		ls := h.Lines
		for i := 0; i < len(ls); {
			if ls[i].Kind == LineContext {
				ln := ls[i]
				maxNo = max(maxNo, max(ln.OldLine, ln.NewLine))
				out = append(out, SplitRow{Left: &ln, Right: &ln, Lang: d.Path})
				i++
				continue
			}
			dStart := i
			for i < len(ls) && ls[i].Kind == LineDel {
				maxNo = max(maxNo, ls[i].OldLine)
				i++
			}
			dEnd := i
			aStart := i
			for i < len(ls) && ls[i].Kind == LineAdd {
				maxNo = max(maxNo, ls[i].NewLine)
				i++
			}
			aEnd := i
			count := max(dEnd-dStart, aEnd-aStart)
			for k := range count {
				var l, r *Line
				if dStart+k < dEnd {
					cp := ls[dStart+k]
					l = &cp
				}
				if aStart+k < aEnd {
					cp := ls[aStart+k]
					r = &cp
				}
				out = append(out, SplitRow{Left: l, Right: r, Lang: d.Path})
			}
		}
	}
	g := len(strconv.Itoa(maxNo))
	for i := range out {
		out[i].Gutter = g
	}
	populateSplitLexStates(out, d.Path)
	return out
}

func populateSplitLexStates(rows []SplitRow, lang string) {
	hl := resolveHighlighter(lang)
	if hl == nil {
		return
	}
	var lSt, rSt syntax.LexState
	for i := range rows {
		if rows[i].Sep {
			lSt, rSt = 0, 0
			continue
		}
		if rows[i].Left != nil {
			rows[i].leftState = lSt
			_, lSt = hl.TokenizeLine(rows[i].Left.Text, lSt)
		}
		if rows[i].Right != nil {
			rows[i].rightState = rSt
			_, rSt = hl.TokenizeLine(rows[i].Right.Text, rSt)
		}
	}
}

// FindSplitHunkRows returns the starting row index of each split-diff hunk containing
// at least one added or deleted line, supporting ]c / [c hunk navigation.
func FindSplitHunkRows(rows []SplitRow) []int {
	var out []int
	for i := 0; i < len(rows); {
		if rows[i].Sep {
			i++
			continue
		}
		start := i
		hasChange := false
		for i < len(rows) && !rows[i].Sep {
			if (rows[i].Left != nil && rows[i].Left.Kind != LineContext) ||
				(rows[i].Right != nil && rows[i].Right.Kind != LineContext) {
				hasChange = true
			}
			i++
		}
		if hasChange {
			out = append(out, start)
		}
	}
	return out
}

// PaintSplitRow draws a side-by-side diff row separated by a quiet center hairline.
func PaintSplitRow(b *buffer.Buffer, x, y, w int, row SplitRow, th theme.Theme) {
	PaintSplitRowAt(b, x, y, w, row, th, 0)
}

// PaintSplitRowAt draws a side-by-side diff row whose left and right code panes pan
// horizontally in lockstep by scrollX columns while both line-number gutters stay sticky.
func PaintSplitRowAt(b *buffer.Buffer, x, y, w int, row SplitRow, th theme.Theme, scrollX int) (overflowLeft, overflowRight bool) {
	if w < 12 {
		return false, false
	}
	if row.Sep {
		b.DrawText(x, y, w, "···", th.TextMuted, color.None, 0)
		return false, false
	}
	half := (w - 3) / 2
	var lLeft, lRight, rLeft, rRight bool
	if row.Left != nil {
		// Left pane always represents the OLD file, so context and deleted lines
		// must both display monotonic OldLine numbers (never NewLine!).
		leftLine := *row.Left
		if leftLine.OldLine > 0 {
			leftLine.NewLine = leftLine.OldLine
		}
		lLeft, lRight = PaintUnifiedRowAt(b, x, y, half, UnifiedRow{
			Line:     leftLine,
			Gutter:   row.Gutter,
			Lang:     row.Lang,
			lexState: row.leftState,
		}, th, scrollX)
	}
	b.SetRune(x+half+1, y, '│', th.Hairline, color.None, 0)
	if row.Right != nil {
		rLeft, rRight = PaintUnifiedRowAt(b, x+half+3, y, max(0, w-half-3), UnifiedRow{
			Line:     *row.Right,
			Gutter:   row.Gutter,
			Lang:     row.Lang,
			lexState: row.rightState,
		}, th, scrollX)
	}
	return lLeft || rLeft, lRight || rRight
}

func resolveHighlighter(lang string) syntax.Highlighter {
	if lang == "" {
		return nil
	}
	reg := syntax.DefaultRegistry()
	if h := reg.ForLang(lang); h != nil {
		return h
	}
	return reg.ForPath(lang)
}

func tokenFG(kind syntax.Kind, baseFG, rowBG color.RGBA, th theme.Theme, context bool) color.RGBA {
	if kind == syntax.KindPlain || kind == syntax.KindPunct {
		return baseFG
	}
	synFG, _ := syntax.ColorFor(kind, th)
	if synFG.IsNone() {
		return baseFG
	}
	if synFG.A < 255 && !rowBG.IsNone() {
		synFG = synFG.Over(rowBG)
	}
	if context {
		return synFG.Lerp(baseFG, 0.25)
	}
	// Blend syntax token fg subtly with the diff polarity fg so token classes stay
	// clearly distinct while harmonizing over DiffAddBG / DiffDelBG.
	return synFG.Lerp(baseFG, 0.22)
}

func paintHighlightedLineAt(
	b *buffer.Buffer,
	x, y, maxW int,
	raw string,
	toks []syntax.Token,
	spans []Span,
	baseFG, rowBG, hiBG color.RGBA,
	th theme.Theme,
	context bool,
	scrollX int,
) (overflowLeft, overflowRight bool) {
	if maxW <= 0 || raw == "" {
		return false, false
	}
	mode := b.WidthMode()
	totalW := lineDisplayWidth(raw, mode)
	if scrollX > 0 && totalW > 0 {
		overflowLeft = true
	}
	drawLimit := maxW
	if totalW > scrollX+maxW {
		overflowRight = true
		drawLimit = max(0, maxW-1) // reserve rightmost cell for crisp ▸ chevron
	}
	if drawLimit <= 0 || scrollX >= totalW {
		return overflowLeft, overflowRight
	}

	gs := text.Graphemes(raw)
	if len(gs) == 0 {
		return overflowLeft, overflowRight
	}

	tokIdx := 0
	tokEnd := 0
	if len(toks) > 0 {
		tokEnd = len(toks[0].Text)
	}
	spanIdx := 0

	byteOff := 0
	col := 0
	used := 0
	runW := 0
	var runBuf strings.Builder
	var runFG, runBG color.RGBA
	var runAttr buffer.Attr
	hasRun := false

	flushRun := func() {
		if !hasRun || runBuf.Len() == 0 {
			runBuf.Reset()
			runW = 0
			return
		}
		rem := drawLimit - used
		if rem > 0 {
			used += b.DrawText(x+used, y, rem, runBuf.String(), runFG, runBG, runAttr)
		}
		runBuf.Reset()
		runW = 0
		hasRun = false
	}

	for gi, g := range gs {
		for tokIdx < len(toks) && byteOff >= tokEnd {
			tokIdx++
			if tokIdx < len(toks) {
				tokEnd += len(toks[tokIdx].Text)
			}
		}
		kind := syntax.KindPlain
		if tokIdx < len(toks) {
			kind = toks[tokIdx].Kind
		}

		for spanIdx < len(spans) && gi >= spans[spanIdx].End {
			spanIdx++
		}
		inSpan := spanIdx < len(spans) && gi >= spans[spanIdx].Start

		seg := g
		gw := 0
		if g == "\t" {
			seg = "  "
			gw = 2
		} else {
			gw = text.StringWidth(g, mode)
		}
		byteOff += len(g)

		if gw == 0 {
			continue
		}
		nextCol := col + gw
		// Entirely left of viewport.
		if nextCol <= scrollX {
			col = nextCol
			continue
		}
		// Partially clipped on the left boundary (wide CJK or 2-col tab straddling scrollX).
		if col < scrollX {
			pad := nextCol - scrollX
			if used+pad > drawLimit {
				break
			}
			for range pad {
				b.SetRune(x+used, y, ' ', baseFG, color.None, 0)
				used++
			}
			col = nextCol
			continue
		}
		// Beyond right drawLimit.
		if used+runW+gw > drawLimit {
			flushRun()
			break
		}

		fg := baseFG
		if len(toks) > 0 {
			fg = tokenFG(kind, baseFG, rowBG, th, context)
		}
		bg := color.None
		var attr buffer.Attr
		if inSpan {
			bg = hiBG
			attr = buffer.AttrBold
		}

		if hasRun && (fg != runFG || bg != runBG || attr != runAttr) {
			flushRun()
		}
		if !hasRun {
			runFG, runBG, runAttr = fg, bg, attr
			hasRun = true
		}
		runBuf.WriteString(seg)
		runW += gw
		col = nextCol
	}
	flushRun()
	return overflowLeft, overflowRight
}

func expandTabs(s string) string {
	if strings.IndexByte(s, '\t') < 0 {
		return s
	}
	return strings.ReplaceAll(s, "\t", "  ")
}
