package layout

import "github.com/xcfyl/cobo/pkg/tui/buffer"

// Direction specifies the primary axis and ordering of a Flex container.
type Direction uint8

const (
	Column Direction = iota
	Row
	ColumnReverse
	RowReverse
)

func (d Direction) isRow() bool     { return d == Row || d == RowReverse }
func (d Direction) isReverse() bool { return d == ColumnReverse || d == RowReverse }

// WrapMode controls whether flex children wrap onto multiple cross-axis lines.
type WrapMode uint8

const (
	NoWrap WrapMode = iota
	Wrap
)

// Overflow controls whether children visually clip or scroll inside a container.
type Overflow uint8

const (
	OverflowVisible Overflow = iota
	OverflowHidden
	OverflowScroll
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

// AlignSelf overrides the parent's cross-axis Align for an individual child.
type AlignSelf uint8

const (
	SelfAuto AlignSelf = iota
	SelfStretch
	SelfStart
	SelfCenter
	SelfEnd
)

func resolveAlign(parent Align, self AlignSelf) Align {
	switch self {
	case SelfStretch:
		return AlignStretch
	case SelfStart:
		return AlignStart
	case SelfCenter:
		return AlignCenter
	case SelfEnd:
		return AlignEnd
	default:
		return parent
	}
}

// ContentAlign distributes multiple wrapped flex lines along the cross axis.
// Its zero value (ContentStart) packs wrapped rows consecutively instead of
// stretching single-line chips across tall terminal panes.
type ContentAlign uint8

const (
	ContentStart ContentAlign = iota
	ContentCenter
	ContentEnd
	ContentStretch
)

// Justify distributes spare main-axis space across children.
type Justify uint8

const (
	JustifyStart Justify = iota
	JustifyCenter
	JustifyEnd
	JustifySpaceBetween
	JustifySpaceAround
	JustifySpaceEvenly
)

// Position controls whether a node participates in flow, stays sticky, or floats.
type Position uint8

const (
	PosRelative Position = iota
	PosAbsolute
	PosSticky
)

// Insets defines top/right/bottom/left cell spacing.
type Insets struct {
	Top, Right, Bottom, Left int
}

func PadAll(n int) Insets   { return Insets{n, n, n, n} }
func PadXY(x, y int) Insets { return Insets{y, x, y, x} }

func (in Insets) Horizontal() int { return in.Left + in.Right }
func (in Insets) Vertical() int   { return in.Top + in.Bottom }

// Breakpoint classifies terminal width into responsive layout tiers.
type Breakpoint uint8

const (
	BreakpointXS Breakpoint = iota // < 52 cols
	BreakpointSM                   // 52..79 cols
	BreakpointMD                   // 80..119 cols
	BreakpointLG                   // >= 120 cols
)

// BreakpointFor maps a terminal width in columns to its responsive Breakpoint.
func BreakpointFor(cols int) Breakpoint {
	switch {
	case cols < 52:
		return BreakpointXS
	case cols < 80:
		return BreakpointSM
	case cols < 120:
		return BreakpointMD
	default:
		return BreakpointLG
	}
}

// Style describes a layout node's pure-Go Flexbox + Absolute constraint rules.
type Style struct {
	Direction    Direction
	Wrap         WrapMode
	Overflow     Overflow
	Position     Position
	Width        SizeSpec
	Height       SizeSpec
	FlexGrow     float32
	FlexShrink   float32 // 0 uses default weight 1 when overflowing (unless NoShrink is true)
	NoShrink     bool
	FlexBasis    SizeSpec
	MinW         int
	MaxW         int // 0 = unbounded
	MinH         int
	MaxH         int // 0 = unbounded
	Margin       Insets
	Border       Insets
	Padding      Insets
	Gap          int // fallback when RowGap / ColGap is 0
	RowGap       int
	ColGap       int
	Align        Align
	AlignSelf    AlignSelf
	AlignContent ContentAlign
	Justify      Justify
	Top          int
	Left         int
	Right        int
	Bottom       int
	HasRight     bool
	HasBottom    bool
	ZIndex       int
	Hidden       bool
}

func (s Style) mainGap(isRow bool) int {
	if isRow && s.ColGap > 0 {
		return s.ColGap
	}
	if !isRow && s.RowGap > 0 {
		return s.RowGap
	}
	return max(0, s.Gap)
}

func (s Style) crossGap(isRow bool) int {
	if isRow && s.RowGap > 0 {
		return s.RowGap
	}
	if !isRow && s.ColGap > 0 {
		return s.ColGap
	}
	return max(0, s.Gap)
}

func (s Style) innerBox(outer buffer.Rect) buffer.Rect {
	return outer.Inset(
		s.Border.Top+s.Padding.Top,
		s.Border.Right+s.Padding.Right,
		s.Border.Bottom+s.Padding.Bottom,
		s.Border.Left+s.Padding.Left,
	)
}

type measureEntry struct {
	valid          bool
	availW, availH int
	w, h           int
}

// Node participates in hierarchical constraint layout solving with an embedded
// 2-slot intrinsic measure cache that prevents exponential re-measurement of
// nested wrapped content.
type Node struct {
	ID          string
	Style       Style
	Intrinsic   func(availW, availH int) (w, h int)
	Children    []*Node
	Rect        buffer.Rect // Computed 0-based border-box screen rectangle after Solve.
	ContentRect buffer.Rect // Computed inner content rectangle (Rect minus Border & Padding).

	mCache [2]measureEntry
	mNext  uint8
}

// InvalidateMeasure clears the 2-slot intrinsic measure cache for n.
func (n *Node) InvalidateMeasure() {
	if n == nil {
		return
	}
	n.mCache[0].valid = false
	n.mCache[1].valid = false
}

// Measure returns the cached or freshly computed intrinsic size for (availW, availH).
func (n *Node) Measure(availW, availH int) (int, int) {
	if n == nil || n.Intrinsic == nil {
		return 0, 0
	}
	if n.mCache[0].valid && n.mCache[0].availW == availW && n.mCache[0].availH == availH {
		return n.mCache[0].w, n.mCache[0].h
	}
	if n.mCache[1].valid && n.mCache[1].availW == availW && n.mCache[1].availH == availH {
		return n.mCache[1].w, n.mCache[1].h
	}
	w, h := n.Intrinsic(availW, availH)
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	n.mCache[n.mNext&1] = measureEntry{valid: true, availW: availW, availH: availH, w: w, h: h}
	n.mNext++
	return w, h
}

// Solve computes screen-space border-box Rect and inner ContentRect for root and
// all visible descendants.
func Solve(root *Node, viewport buffer.Rect) {
	if root == nil || root.Style.Hidden {
		if root != nil {
			root.Rect = buffer.Rect{}
			root.ContentRect = buffer.Rect{}
		}
		return
	}
	r := viewport.Inset(root.Style.Margin.Top, root.Style.Margin.Right, root.Style.Margin.Bottom, root.Style.Margin.Left)
	root.Rect = clampRect(r, root.Style)
	root.ContentRect = root.Style.innerBox(root.Rect)
	solveChildren(root)
}

func solveChildren(parent *Node) {
	inner := parent.ContentRect
	if inner.Empty() || len(parent.Children) == 0 {
		for _, c := range parent.Children {
			c.Rect = buffer.Rect{}
			c.ContentRect = buffer.Rect{}
		}
		return
	}

	flow := make([]*Node, 0, len(parent.Children))
	for _, c := range parent.Children {
		if c.Style.Hidden {
			c.Rect = buffer.Rect{}
			c.ContentRect = buffer.Rect{}
			continue
		}
		if c.Style.Position == PosAbsolute {
			solveAbsolute(c, inner)
			continue
		}
		flow = append(flow, c)
	}
	if len(flow) == 0 {
		return
	}
	if parent.Style.Direction.isReverse() {
		for l, r := 0, len(flow)-1; l < r; l, r = l+1, r-1 {
			flow[l], flow[r] = flow[r], flow[l]
		}
	}

	isRow := parent.Style.Direction.isRow()
	mainAvail := inner.H
	crossAvail := inner.W
	if isRow {
		mainAvail = inner.W
		crossAvail = inner.H
	}
	mGap := parent.Style.mainGap(isRow)
	cGap := parent.Style.crossGap(isRow)

	// Partition flow items into 1 line (NoWrap) or multiple wrapped lines (Wrap).
	var lines [][]*Node
	if parent.Style.Wrap == Wrap {
		var cur []*Node
		curMain := 0
		for _, c := range flow {
			itemMain := estimateBaseMain(c, mainAvail, inner.W, inner.H, isRow) + marginMain(c.Style, isRow)
			add := itemMain
			if len(cur) > 0 {
				add += mGap
			}
			if len(cur) > 0 && curMain+add > mainAvail {
				lines = append(lines, cur)
				cur = []*Node{c}
				curMain = itemMain
			} else {
				cur = append(cur, c)
				curMain += add
			}
		}
		if len(cur) > 0 {
			lines = append(lines, cur)
		}
	} else {
		lines = [][]*Node{flow}
	}

	if len(lines) == 1 {
		solveFlexLine(parent, lines[0], inner, isRow, mGap, 0, crossAvail)
		return
	}

	// Multi-line flex wrapping: measure cross height of each line, then distribute.
	lineCross := make([]int, len(lines))
	totalCross := cGap * max(0, len(lines)-1)
	for li, line := range lines {
		maxC := 0
		for _, c := range line {
			cs := resolveCrossHint(c, crossAvail, inner.W, inner.H, isRow) + marginCross(c.Style, isRow)
			if cs > maxC {
				maxC = cs
			}
		}
		lineCross[li] = maxC
		totalCross += maxC
	}
	spareCross := max(0, crossAvail-totalCross)
	crossCursor := 0
	switch parent.Style.AlignContent {
	case ContentCenter:
		crossCursor = spareCross / 2
	case ContentEnd:
		crossCursor = spareCross
	case ContentStretch:
		if spareCross > 0 && len(lines) > 0 {
			extra := distributeErrorDiffusion(spareCross, uniformWeights(len(lines)))
			for li := range lines {
				lineCross[li] += extra[li]
			}
		}
	}
	for li, line := range lines {
		band := max(0, min(lineCross[li], crossAvail-crossCursor))
		solveFlexLine(parent, line, inner, isRow, mGap, crossCursor, band)
		crossCursor += band + cGap
	}
}

func solveAbsolute(c *Node, inner buffer.Rect) {
	wSpec := c.Style.Width
	hSpec := c.Style.Height
	availW := max(0, inner.W-c.Style.Margin.Horizontal())
	availH := max(0, inner.H-c.Style.Margin.Vertical())

	var w, h int
	if wSpec.Kind == SizeAuto && c.Style.HasRight && c.Intrinsic == nil {
		w = max(0, inner.W-c.Style.Left-c.Style.Right-c.Style.Margin.Horizontal())
	} else {
		w = resolveDim(wSpec, availW, c, true, availW, availH)
	}
	if hSpec.Kind == SizeAuto && c.Style.HasBottom && c.Intrinsic == nil {
		h = max(0, inner.H-c.Style.Top-c.Style.Bottom-c.Style.Margin.Vertical())
	} else {
		h = resolveDim(hSpec, availH, c, false, availW, availH)
	}
	w = clampAxis(w, c.Style, true)
	h = clampAxis(h, c.Style, false)

	x := inner.X + c.Style.Left + c.Style.Margin.Left
	if c.Style.HasRight && c.Style.Left == 0 {
		x = inner.Right() - c.Style.Right - c.Style.Margin.Right - w
	}
	y := inner.Y + c.Style.Top + c.Style.Margin.Top
	if c.Style.HasBottom && c.Style.Top == 0 {
		y = inner.Bottom() - c.Style.Bottom - c.Style.Margin.Bottom - h
	}
	c.Rect = buffer.Rect{X: x, Y: y, W: w, H: h}
	c.ContentRect = c.Style.innerBox(c.Rect)
	solveChildren(c)
}

func solveFlexLine(parent *Node, line []*Node, inner buffer.Rect, isRow bool, baseGap, crossOrigin, crossBand int) {
	mainAvail := inner.H
	if isRow {
		mainAvail = inner.W
	}
	totalGap := baseGap * max(0, len(line)-1)
	totalMargins := 0
	for _, c := range line {
		totalMargins += marginMain(c.Style, isRow)
	}
	budget := max(0, mainAvail-totalGap-totalMargins)

	sizes := make([]int, len(line))
	growWeights := make([]float32, len(line))
	hasGrow := false
	used := 0

	for i, c := range line {
		spec := mainSpec(c.Style, isRow)
		if spec.Kind == SizeFlex {
			w := spec.Value
			if w <= 0 {
				w = 1
			}
			growWeights[i] = w
			hasGrow = true
			continue
		}
		if c.Style.FlexGrow > 0 {
			growWeights[i] = c.Style.FlexGrow
			hasGrow = true
		}
		basis := spec
		if c.Style.FlexBasis.Kind != SizeAuto {
			basis = c.Style.FlexBasis
		}
		sz := resolveDim(basis, budget, c, isRow, inner.W, inner.H)
		sz = clampAxis(sz, c.Style, isRow)
		sizes[i] = sz
		used += sz
	}

	// Distribute spare space using iterative clamping + error-diffusion rounding so
	// shares sum to rem accurately without uneven trailing slack.
	rem := max(0, budget-used)
	if hasGrow && rem > 0 {
		distributeGrow(line, sizes, growWeights, rem, isRow)
	}

	// Weighted shrink when fixed items overflow mainAvail.
	totalUsed := totalGap + totalMargins
	for _, s := range sizes {
		totalUsed += s
	}
	if totalUsed > mainAvail {
		overflow := totalUsed - mainAvail
		shrinkLine(line, sizes, overflow, isRow)
		totalUsed = totalGap + totalMargins
		for _, s := range sizes {
			totalUsed += s
		}
	}

	spare := max(0, mainAvail-totalUsed)
	cursor := 0
	leadGap := 0
	extraGaps := make([]int, max(0, len(line)-1))
	switch parent.Style.Justify {
	case JustifyCenter:
		cursor = spare / 2
	case JustifyEnd:
		cursor = spare
	case JustifySpaceBetween:
		if len(line) > 1 {
			extraGaps = distributeErrorDiffusion(spare, uniformWeights(len(line)-1))
		}
	case JustifySpaceAround:
		if len(line) > 0 {
			slots := distributeErrorDiffusion(spare, uniformWeights(len(line)*2))
			leadGap = slots[0]
			for i := 0; i < len(line)-1; i++ {
				extraGaps[i] = slots[i*2+1] + slots[i*2+2]
			}
		}
	case JustifySpaceEvenly:
		if len(line) > 0 {
			slots := distributeErrorDiffusion(spare, uniformWeights(len(line)+1))
			leadGap = slots[0]
			for i := 0; i < len(line)-1; i++ {
				extraGaps[i] = slots[i+1]
			}
		}
	}
	cursor += leadGap

	for i, c := range line {
		mainSz := sizes[i]
		mStart, mEnd := marginMainPair(c.Style, isRow)
		cStart, cEnd := marginCrossPair(c.Style, isRow)
		availC := max(0, crossBand-cStart-cEnd)
		align := resolveAlign(parent.Style.Align, c.Style.AlignSelf)

		crossSpec := c.Style.Width
		if isRow {
			crossSpec = c.Style.Height
		}
		crossSz := availC
		if crossSpec.Kind != SizeAuto || align != AlignStretch {
			aw, ah := availC, mainSz
			if isRow {
				aw, ah = mainSz, availC
			}
			crossSz = resolveDim(crossSpec, availC, c, !isRow, aw, ah)
		}
		crossSz = min(availC, clampAxis(crossSz, c.Style, !isRow))

		crossOff := crossOrigin + cStart
		switch align {
		case AlignCenter:
			crossOff += max(0, (availC-crossSz)/2)
		case AlignEnd:
			crossOff += max(0, availC-crossSz)
		}

		mainPos := cursor + mStart
		if isRow {
			c.Rect = buffer.Rect{X: inner.X + mainPos, Y: inner.Y + crossOff, W: mainSz, H: crossSz}
		} else {
			c.Rect = buffer.Rect{X: inner.X + crossOff, Y: inner.Y + mainPos, W: crossSz, H: mainSz}
		}
		c.ContentRect = c.Style.innerBox(c.Rect)
		cursor += mStart + mainSz + mEnd + baseGap
		if i < len(extraGaps) {
			cursor += extraGaps[i]
		}
		solveChildren(c)
	}
}

func distributeGrow(line []*Node, sizes []int, weights []float32, rem int, isRow bool) {
	active := make([]float32, len(line))
	copy(active, weights)
	for rem > 0 {
		sumW := float32(0)
		for _, w := range active {
			sumW += w
		}
		if sumW <= 0 {
			break
		}
		shares := distributeErrorDiffusion(rem, active)
		clampedAny := false
		spent := 0
		for i, c := range line {
			if active[i] <= 0 {
				continue
			}
			want := sizes[i] + shares[i]
			clamped := clampAxis(want, c.Style, isRow)
			if clamped != want {
				delta := clamped - sizes[i]
				sizes[i] = clamped
				spent += delta
				active[i] = 0
				clampedAny = true
			}
		}
		if !clampedAny {
			for i := range line {
				if active[i] > 0 {
					sizes[i] += shares[i]
				}
			}
			return
		}
		rem -= spent
		if spent == 0 {
			break
		}
	}
}

func shrinkLine(line []*Node, sizes []int, overflow int, isRow bool) {
	weights := make([]float32, len(line))
	for i, c := range line {
		if c.Style.NoShrink {
			continue
		}
		w := c.Style.FlexShrink
		if w <= 0 {
			w = 1
		}
		minS := minAxis(c.Style, isRow)
		if sizes[i] > minS {
			weights[i] = w
		}
	}
	for overflow > 0 {
		sumW := float32(0)
		for _, w := range weights {
			sumW += w
		}
		if sumW <= 0 {
			break
		}
		cuts := distributeErrorDiffusion(overflow, weights)
		took := 0
		for i, c := range line {
			if weights[i] <= 0 || cuts[i] <= 0 {
				continue
			}
			minS := minAxis(c.Style, isRow)
			canTake := max(0, sizes[i]-minS)
			t := min(canTake, cuts[i])
			sizes[i] -= t
			took += t
			if sizes[i] <= minS {
				weights[i] = 0
			}
		}
		overflow -= took
		if took == 0 {
			break
		}
	}
}

// distributeErrorDiffusion splits total into integer buckets proportional to
// weights with exact sum conservation and balanced remainder distribution
// (e.g. 100 / [1,1,1] -> [33, 34, 33]).
func distributeErrorDiffusion(total int, weights []float32) []int {
	out := make([]int, len(weights))
	if total <= 0 {
		return out
	}
	var sum float64
	lastIdx := -1
	for i, w := range weights {
		if w > 0 {
			sum += float64(w)
			lastIdx = i
		}
	}
	if sum <= 0 {
		return out
	}
	assigned := 0
	var acc float64
	for i, w := range weights {
		if w <= 0 {
			continue
		}
		exact := float64(total) * (float64(w) / sum)
		acc += exact
		// Round accumulated position to nearest integer for balanced spread.
		nextAssigned := int(acc + 0.5)
		if nextAssigned > total {
			nextAssigned = total
		}
		out[i] = max(0, nextAssigned-assigned)
		assigned = nextAssigned
	}
	if assigned < total && lastIdx >= 0 {
		out[lastIdx] += total - assigned
	}
	return out
}

func uniformWeights(n int) []float32 {
	w := make([]float32, n)
	for i := range n {
		w[i] = 1
	}
	return w
}

func mainSpec(s Style, isRow bool) SizeSpec {
	if isRow {
		return s.Width
	}
	return s.Height
}

func marginMain(s Style, isRow bool) int {
	if isRow {
		return s.Margin.Horizontal()
	}
	return s.Margin.Vertical()
}

func marginCross(s Style, isRow bool) int {
	if isRow {
		return s.Margin.Vertical()
	}
	return s.Margin.Horizontal()
}

func marginMainPair(s Style, isRow bool) (int, int) {
	if isRow {
		return s.Margin.Left, s.Margin.Right
	}
	return s.Margin.Top, s.Margin.Bottom
}

func marginCrossPair(s Style, isRow bool) (int, int) {
	if isRow {
		return s.Margin.Top, s.Margin.Bottom
	}
	return s.Margin.Left, s.Margin.Right
}

func estimateBaseMain(c *Node, mainAvail, availW, availH int, isRow bool) int {
	spec := mainSpec(c.Style, isRow)
	if c.Style.FlexBasis.Kind != SizeAuto {
		spec = c.Style.FlexBasis
	}
	if spec.Kind == SizeFlex {
		return minAxis(c.Style, isRow)
	}
	return clampAxis(resolveDim(spec, mainAvail, c, isRow, availW, availH), c.Style, isRow)
}

func resolveCrossHint(c *Node, crossAvail, availW, availH int, isRow bool) int {
	spec := c.Style.Width
	if isRow {
		spec = c.Style.Height
	}
	if spec.Kind == SizeAuto && c.Intrinsic == nil {
		return max(1, minAxis(c.Style, !isRow))
	}
	return clampAxis(resolveDim(spec, crossAvail, c, !isRow, availW, availH), c.Style, !isRow)
}

func resolveDim(spec SizeSpec, avail int, n *Node, horizontal bool, availW, availH int) int {
	switch spec.Kind {
	case SizePx:
		return max(0, int(spec.Value))
	case SizePct:
		return max(0, int(float32(avail)*(spec.Value/100)+0.5))
	case SizeAuto:
		if n.Intrinsic != nil {
			iw, ih := n.Measure(availW, availH)
			if horizontal {
				return max(0, iw)
			}
			return max(0, ih)
		}
		return measureContainerDim(n, avail, horizontal, availW, availH)
	default:
		return 0
	}
}

// measureContainerDim computes a pure container Node's natural content size from
// its visible in-flow children (returning 0 for empty containers), matching CSS
// Flexbox auto-sizing so nested VStack/HStack/Box wrappers shrink-wrap cleanly.
func measureContainerDim(n *Node, avail int, horizontal bool, availW, availH int) int {
	if n == nil {
		return 0
	}
	insetH := n.Style.Border.Horizontal() + n.Style.Padding.Horizontal()
	insetV := n.Style.Border.Vertical() + n.Style.Padding.Vertical()
	innerW := max(0, availW-insetH)
	innerH := max(0, availH-insetV)

	flowCount := 0
	isRow := n.Style.Direction.isRow()
	sumAlong := 0
	maxCross := 0
	for _, c := range n.Children {
		if c == nil || c.Style.Hidden || c.Style.Position == PosAbsolute {
			continue
		}
		flowCount++
		cSpec := mainSpec(c.Style, horizontal)
		var cSz int
		if cSpec.Kind == SizeFlex {
			cSz = minAxis(c.Style, horizontal)
		} else {
			cAvail := innerH
			if horizontal {
				cAvail = innerW
			}
			cSz = clampAxis(resolveDim(cSpec, cAvail, c, horizontal, innerW, innerH), c.Style, horizontal)
		}
		cMargin := marginMain(c.Style, horizontal)
		if horizontal == isRow {
			sumAlong += cSz + cMargin
		} else if cSz+cMargin > maxCross {
			maxCross = cSz + cMargin
		}
	}
	inset := insetV
	if horizontal {
		inset = insetH
	}
	if flowCount == 0 {
		return inset
	}
	if horizontal == isRow {
		gap := n.Style.mainGap(isRow) * max(0, flowCount-1)
		return sumAlong + gap + inset
	}
	return maxCross + inset
}

func minAxis(st Style, horizontal bool) int {
	if horizontal {
		return max(0, st.MinW)
	}
	return max(0, st.MinH)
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

// ColumnMeasure centers an editorial reading column inside outer.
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
