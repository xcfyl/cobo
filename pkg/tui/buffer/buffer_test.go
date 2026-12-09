package buffer

import (
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/hitgrid"
	"github.com/xcfyl/cobo/pkg/tui/text"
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

func TestLinkPoolRefCountSlotReuseAndCopyFrom(t *testing.T) {
	lp := NewLinkPool()
	src := NewWithPools(16, 2, nil, lp)
	dst := NewWithPools(16, 2, nil, lp)

	src.DrawLinkedText(0, 0, 10, "docs", color.RGB(120, 200, 255), color.None, AttrUnderline, "https://example.com/a")
	if lp.ActiveCount() != 1 {
		t.Fatalf("expected 1 active link, got %d", lp.ActiveCount())
	}
	idA := src.LinkIDs()[0]

	dst.CopyFrom(src)
	// Clearing src must preserve the shared pool slot while dst still references it.
	src.Clear(color.None)
	if lp.ActiveCount() != 1 || lp.URL(idA) != "https://example.com/a" {
		t.Fatalf("shared link lost after src.Clear: active=%d url=%q", lp.ActiveCount(), lp.URL(idA))
	}

	// Drawing a different URL into src must allocate a distinct ID rather than colliding with dst.
	src.DrawLinkedText(0, 0, 10, "docs", color.RGB(120, 200, 255), color.None, AttrUnderline, "https://example.com/b")
	idB := src.LinkIDs()[0]
	if idB == idA {
		t.Fatalf("expected distinct link ID while old link retained by dst, both got %d", idA)
	}
	if lp.ActiveCount() != 2 {
		t.Fatalf("expected 2 active links, got %d", lp.ActiveCount())
	}

	// Cross-pool CopyFrom must intern URLs independently without sharing IDs across pools.
	other := New(16, 2, nil)
	other.CopyFrom(src)
	if got := other.CellAt(0, 0).Link; got != "https://example.com/b" {
		t.Fatalf("cross-pool CopyFrom lost link URL, got %q", got)
	}
	other.Release()
	if other.Links().ActiveCount() != 0 {
		t.Fatalf("expected other pool drained, got %d", other.Links().ActiveCount())
	}

	// FillRect must release overwritten hyperlink references.
	src.FillRect(Rect{X: 0, Y: 0, W: 16, H: 1}, color.None)
	if lp.ActiveCount() != 1 {
		t.Fatalf("expected FillRect to release link b, active=%d", lp.ActiveCount())
	}

	dst.Release()
	if lp.ActiveCount() != 0 {
		t.Fatalf("expected 0 active links after release, got %d", lp.ActiveCount())
	}

	// Releasing all links enables slot reuse.
	reused := lp.Intern("https://example.com/c")
	if reused != idA && reused != idB {
		t.Fatalf("expected freed slot reuse (%d or %d), got %d", idA, idB, reused)
	}
	lp.Release(reused)
	if lp.ActiveCount() != 0 {
		t.Fatalf("expected 0 active links after final release, got %d", lp.ActiveCount())
	}
}

func TestUnderlineColorLazyAllocWideGlyphAndClear(t *testing.T) {
	b := New(10, 2, nil)
	if b.UnderlineColors() != nil {
		t.Fatal("expected nil underline color plane before SetUnderlineColor")
	}
	// Passing color.None when plane is absent must remain unallocated.
	b.SetUnderlineColor(0, 0, color.None)
	if b.UnderlineColors() != nil {
		t.Fatal("expected nil underline color plane for color.None no-op")
	}

	b.DrawText(0, 0, 10, "错误", color.RGB(230, 230, 230), color.None, AttrCurlUnderline)
	red := color.RGB(240, 80, 80)
	b.SetUnderlineColor(0, 0, red)
	if got := b.CellAt(0, 0).ULColor; got != red {
		t.Fatalf("lead wide cell ULColor = %+v, want %+v", got, red)
	}
	if got := b.CellAt(1, 0).ULColor; got != red {
		t.Fatalf("continuation wide cell ULColor = %+v, want %+v", got, red)
	}

	b.Clear(color.None)
	if b.UnderlineColors() != nil {
		t.Fatal("expected underline color plane inactive after Clear")
	}
}

func TestDamageBitsetMultiWordUnionAndClearRect(t *testing.T) {
	b := New(40, 140, nil) // > 128 rows exercises 3 uint64 bitset words
	b.ClearDamage()
	if !b.Damage().Empty() || b.Damage().DirtyRowCount() != 0 {
		t.Fatal("expected empty damage after ClearDamage")
	}
	b.SetRune(5, 2, 'A', color.RGB(255, 255, 255), color.None, 0)
	b.SetRune(12, 2, 'B', color.RGB(255, 255, 255), color.None, 0)
	b.SetRune(3, 131, 'Z', color.RGB(255, 255, 255), color.None, 0)

	dmg := b.Damage()
	if dmg.DirtyRowCount() != 2 {
		t.Fatalf("DirtyRowCount = %d, want 2", dmg.DirtyRowCount())
	}
	if x0, x1, ok := dmg.RowSpan(2); !ok || x0 != 5 || x1 != 13 {
		t.Fatalf("row 2 span = (%d,%d,%v), want (5,13,true)", x0, x1, ok)
	}
	if got := dmg.NextDirtyRow(0); got != 2 {
		t.Fatalf("NextDirtyRow(0) = %d, want 2", got)
	}
	if got := dmg.NextDirtyRow(3); got != 131 {
		t.Fatalf("NextDirtyRow(3) = %d, want 131", got)
	}
	if got := dmg.NextDirtyRow(132); got != -1 {
		t.Fatalf("NextDirtyRow(132) = %d, want -1", got)
	}
	if !dmg.Intersects(Rect{X: 10, Y: 0, W: 5, H: 5}) || dmg.Intersects(Rect{X: 0, Y: 50, W: 40, H: 10}) {
		t.Fatal("unexpected Intersects result")
	}

	var prev Damage
	prev.Resize(40, 140)
	prev.Clear()
	prev.MarkSpan(70, 1, 9)
	dmg.Union(&prev)
	if dmg.DirtyRowCount() != 3 || !dmg.RowDirty(70) {
		t.Fatalf("Union failed: count=%d row70=%v", dmg.DirtyRowCount(), dmg.RowDirty(70))
	}

	hg := hitgrid.New(40, 140)
	b.AttachHitGrid(hg)
	b.RegisterHit(Rect{X: 0, Y: 10, W: 20, H: 3}, 99)
	b.ClearDamage()
	b.ClearRect(Rect{X: 4, Y: 10, W: 6, H: 1}, color.RGB(1, 2, 3))
	if hg.At(3, 10) != 99 || hg.At(5, 10) != 0 || hg.At(10, 10) != 99 {
		t.Fatal("ClearRect failed to clear only target HitGrid slice")
	}
	if x0, x1, ok := b.Damage().RowSpan(10); !ok || x0 != 4 || x1 != 10 {
		t.Fatalf("ClearRect damage span = (%d,%d,%v), want (4,10,true)", x0, x1, ok)
	}
}
