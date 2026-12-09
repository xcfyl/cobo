package ui

import (
	"math"
	"sort"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
)

// NavMode configures keyboard traversal semantics inside a FocusScope.
type NavMode uint8

const (
	NavLinearTab     NavMode = iota // Tab / Shift+Tab linear focus ring
	NavDirectional2D                // Arrow-key geometric nearest-neighbor navigation
	NavRoving                       // Single Tab stop with arrow navigation managed by widget
)

// FocusScope controls focus trapping, restoration, and scoped shortcuts for a subtree
// (such as a Modal, Drawer, Toolbar, or Form).
type FocusScope struct {
	Trap             bool
	RestoreOnUnmount bool
	Nav              NavMode
	Keymap           *input.Keymap

	saved *Node
}

// FocusManager owns keyboard focus, focus-scope trapping/restoration, spatial 2D
// navigation, and hardware IME cursor arbitration for a Runtime.
type FocusManager struct {
	rt      *Runtime
	focused *Node
	scopes  []*Node // stack of mounted scope owners
}

func newFocusManager(rt *Runtime) *FocusManager {
	return &FocusManager{rt: rt}
}

// Focused returns the currently focused Node, or nil.
func (fm *FocusManager) Focused() *Node { return fm.focused }

// Focus moves keyboard focus to target, firing FocusOut/FocusIn and marking both nodes dirty.
func (fm *FocusManager) Focus(target *Node, now time.Time) bool {
	if target != nil && !target.IsFocusable() {
		return false
	}
	if fm.focused == target {
		return target != nil
	}
	prev := fm.focused
	fm.focused = target
	if prev != nil {
		prev.MarkDirty(DirtyPaint)
		fm.rt.dispatchNodeEvent(nil, prev, 0, FocusOutEvent{Next: target}, now)
	}
	if target != nil {
		target.MarkDirty(DirtyPaint)
		fm.rt.dispatchNodeEvent(nil, target, 0, FocusInEvent{Previous: prev}, now)
	}
	fm.rt.invalidate()
	return true
}

// Blur clears keyboard focus.
func (fm *FocusManager) Blur(now time.Time) {
	fm.Focus(nil, now)
}

// PushScope registers a mounted FocusScope owner onto the scope stack and snapshots
// the previously focused node when RestoreOnUnmount is enabled.
func (fm *FocusManager) PushScope(owner *Node) {
	if owner == nil || owner.focusScope == nil {
		return
	}
	for _, s := range fm.scopes {
		if s == owner {
			return
		}
	}
	if owner.focusScope.RestoreOnUnmount {
		owner.focusScope.saved = fm.focused
	}
	fm.scopes = append(fm.scopes, owner)
}

// PopScope removes owner from the scope stack and restores saved focus if valid.
func (fm *FocusManager) PopScope(owner *Node, now time.Time) {
	if owner == nil || owner.focusScope == nil {
		return
	}
	idx := -1
	for i := len(fm.scopes) - 1; i >= 0; i-- {
		if fm.scopes[i] == owner {
			idx = i
			break
		}
	}
	if idx < 0 {
		return
	}
	saved := owner.focusScope.saved
	owner.focusScope.saved = nil
	fm.scopes = append(fm.scopes[:idx], fm.scopes[idx+1:]...)

	if owner.focusScope.RestoreOnUnmount && saved != nil && saved.IsFocusable() {
		fm.Focus(saved, now)
		return
	}
	fm.ensureFocusValid(now)
}

// activeTrapRoot returns the top-most mounted trapping FocusScope owner, or the main root.
func (fm *FocusManager) activeTrapRoot() *Node {
	for i := len(fm.scopes) - 1; i >= 0; i-- {
		sc := fm.scopes[i]
		if sc.mounted && !sc.style.Hidden && sc.focusScope != nil && sc.focusScope.Trap {
			return sc
		}
	}
	return fm.rt.root
}

func (fm *FocusManager) activeScopeFor(n *Node) *FocusScope {
	for cur := n; cur != nil; cur = cur.parent {
		if cur.focusScope != nil {
			return cur.focusScope
		}
	}
	return nil
}

func (fm *FocusManager) onNodeUnmount(n *Node, now time.Time) {
	if n.focusScope != nil {
		fm.PopScope(n, now)
	}
	if fm.focused == n {
		fm.focused = nil
	}
}

func (fm *FocusManager) ensureFocusValid(now time.Time) {
	if fm.focused != nil && !fm.focused.IsFocusable() {
		fm.Focus(nil, now)
	}
	trap := fm.activeTrapRoot()
	if trap != nil && trap != fm.rt.root {
		if fm.focused == nil || !isDescendantOrSelf(fm.focused, trap) {
			fm.FocusFirst(trap, now)
		}
	}
}

