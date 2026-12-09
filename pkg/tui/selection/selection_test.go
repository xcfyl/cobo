package selection

import (
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

func TestDragClampAndEdgeAutoScroll(t *testing.T) {
	scope := buffer.Rect{X: 2, Y: 2, W: 10, H: 4}
	var c Controller
	c.Begin(1, scope, buffer.Point{X: 4, Y: 3}, 1, nil)
	if !c.Dragging || c.Active {
		t.Fatalf("expected dragging=true active=false, got %+v", c)
	}
	if d := c.Update(buffer.Point{X: 50, Y: 0}); d != -1 {
		t.Fatalf("expected auto-scroll -1 above top, got %d", d)
	}
	if c.Focus.X != scope.Right()-1 || c.Focus.Y != scope.Y {
		t.Fatalf("expected clamped focus (%d,%d), got %+v", scope.Right()-1, scope.Y, c.Focus)
	}
	if d := c.Update(buffer.Point{X: 0, Y: 99}); d != 1 {
		t.Fatalf("expected auto-scroll +1 below bottom, got %d", d)
	}
	if c.Focus.X != scope.X || c.Focus.Y != scope.Bottom()-1 {
		t.Fatalf("expected clamped focus (%d,%d), got %+v", scope.X, scope.Bottom()-1, c.Focus)
	}
	if d := c.Update(buffer.Point{X: 6, Y: 3}); d != 0 || !c.Active {
		t.Fatalf("expected delta 0 and active=true, got d=%d active=%v", d, c.Active)
	}
}

func TestDoubleClickWordASCIIAndCJK(t *testing.T) {
	pool := text.NewGraphemePool()
	buf := buffer.New(40, 4, pool)
	buf.DrawText(0, 0, 40, "hello world 你好世界 ok", color.MustHex("#ffffff"), color.None, 0)
	scope := buffer.Rect{X: 0, Y: 0, W: 40, H: 4}

	var c Controller
	// Click inside "world"
	c.Begin(1, scope, buffer.Point{X: 8, Y: 0}, 2, buf)
	if got := buf.ExtractText(c.Scope, c.Anchor, c.Focus); got != "world" {
		t.Fatalf("expected %q, got %q", "world", got)
	}
	// Click on the trailing continuation cell of "好" (x=15)
	c.Begin(1, scope, buffer.Point{X: 15, Y: 0}, 2, buf)
	if got := buf.ExtractText(c.Scope, c.Anchor, c.Focus); got != "你好世界" {
		t.Fatalf("expected %q, got %q", "你好世界", got)
	}
}

func TestTripleClickLogicalLineAcrossWrap(t *testing.T) {
	pool := text.NewGraphemePool()
	buf := buffer.New(20, 4, pool)
	buf.DrawText(0, 0, 20, "first", color.MustHex("#ffffff"), color.None, 0)
	buf.DrawText(0, 1, 20, "wrapped_", color.MustHex("#ffffff"), color.None, 0)
	buf.SetRowWrapped(1, true)
	buf.DrawText(0, 2, 20, "sentence", color.MustHex("#ffffff"), color.None, 0)
	buf.DrawText(0, 3, 20, "last", color.MustHex("#ffffff"), color.None, 0)

	scope := buffer.Rect{X: 0, Y: 0, W: 20, H: 4}
	var c Controller
	c.Begin(1, scope, buffer.Point{X: 2, Y: 2}, 3, buf)
	if c.Anchor.Y != 1 || c.Focus.Y != 2 {
		t.Fatalf("expected rows 1..2, got %d..%d", c.Anchor.Y, c.Focus.Y)
	}
	if got := buf.ExtractText(c.Scope, c.Anchor, c.Focus); got != "wrapped_sentence" {
		t.Fatalf("expected rejoined %q, got %q", "wrapped_sentence", got)
	}
}
