package widget

import (
	"sort"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

// TableColumn defines one column in a virtualized Table[T].
type TableColumn[T any] struct {
	Title    string
	Width    int          // Fixed cell width when > 0
	Flex     float32      // Relative flex weight when Width == 0 (defaults to 1)
	Align    layout.Align // Column text alignment (Start, Center, End)
	Cell     func(T) string
	SortLess func(a, b T) bool
}

// Table is a virtualized, sortable, CJK width-safe data table backed by VirtualList.
type Table[T any] struct {
	cols     []TableColumn[T]
	rawRows  []T
	rows     []T
	keyFn    func(T) string
	sortCol  int
	sortDesc bool
	colW     []int

	root   *ui.Node
	header *ui.Node
	list   *VirtualList[T, string]

	OnActivate func(idx int, row T)
}

// NewTable constructs a virtualized Table with a sticky clickable header row.
func NewTable[T any](cols []TableColumn[T]) *Table[T] {
	tb := &Table[T]{
		cols:    cols,
		sortCol: -1,
		colW:    make([]int, len(cols)),
	}
	hdrEl := &tableHeaderElement[T]{tb: tb}
	tb.header = ui.NewNode(hdrEl).SetDebugName("TableHeader").Height(layout.Px(1))
	tb.list = NewVirtualList[T, string](&tableRowRenderer[T]{tb: tb})
	tb.list.Node().Flex(1).SetDebugName("TableRows").On(func(ctx *ui.EventCtx, ev ui.Event) {
		if ke, ok := ev.(ui.KeyEvent); ok && ke.Code == input.KeyEnter {
			idx := tb.list.Selected()
			if row, ok := tb.list.Item(idx); ok && tb.OnActivate != nil {
				tb.OnActivate(idx, row)
				ctx.StopPropagation()
			}
		}
	})
	tb.root = ui.VStack(tb.header, tb.list.Node()).SetDebugName("Table")
	return tb
}

// Node returns the root ui.Node for mounting inside any layout container.
func (tb *Table[T]) Node() *ui.Node { return tb.root }

// List returns the underlying VirtualList for direct scrolling/selection hooks.
func (tb *Table[T]) List() *VirtualList[T, string] { return tb.list }

// SetRows replaces the table's rows and reapplies the active sort order.
func (tb *Table[T]) SetRows(rows []T, keyFn func(T) string) {
	tb.rawRows = append(tb.rawRows[:0], rows...)
	tb.keyFn = keyFn
	tb.applySort()
}

// SortBy sorts by column index col (toggling ascending/descending when already active).
func (tb *Table[T]) SortBy(col int) {
	if col < 0 || col >= len(tb.cols) || tb.cols[col].SortLess == nil {
		return
	}
	if tb.sortCol == col {
		tb.sortDesc = !tb.sortDesc
	} else {
		tb.sortCol = col
		tb.sortDesc = false
	}
	tb.applySort()
	tb.header.MarkDirty(ui.DirtyPaint)
}

// SortState returns the active sort column (-1 when unsorted) and descending flag.
func (tb *Table[T]) SortState() (col int, desc bool) { return tb.sortCol, tb.sortDesc }

// Rows returns the currently ordered row slice.
func (tb *Table[T]) Rows() []T { return tb.rows }

func (tb *Table[T]) applySort() {
	tb.rows = append(tb.rows[:0], tb.rawRows...)
	if tb.sortCol >= 0 && tb.sortCol < len(tb.cols) {
		less := tb.cols[tb.sortCol].SortLess
		if less != nil {
			desc := tb.sortDesc
			sort.SliceStable(tb.rows, func(i, j int) bool {
				if desc {
					return less(tb.rows[j], tb.rows[i])
				}
				return less(tb.rows[i], tb.rows[j])
			})
		}
	}
	tb.list.SetItems(tb.rows, tb.keyFn)
}

func (tb *Table[T]) computeColWidths(totalW int) []int {
	if len(tb.colW) != len(tb.cols) {
		tb.colW = make([]int, len(tb.cols))
	}
	n := len(tb.cols)
	if n == 0 || totalW <= 0 {
		return tb.colW
	}
	gaps := max(0, n-1)
	avail := max(0, totalW-gaps)
	used := 0
	var flexSum float32
	for i, c := range tb.cols {
		if c.Width > 0 {
			tb.colW[i] = min(c.Width, max(0, avail-used))
			used += tb.colW[i]
		} else {
			w := c.Flex
			if w <= 0 {
				w = 1
			}
			flexSum += w
			tb.colW[i] = 0
		}
	}
	rem := max(0, avail-used)
	if flexSum > 0 && rem > 0 {
		var acc float64
		assigned := 0
		for i, c := range tb.cols {
			if c.Width > 0 {
				continue
			}
			w := c.Flex
			if w <= 0 {
				w = 1
			}
			acc += float64(rem) * (float64(w) / float64(flexSum))
			next := min(rem, int(acc+0.5))
			tb.colW[i] = max(0, next-assigned)
			assigned = next
		}
	}
	return tb.colW
}

func drawAlignedCell(b *buffer.Buffer, x, y, w int, s string, align layout.Align, fg, bg color.RGBA, attr buffer.Attr) {
	if w <= 0 {
		return
	}
	mode := b.WidthMode()
	sw := text.StringWidth(s, mode)
	if sw >= w {
		b.DrawTextTrunc(x, y, w, s, fg, bg, attr)
		return
	}
	dx := 0
	switch align {
	case layout.AlignCenter:
		dx = (w - sw) / 2
	case layout.AlignEnd:
		dx = w - sw
	}
	b.DrawText(x+dx, y, w-dx, s, fg, bg, attr)
}

type tableHeaderElement[T any] struct {
	tb *Table[T]
}

func (h *tableHeaderElement[T]) HitSpan() uint32 {
	return uint32(max(1, len(h.tb.cols)))
}

func (h *tableHeaderElement[T]) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return availW, 1
}

