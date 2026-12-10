package ui

import (
	"fmt"
	"os"
	"sort"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/anim"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

type hitSpanEntry struct {
	start NodeID
	end   NodeID // exclusive
	node  *Node
}

// Runtime hosts a retained Node tree with automatic Flexbox layout solving,
// HitGrid->NodeID lookup, DOM-grade Capture/Target/Bubble event routing,
// FocusManager, OverlayHost portals, and optional F12 DevTools.
//
// Runtime implements scene.Root, scene.PasteHandler, scene.CursorOwner,
// scene.InterruptHandler, and scene.ThemeChangeHandler so it runs natively
// inside scene.App and pkg/tui/testkit.
type Runtime struct {
	root     *Node
	overlays *OverlayHost
	focus    *FocusManager
	devtools DevTools
	locale   i18n.Bundle
	theme    theme.Theme
	app      *scene.App

	nextID   uint32
	byID     map[NodeID]*Node
	hitSpans []hitSpanEntry
	tickList []*Node

	hoverNode      *Node
	pointerCapture *Node
	lastW, lastH   int
	lastCursor     render.CursorSpec
	lastWidthMode  text.WidthMode

	curDamage       buffer.Damage
	prevFrameDamage buffer.Damage
	paintDamage     buffer.Damage
	pathScratch     []*Node
	dirty           bool
	reducedMotion   bool
	manualMotion    bool

	onInterrupt   func(ctx *scene.Context) bool
	onThemeChange func(ctx *scene.Context, light bool)
	title         string
}

// NewRuntime creates a Runtime and mounts root.
func NewRuntime(root *Node, initialTheme ...theme.Theme) *Runtime {
	th := theme.Builtins[0]
	if len(initialTheme) > 0 {
		th = initialTheme[0]
	}
	rt := &Runtime{
		nextID:        1,
		byID:          make(map[NodeID]*Node, 64),
		locale:        i18n.EnUS,
		theme:         th,
		lastWidthMode: text.WidthUnicode2027,
		dirty:         true,
	}
	rt.focus = newFocusManager(rt)
	rt.overlays = newOverlayHost(rt)
	if root != nil {
		rt.SetRoot(root)
	}
	return rt
}

// AttachApp binds the owning scene.App so asynchronous signals can call Post.
func (rt *Runtime) AttachApp(app *scene.App) { rt.app = app }

// Post schedules fn onto the UI loop thread (executes inline if no App is attached).
func (rt *Runtime) Post(fn func()) {
	if fn == nil {
		return
	}
	if rt.app != nil {
		rt.app.Post(func(_ *scene.Context) { fn() })
		return
	}
	fn()
}

// Root returns the base application root Node.
func (rt *Runtime) Root() *Node { return rt.root }

// Focus returns the Runtime's FocusManager.
func (rt *Runtime) Focus() *FocusManager { return rt.focus }

// Overlays returns the Runtime's OverlayHost for opening popovers, drawers, and modals.
func (rt *Runtime) Overlays() *OverlayHost { return rt.overlays }

// DevTools returns a pointer to the integrated F12 diagnostic HUD.
func (rt *Runtime) DevTools() *DevTools { return &rt.devtools }

// Locale returns the active localization bundle.
func (rt *Runtime) Locale() i18n.Bundle { return rt.locale }

// Theme returns the most recently applied Theme.
func (rt *Runtime) Theme() theme.Theme { return rt.theme }

// SetLocale swaps the active localization bundle and forces full re-layout & repaint.
func (rt *Runtime) SetLocale(b i18n.Bundle) {
	rt.locale = b
	if rt.root != nil {
		rt.markSubtreeDirty(rt.root, DirtyLayout|DirtyPaint)
	}
	for _, ov := range rt.overlays.entries {
		rt.markSubtreeDirty(ov.node, DirtyLayout|DirtyPaint)
	}
	rt.markAllDamage()
	rt.invalidate()
}

// SetRoot replaces the base root Node, cleanly unmounting any previous tree.
func (rt *Runtime) SetRoot(root *Node) {
	if rt.root == root {
		return
	}
	if rt.root != nil {
		rt.unmountSubtree(rt.root)
	}
	rt.root = root
	if root != nil {
		rt.mountSubtree(root)
	}
	rt.markAllDamage()
	rt.invalidate()
}

// Close unmounts the entire tree and all overlays, disposing every reactive Scope.
func (rt *Runtime) Close() {
	for i := len(rt.overlays.entries) - 1; i >= 0; i-- {
		rt.unmountSubtree(rt.overlays.entries[i].node)
	}
	rt.overlays.entries = nil
	if rt.root != nil {
		rt.unmountSubtree(rt.root)
		rt.root = nil
	}
	rt.hoverNode = nil
	rt.pointerCapture = nil
}

// MountedCount returns the number of currently mounted Nodes (useful for leak tests).
func (rt *Runtime) MountedCount() int { return len(rt.byID) }

// NodeByID looks up a mounted Node by its NodeID.
func (rt *Runtime) NodeByID(id NodeID) *Node { return rt.byID[id] }

// ResolveHit maps a raw HitGrid uint32 ID back to its owning (Node, subHitOffset).
func (rt *Runtime) ResolveHit(raw uint32) (*Node, uint32) {
	if raw == 0 {
		return nil, 0
	}
	id := NodeID(raw)
	if n, ok := rt.byID[id]; ok {
		return n, 0
	}
	// Binary search sparse SubHitOwner ranges (used by VirtualList/Table).
	idx := sort.Search(len(rt.hitSpans), func(i int) bool {
		return rt.hitSpans[i].end > id
	})
	if idx < len(rt.hitSpans) && id >= rt.hitSpans[idx].start && id < rt.hitSpans[idx].end {
		return rt.hitSpans[idx].node, uint32(id - rt.hitSpans[idx].start)
	}
	return nil, 0
}

// OnInterrupt installs an optional Ctrl+C interceptor when no modal overlay is active.
func (rt *Runtime) OnInterrupt(fn func(ctx *scene.Context) bool) { rt.onInterrupt = fn }

// OnThemeChange installs an optional handler for DEC mode 2031 theme changes.
func (rt *Runtime) OnThemeChange(fn func(ctx *scene.Context, light bool)) { rt.onThemeChange = fn }

func (rt *Runtime) invalidate() { rt.dirty = true }

func (rt *Runtime) markDamageRect(r buffer.Rect) {
	if !r.Empty() {
		rt.curDamage.MarkRect(r)
	}
}

// MarkAllDamage implements scene.DamagedPainter, forcing the next frame to
// repaint the full viewport and catch up both double buffers cleanly.
func (rt *Runtime) MarkAllDamage() {
	rt.curDamage.MarkAll()
}

func (rt *Runtime) markAllDamage() {
	rt.curDamage.MarkAll()
}

func (rt *Runtime) markSubtreeDirty(n *Node, f DirtyFlags) {
	if n == nil {
		return
	}
	n.dirty |= f
	n.lNode.InvalidateMeasure()
	for _, c := range n.children {
		rt.markSubtreeDirty(c, f)
	}
}

func (rt *Runtime) mountSubtree(n *Node) {
	if n == nil || n.mounted {
		return
	}
	span := uint32(1)
	if so, ok := n.element.(SubHitOwner); ok {
		if s := so.HitSpan(); s > 1 {
			span = s
		}
	}
	id := NodeID(rt.nextID)
	rt.nextID += span
	n.id = id
	n.hitSpan = span
	n.rt = rt
	n.mounted = true
	n.dirty = DirtyLayout | DirtyPaint
	rt.byID[id] = n
	if span > 1 {
		rt.hitSpans = append(rt.hitSpans, hitSpanEntry{start: id, end: id + NodeID(span), node: n})
	}
	if _, ok := n.element.(Tickable); ok {
		rt.tickList = append(rt.tickList, n)
	}
	if n.scope == nil {
		n.scope = state.NewScope()
	} else {
		n.scope.Reset()
	}
	if n.focusScope != nil {
		rt.focus.PushScope(n)
	}
	if lc, ok := n.element.(Lifecycle); ok {
		lc.OnMount(&MountCtx{Runtime: rt, Node: n, Scope: n.scope})
	}
	for _, initFn := range n.effectInits {
		fn := initFn
		n.scope.Effect(func() func() { return fn(n) })
	}
	for _, c := range n.children {
		c.parent = n
		rt.mountSubtree(c)
	}
}

func (rt *Runtime) unmountSubtree(n *Node) {
	rt.unmountSubtreeAt(n, time.Now())
}

func (rt *Runtime) unmountSubtreeAt(n *Node, now time.Time) {
	if n == nil || !n.mounted {
		return
	}
	// Unmount children bottom-up first.
	for _, c := range n.children {
		rt.unmountSubtreeAt(c, now)
	}
	if !n.bounds.Empty() {
		rt.markDamageRect(n.bounds)
	}
	if n.scope != nil {
		n.scope.Dispose()
	}
	if lc, ok := n.element.(Lifecycle); ok {
		lc.OnUnmount()
	}
	if rt.hoverNode == n {
		rt.hoverNode = nil
	}
	if rt.pointerCapture == n {
		rt.pointerCapture = nil
	}
	rt.focus.onNodeUnmount(n, now)
	delete(rt.byID, n.id)
	if n.hitSpan > 1 {
		for i, sp := range rt.hitSpans {
			if sp.node == n {
				rt.hitSpans = append(rt.hitSpans[:i], rt.hitSpans[i+1:]...)
				break
			}
		}
	}
	if _, ok := n.element.(Tickable); ok {
		for i, tn := range rt.tickList {
			if tn == n {
				rt.tickList = append(rt.tickList[:i], rt.tickList[i+1:]...)
				break
			}
		}
	}
	n.mounted = false
	n.id = 0
	n.hitSpan = 0
	n.rt = nil
	n.bounds = buffer.Rect{}
	n.prevBounds = buffer.Rect{}
	n.content = buffer.Rect{}
	n.clip = buffer.Rect{}
}

// Layout resolves Flexbox bounds for the root tree and all active overlay portals
// only when DirtyLayout/DirtyTree is set or viewport dimensions changed.
func (rt *Runtime) Layout(w, h int, th theme.Theme, mode text.WidthMode) {
	if w <= 0 || h <= 0 {
		return
	}
	rt.theme = th
	rt.lastWidthMode = mode
	screen := buffer.Rect{W: w, H: h}
	resized := w != rt.lastW || h != rt.lastH
	if resized {
		rt.lastW, rt.lastH = w, h
		rt.curDamage.Resize(w, h)
		rt.prevFrameDamage.Resize(w, h)
		rt.paintDamage.Resize(w, h)
		rt.curDamage.MarkAll()
	}
	mctx := &MeasureCtx{Theme: th, Locale: rt.locale, WidthMode: mode}

	if rt.root != nil && (resized || rt.root.dirty&(DirtyLayout|DirtyTree) != 0) {
		syncLayoutTree(rt.root, mctx)
		layout.Solve(&rt.root.lNode, screen)
		applyLayoutRects(rt, rt.root)
	}

	for _, ov := range rt.overlays.entries {
		if !resized && ov.node.dirty&(DirtyLayout|DirtyTree) == 0 && ov.opts.Popover == nil {
			continue
		}
		syncLayoutTree(ov.node, mctx)
		target := screen
		if ov.opts.Popover != nil {
			cw, ch := measureOverlayNode(ov.node, mctx, screen.W, screen.H)
			target = ComputePopoverRect(*ov.opts.Popover, cw, ch, screen)
		}
		if ov.rect != target {
			if !ov.rect.Empty() {
				rt.markDamageRect(ov.rect)
			}
			rt.markDamageRect(target)
			ov.rect = target
		}
		layout.Solve(&ov.node.lNode, target)
		applyLayoutRects(rt, ov.node)
	}
}

func measureOverlayNode(n *Node, mctx *MeasureCtx, availW, availH int) (int, int) {
	st := n.style
	w, h := 0, 0
	if n.element != nil {
		w, h = n.lNode.Measure(availW, availH)
	}
	if st.Width.Kind == layout.SizePx {
		w = int(st.Width.Value)
	} else if st.Width.Kind == layout.SizePct {
		w = int(float32(availW)*(st.Width.Value/100) + 0.5)
	} else if w == 0 {
		w = min(availW, max(1, st.MinW))
	}
	if st.Height.Kind == layout.SizePx {
		h = int(st.Height.Value)
	} else if st.Height.Kind == layout.SizePct {
		h = int(float32(availH)*(st.Height.Value/100) + 0.5)
	} else if h == 0 {
		h = min(availH, max(1, st.MinH))
	}
	if st.MaxW > 0 && w > st.MaxW {
		w = st.MaxW
	}
	if st.MaxH > 0 && h > st.MaxH {
		h = st.MaxH
	}
	return max(1, w), max(1, h)
}

func syncLayoutTree(n *Node, mctx *MeasureCtx) {
	ln := &n.lNode
	ln.ID = n.name
	ln.Style = n.style
	if n.element != nil {
		if cm, ok := n.element.(ContainerMeasurer); ok && cm.MeasureFromChildren() {
			ln.Intrinsic = nil
		} else {
			el := n.element
			ln.Intrinsic = func(aw, ah int) (int, int) {
				return el.Measure(mctx, aw, ah)
			}
		}
	} else {
		ln.Intrinsic = nil
	}
	if cap(ln.Children) < len(n.children) {
		ln.Children = make([]*layout.Node, len(n.children))
	} else {
		ln.Children = ln.Children[:len(n.children)]
	}
	for i, c := range n.children {
		syncLayoutTree(c, mctx)
		ln.Children[i] = &c.lNode
	}
}

func applyLayoutRects(rt *Runtime, n *Node) {
	newB := n.lNode.Rect
	if newB != n.bounds {
		if !n.bounds.Empty() {
			rt.markDamageRect(n.bounds)
		}
		if !newB.Empty() {
			rt.markDamageRect(newB)
		}
		n.prevBounds = n.bounds
		n.bounds = newB
		n.dirty |= DirtyPaint
	}
	n.content = n.lNode.ContentRect
	n.dirty &^= DirtyLayout | DirtyTree
	for _, c := range n.children {
		applyLayoutRects(rt, c)
	}
}

// Paint satisfies scene.Root (repaints the full cleared scene.App framebuffer).
func (rt *Runtime) Paint(ctx *scene.Context, screen buffer.Rect) {
	if screen.Empty() {
		return
	}
	rt.syncReducedMotion(ctx)
	if rt.title != "" {
		ctx.SetTitle(rt.title)
	}
	rt.Layout(screen.W, screen.H, ctx.Theme, ctx.Buf.WidthMode())
	rt.devtools.RecordStats(ctx.Stats)

	pctx := &PaintCtx{
		Buf:      ctx.Buf,
		Theme:    ctx.Theme,
		Locale:   rt.locale,
		Timeline: ctx.Timeline,
		Now:      ctx.Now,
		Runtime:  rt,
	}
	if rt.root != nil {
		rt.paintSubtree(pctx, rt.root, nil)
	}
	rt.paintOverlays(pctx, screen)
	rt.lastCursor = rt.focus.ResolveCursor(pctx)

	rt.paintDamage.CopyFrom(&rt.curDamage)
	rt.devtools.paint(ctx.Buf, ctx.Theme, rt.locale, ctx.Stats, rt, &rt.paintDamage)
	rt.prevFrameDamage.Clear()
	rt.curDamage.Clear()
	rt.dirty = false
}

// PaintDamagedFrame satisfies scene.DamagedPainter, performing O(changed)
// 2-frame double-buffered partial repainting driven by scene.App + RenderSwap.
func (rt *Runtime) PaintDamagedFrame(ctx *scene.Context, prevDamage *buffer.Damage) render.CursorSpec {
	if ctx == nil || ctx.Buf == nil || ctx.Buf.Bounds().Empty() {
		return render.CursorSpec{}
	}
	rt.syncReducedMotion(ctx)
	if rt.title != "" {
		ctx.SetTitle(rt.title)
	}
	rt.devtools.RecordStats(ctx.Stats)
	return rt.paintDamagedInternal(ctx.Buf, ctx.Theme, ctx.Timeline, ctx.Now, ctx.Stats, prevDamage)
}

// LastFrameDamage returns the logical damage produced by the previous frame
// (prior to unioning with its own predecessor), suitable for 2-frame double buffering.
func (rt *Runtime) LastFrameDamage() *buffer.Damage { return &rt.prevFrameDamage }

// PaintDamaged performs true 2-frame double-buffered partial repainting: only regions
// covered by (curDamage ∪ prevDamage) are cleared and repainted, culling untouched
// subtrees in O(1). Passing nil for prevDamage automatically uses Runtime's internal
// rolling single-frame damage history so initial full frames never latch forever.
func (rt *Runtime) PaintDamaged(buf *buffer.Buffer, th theme.Theme, tl *anim.Timeline, now time.Time, prevDamage *buffer.Damage) render.CursorSpec {
	return rt.paintDamagedInternal(buf, th, tl, now, render.FrameStats{}, prevDamage)
}

func (rt *Runtime) paintDamagedInternal(buf *buffer.Buffer, th theme.Theme, tl *anim.Timeline, now time.Time, stats render.FrameStats, prevDamage *buffer.Damage) render.CursorSpec {
	if buf == nil || buf.Bounds().Empty() {
		return render.CursorSpec{}
	}
	screen := buf.Bounds()
	rt.Layout(screen.W, screen.H, th, buf.WidthMode())

	if prevDamage == nil {
		prevDamage = &rt.prevFrameDamage
	}
	rt.paintDamage.CopyFrom(&rt.curDamage)
	rt.paintDamage.Union(prevDamage)
	if rt.paintDamage.Empty() && !rt.devtools.Visible {
		rt.prevFrameDamage.Clear()
		rt.dirty = false
		return rt.lastCursor
	}

	if rt.paintDamage.All() || rt.overlays.Len() > 0 || rt.devtools.Visible {
		buf.Clear(th.Canvas)
		rt.paintDamage.MarkAll()
	} else {
		for y := rt.paintDamage.NextDirtyRow(0); y >= 0; y = rt.paintDamage.NextDirtyRow(y + 1) {
			x0, x1, _ := rt.paintDamage.RowSpan(y)
			buf.ClearRect(buffer.Rect{X: x0, Y: y, W: x1 - x0, H: 1}, th.Canvas)
		}
	}

	pctx := &PaintCtx{
		Buf:      buf,
		Theme:    th,
		Locale:   rt.locale,
		Timeline: tl,
		Now:      now,
		Runtime:  rt,
	}
	if rt.root != nil {
		var cull *buffer.Damage
		if !rt.paintDamage.All() {
			cull = &rt.paintDamage
		}
		rt.paintSubtree(pctx, rt.root, cull)
	}
	rt.paintOverlays(pctx, screen)
	rt.lastCursor = rt.focus.ResolveCursor(pctx)
	rt.devtools.paint(buf, th, rt.locale, stats, rt, &rt.paintDamage)
	// Record ONLY this frame's own curDamage (not curDamage ∪ prevDamage) as the
	// predecessor damage for the swapped buffer on the next frame.
	rt.prevFrameDamage.CopyFrom(&rt.curDamage)
	rt.curDamage.Clear()
	rt.dirty = false
	return rt.lastCursor
}

func (rt *Runtime) paintSubtree(pctx *PaintCtx, n *Node, cull *buffer.Damage) {
	if n == nil || n.style.Hidden || n.bounds.Empty() {
		return
	}
	if cull != nil && !cull.Intersects(n.bounds) {
		n.dirty &^= DirtyPaint | DirtyChild
		return
	}
	b := pctx.Buf
	pushedOp := false
	if n.hasOpacity && n.opacity < 1 {
		b.PushOpacity(n.opacity)
		pushedOp = true
	}
	pushedScissor := false
	if n.style.Overflow != layout.OverflowVisible {
		b.PushScissor(n.bounds)
		pushedScissor = true
	}
	n.clip = n.bounds.Intersect(b.Clip())

	if !n.bg.IsNone() {
		b.FillRect(n.bounds, n.bg)
	}
	if n.borderStyle != buffer.BorderNone {
		b.DrawBorder(n.bounds, n.borderStyle, n.borderColor, color.None)
	}
	if n.id != 0 {
		b.RegisterHit(n.bounds, uint32(n.id))
	}
	if n.element != nil {
		pctx.Node = n
		pctx.Focused = rt.focus.Focused() == n
		pctx.Hovered = rt.hoverNode == n
		pctx.Disabled = n.disabled
		n.element.Paint(pctx, n.content)
	}

	// Sort children by ZIndex only when any child specifies a non-zero ZIndex.
	hasZ := false
	for _, c := range n.children {
		if c.style.ZIndex != 0 {
			hasZ = true
			break
		}
	}
	if !hasZ {
		for _, c := range n.children {
			rt.paintSubtree(pctx, c, cull)
		}
	} else {
		ordered := append([]*Node(nil), n.children...)
		sort.SliceStable(ordered, func(i, j int) bool {
			return ordered[i].style.ZIndex < ordered[j].style.ZIndex
		})
		for _, c := range ordered {
			rt.paintSubtree(pctx, c, cull)
		}
	}

	if pushedScissor {
		b.PopScissor()
	}
	if pushedOp {
		b.PopOpacity()
	}
	n.dirty &^= DirtyPaint | DirtyChild
}

func (rt *Runtime) paintOverlays(pctx *PaintCtx, screen buffer.Rect) {
	if len(rt.overlays.entries) == 0 {
		return
	}
	b := pctx.Buf
	for _, ov := range rt.overlays.entries {
		alpha := float32(1)
		if pctx.Timeline != nil && ov.opts.FadeIn > 0 {
			alpha = pctx.Timeline.Value(ov.animKey, 1)
		}
		if alpha < 1 {
			b.PushOpacity(alpha)
		}
		if ov.opts.Scrim {
			b.Scrim(screen, pctx.Theme.Scrim)
			b.RegisterHit(screen, scene.HitScrim)
		}
		if ov.opts.Shadow && !ov.node.bounds.Empty() {
			b.DrawDropShadow(ov.node.bounds, pctx.Theme.Shadow)
		}
		rt.paintSubtree(pctx, ov.node, nil)
		if alpha < 1 {
			b.PopOpacity()
		}
	}
}

// HandleKey satisfies scene.Root with DevTools, FocusScope shortcuts, Capture/Target/Bubble
// delivery, Esc light-dismiss, and automatic Tab / directional focus traversal.
func (rt *Runtime) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if rt.devtools.handleKey(ev) {
		rt.markAllDamage()
		return true
	}

	target := rt.focus.Focused()
	if target == nil {
		if top := rt.overlays.top(); top != nil {
			target = top.node
		} else {
			target = rt.root
		}
	}
	ec := rt.dispatchNodeEvent(ctx, target, 0, KeyEvent{KeyEvent: ev}, ctx.Now)
	if ec.DefaultPrevented() {
		return true
	}

	// Check FocusScope-bound keymap before default navigation.
	for cur := target; cur != nil; cur = cur.parent {
		if cur.focusScope != nil && cur.focusScope.Keymap != nil {
			if act, consumed := cur.focusScope.Keymap.Match(ev, ctx.Now); consumed {
				if act != "" {
					rt.dispatchNodeEvent(ctx, target, 0, ActionEvent{Name: act}, ctx.Now)
				}
				return true
			}
		}
	}

	// Light-dismiss top overlay on Escape if unhandled.
	if ev.Code == input.KeyEscape {
		if top := rt.overlays.top(); top != nil && top.opts.LightDismiss {
			rt.overlays.remove(top, true, ctx.Now)
			return true
		}
	}

	// Built-in focus navigation (Tab / Shift+Tab, plus arrows inside NavDirectional2D scopes).
	if ev.Code == input.KeyTab && ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 {
		if ev.Mod&input.ModShift != 0 {
			return rt.focus.FocusPrev(ctx.Now)
		}
		return rt.focus.FocusNext(ctx.Now)
	}
	if sc := rt.focus.activeScopeFor(target); sc != nil && sc.Nav == NavDirectional2D && ev.Mod == 0 {
		switch ev.Code {
		case input.KeyLeft:
			return rt.focus.FocusDirection(-1, 0, ctx.Now)
		case input.KeyRight:
			return rt.focus.FocusDirection(1, 0, ctx.Now)
		case input.KeyUp:
			return rt.focus.FocusDirection(0, -1, ctx.Now)
		case input.KeyDown:
			return rt.focus.FocusDirection(0, 1, ctx.Now)
		}
	}
	return ec.Handled()
}