// FocusFirst focuses the first focusable node inside subtree root.
func (fm *FocusManager) FocusFirst(root *Node, now time.Time) bool {
	list := collectFocusable(root)
	if len(list) == 0 {
		return false
	}
	return fm.Focus(list[0], now)
}

// FocusNext advances keyboard focus to the next node in the active focus ring (wrapping).
func (fm *FocusManager) FocusNext(now time.Time) bool {
	return fm.stepLinear(1, now)
}

// FocusPrev moves keyboard focus to the previous node in the active focus ring (wrapping).
func (fm *FocusManager) FocusPrev(now time.Time) bool {
	return fm.stepLinear(-1, now)
}

func (fm *FocusManager) stepLinear(delta int, now time.Time) bool {
	ring := collectFocusable(fm.activeTrapRoot())
	if len(ring) == 0 {
		return false
	}
	curIdx := -1
	for i, n := range ring {
		if n == fm.focused {
			curIdx = i
			break
		}
	}
	if curIdx < 0 {
		if delta < 0 {
			return fm.Focus(ring[len(ring)-1], now)
		}
		return fm.Focus(ring[0], now)
	}
	nextIdx := (curIdx + delta + len(ring)) % len(ring)
	return fm.Focus(ring[nextIdx], now)
}

// FocusDirection moves focus to the closest focusable node along (dx, dy) in 2D space.
func (fm *FocusManager) FocusDirection(dx, dy int, now time.Time) bool {
	if dx == 0 && dy == 0 {
		return false
	}
	ring := collectFocusable(fm.activeTrapRoot())
	if len(ring) == 0 {
		return false
	}
	if fm.focused == nil {
		return fm.Focus(ring[0], now)
	}
	src := fm.focused.bounds
	scx := float64(src.X) + float64(src.W)/2
	scy := float64(src.Y) + float64(src.H)/2

	var best *Node
	bestScore := math.MaxFloat64
	for _, cand := range ring {
		if cand == fm.focused || cand.bounds.Empty() {
			continue
		}
		cx := float64(cand.bounds.X) + float64(cand.bounds.W)/2
		cy := float64(cand.bounds.Y) + float64(cand.bounds.H)/2
		vx, vy := cx-scx, cy-scy
		primary := vx*float64(dx) + vy*float64(dy)
		if primary <= 0 {
			continue
		}
		perp := math.Abs(vx*float64(dy) - vy*float64(dx))
		score := primary + perp*2.5
		if score < bestScore {
			bestScore = score
			best = cand
		}
	}
	if best == nil {
		return false
	}
	return fm.Focus(best, now)
}

// FocusPath returns the chain [root, ..., focused] for diagnostics and DevTools.
func (fm *FocusManager) FocusPath() []*Node {
	if fm.focused == nil {
		return nil
	}
	var path []*Node
	for cur := fm.focused; cur != nil; cur = cur.parent {
		path = append(path, cur)
	}
	for l, r := 0, len(path)-1; l < r; l, r = l+1, r-1 {
		path[l], path[r] = path[r], path[l]
	}
	return path
}

// ResolveCursor queries the focused node's CursorProvider and clips it to its visible bounds.
func (fm *FocusManager) ResolveCursor(ctx *PaintCtx) render.CursorSpec {
	n := fm.focused
	if n == nil || !n.IsFocusable() {
		return render.CursorSpec{}
	}
	cp, ok := n.element.(CursorProvider)
	if !ok {
		return render.CursorSpec{}
	}
	ctx.Node = n
	ctx.Focused = true
	spec := cp.Cursor(ctx)
	if !spec.Visible {
		return render.CursorSpec{}
	}
	if !n.clip.Empty() && !n.clip.Contains(spec.X, spec.Y) {
		return render.CursorSpec{}
	}
	return spec
}

func collectFocusable(root *Node) []*Node {
	if root == nil || root.style.Hidden {
		return nil
	}
	var out []*Node
	var walk func(n *Node)
	walk = func(n *Node) {
		if n == nil || n.style.Hidden || n.disabled {
			return
		}
		if n.focusable && n.mounted && n.tabIndex >= 0 {
			out = append(out, n)
		}
		for _, c := range n.children {
			walk(c)
		}
	}
	walk(root)
	// Preserve tree order for identical tabIndex; explicit positive tabIndex orders first.
	hasExplicit := false
	for _, n := range out {
		if n.tabIndex > 0 {
			hasExplicit = true
			break
		}
	}
	if hasExplicit {
		sort.SliceStable(out, func(i, j int) bool {
			ti, tj := out[i].tabIndex, out[j].tabIndex
			if ti == tj {
				return false
			}
			if ti == 0 {
				return false
			}
			if tj == 0 {
				return true
			}
			return ti < tj
		})
	}
	return out
}

func isDescendantOrSelf(n, ancestor *Node) bool {
	for cur := n; cur != nil; cur = cur.parent {
		if cur == ancestor {
			return true
		}
	}
	return false
}
