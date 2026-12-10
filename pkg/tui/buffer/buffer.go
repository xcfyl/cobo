package buffer

import (
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/hitgrid"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

// Point represents a 0-based terminal cell coordinate.
type Point struct {
	X, Y int
}

// Rect is a 0-based axis-aligned cell rectangle.
type Rect struct {
	X, Y, W, H int
}

// Empty reports whether r covers zero cells.
func (r Rect) Empty() bool { return r.W <= 0 || r.H <= 0 }

// Right returns the exclusive right edge X + W.
func (r Rect) Right() int { return r.X + r.W }

// Bottom returns the exclusive bottom edge Y + H.
func (r Rect) Bottom() int { return r.Y + r.H }

// Contains reports whether (x, y) lies inside r.
func (r Rect) Contains(x, y int) bool {
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

// Intersect returns the overlapping rectangle of r and other.
func (r Rect) Intersect(other Rect) Rect {
	x0 := max(r.X, other.X)
	y0 := max(r.Y, other.Y)
	x1 := min(r.X+r.W, other.X+other.W)
	y1 := min(r.Y+r.H, other.Y+other.H)
	if x1 <= x0 || y1 <= y0 {
		return Rect{}
	}
	return Rect{X: x0, Y: y0, W: x1 - x0, H: y1 - y0}
}

// Inset shrinks r by top, right, bottom, left cells (clamped to empty).
func (r Rect) Inset(top, right, bottom, left int) Rect {
	w := r.W - left - right
	h := r.H - top - bottom
	if w <= 0 || h <= 0 {
		return Rect{X: r.X + left, Y: r.Y + top}
	}
	return Rect{X: r.X + left, Y: r.Y + top, W: w, H: h}
}

// Attr is a bitmask of terminal SGR text attributes.
type Attr = text.StyleAttr

const (
	AttrBold          Attr = text.StyleBold
	AttrDim           Attr = text.StyleDim
	AttrItalic        Attr = text.StyleItalic
	AttrUnderline     Attr = text.StyleUnderline
	AttrStrike        Attr = text.StyleStrike
	AttrInverse       Attr = text.StyleInverse
	AttrBlink         Attr = text.StyleBlink
	AttrCurlUnderline Attr = text.StyleCurlUnderline
)

type linkSlot struct {
	url  string
	refs uint32
}

// LinkPool stores unique OSC 8 hyperlink URLs with reference counting and slot
// reuse, symmetric with text.GraphemePool. When shared between front and back
// framebuffers, uint32 link IDs compare equal iff their underlying URLs match.
type LinkPool struct {
	slots []linkSlot
	index map[string]uint32
	free  []uint32
}

// NewLinkPool constructs a LinkPool with reserved slot 0 (no hyperlink).
func NewLinkPool() *LinkPool {
	return &LinkPool{
		slots: make([]linkSlot, 1, 16),
		index: make(map[string]uint32, 16),
	}
}

// Intern returns a retained numeric ID for url (0 for empty string).
// Callers transferring ownership into Buffer via SetCell should Release their
// temporary reference once drawing completes.
func (lp *LinkPool) Intern(url string) uint32 {
	if lp == nil || url == "" {
		return 0
	}
	if id, ok := lp.index[url]; ok {
		lp.slots[id].refs++
		return id
	}
	owned := strings.Clone(url)
	var id uint32
	if n := len(lp.free); n > 0 {
		id = lp.free[n-1]
		lp.free = lp.free[:n-1]
		lp.slots[id] = linkSlot{url: owned, refs: 1}
	} else {
		id = uint32(len(lp.slots))
		lp.slots = append(lp.slots, linkSlot{url: owned, refs: 1})
	}
	lp.index[owned] = id
	return id
}

// Retain increments the reference count of a pooled hyperlink ID.
func (lp *LinkPool) Retain(id uint32) {
	if lp == nil || id == 0 || int(id) >= len(lp.slots) || lp.slots[id].refs == 0 {
		return
	}
	lp.slots[id].refs++
}

// Release decrements the reference count of id and reclaims its slot at zero.
func (lp *LinkPool) Release(id uint32) {
	if lp == nil || id == 0 || int(id) >= len(lp.slots) || lp.slots[id].refs == 0 {
		return
	}
	lp.slots[id].refs--
	if lp.slots[id].refs == 0 {
		delete(lp.index, lp.slots[id].url)
		lp.slots[id].url = ""
		lp.free = append(lp.free, id)
	}
}

// URL returns the active hyperlink string associated with id.
func (lp *LinkPool) URL(id uint32) string {
	if lp == nil || id == 0 || int(id) >= len(lp.slots) || lp.slots[id].refs == 0 {
		return ""
	}
	return lp.slots[id].url
}

// ActiveCount reports the number of live unique URLs currently retained in lp.
func (lp *LinkPool) ActiveCount() int {
	if lp == nil {
		return 0
	}
	return len(lp.index)
}

// Reset drops all entries unconditionally. Only call when no live Buffer holds
// references into lp.
func (lp *LinkPool) Reset() {
	if lp == nil {
		return
	}
	lp.slots = lp.slots[:1]
	clear(lp.index)
	lp.free = lp.free[:0]
}

// Buffer is a Struct-of-Arrays (SoA) 2D terminal framebuffer with:
//   - zero-GC packed text.Glyph IDs (backed by a shared GraphemePool)
//   - hierarchical ScissorStack clipping
//   - compounding OpacityStack and straight-alpha RGBA compositing
//   - automatic wide-character (CJK/Emoji) orphan cleanup
//   - per-row soft-wrap tracking for logical-line selection copy
//   - integrated HitGrid registration
type Buffer struct {
	w, h      int
	glyphs    []text.Glyph
	widths    []uint8 // 0 = continuation of wide cell, 1 = narrow, 2 = wide lead
	uncertain []bool  // true when terminal cursor advance may disagree (VS16/ZWJ)
	fg         []color.RGBA
	bg         []color.RGBA
	attrs      []Attr
	links      []uint32
	ulColor    []color.RGBA // lazily allocated when SetUnderlineColor is used
	hasLinks   bool
	hasULColor bool
	wrapped    []bool
	damage     Damage

	pool      *text.GraphemePool
	linkPool  *LinkPool
	widthMode text.WidthMode
	hit       *hitgrid.Grid

	scissors  []Rect
	opacities []float32
}

// New creates a Buffer backed by pool (allocating one if nil) and a fresh LinkPool.
func New(w, h int, pool *text.GraphemePool) *Buffer {
	return NewWithPools(w, h, pool, nil)
}

// NewWithPools creates a Buffer sharing pool and linkPool (allocating either if nil).
func NewWithPools(w, h int, pool *text.GraphemePool, linkPool *LinkPool) *Buffer {
	if pool == nil {
		pool = text.NewGraphemePool()
	}
	if linkPool == nil {
		linkPool = NewLinkPool()
	}
	b := &Buffer{
		pool:      pool,
		linkPool:  linkPool,
		widthMode: text.WidthUnicode2027,
		scissors:  make([]Rect, 0, 8),
		opacities: make([]float32, 0, 8),
	}
	b.Resize(w, h)
	return b
}

// Width returns the buffer width in terminal columns.
func (b *Buffer) Width() int { return b.w }

// Height returns the buffer height in terminal rows.
func (b *Buffer) Height() int { return b.h }

// Bounds returns the full buffer rectangle.
func (b *Buffer) Bounds() Rect { return Rect{W: b.w, H: b.h} }

// Pool returns the buffer's shared GraphemePool.
func (b *Buffer) Pool() *text.GraphemePool { return b.pool }

// Links returns the buffer's OSC 8 hyperlink pool.
func (b *Buffer) Links() *LinkPool { return b.linkPool }

// SetWidthMode sets how emoji/VS16 grapheme clusters are measured.
func (b *Buffer) SetWidthMode(mode text.WidthMode) { b.widthMode = mode }

// WidthMode returns the active width measurement mode.
func (b *Buffer) WidthMode() text.WidthMode { return b.widthMode }

// AttachHitGrid binds a HitGrid so RegisterHit writes clipped node IDs.
func (b *Buffer) AttachHitGrid(g *hitgrid.Grid) { b.hit = g }

// HitGrid returns the attached HitGrid (may be nil).
func (b *Buffer) HitGrid() *hitgrid.Grid { return b.hit }

// RegisterHit fills the attached HitGrid inside r clipped to the current scissor.
func (b *Buffer) RegisterHit(r Rect, id uint32) {
	if b.hit == nil || id == 0 {
		return
	}
	clipped := r.Intersect(b.Clip())
	if clipped.Empty() {
		return
	}
	b.hit.Fill(clipped.X, clipped.Y, clipped.W, clipped.H, id)
}

// SoA slice accessors for the high-speed DiffRenderer.
func (b *Buffer) Glyphs() []text.Glyph { return b.glyphs }
func (b *Buffer) Widths() []uint8      { return b.widths }
func (b *Buffer) Uncertain() []bool    { return b.uncertain }
func (b *Buffer) FGs() []color.RGBA    { return b.fg }
func (b *Buffer) BGs() []color.RGBA    { return b.bg }
func (b *Buffer) Attrs() []Attr        { return b.attrs }
func (b *Buffer) LinkIDs() []uint32    { return b.links }

// HasLinks reports whether any cell in b may currently hold a non-zero hyperlink ID.
func (b *Buffer) HasLinks() bool { return b.hasLinks }

// SetHasLinks updates the fast-path hyperlink hint (used by DiffRenderer during front sync).
func (b *Buffer) SetHasLinks(v bool) { b.hasLinks = v }

// Damage returns the per-row dirty tracker updated automatically by Buffer mutations.
func (b *Buffer) Damage() *Damage { return &b.damage }

// ClearDamage resets all dirty flags after a frame has been flushed/synced.
func (b *Buffer) ClearDamage() { b.damage.Clear() }

// MarkAllDirty forces the next diff pass to inspect every row.
func (b *Buffer) MarkAllDirty() { b.damage.MarkAll() }

// MarkDirtyRect marks r dirty explicitly (e.g. after direct slice writes).
func (b *Buffer) MarkDirtyRect(r Rect) { b.damage.MarkRect(r) }

// UnderlineColors returns the optional per-cell underline color slice, or nil when
// no cell in b has a custom underline color.
func (b *Buffer) UnderlineColors() []color.RGBA {
	if !b.hasULColor {
		return nil
	}
	return b.ulColor
}

// SyncUnderlineColors mirrors src's underline color plane into b without allocating
// when neither buffer uses custom underline colors.
func (b *Buffer) SyncUnderlineColors(src *Buffer) {
	if !src.hasULColor {
		if b.hasULColor {
			clear(b.ulColor)
			b.hasULColor = false
		}
		return
	}
	b.ensureULColor()
	copy(b.ulColor, src.ulColor)
	b.hasULColor = true
}

func (b *Buffer) ensureULColor() {
	n := b.w * b.h
	if cap(b.ulColor) < n {
		b.ulColor = make([]color.RGBA, n)
	} else if len(b.ulColor) != n {
		b.ulColor = b.ulColor[:n]
		clear(b.ulColor)
	}
}

// SetRowWrapped records whether row y ended due to an automatic soft wrap.
func (b *Buffer) SetRowWrapped(y int, wrapped bool) {
	if y >= 0 && y < b.h {
		b.wrapped[y] = wrapped
	}
}

// RowWrapped reports whether row y ended in a soft wrap.
func (b *Buffer) RowWrapped(y int) bool {
	return y >= 0 && y < b.h && b.wrapped[y]
}

// ExtractSelection returns the UTF-8 text between cell points a and b (inclusive,
// normalized top-to-bottom / left-to-right), joining consecutive soft-wrapped rows
// (`RowWrapped(y) == true`) into unbroken logical lines and trimming trailing padding
// spaces on hard-terminated rows.
func (b *Buffer) ExtractSelection(a, c Point) string {
	if b.w <= 0 || b.h <= 0 {
		return ""
	}
	clamp := func(p Point) Point {
		return Point{
			X: max(0, min(b.w-1, p.X)),
			Y: max(0, min(b.h-1, p.Y)),
		}
	}
	p0, p1 := clamp(a), clamp(c)
	if p0.Y > p1.Y || (p0.Y == p1.Y && p0.X > p1.X) {
		p0, p1 = p1, p0
	}
	var out strings.Builder
	for y := p0.Y; y <= p1.Y; y++ {
		x0 := 0
		if y == p0.Y {
			x0 = p0.X
		}
		x1 := b.w - 1
		if y == p1.Y {
			x1 = p1.X
		}
		off := y * b.w
		// Expand across leading continuation cell of a wide character.
		if x0 > 0 && b.widths[off+x0] == 0 {
			x0--
		}
		var line strings.Builder
		for x := x0; x <= x1; x++ {
			idx := off + x
			if b.widths[idx] == 0 {
				continue
			}
			line.WriteString(b.pool.String(b.glyphs[idx]))
		}
		rowStr := line.String()
		if y < p1.Y && b.wrapped[y] {
			out.WriteString(rowStr)
		} else {
			out.WriteString(strings.TrimRight(rowStr, " "))
			if y < p1.Y {
				out.WriteByte('\n')
			}
		}
	}
	return out.String()
}

// Resize reallocates slices when needed, releases pooled glyphs, and clears the buffer.
func (b *Buffer) Resize(w, h int) {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	b.releaseAllGlyphs()
	b.releaseAllLinks()
	b.w, b.h = w, h
	n := w * h
	if cap(b.glyphs) < n {
		b.glyphs = make([]text.Glyph, n)
		b.widths = make([]uint8, n)
		b.uncertain = make([]bool, n)
		b.fg = make([]color.RGBA, n)
		b.bg = make([]color.RGBA, n)
		b.attrs = make([]Attr, n)
		b.links = make([]uint32, n)
		b.ulColor = nil
	} else {
		b.glyphs = b.glyphs[:n]
		b.widths = b.widths[:n]
		b.uncertain = b.uncertain[:n]
		b.fg = b.fg[:n]
		b.bg = b.bg[:n]
		b.attrs = b.attrs[:n]
		b.links = b.links[:n]
		if b.hasULColor && cap(b.ulColor) >= n {
			b.ulColor = b.ulColor[:n]
			clear(b.ulColor)
		} else if cap(b.ulColor) < n {
			b.ulColor = nil
		}
	}
	b.hasULColor = false
	if cap(b.wrapped) < h {
		b.wrapped = make([]bool, h)
	} else {
		b.wrapped = b.wrapped[:h]
	}
	b.scissors = b.scissors[:0]
	b.opacities = b.opacities[:0]
	for i := range n {
		b.glyphs[i] = text.SpaceGlyph
		b.widths[i] = 1
		b.uncertain[i] = false
		b.fg[i] = color.None
		b.bg[i] = color.None
		b.attrs[i] = 0
		b.links[i] = 0
	}
	clear(b.wrapped)
	b.damage.Resize(w, h)
	if b.hit != nil {
		b.hit.Resize(w, h)
	}
}

// Clear fills every cell with a space glyph, default fg, and the provided background.
// It resets scissor/opacity stacks, soft-wrap flags, pooled references held by this
// buffer (without resetting shared pools), and attached HitGrid.
func (b *Buffer) Clear(bg color.RGBA) {
	b.releaseAllGlyphs()
	b.releaseAllLinks()
	b.scissors = b.scissors[:0]
	b.opacities = b.opacities[:0]
	n := b.w * b.h
	if n > 0 {
		glyphs := b.glyphs[:n]
		widths := b.widths[:n]
		fg := b.fg[:n]
		bgSlice := b.bg[:n]
		for i := range n {
			glyphs[i] = text.SpaceGlyph
			widths[i] = 1
			fg[i] = color.None
			bgSlice[i] = bg
		}
		clear(b.uncertain[:n])
		clear(b.attrs[:n])
	}
	if b.hasULColor {
		clear(b.ulColor)
		b.hasULColor = false
	}
	clear(b.wrapped)
	b.damage.MarkAll()
	if b.hit != nil {
		b.hit.Clear()
	}
}

// ClearRect resets only cells inside r (clipped to bounds) to space on bg,
// clearing hit-test IDs and marking r dirty for partial-damage double buffering.
func (b *Buffer) ClearRect(r Rect, bg color.RGBA) {
	cl := r.Intersect(b.Bounds())
	if cl.Empty() {
		return
	}
	if cl.X == 0 && cl.Y == 0 && cl.W == b.w && cl.H == b.h {
		b.Clear(bg)
		return
	}
	// Fast path for full-width dirty bands (the 99% case in retained PaintDamaged):
	// no wide-glyph orphans can straddle buffer edges, so contiguous slice loops
	// and built-in clear() avoid per-cell method calls and branch checks.
	if cl.X == 0 && cl.W == b.w {
		start := cl.Y * b.w
		end := cl.Bottom() * b.w
		glyphs := b.glyphs[start:end]
		widths := b.widths[start:end]
		fg := b.fg[start:end]
		bgSlice := b.bg[start:end]
		if b.pool != nil {
			for i, g := range glyphs {
				if g.IsPooled() {
					b.pool.Release(g)
				}
				glyphs[i] = text.SpaceGlyph
			}
		} else {
			for i := range glyphs {
				glyphs[i] = text.SpaceGlyph
			}
		}
		for i := range widths {
			widths[i] = 1
			fg[i] = color.None
			bgSlice[i] = bg
		}
		clear(b.uncertain[start:end])
		clear(b.attrs[start:end])
		if b.hasLinks {
			links := b.links[start:end]
			for i, id := range links {
				if id != 0 {
					b.linkPool.Release(id)
					links[i] = 0
				}
			}
		}
		if b.hasULColor {
			clear(b.ulColor[start:end])
		}
		clear(b.wrapped[cl.Y:cl.Bottom()])
		b.damage.MarkRect(cl)
		if b.hit != nil {
			b.hit.ClearRect(cl.X, cl.Y, cl.W, cl.H)
		}
		return
	}
	for y := cl.Y; y < cl.Bottom(); y++ {
		// Wide characters can only straddle the left or right boundary of cl.
		b.clearOrphan(cl.X, y)
		if cl.W > 1 {
			b.clearOrphan(cl.Right()-1, y)
		}
		off := y * b.w
		rowStart := off + cl.X
		rowEnd := off + cl.Right()
		glyphs := b.glyphs[rowStart:rowEnd]
		widths := b.widths[rowStart:rowEnd]
		fg := b.fg[rowStart:rowEnd]
		bgSlice := b.bg[rowStart:rowEnd]
		if b.pool != nil {
			for i, g := range glyphs {
				if g.IsPooled() {
					b.pool.Release(g)
				}
				glyphs[i] = text.SpaceGlyph
			}
		} else {
			for i := range glyphs {
				glyphs[i] = text.SpaceGlyph
			}
		}
		for i := range widths {
			widths[i] = 1
			fg[i] = color.None
			bgSlice[i] = bg
		}
		clear(b.uncertain[rowStart:rowEnd])
		clear(b.attrs[rowStart:rowEnd])
		if b.hasLinks {
			links := b.links[rowStart:rowEnd]
			for i, id := range links {
				if id != 0 {
					b.linkPool.Release(id)
					links[i] = 0
				}
			}
		}
		if b.hasULColor {
			clear(b.ulColor[rowStart:rowEnd])
		}
	}
	b.damage.MarkRect(cl)
	if b.hit != nil {
		b.hit.ClearRect(cl.X, cl.Y, cl.W, cl.H)
	}
}

// Release releases all pooled grapheme and hyperlink references held by this buffer.
func (b *Buffer) Release() {
	b.releaseAllGlyphs()
	b.releaseAllLinks()
}

func (b *Buffer) releaseAllLinks() {
	if !b.hasLinks || b.linkPool == nil {
		b.hasLinks = false
		return
	}
	for i, id := range b.links {
		if id != 0 {
			b.linkPool.Release(id)
			b.links[i] = 0
		}
	}
	b.hasLinks = false
}

func (b *Buffer) releaseAllGlyphs() {
	if b.pool == nil {
		return
	}
	for i, g := range b.glyphs {
		if g.IsPooled() {
			b.pool.Release(g)
			b.glyphs[i] = text.SpaceGlyph
		}
	}
}

// CopyFrom clones src into b, properly retaining/releasing pooled glyphs and links.
func (b *Buffer) CopyFrom(src *Buffer) {
	if b == src {
		return
	}
	if b.w != src.w || b.h != src.h {
		b.Resize(src.w, src.h)
	} else {
		b.releaseAllGlyphs()
		b.releaseAllLinks()
	}
	if b.pool == src.pool {
		copy(b.glyphs, src.glyphs)
		if b.pool != nil {
			for _, g := range b.glyphs {
				if g.IsPooled() {
					b.pool.Retain(g)
				}
			}
		}
	} else {
		for i, g := range src.glyphs {
			if g.IsPooled() {
				b.glyphs[i] = b.pool.Intern(src.pool.String(g))
			} else {
				b.glyphs[i] = g
			}
		}
	}
	copy(b.widths, src.widths)
	copy(b.uncertain, src.uncertain)
	copy(b.fg, src.fg)
	copy(b.bg, src.bg)
	copy(b.attrs, src.attrs)
	if src.hasLinks {
		if b.linkPool == src.linkPool {
			copy(b.links, src.links)
			anyLink := false
			for _, id := range b.links {
				if id != 0 {
					b.linkPool.Retain(id)
					anyLink = true
				}
			}
			b.hasLinks = anyLink
		} else {
			anyLink := false
			for i, id := range src.links {
				if id != 0 {
					nid := b.linkPool.Intern(src.linkPool.URL(id))
					b.links[i] = nid
					if nid != 0 {
						anyLink = true
					}
				} else {
					b.links[i] = 0
				}
			}
			b.hasLinks = anyLink
		}
	} else {
		clear(b.links)
		b.hasLinks = false
	}
	b.SyncUnderlineColors(src)
	copy(b.wrapped, src.wrapped)
	b.damage.MarkAll()
}

// ShiftRows shifts the inclusive row band [top, bot] vertically by delta rows
// (delta > 0 scrolls content UP and exposes blank rows at the bottom; delta < 0
// scrolls content DOWN and exposes blank rows at the top). Newly exposed rows
// are filled with plain SpaceGlyph on color.None background, matching the exact
// terminal state after `\x1b[0m` + VT102 DECSTBM + DL/IL. Pooled glyphs and
// hyperlinks on discarded rows are properly released with zero heap allocations.
func (b *Buffer) ShiftRows(top, bot, delta int) {
	if delta == 0 || top < 0 || bot >= b.h || top > bot {
		return
	}
	regionH := bot - top + 1
	bw := b.w
	releaseSpan := func(lo, hi int) {
		if b.pool != nil {
			for i := lo; i < hi; i++ {
				if b.glyphs[i].IsPooled() {
					b.pool.Release(b.glyphs[i])
					b.glyphs[i] = text.SpaceGlyph
				}
			}
		}
		if b.hasLinks && b.linkPool != nil {
			for i := lo; i < hi; i++ {
				if id := b.links[i]; id != 0 {
					b.linkPool.Release(id)
					b.links[i] = 0
				}
			}
		}
	}
	blankSpan := func(lo, hi, rowStart, rowEnd int) {
		glyphs := b.glyphs[lo:hi]
		widths := b.widths[lo:hi]
		fg := b.fg[lo:hi]
		bg := b.bg[lo:hi]
		for i := range glyphs {
			glyphs[i] = text.SpaceGlyph
			widths[i] = 1
			fg[i] = color.None
			bg[i] = color.None
		}
		clear(b.uncertain[lo:hi])
		clear(b.attrs[lo:hi])
		if b.hasLinks {
			clear(b.links[lo:hi])
		}
		if b.hasULColor {
			clear(b.ulColor[lo:hi])
		}
		clear(b.wrapped[rowStart:rowEnd])
	}

	if delta >= regionH || -delta >= regionH {
		lo, hi := top*bw, (bot+1)*bw
		releaseSpan(lo, hi)
		blankSpan(lo, hi, top, bot+1)
		return
	}

	if delta > 0 {
		// Scroll UP: discard [top .. top+delta-1], shift [top+delta .. bot] -> [top .. bot-delta].
		releaseSpan(top*bw, (top+delta)*bw)
		srcLo, srcHi := (top+delta)*bw, (bot+1)*bw
		dstLo, dstHi := top*bw, (bot-delta+1)*bw
		copy(b.glyphs[dstLo:dstHi], b.glyphs[srcLo:srcHi])
		copy(b.widths[dstLo:dstHi], b.widths[srcLo:srcHi])
		copy(b.uncertain[dstLo:dstHi], b.uncertain[srcLo:srcHi])
		copy(b.fg[dstLo:dstHi], b.fg[srcLo:srcHi])
		copy(b.bg[dstLo:dstHi], b.bg[srcLo:srcHi])
		copy(b.attrs[dstLo:dstHi], b.attrs[srcLo:srcHi])
		if b.hasLinks {
			copy(b.links[dstLo:dstHi], b.links[srcLo:srcHi])
		}
		if b.hasULColor {
			copy(b.ulColor[dstLo:dstHi], b.ulColor[srcLo:srcHi])
		}
		copy(b.wrapped[top:bot-delta+1], b.wrapped[top+delta:bot+1])
		blankSpan(dstHi, srcHi, bot-delta+1, bot+1)
		return
	}

	// Scroll DOWN by k: discard [bot-k+1 .. bot], shift [top .. bot-k] -> [top+k .. bot].
	k := -delta
	releaseSpan((bot-k+1)*bw, (bot+1)*bw)
	srcLo, srcHi := top*bw, (bot-k+1)*bw
	dstLo, dstHi := (top+k)*bw, (bot+1)*bw
	copy(b.glyphs[dstLo:dstHi], b.glyphs[srcLo:srcHi])
	copy(b.widths[dstLo:dstHi], b.widths[srcLo:srcHi])
	copy(b.uncertain[dstLo:dstHi], b.uncertain[srcLo:srcHi])
	copy(b.fg[dstLo:dstHi], b.fg[srcLo:srcHi])
	copy(b.bg[dstLo:dstHi], b.bg[srcLo:srcHi])
	copy(b.attrs[dstLo:dstHi], b.attrs[srcLo:srcHi])
	if b.hasLinks {
		copy(b.links[dstLo:dstHi], b.links[srcLo:srcHi])
	}
	if b.hasULColor {
		copy(b.ulColor[dstLo:dstHi], b.ulColor[srcLo:srcHi])
	}
	copy(b.wrapped[top+k:bot+1], b.wrapped[top:bot-k+1])
	blankSpan(srcLo, dstLo, top, top+k)
}

// PushScissor intersects r with the active clipping rectangle and pushes it.
func (b *Buffer) PushScissor(r Rect) {
	b.scissors = append(b.scissors, r.Intersect(b.Clip()))
}

// PopScissor pops the top clipping rectangle.
func (b *Buffer) PopScissor() {
	if len(b.scissors) > 0 {
		b.scissors = b.scissors[:len(b.scissors)-1]
	}
}

// Clip returns the current effective clipping rectangle.
func (b *Buffer) Clip() Rect {
	if len(b.scissors) == 0 {
		return b.Bounds()
	}
	return b.scissors[len(b.scissors)-1]
}

// PushOpacity compounds alpha (clamped to [0, 1]) onto the opacity stack.
func (b *Buffer) PushOpacity(alpha float32) {
	if alpha < 0 {
		alpha = 0
	} else if alpha > 1 {
		alpha = 1
	}
	b.opacities = append(b.opacities, b.Opacity()*alpha)
}

// PopOpacity pops the top opacity level.
func (b *Buffer) PopOpacity() {
	if len(b.opacities) > 0 {
		b.opacities = b.opacities[:len(b.opacities)-1]
	}
}

// Opacity returns the effective compounded opacity in [0, 1].
func (b *Buffer) Opacity() float32 {
	if len(b.opacities) == 0 {
		return 1
	}
	return b.opacities[len(b.opacities)-1]
}

// CellSnapshot returns a decoded snapshot of cell (x, y) for inspection and testing.
type CellSnapshot struct {
	Text      string
	Width     uint8
	Uncertain bool
	FG        color.RGBA
	BG        color.RGBA
	ULColor   color.RGBA
	Attr      Attr
	Link      string
}

// CellAt reads a single cell snapshot at (x, y).
func (b *Buffer) CellAt(x, y int) CellSnapshot {
	if x < 0 || y < 0 || x >= b.w || y >= b.h {
		return CellSnapshot{}
	}
	idx := y*b.w + x
	var ul color.RGBA
	if b.hasULColor {
		ul = b.ulColor[idx]
	}
	return CellSnapshot{
		Text:      b.pool.String(b.glyphs[idx]),
		Width:     b.widths[idx],
		Uncertain: b.uncertain[idx],
		FG:        b.fg[idx],
		BG:        b.bg[idx],
		ULColor:   ul,
		Attr:      b.attrs[idx],
		Link:      b.linkPool.URL(b.links[idx]),
	}
}

func (b *Buffer) replaceGlyph(idx int, g text.Glyph) {
	old := b.glyphs[idx]
	if old == g {
		return
	}
	if old.IsPooled() {
		b.pool.Release(old)
	}
	if g.IsPooled() {
		b.pool.Retain(g)
	}
	b.glyphs[idx] = g
}

func (b *Buffer) replaceLink(idx int, id uint32) {
	old := b.links[idx]
	if old == id {
		return
	}
	if old != 0 {
		b.linkPool.Release(old)
	}
	if id != 0 {
		b.linkPool.Retain(id)
		b.hasLinks = true
	}
	b.links[idx] = id
}

// clearOrphan fixes the surviving half of a 2-column wide character whenever one
// of its cells is about to be overwritten or clipped.
func (b *Buffer) clearOrphan(x, y int) {
	idx := y*b.w + x
	switch b.widths[idx] {
	case 0: // overwriting the right half -> erase left half
		if x > 0 && b.widths[idx-1] == 2 {
			b.replaceGlyph(idx-1, text.SpaceGlyph)
			b.replaceLink(idx-1, 0)
			if b.hasULColor {
				b.ulColor[idx-1] = color.None
			}
			b.widths[idx-1] = 1
			b.uncertain[idx-1] = false
			b.damage.MarkSpan(y, x-1, x)
		}
	case 2: // overwriting the left half -> erase right half
		if x+1 < b.w && b.widths[idx+1] == 0 {
			b.replaceGlyph(idx+1, text.SpaceGlyph)
			b.replaceLink(idx+1, 0)
			if b.hasULColor {
				b.ulColor[idx+1] = color.None
			}
			b.widths[idx+1] = 1
			b.uncertain[idx+1] = false
			b.damage.MarkSpan(y, x+1, x+2)
		}
	}
}

// SetCell writes a glyph directly (honoring scissor clipping, opacity blending,
// and wide-character orphan cleanup). Passing fg/bg with alpha < 255 blends over
// the existing cell background using Porter-Duff source-over.
func (b *Buffer) SetCell(x, y int, g text.Glyph, width uint8, uncertain bool, fg, bg color.RGBA, attr Attr, linkID uint32) {
	clip := b.Clip()
	if !clip.Contains(x, y) {
		return
	}
	op := b.Opacity()
	if op <= 0 {
		return
	}
	if width == 0 {
		return
	}
	if width == 2 && !clip.Contains(x+1, y) {
		// Wide glyph cannot fit inside the clipping boundary; fill with space
		// so no broken half-glyph ever spills across a pane or modal border.
		g = text.SpaceGlyph
		width = 1
		uncertain = false
	}

	idx := y*b.w + x
	b.clearOrphan(x, y)
	if width == 2 {
		b.clearOrphan(x+1, y)
	}

	effBG := b.bg[idx]
	if !bg.IsNone() {
		effBG = bg.ScaleAlpha(op).Over(effBG)
	}
	effFG := fg
	if !fg.IsNone() {
		scaled := fg.ScaleAlpha(op)
		if !effBG.IsNone() && scaled.A < 255 {
			effFG = scaled.Over(effBG)
		} else {
			effFG = scaled
		}
	}

	b.replaceGlyph(idx, g)
	b.widths[idx] = width
	b.uncertain[idx] = uncertain
	b.fg[idx] = effFG
	b.bg[idx] = effBG
	b.attrs[idx] = attr
	b.replaceLink(idx, linkID)
	if b.hasULColor {
		b.ulColor[idx] = color.None
	}

	if width == 2 {
		next := idx + 1
		b.replaceGlyph(next, text.EmptyGlyph)
		b.widths[next] = 0
		b.uncertain[next] = false
		b.fg[next] = effFG
		b.bg[next] = effBG
		b.attrs[next] = attr
		b.replaceLink(next, linkID)
		if b.hasULColor {
			b.ulColor[next] = color.None
		}
	}
	b.damage.MarkSpan(y, x, x+int(width))
}

// SetUnderlineColor assigns an optional SGR 58 underline color to cell (x, y),
// lazily allocating the underline color plane on first use. Passing color.None
// reverts the cell to its foreground underline color without allocating.
func (b *Buffer) SetUnderlineColor(x, y int, c color.RGBA) {
	clip := b.Clip()
	if !clip.Contains(x, y) {
		return
	}
	op := b.Opacity()
	if op <= 0 {
		return
	}
	if c.IsNone() && !b.hasULColor {
		return
	}
	idx := y*b.w + x
	eff := c
	if !c.IsNone() {
		scaled := c.ScaleAlpha(op)
		if !b.bg[idx].IsNone() && scaled.A < 255 {
			eff = scaled.Over(b.bg[idx])
		} else {
			eff = scaled
		}
		b.ensureULColor()
		b.hasULColor = true
	}
	b.ulColor[idx] = eff
	spanEnd := x + 1
	if b.widths[idx] == 2 && x+1 < b.w {
		b.ulColor[idx+1] = eff
		spanEnd = x + 2
	}
	b.damage.MarkSpan(y, x, spanEnd)
}

// SetRune writes a single rune cell with width computed from the active WidthMode.
func (b *Buffer) SetRune(x, y int, r rune, fg, bg color.RGBA, attr Attr) {
	if r >= 0x20 && r < 0x7f {
		b.SetCell(x, y, text.Glyph(r), 1, false, fg, bg, attr, 0)
		return
	}
	s := string(r)
	info := text.MeasureGrapheme(s, b.widthMode)
	if info.Width == 0 {
		return
	}
	b.SetCell(x, y, text.Glyph(r), uint8(info.Width), info.Uncertain, fg, bg, attr, 0)
}
