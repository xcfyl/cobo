package layout

import (
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
)

func TestFlexAndAbsoluteSolve(t *testing.T) {
	header := &Node{ID: "header", Style: Style{Height: Px(2)}}
	main := &Node{ID: "main", Style: Style{Width: Flex(1)}}
	side := &Node{ID: "side", Style: Style{Width: Px(30)}}
	body := &Node{ID: "body", Style: Style{Direction: Row, Height: Flex(1)}, Children: []*Node{main, side}}
	footer := &Node{ID: "footer", Style: Style{Height: Px(1)}}
	toast := &Node{ID: "toast", Style: Style{Position: PosAbsolute, Top: 1, Left: 80, Width: Px(20), Height: Px(1), ZIndex: 10}}
	root := &Node{ID: "root", Style: Style{Direction: Column}, Children: []*Node{header, body, footer, toast}}

	Solve(root, buffer.Rect{W: 120, H: 40})
	if header.Rect != (buffer.Rect{X: 0, Y: 0, W: 120, H: 2}) {
		t.Fatalf("bad header: %+v", header.Rect)
	}
	if main.Rect != (buffer.Rect{X: 0, Y: 2, W: 90, H: 37}) {
		t.Fatalf("bad main: %+v", main.Rect)
	}
	if side.Rect != (buffer.Rect{X: 90, Y: 2, W: 30, H: 37}) {
		t.Fatalf("bad side: %+v", side.Rect)
	}
	if footer.Rect != (buffer.Rect{X: 0, Y: 39, W: 120, H: 1}) {
		t.Fatalf("bad footer: %+v", footer.Rect)
	}
	if toast.Rect != (buffer.Rect{X: 80, Y: 1, W: 20, H: 1}) {
		t.Fatalf("bad absolute toast: %+v", toast.Rect)
	}
}

func TestErrorDiffusionFlexSumInvariant(t *testing.T) {
	// Across widths 1..250, 3 equal Flex(1) columns must sum to exact width with |w_i - w_j| <= 1.
	for total := 1; total <= 250; total++ {
		c1 := &Node{Style: Style{Width: Flex(1)}}
		c2 := &Node{Style: Style{Width: Flex(1)}}
		c3 := &Node{Style: Style{Width: Flex(1)}}
		root := &Node{Style: Style{Direction: Row}, Children: []*Node{c1, c2, c3}}
		Solve(root, buffer.Rect{W: total, H: 10})
		sum := c1.Rect.W + c2.Rect.W + c3.Rect.W
		if sum != total {
			t.Fatalf("width=%d: sum=%d (%d,%d,%d)", total, sum, c1.Rect.W, c2.Rect.W, c3.Rect.W)
		}
		lo := min(c1.Rect.W, min(c2.Rect.W, c3.Rect.W))
		hi := max(c1.Rect.W, max(c2.Rect.W, c3.Rect.W))
		if hi-lo > 1 {
			t.Fatalf("width=%d: unbalanced shares (%d,%d,%d)", total, c1.Rect.W, c2.Rect.W, c3.Rect.W)
		}
		if c3.Rect.Right() != total {
			t.Fatalf("width=%d: right edge %d != %d", total, c3.Rect.Right(), total)
		}
	}
}

func TestFlexWrapWeightedShrinkAndReverse(t *testing.T) {
	// Wrap 5 chips of width 10 inside width 24 with ColGap=2 -> rows [2, 2, 1].
	chips := make([]*Node, 5)
	for i := range chips {
		chips[i] = &Node{Style: Style{Width: Px(10), Height: Px(1)}}
	}
	bar := &Node{Style: Style{Direction: Row, Wrap: Wrap, ColGap: 2, RowGap: 1}, Children: chips}
	Solve(bar, buffer.Rect{W: 24, H: 10})
	if chips[0].Rect.Y != 0 || chips[1].Rect.Y != 0 || chips[2].Rect.Y != 2 || chips[4].Rect.Y != 4 {
		t.Fatalf("unexpected wrap rows: %d %d %d %d %d",
			chips[0].Rect.Y, chips[1].Rect.Y, chips[2].Rect.Y, chips[3].Rect.Y, chips[4].Rect.Y)
	}

	// Weighted shrink: rigid (NoShrink), shrink=1, shrink=3 overflowing by 40.
	a := &Node{Style: Style{Width: Px(30), NoShrink: true}}
	b := &Node{Style: Style{Width: Px(50), FlexShrink: 1}}
	c := &Node{Style: Style{Width: Px(60), FlexShrink: 3}}
	row := &Node{Style: Style{Direction: Row}, Children: []*Node{a, b, c}}
	Solve(row, buffer.Rect{W: 100, H: 2})
	if a.Rect.W != 30 || b.Rect.W != 40 || c.Rect.W != 30 {
		t.Fatalf("weighted shrink got (%d,%d,%d), want (30,40,30)", a.Rect.W, b.Rect.W, c.Rect.W)
	}

	// RowReverse reverses visual placement.
	r1 := &Node{Style: Style{Width: Px(10)}}
	r2 := &Node{Style: Style{Width: Px(20)}}
	rev := &Node{Style: Style{Direction: RowReverse}, Children: []*Node{r1, r2}}
	Solve(rev, buffer.Rect{W: 40, H: 2})
	if r2.Rect.X != 0 || r1.Rect.X != 20 {
		t.Fatalf("RowReverse got r2.X=%d r1.X=%d, want 0 and 20", r2.Rect.X, r1.Rect.X)
	}
}

func TestTwoSlotMeasureCacheAndGrid(t *testing.T) {
	calls := 0
	n := &Node{
		Intrinsic: func(aw, ah int) (int, int) {
			calls++
			return min(aw, 12), 2
		},
	}
	w1, h1 := n.Measure(80, 24)
	w2, h2 := n.Measure(40, 24)
	w3, h3 := n.Measure(80, 24) // slot 0 cache hit
	if calls != 2 || w1 != 12 || h1 != 2 || w2 != 12 || h2 != 2 || w3 != 12 || h3 != 2 {
		t.Fatalf("measure cache failed: calls=%d", calls)
	}
	n.InvalidateMeasure()
	_, _ = n.Measure(80, 24)
	if calls != 3 {
		t.Fatalf("InvalidateMeasure did not clear cache: calls=%d", calls)
	}

	// 2D Grid with span and auto placement.
	items := []GridItem{
		{Node: &Node{}, ColSpan: 2},
		{Node: &Node{}},
		{Node: &Node{}},
	}
	SolveGrid(buffer.Rect{W: 42, H: 10}, GridStyle{
		Cols:   []Track{TrackPx(12), TrackFr(1)},
		Rows:   []Track{TrackPx(1), TrackFr(1)},
		ColGap: 2,
		RowGap: 1,
	}, items)
	if items[0].Rect != (buffer.Rect{X: 0, Y: 0, W: 42, H: 1}) {
		t.Fatalf("grid header span = %+v", items[0].Rect)
	}
	if items[1].Rect != (buffer.Rect{X: 0, Y: 2, W: 12, H: 8}) || items[2].Rect != (buffer.Rect{X: 14, Y: 2, W: 28, H: 8}) {
		t.Fatalf("grid body cells = %+v, %+v", items[1].Rect, items[2].Rect)
	}
}
