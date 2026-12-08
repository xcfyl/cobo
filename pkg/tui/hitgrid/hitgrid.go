package hitgrid

// Grid is an O(1) spatial lookup table mapping terminal (x, y) cells to node IDs.
// Visible nodes paint their ID during the render pass (automatically honoring
// scissor clipping and z-index draw order). ID 0 means empty / no hit target.
type Grid struct {
	w, h  int
	cells []uint32
}

// New creates a HitGrid with the given terminal dimensions.
func New(w, h int) *Grid {
	g := &Grid{}
	g.Resize(w, h)
	return g
}

// Width returns the grid width in columns.
func (g *Grid) Width() int { return g.w }

// Height returns the grid height in rows.
func (g *Grid) Height() int { return g.h }

// Resize ensures the grid holds w*h cells and clears its contents.
func (g *Grid) Resize(w, h int) {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	g.w, g.h = w, h
	need := w * h
	if cap(g.cells) < need {
		g.cells = make([]uint32, need)
		return
	}
	g.cells = g.cells[:need]
	clear(g.cells)
}

// Clear resets every cell in the grid to 0.
func (g *Grid) Clear() {
	clear(g.cells)
}

// ClearRect resets cells inside [x, x+w) x [y, y+h) (clipped to bounds) to 0.
func (g *Grid) ClearRect(x, y, w, h int) {
	if g == nil || w <= 0 || h <= 0 {
		return
	}
	x0 := max(0, x)
	y0 := max(0, y)
	x1 := min(g.w, x+w)
	y1 := min(g.h, y+h)
	if x0 >= x1 || y0 >= y1 {
		return
	}
	for row := y0; row < y1; row++ {
		off := row * g.w
		clear(g.cells[off+x0 : off+x1])
	}
}

// Fill writes id to all cells inside [x, x+w) x [y, y+h), clipped to bounds.
func (g *Grid) Fill(x, y, w, h int, id uint32) {
	if g == nil || id == 0 || w <= 0 || h <= 0 {
		return
	}
	x0 := max(0, x)
	y0 := max(0, y)
	x1 := min(g.w, x+w)
	y1 := min(g.h, y+h)
	if x0 >= x1 || y0 >= y1 {
		return
	}
	for row := y0; row < y1; row++ {
		off := row * g.w
		for col := x0; col < x1; col++ {
			g.cells[off+col] = id
		}
	}
}

// At returns the top-most node ID registered at (x, y), or 0 if out of bounds/empty.
func (g *Grid) At(x, y int) uint32 {
	if g == nil || x < 0 || y < 0 || x >= g.w || y >= g.h {
		return 0
	}
	return g.cells[y*g.w+x]
}
