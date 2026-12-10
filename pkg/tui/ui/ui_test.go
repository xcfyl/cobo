package ui_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/anim"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/hitgrid"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

type testLabel struct {
	text   string
	paints int
	cursor bool
}

func (l *testLabel) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	return text.StringWidth(l.text, ctx.WidthMode), 1
}

func (l *testLabel) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	l.paints++
	fg := ctx.Theme.TextPrimary
	if ctx.Focused {
		fg = ctx.Theme.Accent
	}
	ctx.Buf.DrawTextTrunc(r.X, r.Y, r.W, l.text, fg, color.None, 0)
}

func (l *testLabel) Cursor(ctx *ui.PaintCtx) render.CursorSpec {
	if !l.cursor {
		return render.CursorSpec{}
	}
	r := ctx.Node.ContentRect()
	return render.CursorSpec{X: r.X + len(l.text), Y: r.Y, Visible: true, Style: render.CursorBar}
}

type testVirtualList struct {
	rows int
}

func (v *testVirtualList) HitSpan() uint32 { return uint32(v.rows) }
func (v *testVirtualList) Measure(_ *ui.MeasureCtx, aw, _ int) (int, int) {
	return aw, v.rows
}
func (v *testVirtualList) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	base := uint32(ctx.Node.ID())
	for i := 0; i < v.rows && i < r.H; i++ {
		rowR := buffer.Rect{X: r.X, Y: r.Y + i, W: r.W, H: 1}
		ctx.Buf.RegisterHit(rowR, base+uint32(i))
		ctx.Buf.DrawText(r.X, r.Y+i, r.W, fmt.Sprintf("row-%d", i), ctx.Theme.TextPrimary, color.None, 0)
	}
}

func TestReactiveCounterAppClickAndZeroLeakUnmount(t *testing.T) {
	count := state.New(0)
	summary := state.Derive(func() string {
		return fmt.Sprintf("Count: %d", count.Get())
	})

	lblEl := &testLabel{}
	lbl := ui.NewNode(lblEl).SetDebugName("Label").Height(layout.Px(1)).Effect(func(n *ui.Node) func() {
		lblEl.text = summary.Get()
		n.MarkDirty(ui.DirtyPaint)
		return nil
	})
	inc := ui.NewNode(&testLabel{text: "[+1]"}).SetDebugName("IncBtn").
		Size(layout.Px(6), layout.Px(1)).Focusable(true).
		On(func(ctx *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress {
				count.Update(func(n int) int { return n + 1 })
				ctx.StopPropagation()
			}
		})

	root := ui.VStack(lbl, inc).SetDebugName("Root").Gap(1)
	rt := ui.NewRuntime(root, theme.Builtins[0])
	h := testkit.New(40, 8, rt, theme.Builtins[0], nil)

	if !strings.Contains(h.PlainText(), "Count: 0") {
		t.Fatalf("expected initial counter text, got:\n%s", h.PlainText())
	}
	// Click [+1] using automatically registered NodeID in HitGrid (zero HitAlloc!).
	b := inc.Bounds()
	h.Click(b.X+1, b.Y)
	h.Click(b.X+1, b.Y)
	if !strings.Contains(h.PlainText(), "Count: 2") {
		t.Fatalf("expected Count: 2 after 2 clicks, got:\n%s", h.PlainText())
	}

	rt.Close()
	if rt.MountedCount() != 0 || count.SubscriberCount() != 0 {
		t.Fatalf("expected zero leaks on Close: mounted=%d subs=%d", rt.MountedCount(), count.SubscriberCount())
	}
}

