package diffview

import (
	"fmt"
	"strconv"
	"strings"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/text"
	"cobo.local/agent/pkg/tui/theme"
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

// Line represents one line inside a diff hunk with optional inline changed span.
type Line struct {
	Kind    LineKind
	Text    string
	OldLine int
	NewLine int
	Changed Span // non-empty when paired against an adjacent del/add line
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

const maxLCSCells = 200_000

// Compute builds a structured LCS diff between oldText and newText with 2 lines of context
// and inline changed-span highlights on paired del/add lines.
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
		ops = lcsOps(oldLines, newLines)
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

func lcsOps(oldLines, newLines []string) []Line {
	m, n := len(oldLines), len(newLines)
	if m*n > maxLCSCells {
		ops := make([]Line, 0, m+n)
		for i, s := range oldLines {
			ops = append(ops, Line{Kind: LineDel, Text: s, OldLine: i + 1})
		}
		for j, s := range newLines {
			ops = append(ops, Line{Kind: LineAdd, Text: s, NewLine: j + 1})
		}
		return ops
	}

	stride := n + 1
	dp := make([]uint32, (m+1)*stride)
	for i := m - 1; i >= 0; i-- {
		row := i * stride
		next := (i + 1) * stride
		for j := n - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[row+j] = dp[next+j+1] + 1
			} else if dp[next+j] >= dp[row+j+1] {
				dp[row+j] = dp[next+j]
			} else {
				dp[row+j] = dp[row+j+1]
			}
		}
	}

	ops := make([]Line, 0, m+n)
	i, j := 0, 0
	for i < m && j < n {
		if oldLines[i] == newLines[j] {
			ops = append(ops, Line{Kind: LineContext, Text: oldLines[i], OldLine: i + 1, NewLine: j + 1})
			i++
			j++
		} else if dp[(i+1)*stride+j] >= dp[i*stride+j+1] {
			ops = append(ops, Line{Kind: LineDel, Text: oldLines[i], OldLine: i + 1})
			i++
		} else {
			ops = append(ops, Line{Kind: LineAdd, Text: newLines[j], NewLine: j + 1})
			j++
		}
	}
	for ; i < m; i++ {
		ops = append(ops, Line{Kind: LineDel, Text: oldLines[i], OldLine: i + 1})
	}
	for ; j < n; j++ {
		ops = append(ops, Line{Kind: LineAdd, Text: newLines[j], NewLine: j + 1})
	}
	return ops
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

// annotateInlineSpans detects contiguous [dels...][adds...] runs of matching length
// and marks the exact differing grapheme span between paired lines.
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
			oldSpan, newSpan := diffGraphemeSpan(lines[dStart+k].Text, lines[aStart+k].Text)
			lines[dStart+k].Changed = oldSpan
			lines[aStart+k].Changed = newSpan
		}
	}
}

func diffGraphemeSpan(a, b string) (Span, Span) {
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
	sa := Span{Start: prefix, End: len(ga) - suffix}
	sb := Span{Start: prefix, End: len(gb) - suffix}
	// Avoid highlighting the entire line when nothing is shared (keeps output calm).
	if prefix == 0 && suffix == 0 {
		return Span{}, Span{}
	}
	return sa, sb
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
	Sep    bool
	Line   Line
	Gutter int
}

