package layout

import "cobo.local/agent/pkg/tui/buffer"

// Direction specifies the primary axis of a Flex container.
type Direction uint8

const (
	Column Direction = iota
	Row
)

// SizeKind classifies a layout dimension specification.
type SizeKind uint8

const (
	SizeAuto SizeKind = iota
	SizePx
	SizePct
	SizeFlex
)

// SizeSpec describes a single axis sizing rule.
type SizeSpec struct {
	Kind  SizeKind
	Value float32
}

func Auto() SizeSpec          { return SizeSpec{Kind: SizeAuto} }
func Px(n int) SizeSpec       { return SizeSpec{Kind: SizePx, Value: float32(n)} }
func Pct(p float32) SizeSpec  { return SizeSpec{Kind: SizePct, Value: p} }
func Flex(w float32) SizeSpec { return SizeSpec{Kind: SizeFlex, Value: w} }

// Align positions children along the cross axis.
type Align uint8

const (
	AlignStretch Align = iota
	AlignStart
	AlignCenter
	AlignEnd
)

// Justify distributes spare main-axis space across children.
type Justify uint8

const (
	JustifyStart Justify = iota
	JustifyCenter
	JustifyEnd
	JustifySpaceBetween
)

// Position controls whether a node participates in flow or floats over its parent.
type Position uint8

const (
	PosRelative Position = iota
	PosAbsolute
)

// Insets defines top/right/bottom/left cell spacing.
type Insets struct {
	Top, Right, Bottom, Left int
}

func PadAll(n int) Insets   { return Insets{n, n, n, n} }
func PadXY(x, y int) Insets { return Insets{y, x, y, x} }

// Style describes a layout node's pure-Go Flex + Absolute constraint rules.
type Style struct {
	Direction Direction
	Position  Position
	Width     SizeSpec
	Height    SizeSpec
	MinW      int
	MaxW      int // 0 = unbounded
	MinH      int
	MaxH      int // 0 = unbounded
	Padding   Insets
	Gap       int
	Align     Align
	Justify   Justify
	Top       int
	Left      int
	ZIndex    int
	Hidden    bool
}

// Node participates in hierarchical constraint layout solving.
type Node struct {
	ID        string
	Style     Style
	Intrinsic func(availW, availH int) (w, h int)
	Children  []*Node
	Rect      buffer.Rect // Computed 0-based screen rectangle after Solve.
}

// Solve computes screen-space rectangles for root and all visible descendants.
func Solve(root *Node, viewport buffer.Rect) {
	if root == nil || root.Style.Hidden {
		return
	}
	root.Rect = clampRect(viewport, root.Style)
	solveChildren(root)
}

