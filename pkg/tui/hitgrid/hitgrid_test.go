package hitgrid

import "testing"

func TestGridFillClearRectAndBounds(t *testing.T) {
	g := New(10, 4)
	g.Fill(-2, 1, 6, 2, 7) // clips to x=[0,4), y=[1,3)
	if g.At(0, 1) != 7 || g.At(3, 2) != 7 || g.At(4, 1) != 0 || g.At(-1, 1) != 0 {
		t.Fatalf("unexpected Fill clipping")
	}
	// Fill with id==0 remains a no-op so unregistered widgets never erase parent targets.
	g.Fill(0, 1, 4, 2, 0)
	if g.At(1, 1) != 7 {
		t.Fatalf("Fill with id 0 should be a no-op, got %d", g.At(1, 1))
	}
	// ClearRect explicitly erases only the requested slice.
	g.ClearRect(1, 1, 2, 1)
	if g.At(0, 1) != 7 || g.At(1, 1) != 0 || g.At(2, 1) != 0 || g.At(3, 1) != 7 || g.At(1, 2) != 7 {
		t.Fatalf("ClearRect failed to erase exact slice")
	}
}