// HandleMouse satisfies scene.Root with pointer capture, automatic MouseEnter/MouseLeave
// synthesis, light-dismiss outside clicks, click-to-focus, and Capture/Target/Bubble delivery.
func (rt *Runtime) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	var target *Node
	var subHit uint32
	if rt.pointerCapture != nil && rt.pointerCapture.mounted {
		target = rt.pointerCapture
	} else {
		target, subHit = rt.ResolveHit(hitID)
	}

	// Update hover transition (MouseLeave -> MouseEnter).
	hoverChanged := false
	if rt.pointerCapture == nil && target != rt.hoverNode {
		prev := rt.hoverNode
		rt.hoverNode = target
		if prev != nil && prev.mounted {
			prev.MarkDirty(DirtyPaint)
			rt.dispatchNodeEvent(ctx, prev, 0, MouseLeaveEvent{X: ev.X, Y: ev.Y}, ctx.Now)
		}
		if target != nil && target.mounted {
			target.MarkDirty(DirtyPaint)
			rt.dispatchNodeEvent(ctx, target, 0, MouseEnterEvent{X: ev.X, Y: ev.Y}, ctx.Now)
		}
		hoverChanged = true
	}

	// Light-dismiss click outside top overlay.
	if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft {
		if top := rt.overlays.top(); top != nil && top.opts.LightDismiss {
			if hitID == scene.HitScrim || (target != nil && !isDescendantOrSelf(target, top.node)) || target == nil {
				rt.overlays.remove(top, true, ctx.Now)
				return true
			}
		}
	}

	if target == nil {
		if ev.Kind == input.MouseRelease {
			rt.pointerCapture = nil
		}
		return hoverChanged || rt.devtools.Visible
	}

	// Auto-focus nearest focusable ancestor on left press unless default prevented.
	ec := rt.dispatchNodeEvent(ctx, target, subHit, MouseEvent{MouseEvent: ev}, ctx.Now)
	if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft && !ec.DefaultPrevented() {
		for cur := target; cur != nil; cur = cur.parent {
			if cur.IsFocusable() {
				rt.focus.Focus(cur, ctx.Now)
				break
			}
		}
	}
	if ev.Kind == input.MouseRelease && rt.pointerCapture != nil {
		rt.pointerCapture = nil
	}
	return ec.Handled() || hoverChanged || rt.devtools.Visible
}