func (h *tableHeaderElement[T]) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	ctx.Buf.FillRect(r, ctx.Theme.Plane)
	widths := h.tb.computeColWidths(r.W)
	base := uint32(ctx.Node.ID())
	cx := r.X
	for i, c := range h.tb.cols {
		cw := widths[i]
		title := c.Title
		fg := ctx.Theme.TextSecondary
		if h.tb.sortCol == i {
			fg = ctx.Theme.Accent
			if h.tb.sortDesc {
				title += " ▼"
			} else {
				title += " ▲"
			}
		}
		if cw > 0 {
			ctx.Buf.RegisterHit(buffer.Rect{X: cx, Y: r.Y, W: cw, H: 1}, base+uint32(i))
			drawAlignedCell(ctx.Buf, cx, r.Y, cw, title, c.Align, fg, color.None, buffer.AttrBold)
		}
		cx += cw + 1
	}
}

func (h *tableHeaderElement[T]) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft {
		return
	}
	col := int(ctx.SubHit)
	if col >= 0 && col < len(h.tb.cols) && h.tb.cols[col].SortLess != nil {
		h.tb.SortBy(col)
		ctx.StopPropagation()
	}
}

type tableRowRenderer[T any] struct {
	tb *Table[T]
}

func (rr *tableRowRenderer[T]) Measure(_ T, _ int, _ *ui.MeasureCtx) int { return 1 }

func (rr *tableRowRenderer[T]) Paint(item T, idx int, r buffer.Rect, st ItemState, ctx *ui.PaintCtx) {
	bg := color.None
	fg := ctx.Theme.TextPrimary
	if st.Selected {
		bg = ctx.Theme.Selected
		fg = ctx.Theme.AccentSoft
	} else if st.Hovered {
		bg = ctx.Theme.Hover
	}
	if !bg.IsNone() {
		ctx.Buf.FillRect(r, bg)
	}
	widths := rr.tb.computeColWidths(r.W)
	cx := r.X
	for i, c := range rr.tb.cols {
		cw := widths[i]
		if cw > 0 && c.Cell != nil {
			drawAlignedCell(ctx.Buf, cx, r.Y, cw, c.Cell(item), c.Align, fg, color.None, 0)
		}
		cx += cw + 1
	}
	_ = idx
}