func TestEventCaptureTargetBubbleHoverAndPointerCapture(t *testing.T) {
	var trace []string
	var hovered, draggedOutside int

	leaf := ui.NewNode(&testLabel{text: "leaf"}).Size(layout.Px(8), layout.Px(2)).
		OnCapture(func(_ *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress {
				trace = append(trace, "leaf:cap")
			}
		}).
		On(func(ctx *ui.EventCtx, ev ui.Event) {
			switch e := ev.(type) {
			case ui.MouseEnterEvent:
				hovered++
			case ui.MouseLeaveEvent:
				hovered--
			case ui.MouseEvent:
				if e.Kind == input.MousePress {
					trace = append(trace, "leaf:target")
					ctx.CapturePointer(ctx.CurrentTarget)
				} else if e.Kind == input.MouseDrag && !ctx.CurrentTarget.Bounds().Contains(e.X, e.Y) {
					draggedOutside++
				}
			}
		})
	mid := ui.Box(leaf).Size(layout.Px(12), layout.Px(3)).
		OnCapture(func(_ *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress {
				trace = append(trace, "mid:cap")
			}
		}).
		On(func(_ *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress {
				trace = append(trace, "mid:bubble")
			}
		})
	root := ui.Box(mid).
		OnCapture(func(_ *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress {
				trace = append(trace, "root:cap")
			}
		}).
		On(func(_ *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress {
				trace = append(trace, "root:bubble")
			}
		})

	rt := ui.NewRuntime(root, theme.Builtins[0])
	h := testkit.New(40, 10, rt, theme.Builtins[0], nil)

	// Press inside leaf (1,0), drag far outside leaf (35, 8), release.
	h.Drag(1, 0, 35, 8)
	want := "[root:cap mid:cap leaf:cap leaf:target mid:bubble root:bubble]"
	if fmt.Sprint(trace) != want {
		t.Fatalf("propagation order = %v, want %s", trace, want)
	}
	if draggedOutside != 1 {
		t.Fatalf("pointer capture failed to forward outside drag, count=%d", draggedOutside)
	}

	// Move pointer off leaf to verify MouseLeave fires.
	h.App.Dispatch(input.MouseEvent{Kind: input.MouseMove, X: 30, Y: 7}, h.Now)
	if hovered != 0 {
		t.Fatalf("expected balanced enter/leave hover count 0, got %d", hovered)
	}
}

func TestFocusTrapRestoreSpatial2DAndCursor(t *testing.T) {
	inpEl := &testLabel{text: "abc", cursor: true}
	inp := ui.NewNode(inpEl).SetDebugName("Input").Size(layout.Px(10), layout.Px(1)).Focusable(true)
	btn := ui.NewNode(&testLabel{text: "Go"}).SetDebugName("Go").Size(layout.Px(6), layout.Px(1)).Focusable(true)
	toolbar := ui.HStack(inp, btn).Gap(2).Height(layout.Px(1)).
		WithFocusScope(&ui.FocusScope{Nav: ui.NavDirectional2D})
	root := ui.VStack(toolbar)

	rt := ui.NewRuntime(root, theme.Builtins[0])
	h := testkit.New(40, 12, rt, theme.Builtins[0], nil)

	rt.Focus().Focus(inp, h.Now)
	h.Render()
	if cur := h.Cursor(); !cur.Visible || cur.X != 3 || cur.Y != 0 {
		t.Fatalf("expected hardware IME cursor at (3,0), got %+v", cur)
	}

	// Spatial 2D Right arrow moves focus from inp -> btn.
	h.Press(input.KeyEvent{Code: input.KeyRight})
	if rt.Focus().Focused() != btn {
		t.Fatalf("expected spatial right focus to btn, got %v", rt.Focus().Focused())
	}
	h.Press(input.KeyEvent{Code: input.KeyLeft})
	if rt.Focus().Focused() != inp {
		t.Fatalf("expected spatial left focus back to inp")
	}

	// Open a modal overlay -> focus automatically moves into modal & traps Tab.
	m1 := ui.NewNode(&testLabel{text: "OK"}).SetDebugName("M1").Size(layout.Px(4), layout.Px(1)).Focusable(true)
	m2 := ui.NewNode(&testLabel{text: "No"}).SetDebugName("M2").Size(layout.Px(4), layout.Px(1)).Focusable(true)
	modal := ui.HStack(m1, m2).SetDebugName("Modal").Size(layout.Px(16), layout.Px(3))
	closed := false
	handle := rt.Overlays().Open(modal, ui.OverlayOptions{
		Layer:        ui.LayerModal,
		LightDismiss: true,
		OnClose:      func(cancelled bool) { closed = cancelled },
	}, nil, h.Now)
	h.Render()
	if rt.Focus().Focused() != m1 {
		t.Fatalf("expected modal to auto-focus m1, got %v", rt.Focus().Focused())
	}
	h.Press(input.KeyEvent{Code: input.KeyTab})
	if rt.Focus().Focused() != m2 {
		t.Fatalf("expected Tab to move to m2")
	}
	h.Press(input.KeyEvent{Code: input.KeyTab})
	if rt.Focus().Focused() != m1 {
		t.Fatalf("expected trapped Tab to wrap inside modal to m1, got %v", rt.Focus().Focused())
	}

	// Closing modal restores focus + IME cursor back to original inp!
	_ = handle
	h.Press(input.KeyEvent{Code: input.KeyEscape})
	if !closed || rt.Overlays().Len() != 0 {
		t.Fatalf("expected Esc light-dismiss on modal: closed=%v len=%d", closed, rt.Overlays().Len())
	}
	if rt.Focus().Focused() != inp {
		t.Fatalf("expected focus restored to inp after modal close, got %v", rt.Focus().Focused())
	}
}