func solveChildren(parent *Node) {
	inner := parent.Rect.Inset(
		parent.Style.Padding.Top,
		parent.Style.Padding.Right,
		parent.Style.Padding.Bottom,
		parent.Style.Padding.Left,
	)
	if inner.Empty() || len(parent.Children) == 0 {
		for _, c := range parent.Children {
			c.Rect = buffer.Rect{}
		}
		return
	}

	flow := make([]*Node, 0, len(parent.Children))
	for _, c := range parent.Children {
		if c.Style.Hidden {
			c.Rect = buffer.Rect{}
			continue
		}
		if c.Style.Position == PosAbsolute {
			w := resolveDim(c.Style.Width, inner.W, c, true, inner.W, inner.H)
			h := resolveDim(c.Style.Height, inner.H, c, false, inner.W, inner.H)
			c.Rect = clampRect(buffer.Rect{X: inner.X + c.Style.Left, Y: inner.Y + c.Style.Top, W: w, H: h}, c.Style)
			solveChildren(c)
			continue
		}
		flow = append(flow, c)
	}
	if len(flow) == 0 {
		return
	}

	isRow := parent.Style.Direction == Row
	mainAvail := inner.H
	crossAvail := inner.W
	if isRow {
		mainAvail = inner.W
		crossAvail = inner.H
	}
	totalGap := parent.Style.Gap * max(0, len(flow)-1)
	budget := max(0, mainAvail-totalGap)

	sizes := make([]int, len(flow))
	var flexTotal float32
	used := 0

	for i, c := range flow {
		spec := c.Style.Height
		if isRow {
			spec = c.Style.Width
		}
		if spec.Kind == SizeFlex {
			w := spec.Value
			if w <= 0 {
				w = 1
			}
			flexTotal += w
			continue
		}
		sz := resolveDim(spec, budget, c, isRow, inner.W, inner.H)
		sz = clampAxis(sz, c.Style, isRow)
		sizes[i] = sz
		used += sz
	}

	rem := max(0, budget-used)
	if flexTotal > 0 && rem > 0 {
		assigned := 0
		lastFlex := -1
		for i, c := range flow {
			spec := c.Style.Height
			if isRow {
				spec = c.Style.Width
			}
			if spec.Kind != SizeFlex {
				continue
			}
			weight := spec.Value
			if weight <= 0 {
				weight = 1
			}
			share := int(float32(rem) * (weight / flexTotal))
			share = clampAxis(share, c.Style, isRow)
			sizes[i] = share
			assigned += share
			lastFlex = i
		}
		if lastFlex >= 0 && rem > assigned {
			sizes[lastFlex] = clampAxis(sizes[lastFlex]+(rem-assigned), flow[lastFlex].Style, isRow)
		}
	}

	// Shrink gracefully if fixed items exceeded available main axis.
	totalUsed := totalGap
	for _, s := range sizes {
		totalUsed += s
	}
	if totalUsed > mainAvail {
		overflow := totalUsed - mainAvail
		for i := len(sizes) - 1; i >= 0 && overflow > 0; i-- {
			minS := flow[i].Style.MinH
			if isRow {
				minS = flow[i].Style.MinW
			}
			canTake := max(0, sizes[i]-minS)
			take := min(canTake, overflow)
			sizes[i] -= take
			overflow -= take
		}
		totalUsed = totalGap
		for _, s := range sizes {
			totalUsed += s
		}
	}

	spare := max(0, mainAvail-totalUsed)
	cursor := 0
	gap := parent.Style.Gap
	switch parent.Style.Justify {
	case JustifyCenter:
		cursor = spare / 2
	case JustifyEnd:
		cursor = spare
	case JustifySpaceBetween:
		if len(flow) > 1 {
			gap += spare / (len(flow) - 1)
		}
	}

	for i, c := range flow {
		mainSz := sizes[i]
		crossSpec := c.Style.Width
		if isRow {
			crossSpec = c.Style.Height
		}
		crossSz := crossAvail
		if crossSpec.Kind != SizeAuto || parent.Style.Align != AlignStretch {
			crossSz = resolveDim(crossSpec, crossAvail, c, !isRow, inner.W, inner.H)
		}
		crossSz = min(crossAvail, clampAxis(crossSz, c.Style, !isRow))

		crossOff := 0
		switch parent.Style.Align {
		case AlignCenter:
			crossOff = max(0, (crossAvail-crossSz)/2)
		case AlignEnd:
			crossOff = max(0, crossAvail-crossSz)
		}

		if isRow {
			c.Rect = buffer.Rect{X: inner.X + cursor, Y: inner.Y + crossOff, W: mainSz, H: crossSz}
		} else {
			c.Rect = buffer.Rect{X: inner.X + crossOff, Y: inner.Y + cursor, W: crossSz, H: mainSz}
		}
		cursor += mainSz + gap
		solveChildren(c)
	}
}

func resolveDim(spec SizeSpec, avail int, n *Node, horizontal bool, availW, availH int) int {
	switch spec.Kind {
	case SizePx:
		return max(0, int(spec.Value))
	case SizePct:
		return max(0, int(float32(avail)*(spec.Value/100)+0.5))
	case SizeAuto:
		if n.Intrinsic != nil {
			iw, ih := n.Intrinsic(availW, availH)
			if horizontal {
				return max(0, iw)
			}
			return max(0, ih)
		}
		return avail
	default:
		return 0
	}
}