func (rr *tableRowRenderer[T]) OnClick(item T, idx int, _ uint32, ctx *ui.EventCtx) {
	rr.tb.list.Select(idx)
	if rr.tb.OnActivate != nil {
		rr.tb.OnActivate(idx, item)
	}
	ctx.MarkHandled()
}

// TreeNode represents a hierarchical item inside a virtualized Tree[T].
type TreeNode[T any] struct {
	ID       string
	Label    string
	Tag      string
	Data     T
	Children []*TreeNode[T]
	Expanded bool
}

type flatTreeRow[T any] struct {
	node      *TreeNode[T]
	parentIdx int
	depth     int
	isLast    bool
	prefix    string
}

// Tree renders an expandable hierarchical tree virtualized over VirtualList.
// Supports Left/Right/Enter keyboard navigation and click-to-toggle/activate.
type Tree[T any] struct {
	roots []*TreeNode[T]
	flat  []flatTreeRow[T]
	list  *VirtualList[flatTreeRow[T], string]

	OnSelect   func(node *TreeNode[T])
	OnActivate func(node *TreeNode[T])
}

// NewTree constructs a focusable virtualized Tree[T].
func NewTree[T any]() *Tree[T] {
	tr := &Tree[T]{}
	tr.list = NewVirtualList[flatTreeRow[T], string](&treeRowRenderer[T]{tr: tr})
	tr.list.SetOnSelect(func(_ int, row flatTreeRow[T]) {
		if tr.OnSelect != nil && row.node != nil {
			tr.OnSelect(row.node)
		}
	})
	tr.list.Node().SetDebugName("Tree").OnCapture(func(ctx *ui.EventCtx, ev ui.Event) {
		ke, ok := ev.(ui.KeyEvent)
		if !ok || ke.Mod != 0 {
			return
		}
		idx := tr.list.Selected()
		if idx < 0 || idx >= len(tr.flat) {
			return
		}
		cur := tr.flat[idx]
		switch ke.Code {
		case input.KeyRight:
			if len(cur.node.Children) > 0 {
				if !cur.node.Expanded {
					cur.node.Expanded = true
					tr.Refresh()
				} else if idx+1 < len(tr.flat) {
					tr.list.Select(idx + 1)
				}
				ctx.StopPropagation()
			}
		case input.KeyLeft:
			if len(cur.node.Children) > 0 && cur.node.Expanded {
				cur.node.Expanded = false
				tr.Refresh()
				ctx.StopPropagation()
			} else if cur.parentIdx >= 0 {
				tr.list.Select(cur.parentIdx)
				ctx.StopPropagation()
			}
		case input.KeyEnter:
			if len(cur.node.Children) > 0 {
				cur.node.Expanded = !cur.node.Expanded
				tr.Refresh()
			}
			if tr.OnActivate != nil {
				tr.OnActivate(cur.node)
			}
			ctx.StopPropagation()
		}
	})
	return tr
}

// Node returns the underlying ui.Node.
func (tr *Tree[T]) Node() *ui.Node { return tr.list.Node() }

// SetRoots updates the top-level TreeNodes and refreshes the flattened display list.
func (tr *Tree[T]) SetRoots(roots []*TreeNode[T]) {
	tr.roots = roots
	tr.Refresh()
}

// VisibleCount reports how many flattened rows are currently expanded/visible.
func (tr *Tree[T]) VisibleCount() int { return len(tr.flat) }

// SelectedNode returns the currently focused TreeNode, or nil.
func (tr *Tree[T]) SelectedNode() *TreeNode[T] {
	idx := tr.list.Selected()
	if idx < 0 || idx >= len(tr.flat) {
		return nil
	}
	return tr.flat[idx].node
}

// Select selects visible row index idx.
func (tr *Tree[T]) Select(idx int) { tr.list.Select(idx) }