func TestComputePopoverRectFlipShiftAndClamp(t *testing.T) {
	screen := buffer.Rect{W: 40, H: 12}
	// Anchor near top-right: TopStart wants 5 rows above y=1 (only 1 row available) -> flips below,
	// and width 20 at x=32 overflows right edge -> shifts left to x=20.
	anchor := buffer.Rect{X: 32, Y: 1, W: 4, H: 1}
	got := ui.ComputePopoverRect(ui.PopoverSpec{
		AnchorRect:   &anchor,
		Placement:    ui.PlaceTopStart,
		Flip:         true,
		Shift:        true,
		ClampToAvail: true,
	}, 20, 5, screen)
	if got != (buffer.Rect{X: 20, Y: 2, W: 20, H: 5}) {
		t.Fatalf("ComputePopoverRect = %+v, want {20 2 20 5}", got)
	}

	// Clamp height when available space is tighter than content.
	bottomAnchor := buffer.Rect{X: 2, Y: 4, W: 4, H: 1}
	clamped := ui.ComputePopoverRect(ui.PopoverSpec{
		AnchorRect:   &bottomAnchor,
		Placement:    ui.PlaceTopStart,
		Flip:         false,
		ClampToAvail: true,
	}, 15, 20, screen)
	if clamped.H != 4 || clamped.Y != 0 {
		t.Fatalf("expected height clamped to 4 above y=4, got %+v", clamped)
	}
}

func TestWhenAndForEachKeyedReconciliation(t *testing.T) {
	show := state.New(true)
	inner := state.New("v1")
	branch := ui.When(show, func() *ui.Node {
		el := &testLabel{}
		return ui.NewNode(el).Effect(func(n *ui.Node) func() {
			el.text = inner.Get()
			return nil
		})
	})

	items := state.New([]string{"a", "b", "c"})
	built := 0
	list := ui.ForEach(items, func(s string) string { return s }, func(s string, _ int) *ui.Node {
		built++
		return ui.NewNode(&testLabel{text: s}).SetKey(s).Height(layout.Px(1))
	})

	rt := ui.NewRuntime(ui.VStack(branch, list), theme.Builtins[0])
	defer rt.Close()
	if inner.SubscriberCount() != 1 || built != 3 {
		t.Fatalf("unexpected initial state: subs=%d built=%d", inner.SubscriberCount(), built)
	}
	origA := list.Children()[0]
	origAID := origA.ID()

	// Reordering preserves mounted Node pointer & NodeID without rebuilding!
	items.Set([]string{"c", "a", "b"})
	if built != 3 || list.Children()[1] != origA || list.Children()[1].ID() != origAID {
		t.Fatalf("ForEach failed to reuse keyed Node: built=%d id=%d!=%d", built, list.Children()[1].ID(), origAID)
	}

	// Hiding When branch unmounts child and disposes inner signal subscription.
	show.Set(false)
	if inner.SubscriberCount() != 0 {
		t.Fatalf("When leaked inactive branch subscription: %d", inner.SubscriberCount())
	}
}