// HandlePaste satisfies scene.PasteHandler, routing bracketed paste to the focused node.
func (rt *Runtime) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	target := rt.focus.Focused()
	if target == nil {
		target = rt.root
	}
	return rt.dispatchNodeEvent(ctx, target, 0, PasteEvent{PasteEvent: ev}, ctx.Now).Handled()
}

// HandleInterrupt satisfies scene.InterruptHandler (closes top modal before quitting).
func (rt *Runtime) HandleInterrupt(ctx *scene.Context) bool {
	if top := rt.overlays.top(); top != nil && (top.opts.Layer == LayerModal || top.opts.LightDismiss) {
		rt.overlays.remove(top, true, ctx.Now)
		return true
	}
	if rt.onInterrupt != nil {
		return rt.onInterrupt(ctx)
	}
	return false
}

// HandleThemeChange satisfies scene.ThemeChangeHandler for DEC mode 2031 transitions.
func (rt *Runtime) HandleThemeChange(ctx *scene.Context, light bool) bool {
	if rt.onThemeChange != nil {
		rt.onThemeChange(ctx, light)
	}
	if rt.root != nil {
		rt.dispatchNodeEvent(ctx, rt.root, 0, ThemeChangeEvent{Light: light}, ctx.Now)
	}
	return true
}

