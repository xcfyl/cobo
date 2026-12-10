package buffer

import (
	"strings"

	"github.com/rivo/uniseg"

	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

// BorderStyle selects a box or edge drawing grammar.
type BorderStyle uint8

const (
	BorderNone BorderStyle = iota
	BorderSingle
	BorderRounded
	BorderHeavy
	BorderDouble
	BorderHairlineTB // Cobo signature: top & bottom hairlines, open sides
	BorderLeftRail   // Cobo signature: single crisp left semantic bar (┃)
	BorderLeftThin   // quiet left scope rail (│)
)

// FillRect paints r with bg (alpha-blended when bg.A < 255 or opacity < 1),
// resetting glyphs to spaces. Use TintRect/Scrim to preserve underlying text.
func (b *Buffer) FillRect(r Rect, bg color.RGBA) {
	clipped := r.Intersect(b.Clip())
	if clipped.Empty() {
		return
	}
	op := b.Opacity()
	if op <= 0 {
		return
	}
	scaled := bg.ScaleAlpha(op)
	for y := clipped.Y; y < clipped.Bottom(); y++ {
		for x := clipped.X; x < clipped.Right(); x++ {
			b.clearOrphan(x, y)
			idx := y*b.w + x
			b.replaceGlyph(idx, text.SpaceGlyph)
			b.widths[idx] = 1
			b.uncertain[idx] = false
			b.fg[idx] = color.None
			if bg.IsNone() && op >= 1 {
				b.bg[idx] = color.None
			} else if !scaled.IsNone() {
				b.bg[idx] = scaled.Over(b.bg[idx])
			}
			b.attrs[idx] = 0
			b.replaceLink(idx, 0)
			if b.hasULColor {
				b.ulColor[idx] = color.None
			}
		}
	}
	b.damage.MarkRect(clipped)
}

// Scrim alpha-blends tint over BOTH fg and bg of existing cells inside r while
// keeping their glyphs intact — producing frosted/dimmed backdrop overlays.
func (b *Buffer) Scrim(r Rect, tint color.RGBA) {
	clipped := r.Intersect(b.Clip())
	if clipped.Empty() || tint.IsNone() {
		return
	}
	scaled := tint.ScaleAlpha(b.Opacity())
	if scaled.IsNone() {
		return
	}
	for y := clipped.Y; y < clipped.Bottom(); y++ {
		off := y * b.w
		for x := clipped.X; x < clipped.Right(); x++ {
			idx := off + x
			dstBG := b.bg[idx]
			if dstBG.IsNone() {
				dstBG = color.RGB(tint.R, tint.G, tint.B)
			}
			b.bg[idx] = scaled.Over(dstBG)
			if !b.fg[idx].IsNone() {
				b.fg[idx] = scaled.Over(b.fg[idx])
			} else {
				b.attrs[idx] |= AttrDim
			}
		}
	}
	b.damage.MarkRect(clipped)
}

// TintBackground blends tint over existing cell backgrounds without altering text
// or foreground colors (ideal for selection highlights and hover states).
func (b *Buffer) TintBackground(r Rect, tint color.RGBA) {
	clipped := r.Intersect(b.Clip())
	if clipped.Empty() || tint.IsNone() {
		return
	}
	scaled := tint.ScaleAlpha(b.Opacity())
	if scaled.IsNone() {
		return
	}
	for y := clipped.Y; y < clipped.Bottom(); y++ {
		off := y * b.w
		for x := clipped.X; x < clipped.Right(); x++ {
			idx := off + x
			if b.bg[idx].IsNone() {
				b.bg[idx] = color.RGB(scaled.R, scaled.G, scaled.B)
			} else {
				b.bg[idx] = scaled.Over(b.bg[idx])
			}
		}
	}
	b.damage.MarkRect(clipped)
}

// DrawDropShadow casts a feathered, sub-cell-aware translucent elevation shadow
// around a floating surface rect: 2-stage right penumbra with a subtle lower-half
// top-right onset (▄) and a delicate 0.5-row upper-half bottom shadow (▀) so the
// elevation looks optically light on both dark and paper-light themes.
func (b *Buffer) DrawDropShadow(r Rect, shadow color.RGBA) {
	if r.Empty() || shadow.IsNone() {
		return
	}
	clip := b.Clip()
	op := b.Opacity()
	if op <= 0 {
		return
	}
	core := shadow.ScaleAlpha(op)
	penumbra := core.ScaleAlpha(0.42)
	if core.IsNone() {
		return
	}

	blendHalf := func(x, y int, ch rune, tint color.RGBA) {
		if x < clip.X || x >= clip.Right() || y < clip.Y || y >= clip.Bottom() {
			return
		}
		if x < 0 || x >= b.w || y < 0 || y >= b.h {
			return
		}
		idx := y*b.w + x
		if b.glyphs[idx] == text.SpaceGlyph && b.widths[idx] == 1 {
			dstBG := b.bg[idx]
			fg := tint.Over(dstBG)
			if dstBG.IsNone() {
				fg = color.RGB(tint.R, tint.G, tint.B)
			}
			b.SetCell(x, y, text.Glyph(ch), 1, false, fg, dstBG, 0, 0)
			return
		}
		// Underlying cell holds visible backdrop text: soften with alpha scrim
		// instead of overwriting the glyph.
		b.Scrim(Rect{X: x, Y: y, W: 1, H: 1}, tint.ScaleAlpha(0.65))
	}

	// Right edge: 1-col core shadow + 1-col feathered outer penumbra,
	// with a smooth lower-half (▄) onset at the top-right rounded corner.
	rx := r.Right()
	blendHalf(rx, r.Y, '▄', core)
	if r.H > 1 {
		b.Scrim(Rect{X: rx, Y: r.Y + 1, W: 1, H: r.H - 1}, core)
		b.Scrim(Rect{X: rx + 1, Y: r.Y + 1, W: 1, H: r.H - 1}, penumbra)
	}

	// Bottom edge: razor-delicate half-row elevation shadow (▀) with soft
	// feathered onset/tail at bottom-left and bottom-right corners.
	by := r.Bottom()
	blendHalf(r.X+1, by, '▀', penumbra)
	for x := r.X + 2; x <= rx; x++ {
		blendHalf(x, by, '▀', core)
	}
	blendHalf(rx+1, by, '▀', penumbra)
}

// DrawHLine draws a horizontal line of ch across [x, x+w).
func (b *Buffer) DrawHLine(x, y, w int, ch rune, fg, bg color.RGBA) {
	if w <= 0 {
		return
	}
	g := text.Glyph(ch)
	for col := x; col < x+w; col++ {
		b.SetCell(col, y, g, 1, false, fg, bg, 0, 0)
	}
}

// DrawVLine draws a vertical line of ch across [y, y+h).
func (b *Buffer) DrawVLine(x, y, h int, ch rune, fg, bg color.RGBA) {
	if h <= 0 {
		return
	}
	g := text.Glyph(ch)
	for row := y; row < y+h; row++ {
		b.SetCell(x, row, g, 1, false, fg, bg, 0, 0)
	}
}

// DrawBorder draws a styled frame or minimal rail along the edge of r.
func (b *Buffer) DrawBorder(r Rect, style BorderStyle, fg, bg color.RGBA) {
	if r.Empty() || style == BorderNone {
		return
	}
	switch style {
	case BorderHairlineTB:
		b.DrawHLine(r.X, r.Y, r.W, '─', fg, bg)
		if r.H > 1 {
			b.DrawHLine(r.X, r.Bottom()-1, r.W, '─', fg, bg)
		}
		return
	case BorderLeftRail:
		b.DrawVLine(r.X, r.Y, r.H, '┃', fg, bg)
		return
	case BorderLeftThin:
		b.DrawVLine(r.X, r.Y, r.H, '│', fg, bg)
		return
	}

	var tl, tr, bl, br, hz, vt rune
	switch style {
	case BorderRounded:
		tl, tr, bl, br, hz, vt = '╭', '╮', '╰', '╯', '─', '│'
	case BorderHeavy:
		tl, tr, bl, br, hz, vt = '┏', '┓', '┗', '┛', '━', '┃'
	case BorderDouble:
		tl, tr, bl, br, hz, vt = '╔', '╗', '╚', '╝', '═', '║'
	default:
		tl, tr, bl, br, hz, vt = '┌', '┐', '└', '┘', '─', '│'
	}
	if r.W == 1 {
		b.DrawVLine(r.X, r.Y, r.H, vt, fg, bg)
		return
	}
	if r.H == 1 {
		b.DrawHLine(r.X, r.Y, r.W, hz, fg, bg)
		return
	}
	b.SetCell(r.X, r.Y, text.Glyph(tl), 1, false, fg, bg, 0, 0)
	b.SetCell(r.Right()-1, r.Y, text.Glyph(tr), 1, false, fg, bg, 0, 0)
	b.SetCell(r.X, r.Bottom()-1, text.Glyph(bl), 1, false, fg, bg, 0, 0)
	b.SetCell(r.Right()-1, r.Bottom()-1, text.Glyph(br), 1, false, fg, bg, 0, 0)
	b.DrawHLine(r.X+1, r.Y, r.W-2, hz, fg, bg)
	b.DrawHLine(r.X+1, r.Bottom()-1, r.W-2, hz, fg, bg)
	b.DrawVLine(r.X, r.Y+1, r.H-2, vt, fg, bg)
	b.DrawVLine(r.Right()-1, r.Y+1, r.H-2, vt, fg, bg)
}

// DrawText draws plain UTF-8 text on row y starting at x, stopping once maxW
// columns are consumed. Returns the number of columns actually drawn.
func (b *Buffer) DrawText(x, y, maxW int, s string, fg, bg color.RGBA, attr Attr) int {
	return b.DrawLinkedText(x, y, maxW, s, fg, bg, attr, "")
}

// DrawLinkedText draws plain text optionally attached to an OSC 8 hyperlink URL.
func (b *Buffer) DrawLinkedText(x, y, maxW int, s string, fg, bg color.RGBA, attr Attr, link string) int {
	if maxW <= 0 || s == "" {
		return 0
	}
	clip := b.Clip()
	if y < clip.Y || y >= clip.Bottom() || x >= clip.Right() {
		return 0
	}
	linkID := b.linkPool.Intern(link)
	used := 0
	state := -1
	for len(s) > 0 && used < maxW {
		var cluster string
		cluster, s, _, state = uniseg.FirstGraphemeClusterInString(s, state)
		if cluster == "\n" || cluster == "\r" {
			break
		}
		if cluster == "\t" {
			for k := 0; k < 4 && used < maxW; k++ {
				b.SetCell(x+used, y, text.SpaceGlyph, 1, false, fg, bg, attr, linkID)
				used++
			}
			continue
		}
		info := text.MeasureGrapheme(cluster, b.widthMode)
		if info.Width == 0 {
			continue
		}
		if used+info.Width > maxW {
			break
		}
		g := b.pool.Intern(cluster)
		b.SetCell(x+used, y, g, uint8(info.Width), info.Uncertain, fg, bg, attr, linkID)
		// SetCell retains pooled glyphs; release the local Intern reference.
		if g.IsPooled() {
			b.pool.Release(g)
		}
		used += info.Width
	}
	if linkID != 0 {
		b.linkPool.Release(linkID)
	}
	return used
}

// DrawTextTrunc draws s truncated with "…" if it exceeds maxW columns.
func (b *Buffer) DrawTextTrunc(x, y, maxW int, s string, fg, bg color.RGBA, attr Attr) int {
	if maxW <= 0 || s == "" {
		return 0
	}
	t := text.Truncate(s, maxW, "…", b.widthMode)
	return b.DrawText(x, y, maxW, t, fg, bg, attr)
}

// DrawANSI draws an ANSI SGR / OSC 8 styled string starting at (x, y) within maxW columns.
func (b *Buffer) DrawANSI(x, y, maxW int, s string, baseFG, baseBG color.RGBA) int {
	if maxW <= 0 || s == "" {
		return 0
	}
	spans := text.ParseANSI(s, baseFG, baseBG)
	used := 0
	for _, sp := range spans {
		if used >= maxW {
			break
		}
		used += b.DrawLinkedText(x+used, y, maxW-used, sp.Text, sp.FG, sp.BG, sp.Attr, sp.Link)
	}
	return used
}

var subCellBlocks = [8]rune{' ', '▏', '▎', '▍', '▌', '▋', '▊', '▉'}

// DrawMeter draws an optical sub-cell fractional horizontal bar using Unicode
// eighth-blocks (▏▎▍▌▋▊▉█) for smooth high-resolution telemetry displays.
func (b *Buffer) DrawMeter(x, y, w int, ratio float32, fillFG, trackFG, bg color.RGBA) {
	if w <= 0 {
		return
	}
	if ratio < 0 {
		ratio = 0
	} else if ratio > 1 {
		ratio = 1
	}
	eighths := int(ratio*float32(w*8) + 0.5)
	full := eighths / 8
	rem := eighths % 8
	for i := range w {
		switch {
		case i < full:
			b.SetCell(x+i, y, text.Glyph('█'), 1, false, fillFG, bg, 0, 0)
		case i == full && rem > 0:
			b.SetCell(x+i, y, text.Glyph(subCellBlocks[rem]), 1, false, fillFG, bg, 0, 0)
		default:
			b.SetCell(x+i, y, text.Glyph('░'), 1, false, trackFG, bg, 0, 0)
		}
	}
}

// ApplySelection tints the character cells between anchor and focus constrained
// strictly inside scope (preventing cross-pane selection leaks into sidebars).
func (b *Buffer) ApplySelection(scope Rect, anchor, focus Point, selBG color.RGBA) {
	a, f := normalizeSpan(clampPoint(anchor, scope), clampPoint(focus, scope))
	for y := a.Y; y <= f.Y; y++ {
		x0 := scope.X
		x1 := scope.Right() - 1
		if y == a.Y {
			x0 = a.X
		}
		if y == f.Y {
			x1 = f.X
		}
		if x1 >= x0 {
			b.TintBackground(Rect{X: x0, Y: y, W: x1 - x0 + 1, H: 1}, selBG)
		}
	}
}

// ExtractText reads plain UTF-8 text from anchor through focus inside scope,
// skipping wide-char continuation cells, trimming right padding spaces, and
// seamlessly rejoining rows marked soft-wrapped.
func (b *Buffer) ExtractText(scope Rect, anchor, focus Point) string {
	if scope.Empty() {
		return ""
	}
	a, f := normalizeSpan(clampPoint(anchor, scope), clampPoint(focus, scope))
	var out strings.Builder
	var rowBuf strings.Builder
	for y := a.Y; y <= f.Y; y++ {
		if y < 0 || y >= b.h {
			continue
		}
		x0 := scope.X
		x1 := scope.Right() - 1
		if y == a.Y {
			x0 = a.X
		}
		if y == f.Y {
			x1 = f.X
		}
		x0 = max(0, x0)
		x1 = min(b.w-1, x1)
		// If selection starts on the right half of a wide glyph, include its left half.
		if x0 > scope.X && b.widths[y*b.w+x0] == 0 {
			x0--
		}
		rowBuf.Reset()
		for x := x0; x <= x1; x++ {
			idx := y*b.w + x
			if b.widths[idx] == 0 {
				continue
			}
			rowBuf.WriteString(b.pool.String(b.glyphs[idx]))
		}
		line := strings.TrimRight(rowBuf.String(), " ")
		out.WriteString(line)
		if y < f.Y && !b.wrapped[y] {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// PlainLines dumps the entire buffer as plain UTF-8 lines (useful for tests & --dump).
func (b *Buffer) PlainLines() []string {
	lines := make([]string, b.h)
	var row strings.Builder
	for y := range b.h {
		row.Reset()
		off := y * b.w
		for x := range b.w {
			if b.widths[off+x] == 0 {
				continue
			}
			row.WriteString(b.pool.String(b.glyphs[off+x]))
		}
		lines[y] = row.String()
	}
	return lines
}

func clampPoint(p Point, r Rect) Point {
	if p.X < r.X {
		p.X = r.X
	} else if p.X >= r.Right() {
		p.X = r.Right() - 1
	}
	if p.Y < r.Y {
		p.Y = r.Y
	} else if p.Y >= r.Bottom() {
		p.Y = r.Bottom() - 1
	}
	return p
}

func normalizeSpan(a, b Point) (Point, Point) {
	if a.Y > b.Y || (a.Y == b.Y && a.X > b.X) {
		return b, a
	}
	return a, b
}