func TestPaintDamagedSubtreeCullingWithRenderSwap(t *testing.T) {
	headerEl := &testLabel{text: "STATIC HEADER"}
	footerEl := &testLabel{text: "tick 0"}
	header := ui.NewNode(headerEl).Height(layout.Px(1))
	footer := ui.NewNode(footerEl).Height(layout.Px(1))
	root := ui.VStack(header, ui.Spacer(), footer)

	rt := ui.NewRuntime(root, theme.Builtins[0])
	defer rt.Close()
	buf := buffer.New(40, 10, nil)
	buf.AttachHitGrid(hitgrid.New(40, 10))
	diff := render.New(term.Capabilities{TrueColor: true, SyncOutput2026: true})
	tl := anim.NewTimeline()
	now := time.Unix(1, 0)
	var out bytes.Buffer

	// Seed double-buffer pair (frame 1 initializes bufA; frame 2 catches up bufB).
	cur := rt.PaintDamaged(buf, theme.Builtins[0], tl, now, nil)
	_, _, _ = diff.RenderSwap(&out, &buf, cur)
	cur = rt.PaintDamaged(buf, theme.Builtins[0], tl, now, nil)
	_, _, _ = diff.RenderSwap(&out, &buf, cur)

	headerBefore := headerEl.paints
	footerEl.text = "tick 1"
	footer.MarkDirty(ui.DirtyPaint)

	out.Reset()
	cur = rt.PaintDamaged(buf, theme.Builtins[0], tl, now, nil)
	_, st, err := diff.RenderSwap(&out, &buf, cur)
	if err != nil {
		t.Fatal(err)
	}
	if headerEl.paints != headerBefore {
		t.Fatalf("untouched header should have been culled by Damage.Intersects: before=%d after=%d", headerBefore, headerEl.paints)
	}
	if st.ChangedCells == 0 || st.ChangedCells > 40 {
		t.Fatalf("expected tiny single-row footer delta, got %+v", st)
	}
}

func TestSubHitOwnerVirtualRowsAndDevTools(t *testing.T) {
	var clickedSub uint32 = 999
	vl := ui.NewNode(&testVirtualList{rows: 8}).Height(layout.Px(8)).
		On(func(ctx *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress {
				clickedSub = ctx.SubHit
			}
		})
	rt := ui.NewRuntime(ui.VStack(vl), theme.Builtins[0])
	rt.DevTools().Enabled = true
	h := testkit.New(60, 14, rt, theme.Builtins[0], nil)

	h.Click(2, 5)
	if clickedSub != 5 {
		t.Fatalf("expected virtual row subHit=5, got %d", clickedSub)
	}

	// Toggle F12 DevTools HUD in English and switch live to ZhCN.
	h.Press(input.KeyEvent{Code: input.KeyF12})
	if !strings.Contains(h.PlainText(), "DevTools") {
		t.Fatalf("expected English DevTools HUD, got:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "d", Mod: input.ModAlt})
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "b", Mod: input.ModAlt})
	if !rt.DevTools().ShowDamage || !rt.DevTools().ShowBox {
		t.Fatal("expected Alt+d and Alt+b to toggle DevTools overlays")
	}
	rt.SetLocale(i18n.ZhCN)
	h.App.StepFrame(h.Now, true)
	if !strings.Contains(h.PlainText(), "调试面板") {
		t.Fatalf("expected ZhCN DevTools HUD after SetLocale, got:\n%s", h.PlainText())
	}
	if !strings.Contains(h.PlainText(), "SYNC2026=ON") || !strings.Contains(h.PlainText(), "curRst=0") {
		t.Fatalf("expected zero-flicker DevTools probe telemetry, got:\n%s", h.PlainText())
	}
}

func TestSceneAppZeroFlickerDamagedSwapAndAtomicTitle(t *testing.T) {
	headerEl := &testLabel{text: "HEADER"}
	footerEl := &testLabel{text: "tick 0"}
	header := ui.NewNode(headerEl).Height(layout.Px(1))
	footer := ui.NewNode(footerEl).Height(layout.Px(1))
	rt := ui.NewRuntime(ui.VStack(header, ui.Spacer(), footer), theme.Builtins[0])
	defer rt.Close()

	h := testkit.New(50, 8, rt, theme.Builtins[0], nil)
	// Seed second double buffer on frame 2.
	footerEl.text = "tick 1"
	footer.MarkDirty(ui.DirtyPaint)
	h.Render()

	headerBefore := headerEl.paints
	h.Term.ResetWritten()
	footerEl.text = "tick 2"
	footer.MarkDirty(ui.DirtyPaint)
	st := h.Render()

	if headerEl.paints != headerBefore {
		t.Fatalf("scene.App should cull untouched header via PaintDamagedFrame+RenderSwap: before=%d after=%d", headerBefore, headerEl.paints)
	}
	if st.Full || !st.Sync2026 || st.CursorReset {
		t.Fatalf("expected partial zero-flicker frame stats, got %+v", st)
	}
	written := string(h.Term.Written())
	if !strings.HasPrefix(written, "\x1b[?2026h") || !strings.HasSuffix(written, "\x1b[?2026l") {
		t.Fatalf("expected synchronized frame envelope, got %q", written)
	}
}
