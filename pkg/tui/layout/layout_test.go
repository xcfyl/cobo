package layout

import (
	"testing"

	"cobo.local/agent/pkg/tui/buffer"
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