// Cursor satisfies scene.CursorOwner.
func (rt *Runtime) Cursor(_ *scene.Context) render.CursorSpec { return rt.lastCursor }

// NeedsTick satisfies scene.Root (returns false when idle -> 0% CPU).
func (rt *Runtime) NeedsTick(now time.Time) bool {
	for _, n := range rt.tickList {
		if n.style.Hidden {
			continue
		}
		if tk, ok := n.element.(Tickable); ok && tk.NeedsTick(now) {
			return true
		}
	}
	return false
}

// SetReducedMotion explicitly enables or disables static reduced-motion rendering.
func (rt *Runtime) SetReducedMotion(on bool) {
	rt.reducedMotion = on
	rt.manualMotion = true
}

// ReducedMotion reports whether pulsing/breathing animations are suppressed.
func (rt *Runtime) ReducedMotion() bool {
	return rt != nil && rt.reducedMotion
}

func (rt *Runtime) syncReducedMotion(ctx *scene.Context) {
	if rt.manualMotion || ctx == nil {
		return
	}
	rt.reducedMotion = (ctx.Timeline != nil && ctx.Timeline.ReducedMotion()) ||
		(!ctx.Caps.SyncOutput2026 && (ctx.Caps.TermProgram != "" || ctx.Caps.InSSH || ctx.Caps.InTmux))
}