// Refresh re-flattens expanded nodes while preserving the selected node ID when visible.
func (tr *Tree[T]) Refresh() {
	var prevID string
	if sel := tr.SelectedNode(); sel != nil {
		prevID = sel.ID
	}
	tr.flat = tr.flat[:0]
	var walk func(nodes []*TreeNode[T], parentIdx, depth int, guides string)
	walk = func(nodes []*TreeNode[T], parentIdx, depth int, guides string) {
		for i, n := range nodes {
			if n == nil {
				continue
			}
			isLast := i == len(nodes)-1
			pref := ""
			nextGuides := guides
			if depth > 0 {
				conn := "├─ "
				nextSeg := "│  "
				if isLast {
					conn = "└─ "
					nextSeg = "   "
				}
				pref = guides + conn
				nextGuides = guides + nextSeg
			}
			myIdx := len(tr.flat)
			tr.flat = append(tr.flat, flatTreeRow[T]{
				node:      n,
				parentIdx: parentIdx,
				depth:     depth,
				isLast:    isLast,
				prefix:    pref,
			})
			if n.Expanded && len(n.Children) > 0 {
				walk(n.Children, myIdx, depth+1, nextGuides)
			}
		}
	}
	walk(tr.roots, -1, 0, "")
	tr.list.SetItems(tr.flat, func(r flatTreeRow[T]) string {
		if r.node == nil {
			return ""
		}
		if r.node.ID != "" {
			return r.node.ID
		}
		return r.node.Label
	})
	if prevID != "" {
		for i, r := range tr.flat {
			if r.node != nil && r.node.ID == prevID {
				tr.list.Select(i)
				return
			}
		}
	}
	if len(tr.flat) > 0 && tr.list.Selected() < 0 {
		tr.list.Select(0)
	}
}

type treeRowRenderer[T any] struct {
	tr *Tree[T]
}

func (rr *treeRowRenderer[T]) Measure(_ flatTreeRow[T], _ int, _ *ui.MeasureCtx) int { return 1 }

func (rr *treeRowRenderer[T]) Paint(row flatTreeRow[T], _ int, r buffer.Rect, st ItemState, ctx *ui.PaintCtx) {
	if row.node == nil || r.Empty() {
		return
	}
	bg := color.None
	fg := ctx.Theme.TextPrimary
	if st.Selected {
		bg = ctx.Theme.Selected
		fg = ctx.Theme.Accent
	} else if st.Hovered {
		bg = ctx.Theme.Hover
	}
	if !bg.IsNone() {
		ctx.Buf.FillRect(r, bg)
	}
	cx := r.X
	rem := r.W
	if row.prefix != "" {
		n := ctx.Buf.DrawText(cx, r.Y, rem, row.prefix, ctx.Theme.Rail, color.None, 0)
		cx += n
		rem -= n
	}
	glyph := "  "
	gColor := ctx.Theme.TextMuted
	if len(row.node.Children) > 0 {
		if row.node.Expanded {
			glyph = "▾ "
			gColor = ctx.Theme.Accent
		} else {
			glyph = "▸ "
			gColor = ctx.Theme.TextSecondary
		}
	}
	if rem > 0 {
		n := ctx.Buf.DrawText(cx, r.Y, rem, glyph, gColor, color.None, 0)
		cx += n
		rem -= n
	}
	tagW := 0
	if row.node.Tag != "" {
		tagW = text.StringWidth(row.node.Tag, ctx.Buf.WidthMode()) + 2
	}
	labelW := max(0, rem-tagW)
	if tagW >= rem {
		labelW = rem
		tagW = 0
	}
	ctx.Buf.DrawTextTrunc(cx, r.Y, labelW, strings.TrimSpace(row.node.Label), fg, color.None, 0)
	if tagW > 0 {
		ctx.Buf.DrawText(r.Right()-tagW+1, r.Y, tagW-1, row.node.Tag, ctx.Theme.TextMuted, color.None, 0)
	}
}

func (rr *treeRowRenderer[T]) OnClick(row flatTreeRow[T], idx int, _ uint32, ctx *ui.EventCtx) {
	rr.tr.list.Select(idx)
	if row.node != nil {
		if len(row.node.Children) > 0 {
			row.node.Expanded = !row.node.Expanded
			rr.tr.Refresh()
		}
		if rr.tr.OnActivate != nil {
			rr.tr.OnActivate(row.node)
		}
	}
	ctx.MarkHandled()
}