func clampAxis(v int, st Style, horizontal bool) int {
	minV, maxV := st.MinH, st.MaxH
	if horizontal {
		minV, maxV = st.MinW, st.MaxW
	}
	if v < minV {
		v = minV
	}
	if maxV > 0 && v > maxV {
		v = maxV
	}
	return max(0, v)
}

func clampRect(r buffer.Rect, st Style) buffer.Rect {
	r.W = clampAxis(r.W, st, true)
	r.H = clampAxis(r.H, st, false)
	return r
}

// Ergonomic pure-rect helpers for direct layout composition.

// SplitH divides r horizontally into a left rect of width leftW and remaining right rect.
func SplitH(r buffer.Rect, leftW, gap int) (left, right buffer.Rect) {
	lw := max(0, min(r.W, leftW))
	left = buffer.Rect{X: r.X, Y: r.Y, W: lw, H: r.H}
	rx := r.X + lw + gap
	rw := max(0, r.Right()-rx)
	right = buffer.Rect{X: rx, Y: r.Y, W: rw, H: r.H}
	return left, right
}

// SplitRight carves a right-hand pane (e.g. collapsible IDE sidebar) of width rightW.
func SplitRight(r buffer.Rect, rightW, gap int) (main, side buffer.Rect) {
	rw := max(0, min(r.W, rightW))
	mw := max(0, r.W-rw-gap)
	main = buffer.Rect{X: r.X, Y: r.Y, W: mw, H: r.H}
	side = buffer.Rect{X: r.X + mw + gap, Y: r.Y, W: max(0, r.Right()-(r.X+mw+gap)), H: r.H}
	return main, side
}

// SplitV divides r vertically into a top rect of height topH and remaining bottom rect.
func SplitV(r buffer.Rect, topH, gap int) (top, bottom buffer.Rect) {
	th := max(0, min(r.H, topH))
	top = buffer.Rect{X: r.X, Y: r.Y, W: r.W, H: th}
	by := r.Y + th + gap
	bh := max(0, r.Bottom()-by)
	bottom = buffer.Rect{X: r.X, Y: by, W: r.W, H: bh}
	return top, bottom
}

// SplitBottom carves a bottom dock of height bottomH from r.
func SplitBottom(r buffer.Rect, bottomH, gap int) (top, bottom buffer.Rect) {
	bh := max(0, min(r.H, bottomH))
	th := max(0, r.H-bh-gap)
	top = buffer.Rect{X: r.X, Y: r.Y, W: r.W, H: th}
	bottom = buffer.Rect{X: r.X, Y: r.Y + th + gap, W: r.W, H: max(0, r.Bottom()-(r.Y+th+gap))}
	return top, bottom
}

// Center returns a centered rectangle of size (w, h) clamped inside outer.
func Center(outer buffer.Rect, w, h int) buffer.Rect {
	cw := max(0, min(outer.W, w))
	ch := max(0, min(outer.H, h))
	return buffer.Rect{
		X: outer.X + (outer.W-cw)/2,
		Y: outer.Y + (outer.H-ch)/2,
		W: cw,
		H: ch,
	}
}

// ColumnMeasure centers an editorial reading column (Cobo Swiss spine) inside outer.
func ColumnMeasure(outer buffer.Rect, maxWidth int) buffer.Rect {
	if outer.W <= 52 {
		return outer.Inset(0, 1, 0, 1)
	}
	if outer.W <= maxWidth+4 {
		return outer.Inset(0, 2, 0, 2)
	}
	padL := (outer.W - maxWidth) / 2
	return buffer.Rect{X: outer.X + padL, Y: outer.Y, W: maxWidth, H: outer.H}
}