// UnifiedRows flattens a Diff into paintable unified rows (optionally capped at maxLines).
func (d Diff) UnifiedRows(maxLines int) (rows []UnifiedRow, omitted int) {
	var all []UnifiedRow
	maxNo := 1
	for hi, h := range d.Hunks {
		if hi > 0 {
			all = append(all, UnifiedRow{Sep: true})
		}
		for _, ln := range h.Lines {
			maxNo = max(maxNo, max(ln.OldLine, ln.NewLine))
			all = append(all, UnifiedRow{Line: ln})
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
		return all[first:end], len(all) - (end - first)
	}
	return all, 0
}

// PaintUnifiedRow draws one unified diff row with inline word-change tint directly into b.
func PaintUnifiedRow(b *buffer.Buffer, x, y, w int, row UnifiedRow, th theme.Theme) {
	if w <= 0 {
		return
	}
	if row.Sep {
		b.DrawText(x, y, w, "···", th.TextMuted, color.None, 0)
		return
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
		return
	}
	switch ln.Kind {
	case LineAdd:
		b.FillRect(buffer.Rect{X: bx, Y: y, W: bw, H: 1}, th.DiffAddBG)
		b.DrawText(bx, y, 2, "+ ", th.DiffAddFG, color.None, 0)
		hiBG := th.DiffAddFG.WithAlpha(55).Over(th.DiffAddBG)
		paintWithSpan(b, bx+2, y, max(0, bw-2), ln.Text, ln.Changed, th.DiffAddFG, hiBG)
	case LineDel:
		b.FillRect(buffer.Rect{X: bx, Y: y, W: bw, H: 1}, th.DiffDelBG)
		b.DrawText(bx, y, 2, "- ", th.DiffDelFG, color.None, 0)
		hiBG := th.DiffDelFG.WithAlpha(55).Over(th.DiffDelBG)
		paintWithSpan(b, bx+2, y, max(0, bw-2), ln.Text, ln.Changed, th.DiffDelFG, hiBG)
	default:
		b.DrawText(bx, y, 2, "  ", th.TextMuted, color.None, 0)
		b.DrawTextTrunc(bx+2, y, max(0, bw-2), strings.ReplaceAll(ln.Text, "\t", "  "), th.TextSecondary, color.None, 0)
	}
}

// SplitRow pairs a left (old) and right (new) line for wide side-by-side diff viewing.
type SplitRow struct {
	Sep    bool
	Left   *Line
	Right  *Line
	Gutter int
}

// SplitRows builds paired side-by-side rows suitable for wide terminals (>= 104 cols).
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
				out = append(out, SplitRow{Left: &ln, Right: &ln})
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
				out = append(out, SplitRow{Left: l, Right: r})
			}
		}
	}
	g := len(strconv.Itoa(maxNo))
	for i := range out {
		out[i].Gutter = g
	}
	return out
}

// PaintSplitRow draws a side-by-side diff row separated by a quiet center hairline.
func PaintSplitRow(b *buffer.Buffer, x, y, w int, row SplitRow, th theme.Theme) {
	if w < 12 {
		return
	}
	if row.Sep {
		b.DrawText(x, y, w, "···", th.TextMuted, color.None, 0)
		return
	}
	half := (w - 3) / 2
	if row.Left != nil {
		PaintUnifiedRow(b, x, y, half, UnifiedRow{Line: *row.Left, Gutter: row.Gutter}, th)
	}
	b.SetRune(x+half+1, y, '│', th.Hairline, color.None, 0)
	if row.Right != nil {
		PaintUnifiedRow(b, x+half+3, y, max(0, w-half-3), UnifiedRow{Line: *row.Right, Gutter: row.Gutter}, th)
	}
}

func paintWithSpan(b *buffer.Buffer, x, y, maxW int, raw string, sp Span, fg, hiBG color.RGBA) {
	if maxW <= 0 || raw == "" {
		return
	}
	if sp.End <= sp.Start {
		b.DrawTextTrunc(x, y, maxW, strings.ReplaceAll(raw, "\t", "  "), fg, color.None, 0)
		return
	}
	mode := b.WidthMode()
	gs := text.Graphemes(raw)
	used := 0
	drawSeg := func(seg string, bg color.RGBA, attr buffer.Attr) bool {
		rem := maxW - used
		if seg == "" || rem <= 0 {
			return rem > 0
		}
		if text.StringWidth(seg, mode) > rem {
			used += b.DrawTextTrunc(x+used, y, rem, seg, fg, bg, attr)
			return false
		}
		used += b.DrawText(x+used, y, rem, seg, fg, bg, attr)
		return used < maxW
	}
	if sp.Start > 0 && sp.Start <= len(gs) {
		pre := strings.ReplaceAll(strings.Join(gs[:sp.Start], ""), "\t", "  ")
		if !drawSeg(pre, color.None, 0) {
			return
		}
	}
	if sp.Start < len(gs) {
		end := min(len(gs), sp.End)
		mid := strings.ReplaceAll(strings.Join(gs[sp.Start:end], ""), "\t", "  ")
		if !drawSeg(mid, hiBG, buffer.AttrBold) {
			return
		}
	}
	if sp.End < len(gs) {
		suf := strings.ReplaceAll(strings.Join(gs[sp.End:], ""), "\t", "  ")
		drawSeg(suf, color.None, 0)
	}
}
