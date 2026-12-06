package text

import (
	"strings"
	"unicode/utf8"
)

const glyphPoolFlag uint32 = 1 << 31

// Glyph packs either a single Unicode scalar value (bit 31 == 0) or a
// reference-counted GraphemePool slot ID (bit 31 == 1).
// Keeping framebuffers in []Glyph avoids Go GC pointer scanning across
// tens of thousands of terminal cells.
type Glyph uint32

const (
	// EmptyGlyph marks the right-hand continuation cell of a 2-column wide glyph.
	EmptyGlyph Glyph = 0
	// SpaceGlyph is the inline ASCII space glyph.
	SpaceGlyph Glyph = Glyph(' ')
)

// IsPooled reports whether g references a multi-codepoint entry in GraphemePool.
func (g Glyph) IsPooled() bool {
	return uint32(g)&glyphPoolFlag != 0
}

// Rune returns the inline rune when !IsPooled().
func (g Glyph) Rune() rune {
	return rune(g)
}

func (g Glyph) poolID() uint32 {
	return uint32(g) &^ glyphPoolFlag
}

type poolSlot struct {
	data string
	refs uint32
}

// GraphemePool stores unique multi-codepoint grapheme clusters (ZWJ emoji,
// VS16 sequences, combining marks) with reference counting and slot reuse.
// It is designed for single-threaded ownership by the frame loop.
type GraphemePool struct {
	slots []poolSlot
	index map[string]uint32
	free  []uint32
}

// NewGraphemePool allocates a GraphemePool with reserved slot 0.
func NewGraphemePool() *GraphemePool {
	return &GraphemePool{
		slots: make([]poolSlot, 1, 64),
		index: make(map[string]uint32, 64),
	}
}

// Intern returns an inline Glyph for single runes or a retained pooled Glyph
// for multi-codepoint grapheme clusters.
func (p *GraphemePool) Intern(cluster string) Glyph {
	if len(cluster) == 0 {
		return EmptyGlyph
	}
	if len(cluster) == 1 && cluster[0] < utf8.RuneSelf {
		return Glyph(cluster[0])
	}
	if r, size := utf8.DecodeRuneInString(cluster); size == len(cluster) {
		return Glyph(r)
	}
	if id, ok := p.index[cluster]; ok {
		p.slots[id].refs++
		return Glyph(glyphPoolFlag | id)
	}
	owned := strings.Clone(cluster)
	var id uint32
	if n := len(p.free); n > 0 {
		id = p.free[n-1]
		p.free = p.free[:n-1]
		p.slots[id] = poolSlot{data: owned, refs: 1}
	} else {
		id = uint32(len(p.slots))
		p.slots = append(p.slots, poolSlot{data: owned, refs: 1})
	}
	p.index[owned] = id
	return Glyph(glyphPoolFlag | id)
}

// Retain increments the reference count of a pooled glyph.
func (p *GraphemePool) Retain(g Glyph) {
	if !g.IsPooled() || p == nil {
		return
	}
	id := g.poolID()
	if int(id) < len(p.slots) && p.slots[id].refs > 0 {
		p.slots[id].refs++
	}
}

// Release decrements the reference count of a pooled glyph and reclaims its slot at zero.
func (p *GraphemePool) Release(g Glyph) {
	if !g.IsPooled() || p == nil {
		return
	}
	id := g.poolID()
	if int(id) >= len(p.slots) || p.slots[id].refs == 0 {
		return
	}
	p.slots[id].refs--
	if p.slots[id].refs == 0 {
		delete(p.index, p.slots[id].data)
		p.slots[id].data = ""
		p.free = append(p.free, id)
	}
}

// String decodes g into a Go string.
func (p *GraphemePool) String(g Glyph) string {
	if g == EmptyGlyph {
		return ""
	}
	if !g.IsPooled() {
		return string(rune(g))
	}
	if p == nil {
		return ""
	}
	id := g.poolID()
	if int(id) < len(p.slots) {
		return p.slots[id].data
	}
	return ""
}

// AppendUTF8 appends the UTF-8 encoding of g to dst with zero allocations.
func (p *GraphemePool) AppendUTF8(dst []byte, g Glyph) []byte {
	if g == EmptyGlyph {
		return dst
	}
	if !g.IsPooled() {
		return utf8.AppendRune(dst, rune(g))
	}
	if p == nil {
		return dst
	}
	id := g.poolID()
	if int(id) < len(p.slots) {
		return append(dst, p.slots[id].data...)
	}
	return dst
}

// LiveCount returns the number of currently referenced pooled grapheme clusters.
func (p *GraphemePool) LiveCount() int {
	if p == nil {
		return 0
	}
	return len(p.index)
}