// Tick satisfies scene.Root and surfaces programmatic Signal/Focus/Overlay invalidations.
func (rt *Runtime) Tick(ctx *scene.Context) bool {
	rt.syncReducedMotion(ctx)
	changed := rt.dirty
	for _, n := range rt.tickList {
		if n.style.Hidden {
			continue
		}
		if tk, ok := n.element.(Tickable); ok && tk.Tick(ctx.Now) {
			n.MarkDirty(DirtyPaint)
			changed = true
		}
	}
	return changed
}

// Option configures tui/ui.Run.
type Option func(*runConfig)

type runConfig struct {
	title            string
	theme            *theme.Theme
	themeID          string
	autoTheme        bool
	locale           i18n.Bundle
	hasLocale        bool
	devTools         bool
	reducedMotion    bool
	keymap           *input.Keymap
	minFrameInterval *time.Duration
	termOpts         term.Options
}

func WithTitle(t string) Option                 { return func(c *runConfig) { c.title = t } }
func WithTheme(th theme.Theme) Option           { return func(c *runConfig) { c.theme = &th } }
func WithThemeID(id string) Option              { return func(c *runConfig) { c.themeID = id } }
func WithAutoTheme() Option                     { return func(c *runConfig) { c.autoTheme = true } }
func WithLocale(b i18n.Bundle) Option           { return func(c *runConfig) { c.locale = b; c.hasLocale = true } }
func WithDevTools(on bool) Option               { return func(c *runConfig) { c.devTools = on } }
func WithReducedMotion(on bool) Option          { return func(c *runConfig) { c.reducedMotion = on } }
func WithKeymap(km *input.Keymap) Option        { return func(c *runConfig) { c.keymap = km } }
func WithMouse(on bool) Option                  { return func(c *runConfig) { c.termOpts.Mouse = on } }
func WithMouseHover(on bool) Option             { return func(c *runConfig) { c.termOpts.MouseHover = on } }
func WithKittyKeyboard(on bool) Option          { return func(c *runConfig) { c.termOpts.KittyKeyboard = on } }
func WithMinFrameInterval(d time.Duration) Option { return func(c *runConfig) { c.minFrameInterval = &d } }

