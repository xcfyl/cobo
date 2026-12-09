package layout

import "github.com/xcfyl/cobo/pkg/tui/buffer"

// TrackKind classifies a 2D Grid column or row track sizing rule.
type TrackKind uint8

const (
	TrackKindPx TrackKind = iota
	TrackKindFr
	TrackKindAuto
)

// Track defines a single column or row inside GridStyle.
type Track struct {
	Kind  TrackKind
	Value float32
	Min   int
	Max   int // 0 = unbounded
}

func TrackPx(n int) Track      { return Track{Kind: TrackKindPx, Value: float32(max(0, n))} }
func TrackFr(w float32) Track  { return Track{Kind: TrackKindFr, Value: w} }
func TrackAuto() Track         { return Track{Kind: TrackKindAuto} }

// GridStyle configures a lightweight CSS-style 2D grid container (ideal for forms,
// tables, inspector panes, and side-by-side diffs).
type GridStyle struct {
	Cols    []Track
	Rows    []Track // optional; implicit rows are added with TrackPx(1) / auto-measured height
	ColGap  int
	RowGap  int
	Padding Insets
}

// GridItem places a Node into a Grid (Col/Row are 1-based when explicit; 0 = auto-place).
type GridItem struct {
	Node    *Node
	Col     int // 1-based column start (0 = auto)
	Row     int // 1-based row start (0 = auto)
	ColSpan int // defaults to 1
	RowSpan int // defaults to 1
	Rect    buffer.Rect
}

// SolveGrid computes cell rectangles for items inside bounds and recursively solves
// each item's child Node tree.
func SolveGrid(bounds buffer.Rect, style GridStyle, items []GridItem) {
	inner := bounds.Inset(style.Padding.Top, style.Padding.Right, style.Padding.Bottom, style.Padding.Left)
	if inner.Empty() || len(items) == 0 || len(style.Cols) == 0 {
		for i := range items {
			items[i].Rect = buffer.Rect{}
		}
		return
	}

	numCols := len(style.Cols)
	type placement struct {
		col, row, cs, rs int
	}
	placed := make([]placement, len(items))
	occupied := make(map[[2]int]bool, len(items)*2)

	maxRow := len(style.Rows)
	curRow, curCol := 0, 0
	fits := func(r, c, rs, cs int) bool {
		if c+cs > numCols {
			return false
		}
		for dr := range rs {
			for dc := range cs {
				if occupied[[2]int{r + dr, c + dc}] {
					return false
				}
			}
		}
		return true
	}

	for i := range items {
		it := &items[i]
		cs := max(1, min(numCols, it.ColSpan))
		rs := max(1, it.RowSpan)
		var r, c int
		if it.Col > 0 && it.Row > 0 {
			c = min(numCols-cs, it.Col-1)
			r = it.Row - 1
		} else if it.Col > 0 {
			c = min(numCols-cs, it.Col-1)
			r = curRow
			for !fits(r, c, rs, cs) {
				r++
			}
		} else {
			r, c = curRow, curCol
			if it.Row > 0 {
				r = it.Row - 1
				c = 0
			}
			for !fits(r, c, rs, cs) {
				c++
				if c+cs > numCols {
					c = 0
					r++
				}
			}
			curRow, curCol = r, c+cs
			if curCol >= numCols {
				curCol = 0
				curRow++
			}
		}
		for dr := range rs {
			for dc := range cs {
				occupied[[2]int{r + dr, c + dc}] = true
			}
		}
		placed[i] = placement{col: c, row: r, cs: cs, rs: rs}
		if r+rs > maxRow {
			maxRow = r + rs
		}
	}

	colTracks := style.Cols
	rowTracks := make([]Track, maxRow)
	copy(rowTracks, style.Rows)
	for r := len(style.Rows); r < maxRow; r++ {
		rowTracks[r] = TrackAuto()
	}

	// Auto column intrinsic pass (single-column items only).
	autoCol := make([]int, numCols)
	for i, p := range placed {
		if p.cs == 1 && colTracks[p.col].Kind == TrackKindAuto && items[i].Node != nil && items[i].Node.Intrinsic != nil {
			iw, _ := items[i].Node.Measure(inner.W, inner.H)
			if iw > autoCol[p.col] {
				autoCol[p.col] = iw
			}
		}
	}
	colW := resolveTracks(colTracks, autoCol, inner.W, max(0, style.ColGap))

	// Auto row intrinsic pass using resolved column widths.
	autoRow := make([]int, maxRow)
	for i, p := range placed {
		if p.rs == 1 && rowTracks[p.row].Kind == TrackKindAuto {
			spanW := spanSize(colW, p.col, p.cs, max(0, style.ColGap))
			ih := 1
			if items[i].Node != nil {
				if items[i].Node.Style.Height.Kind == SizePx {
					ih = int(items[i].Node.Style.Height.Value)
				} else if items[i].Node.Intrinsic != nil {
					_, mh := items[i].Node.Measure(spanW, inner.H)
					ih = max(1, mh)
				}
			}
			if ih > autoRow[p.row] {
				autoRow[p.row] = ih
			}
		}
	}
	rowH := resolveTracks(rowTracks, autoRow, inner.H, max(0, style.RowGap))

	colOff := trackOffsets(colW, inner.X, max(0, style.ColGap))
	rowOff := trackOffsets(rowH, inner.Y, max(0, style.RowGap))

	for i, p := range placed {
		w := spanSize(colW, p.col, p.cs, max(0, style.ColGap))
		h := spanSize(rowH, p.row, p.rs, max(0, style.RowGap))
		rect := buffer.Rect{X: colOff[p.col], Y: rowOff[p.row], W: w, H: h}.Intersect(inner)
		items[i].Rect = rect
		if items[i].Node != nil {
			items[i].Node.Rect = rect
			items[i].Node.ContentRect = items[i].Node.Style.innerBox(rect)
			solveChildren(items[i].Node)
		}
	}
}

func resolveTracks(tracks []Track, autoHint []int, avail, gap int) []int {
	out := make([]int, len(tracks))
	totalGap := gap * max(0, len(tracks)-1)
	budget := max(0, avail-totalGap)
	weights := make([]float32, len(tracks))
	used := 0
	for i, tr := range tracks {
		switch tr.Kind {
		case TrackKindPx:
			v := clampTrack(int(tr.Value), tr)
			out[i] = v
			used += v
		case TrackKindAuto:
			v := clampTrack(autoHint[i], tr)
			out[i] = v
			used += v
		case TrackKindFr:
			w := tr.Value
			if w <= 0 {
				w = 1
			}
			weights[i] = w
		}
	}
	rem := max(0, budget-used)
	if rem > 0 {
		shares := distributeErrorDiffusion(rem, weights)
		for i, tr := range tracks {
			if weights[i] > 0 {
				out[i] = clampTrack(shares[i], tr)
			}
		}
	}
	return out
}

func clampTrack(v int, tr Track) int {
	if v < tr.Min {
		v = tr.Min
	}
	if tr.Max > 0 && v > tr.Max {
		v = tr.Max
	}
	return max(0, v)
}

func trackOffsets(sizes []int, origin, gap int) []int {
	off := make([]int, len(sizes))
	cur := origin
	for i, s := range sizes {
		off[i] = cur
		cur += s + gap
	}
	return off
}

func spanSize(sizes []int, start, count, gap int) int {
	total := gap * max(0, count-1)
	for i := range count {
		if start+i < len(sizes) {
			total += sizes[start+i]
		}
	}
	return max(0, total)
}
