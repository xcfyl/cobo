package buffer

import "math/bits"

// Damage tracks dirty framebuffer rows using a compact 64-bit word bitset plus
// per-row [minX, maxX) horizontal spans. It enables O(dirty_rows) diffing and
// zero-copy 2-frame double-buffer damage unions (curDamage | prevDamage).
type Damage struct {
	w, h  int
	all   bool
	words []uint64
	minX  []int
	maxX  []int
}

// Resize configures d for a (w, h) framebuffer and marks all cells dirty.
func (d *Damage) Resize(w, h int) {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	d.w, d.h = w, h
	nw := (h + 63) / 64
	if cap(d.words) < nw {
		d.words = make([]uint64, nw)
	} else {
		d.words = d.words[:nw]
		clear(d.words)
	}
	if cap(d.minX) < h {
		d.minX = make([]int, h)
		d.maxX = make([]int, h)
	} else {
		d.minX = d.minX[:h]
		d.maxX = d.maxX[:h]
	}
	d.all = w > 0 && h > 0
}

// Clear resets all dirty flags in O(h/64) time without touching per-row span slices.
func (d *Damage) Clear() {
	d.all = false
	clear(d.words)
}

// MarkAll marks the entire framebuffer dirty.
func (d *Damage) MarkAll() {
	if d.w > 0 && d.h > 0 {
		d.all = true
	}
}

// MarkSpan marks cells [x0, x1) on row y dirty.
func (d *Damage) MarkSpan(y, x0, x1 int) {
	if d.all || y < 0 || y >= d.h {
		return
	}
	if x0 < 0 {
		x0 = 0
	}
	if x1 > d.w {
		x1 = d.w
	}
	if x0 >= x1 {
		return
	}
	wi := y >> 6
	bit := uint64(1) << (uint(y) & 63)
	if d.words[wi]&bit == 0 {
		d.words[wi] |= bit
		d.minX[y] = x0
		d.maxX[y] = x1
		return
	}
	if x0 < d.minX[y] {
		d.minX[y] = x0
	}
	if x1 > d.maxX[y] {
		d.maxX[y] = x1
	}
}

// MarkRect marks every cell inside r (clamped to bounds) dirty.
func (d *Damage) MarkRect(r Rect) {
	if d.all || d.w <= 0 || d.h <= 0 {
		return
	}
	cl := r.Intersect(Rect{W: d.w, H: d.h})
	if cl.Empty() {
		return
	}
	if cl.X == 0 && cl.Y == 0 && cl.W == d.w && cl.H == d.h {
		d.all = true
		return
	}
	x0, x1 := cl.X, cl.Right()
	for y := cl.Y; y < cl.Bottom(); y++ {
		d.MarkSpan(y, x0, x1)
	}
}

// CopyFrom copies other's dimensions and dirty state into d without allocating when sized alike.
func (d *Damage) CopyFrom(other *Damage) {
	if other == nil {
		d.Clear()
		return
	}
	if d.w != other.w || d.h != other.h {
		d.Resize(other.w, other.h)
	}
	d.all = other.all
	if other.all {
		clear(d.words)
		return
	}
	copy(d.words, other.words)
	for y := other.NextDirtyRow(0); y >= 0; y = other.NextDirtyRow(y + 1) {
		d.minX[y] = other.minX[y]
		d.maxX[y] = other.maxX[y]
	}
}

// Union merges other's dirty spans into d (used for 2-frame double-buffer repainting).
func (d *Damage) Union(other *Damage) {
	if other == nil || other.Empty() || d.all {
		return
	}
	if d.w != other.w || d.h != other.h || other.all {
		d.MarkAll()
		return
	}
	for y := other.NextDirtyRow(0); y >= 0; y = other.NextDirtyRow(y + 1) {
		d.MarkSpan(y, other.minX[y], other.maxX[y])
	}
}

// All reports whether the entire framebuffer is marked dirty.
func (d *Damage) All() bool { return d.all }

// Empty reports whether zero cells are marked dirty.
func (d *Damage) Empty() bool {
	if d.all {
		return false
	}
	for _, w := range d.words {
		if w != 0 {
			return false
		}
	}
	return true
}

// RowDirty reports whether row y has any dirty cells.
func (d *Damage) RowDirty(y int) bool {
	if y < 0 || y >= d.h {
		return false
	}
	if d.all {
		return true
	}
	return d.words[y>>6]&(uint64(1)<<(uint(y)&63)) != 0
}

// RowSpan returns the dirty column interval [x0, x1) on row y.
func (d *Damage) RowSpan(y int) (x0, x1 int, ok bool) {
	if y < 0 || y >= d.h {
		return 0, 0, false
	}
	if d.all {
		return 0, d.w, true
	}
	if d.words[y>>6]&(uint64(1)<<(uint(y)&63)) == 0 {
		return 0, 0, false
	}
	return d.minX[y], d.maxX[y], true
}

// DirtyRowCount returns how many rows contain at least one dirty cell.
func (d *Damage) DirtyRowCount() int {
	if d.all {
		return d.h
	}
	n := 0
	for _, w := range d.words {
		n += bits.OnesCount64(w)
	}
	return n
}

// NextDirtyRow returns the smallest dirty row index >= from, or -1 if none remain.
func (d *Damage) NextDirtyRow(from int) int {
	if from < 0 {
		from = 0
	}
	if from >= d.h {
		return -1
	}
	if d.all {
		return from
	}
	wi := from >> 6
	mask := ^uint64(0) << (uint(from) & 63)
	if w := d.words[wi] & mask; w != 0 {
		y := (wi << 6) + bits.TrailingZeros64(w)
		if y < d.h {
			return y
		}
		return -1
	}
	for wi++; wi < len(d.words); wi++ {
		if w := d.words[wi]; w != 0 {
			y := (wi << 6) + bits.TrailingZeros64(w)
			if y < d.h {
				return y
			}
			return -1
		}
	}
	return -1
}

// Intersects reports whether any dirty span overlaps r (for retained subtree culling).
func (d *Damage) Intersects(r Rect) bool {
	if d.Empty() {
		return false
	}
	cl := r.Intersect(Rect{W: d.w, H: d.h})
	if cl.Empty() {
		return false
	}
	if d.all {
		return true
	}
	for y := d.NextDirtyRow(cl.Y); y >= 0 && y < cl.Bottom(); y = d.NextDirtyRow(y + 1) {
		if d.minX[y] < cl.Right() && d.maxX[y] > cl.X {
			return true
		}
	}
	return false
}