// Run launches a full interactive terminal session hosting root with crash-safe cleanup.
func Run(root *Node, opts ...Option) (retErr error) {
	cfg := runConfig{termOpts: term.DefaultOptions()}
	for _, fn := range opts {
		if fn != nil {
			fn(&cfg)
		}
	}
	tty, err := term.Open(os.Stdin, os.Stdout)
	if err != nil {
		return fmt.Errorf("open terminal: %w", err)
	}
	caps, err := tty.Enter(cfg.termOpts)
	if err != nil {
		return fmt.Errorf("enter terminal mode: %w", err)
	}
	defer func() {
		_ = tty.Restore()
		if rec := recover(); rec != nil {
			retErr = fmt.Errorf("ui panic (terminal restored): %v", rec)
		}
	}()

	th := theme.Default(caps.LightTheme)
	if cfg.theme != nil {
		th = *cfg.theme
	} else if cfg.themeID != "" {
		if found, ok := theme.ByID(cfg.themeID); ok {
			th = found
		}
	}

	rt := NewRuntime(root, th)
	defer rt.Close()
	rt.title = cfg.title
	rt.devtools.Enabled = cfg.devTools
	if cfg.hasLocale {
		rt.SetLocale(cfg.locale)
	}
	if cfg.autoTheme {
		rt.OnThemeChange(func(ctx *scene.Context, light bool) {
			ctx.SetTheme(theme.Default(light).WithTransparent(ctx.Theme.Transparent))
		})
	}

	app, err := scene.NewApp(tty, rt, th, cfg.keymap)
	if err != nil {
		return err
	}
	rt.AttachApp(app)
	if cfg.minFrameInterval != nil {
		app.SetMinFrameInterval(*cfg.minFrameInterval)
	}
	if cfg.reducedMotion {
		app.Post(func(ctx *scene.Context) { ctx.Timeline.SetReducedMotion(true) })
	}
	return app.Run()
}
