package buffer

import (
	"testing"

	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/hitgrid"
	"cobo.local/agent/pkg/tui/text"
)

func TestWideGlyphOrphanCleanup(t *testing.T) {
	pool := text.NewGraphemePool()
	b := New(10, 2, pool)
	b.DrawText(0, 0, 10, "你好世界", color.RGB(255, 255, 255), color.RGB(10, 10, 10), 0)

	// Overwrite right half of '你' (x=1): left half (x=0) must be erased to space.
	b.SetRune(1, 0, 'X', color.RGB(255, 0, 0), color.None, 0)
	if c0 := b.CellAt(0, 0); c0.Text != " " || c0.Width != 1 {
		t.Fatalf("expected orphan left half erased to space, got %+v", c0)
	}
	if c1 := b.CellAt(1, 0); c1.Text != "X" || c1.Width != 1 {
		t.Fatalf("expected 'X' at (1,0), got %+v", c1)
	}

	// Overwrite left half of '好' (x=2): right half (x=3) must become space width 1.
	b.SetRune(2, 0, 'Y', color.RGB(0, 255, 0), color.None, 0)
	if c3 := b.CellAt(3, 0); c3.Text != " " || c3.Width != 1 {
		t.Fatalf("expected orphan right half erased to space, got %+v", c3)
	}

	// Wide glyph clipped at scissor right edge must not spill across clip.
	b.PushScissor(Rect{X: 0, Y: 1, W: 3, H: 1})
	b.DrawText(2, 1, 4, "中", color.RGB(255, 255, 255), color.None, 0)
	b.PopScissor()
	if c3 := b.CellAt(3, 1); c3.Text != " " || c3.Width != 1 {
		t.Fatalf("wide glyph spilled past scissor clip: %+v", c3)
	}
	b.Release()
	if pool.LiveCount() != 0 {
		t.Fatalf("expected zero live pooled glyphs, got %d", pool.LiveCount())
	}
}

func TestScrimOpacityAndHitGridClipping(t *testing.T) {
	b := New(20, 5, nil)
	hg := hitgrid.New(20, 5)
	b.AttachHitGrid(hg)
	b.Clear(color.RGB(100, 120, 140))
	b.DrawText(2, 1, 10, "Hello", color.RGB(240, 240, 240), color.None, 0)

	b.PushOpacity(0.5)
	b.Scrim(b.Bounds(), color.New(0, 0, 0, 200))
	b.PopOpacity()

	c := b.CellAt(2, 1)
	if c.Text != "H" {
		t.Fatalf("scrim should preserve underlying glyph, got %q", c.Text)
	}
	if c.BG.R >= 100 || c.FG.R >= 240 {
		t.Fatalf("scrim should darken both bg and fg: bg=%+v fg=%+v", c.BG, c.FG)
	}

	b.PushScissor(Rect{X: 4, Y: 1, W: 4, H: 2})
	b.RegisterHit(Rect{X: 0, Y: 0, W: 20, H: 5}, 42)
	b.PopScissor()
	if hg.At(3, 1) != 0 || hg.At(4, 1) != 42 || hg.At(7, 2) != 42 || hg.At(8, 2) != 0 {
		t.Fatalf("hitgrid failed to honor scissor clip: (3,1)=%d (4,1)=%d (7,2)=%d (8,2)=%d",
			hg.At(3, 1), hg.At(4, 1), hg.At(7, 2), hg.At(8, 2))
	}
}

func TestExtractTextMergesSoftWrapsAndStaysInsidePane(t *testing.T) {
	b := New(20, 3, nil)
	b.DrawText(0, 0, 10, "你好世界", color.RGB(255, 255, 255), color.None, 0)
	b.DrawText(12, 0, 8, "SIDEBAR", color.RGB(255, 255, 255), color.None, 0)
	b.SetRowWrapped(0, true)
	b.DrawText(0, 1, 10, "继续一行", color.RGB(255, 255, 255), color.None, 0)
	b.DrawText(12, 1, 8, "IGNORE", color.RGB(255, 255, 255), color.None, 0)
	b.SetRowWrapped(1, false)
	b.DrawText(0, 2, 10, "新段落", color.RGB(255, 255, 255), color.None, 0)

	pane := Rect{X: 0, Y: 0, W: 10, H: 3}
	got := b.ExtractText(pane, Point{X: 1, Y: 0}, Point{X: 18, Y: 2})
	want := "你好世界继续一行\n新段落"
	if got != want {
		t.Fatalf("ExtractText = %q, want %q", got, want)
	}
}

func TestPooledGlyphRefCountAcrossCopyAndClear(t *testing.T) {
	pool := text.NewGraphemePool()
	src := New(8, 1, pool)
	dst := New(8, 1, pool)
	src.DrawText(0, 0, 8, "👨‍👩‍👧✍️", color.RGB(255, 255, 255), color.None, 0)
	if pool.LiveCount() != 2 {
		t.Fatalf("expected 2 pooled clusters, got %d", pool.LiveCount())
	}
	dst.CopyFrom(src)
	src.Clear(color.None)
	if pool.LiveCount() != 2 {
		t.Fatalf("dst should keep pooled glyphs alive after src.Clear, got %d", pool.LiveCount())
	}
	dst.Release()
	if pool.LiveCount() != 0 {
		t.Fatalf("expected 0 pooled clusters after both released, got %d", pool.LiveCount())
	}
}
