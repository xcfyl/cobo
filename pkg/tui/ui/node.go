// Package ui provides the retained component runtime uniting scene nodes,
// Flexbox/Grid layout, O(1) HitGrid node mapping, Capture/Target/Bubble event
// routing, FocusScope management, collision-aware Popover/Modal overlays,
// fine-grained state.Signal subscriptions, and an integrated F12 DevTools overlay.
package ui

import (
	"time"

	"github.com/xcfyl/cobo/pkg/tui/anim"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

// NodeID uniquely identifies a mounted Node inside a Runtime. HitGrid stores
// uint32(NodeID) directly so pointer routing needs zero manual HitAlloc tables.
type NodeID uint32

// DirtyFlags mark what kind of work a retained Node requires on the next frame.
type DirtyFlags uint8

const (
	DirtyPaint  DirtyFlags = 1 << iota // Repaint this node's bounds
	DirtyLayout                        // Re-measure and re-solve layout
	DirtyTree                          // Child slice mutated
	DirtyChild                         // At least one descendant has DirtyPaint/DirtyLayout/DirtyTree
)

// LayerKind orders floating overlay stacks above the base application tree.
type LayerKind uint8

const (
	LayerBase LayerKind = iota
	LayerSticky
	LayerPopover // Autocomplete menus, dropdowns, tooltips
	LayerDrawer  // Slide-in side panels
	LayerModal   // Blocking dialogs with scrim and focus trap
	LayerToast   // Non-blocking notifications
	LayerDebug   // F12 DevTools overlay
)

// Component is the standard high-level interface for composable reusable UI.
type Component interface {
	Build(ctx *BuildCtx) *Node
}

// BuildCtx provides read-only theme, locale, and runtime hooks during Component.Build.
type BuildCtx struct {
	Runtime *Runtime
	Theme   theme.Theme
	Locale  i18n.Bundle
}

// MeasureCtx provides text measurement and locale context during Element.Measure.
type MeasureCtx struct {
	Theme     theme.Theme
	Locale    i18n.Bundle
	WidthMode text.WidthMode
}

// PaintCtx carries framebuffer, theme, animation, and state information into Element.Paint.
type PaintCtx struct {
	Buf      *buffer.Buffer
	Theme    theme.Theme
	Locale   i18n.Bundle
	Timeline *anim.Timeline
	Now      time.Time
	Node     *Node
	Focused  bool
	Hovered  bool
	Disabled bool
	Runtime  *Runtime
}

// T resolves a localized string using the active Runtime locale bundle.
func (p *PaintCtx) T(key i18n.Key, kv ...any) string {
	return p.Locale.T(key, kv...)
}

// ReducedMotion reports whether animations and breathing pulses should render
// statically (explicitly requested or auto-enabled on terminals without DEC ?2026).
func (p *PaintCtx) ReducedMotion() bool {
	return (p.Timeline != nil && p.Timeline.ReducedMotion()) ||
		(p.Runtime != nil && p.Runtime.ReducedMotion())
}

// MountCtx is delivered to Lifecycle.OnMount when a Node enters a live Runtime.
type MountCtx struct {
	Runtime *Runtime
	Node    *Node
	Scope   *state.Scope
}

// Element implements custom primitive measurement and painting on a Node.
type Element interface {
	Measure(ctx *MeasureCtx, availW, availH int) (w, h int)
	Paint(ctx *PaintCtx, rect buffer.Rect)
}

// ContainerMeasurer is optionally implemented by decorative container Elements
// (such as Card or Panel) that paint chrome around child Nodes and should auto-size
// from their in-flow children via Flexbox measurement instead of calling Measure.
type ContainerMeasurer interface {
	MeasureFromChildren() bool
}

// Lifecycle is optionally implemented by Elements needing mount/unmount hooks.
type Lifecycle interface {
	OnMount(ctx *MountCtx)
	OnUnmount()
}

// EventHandler is optionally implemented by Elements handling routed UI events.
type EventHandler interface {
	OnEvent(ctx *EventCtx, ev Event)
}

// CursorProvider is optionally implemented by focused Elements owning the hardware IME cursor.
type CursorProvider interface {
	Cursor(ctx *PaintCtx) render.CursorSpec
}

// SubHitOwner is optionally implemented by virtualized Elements (e.g. VirtualList, Table)
// that reserve a contiguous range of HitGrid IDs [node.ID, node.ID+HitSpan()) without
// allocating a child Node for every row.
type SubHitOwner interface {
	HitSpan() uint32
}

// Tickable is optionally implemented by Elements driving continuous time-based visuals
// (such as breathing status LEDs or spinners).
type Tickable interface {
	NeedsTick(now time.Time) bool
	Tick(now time.Time) bool
}

type listenerEntry struct {
	capture bool
	fn      func(ctx *EventCtx, ev Event)
}

// Node is the single retained tree primitive combining layout, styling, clipping,
// HitGrid registration, focus metadata, reactive disposal Scope, and event hooks.
type Node struct {
	id      NodeID
	hitSpan uint32
	rt      *Runtime
	mounted bool

	parent   *Node
	children []*Node
	key      string
	name     string

	style       layout.Style
	bg          color.RGBA
	borderStyle buffer.BorderStyle
	borderColor color.RGBA
	opacity     float32 // 0 means unset (treated as 1.0); use hasOpacity for explicit 0
	hasOpacity  bool

	focusable  bool
	disabled   bool
	tabIndex   int
	focusScope *FocusScope

	element     Element
	listeners   []listenerEntry
	effectInits []func(n *Node) func()
	scope       *state.Scope

	dirty      DirtyFlags
	bounds     buffer.Rect
	prevBounds buffer.Rect
	content    buffer.Rect
	clip       buffer.Rect
	lNode      layout.Node
}

// NewNode constructs a retained Node backed by an optional Element.
func NewNode(el Element) *Node {
	return &Node{
		element: el,
		opacity: 1,
		dirty:   DirtyLayout | DirtyPaint,
	}
}

// MountComponent builds c and returns its root Node (safe with nil c).
func MountComponent(ctx *BuildCtx, c Component) *Node {
	if c == nil {
		return NewNode(nil)
	}
	return c.Build(ctx)
}

// Box creates a generic container Node.
func Box(children ...*Node) *Node {
	n := NewNode(nil)
	n.name = "Box"
	n.Add(children...)
	return n
}

// VStack creates a vertical Flexbox container Node.
func VStack(children ...*Node) *Node {
	n := NewNode(nil)
	n.name = "VStack"
	n.style.Direction = layout.Column
	n.Add(children...)
	return n
}

// HStack creates a horizontal Flexbox container Node.
func HStack(children ...*Node) *Node {
	n := NewNode(nil)
	n.name = "HStack"
	n.style.Direction = layout.Row
	n.Add(children...)
	return n
}

// Spacer creates a flexible empty Node that absorbs remaining main-axis space.
func Spacer() *Node {
	n := NewNode(nil)
	n.name = "Spacer"
	n.style.FlexGrow = 1
	n.style.Width = layout.Px(0)
	n.style.Height = layout.Px(0)
	return n
}

// ID returns the Node's assigned Runtime ID (0 while unmounted).
func (n *Node) ID() NodeID { return n.id }

// HitSpan returns how many contiguous HitGrid IDs n owns (at least 1 when mounted).
func (n *Node) HitSpan() uint32 {
	if n.hitSpan == 0 {
		return 1
	}
	return n.hitSpan
}

// Mounted reports whether n is currently attached to a live Runtime.
func (n *Node) Mounted() bool { return n != nil && n.mounted }

// Runtime returns the owning Runtime, or nil if unmounted.
func (n *Node) Runtime() *Runtime {
	if n == nil {
		return nil
	}
	return n.rt
}

// Parent returns n's parent Node (nil for root or unmounted nodes).
func (n *Node) Parent() *Node { return n.parent }

// Children returns n's direct child slice (treat as read-only).
func (n *Node) Children() []*Node { return n.children }

// Element returns n's underlying Element (may be nil for pure containers).
func (n *Node) Element() Element { return n.element }

// Bounds returns n's computed 0-based border-box screen rectangle.
func (n *Node) Bounds() buffer.Rect { return n.bounds }

// ContentRect returns n's inner content rectangle after subtracting Border & Padding.
func (n *Node) ContentRect() buffer.Rect { return n.content }

// Clip returns n's effective clipped rectangle from the most recent Paint pass.
func (n *Node) Clip() buffer.Rect { return n.clip }

// LayoutStyle returns a copy of n's current layout.Style.
func (n *Node) LayoutStyle() layout.Style { return n.style }

// DebugName returns n's diagnostic label (used by F12 DevTools).
func (n *Node) DebugName() string {
	if n.name != "" {
		return n.name
	}
	if n.key != "" {
		return n.key
	}
	return "Node"
}

// Key returns n's reconciliation key.
func (n *Node) Key() string { return n.key }

// IsFocusable reports whether n can currently receive keyboard focus.
func (n *Node) IsFocusable() bool {
	return n != nil && n.mounted && n.focusable && !n.disabled && !n.style.Hidden
}

// IsDisabled reports whether n is disabled.
func (n *Node) IsDisabled() bool { return n != nil && n.disabled }

// IsHidden reports whether n is hidden from layout, paint, and focus.
func (n *Node) IsHidden() bool { return n != nil && n.style.Hidden }

// IsFocused reports whether n currently holds keyboard focus in its Runtime.
func (n *Node) IsFocused() bool {
	return n != nil && n.rt != nil && n.rt.focus.Focused() == n
}

// IsHovered reports whether the pointer currently rests over n in its Runtime.
func (n *Node) IsHovered() bool {
	return n != nil && n.rt != nil && n.rt.hoverNode == n
}

// Dirty returns n's active DirtyFlags bitmask.
func (n *Node) Dirty() DirtyFlags { return n.dirty }

// MarkDirty flags n with f and bubbles DirtyChild up ancestors in O(depth),
// stopping early when an ancestor already carries the propagated bits.
func (n *Node) MarkDirty(f DirtyFlags) {
	if n == nil || f == 0 {
		return
	}
	if f&(DirtyLayout|DirtyTree) != 0 {
		n.lNode.InvalidateMeasure()
	}
	n.dirty |= f
	if f&DirtyPaint != 0 && n.rt != nil && !n.bounds.Empty() {
		n.rt.markDamageRect(n.bounds)
	}
	prop := DirtyChild
	if f&(DirtyLayout|DirtyTree) != 0 {
		prop |= DirtyLayout
	}
	for p := n.parent; p != nil; p = p.parent {
		if p.dirty&prop == prop {
			break
		}
		if prop&DirtyLayout != 0 {
			p.lNode.InvalidateMeasure()
		}
		p.dirty |= prop
	}
	if n.rt != nil {
		n.rt.invalidate()
	}
}

// Add appends non-nil children to n, detaching them from any prior parent.
func (n *Node) Add(children ...*Node) *Node {
	changed := false
	for _, c := range children {
		if c == nil || c == n {
			continue
		}
		if c.parent != nil {
			c.parent.Remove(c)
		}
		c.parent = n
		n.children = append(n.children, c)
		if n.mounted && n.rt != nil {
			n.rt.mountSubtree(c)
		}
		changed = true
	}
	if changed {
		n.MarkDirty(DirtyTree | DirtyLayout | DirtyPaint)
	}
	return n
}

// Remove detaches child from n and unmounts its subtree (disposing all reactive scopes).
func (n *Node) Remove(child *Node) *Node {
	if child == nil || child.parent != n {
		return n
	}
	for i, c := range n.children {
		if c == child {
			if n.mounted && n.rt != nil {
				n.rt.unmountSubtree(c)
			}
			c.parent = nil
			copy(n.children[i:], n.children[i+1:])
			n.children[len(n.children)-1] = nil
			n.children = n.children[:len(n.children)-1]
			n.MarkDirty(DirtyTree | DirtyLayout | DirtyPaint)
			break
		}
	}
	return n
}

// ClearChildren unmounts and removes all children of n.
func (n *Node) ClearChildren() *Node {
	if len(n.children) == 0 {
		return n
	}
	for i, c := range n.children {
		if n.mounted && n.rt != nil {
			n.rt.unmountSubtree(c)
		}
		c.parent = nil
		n.children[i] = nil
	}
	n.children = n.children[:0]
	n.MarkDirty(DirtyTree | DirtyLayout | DirtyPaint)
	return n
}

// SetChildren replaces n's children while preserving already-mounted instances
// that remain in next (avoiding unnecessary unmount/remount or focus loss).
func (n *Node) SetChildren(next []*Node) *Node {
	keep := make(map[*Node]bool, len(next))
	filtered := make([]*Node, 0, len(next))
	for _, c := range next {
		if c == nil || c == n || keep[c] {
			continue
		}
		keep[c] = true
		filtered = append(filtered, c)
	}
	for _, old := range n.children {
		if !keep[old] {
			if n.mounted && n.rt != nil {
				n.rt.unmountSubtree(old)
			}
			old.parent = nil
		}
	}
	for _, c := range filtered {
		if c.parent != nil && c.parent != n {
			c.parent.Remove(c)
		}
		c.parent = n
		if n.mounted && n.rt != nil && !c.mounted {
			n.rt.mountSubtree(c)
		}
	}
	n.children = filtered
	n.MarkDirty(DirtyTree | DirtyLayout | DirtyPaint)
	return n
}

// Chainable declarative builders.

func (n *Node) SetKey(k string) *Node               { n.key = k; return n }
func (n *Node) SetDebugName(name string) *Node      { n.name = name; return n }
func (n *Node) SetStyle(s layout.Style) *Node       { n.style = s; n.MarkDirty(DirtyLayout | DirtyPaint); return n }
func (n *Node) Direction(d layout.Direction) *Node  { n.style.Direction = d; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Wrap(w layout.WrapMode) *Node        { n.style.Wrap = w; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Overflow(o layout.Overflow) *Node    { n.style.Overflow = o; n.MarkDirty(DirtyPaint); return n }
func (n *Node) Position(p layout.Position) *Node    { n.style.Position = p; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Width(s layout.SizeSpec) *Node       { n.style.Width = s; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Height(s layout.SizeSpec) *Node      { n.style.Height = s; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Size(w, h layout.SizeSpec) *Node     { n.style.Width = w; n.style.Height = h; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Flex(w float32) *Node {
	n.style.FlexGrow = w
	if w > 0 {
		n.style.FlexBasis = layout.Px(0)
	}
	n.MarkDirty(DirtyLayout)
	return n
}
func (n *Node) Shrink(w float32) *Node              { n.style.FlexShrink = w; n.style.NoShrink = false; n.MarkDirty(DirtyLayout); return n }
func (n *Node) NoShrink() *Node                     { n.style.NoShrink = true; n.MarkDirty(DirtyLayout); return n }
func (n *Node) MinSize(w, h int) *Node              { n.style.MinW = w; n.style.MinH = h; n.MarkDirty(DirtyLayout); return n }
func (n *Node) MaxSize(w, h int) *Node              { n.style.MaxW = w; n.style.MaxH = h; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Padding(in layout.Insets) *Node      { n.style.Padding = in; n.MarkDirty(DirtyLayout | DirtyPaint); return n }
func (n *Node) Margin(in layout.Insets) *Node       { n.style.Margin = in; n.MarkDirty(DirtyLayout | DirtyPaint); return n }
func (n *Node) Gap(g int) *Node                     { n.style.Gap = g; n.MarkDirty(DirtyLayout); return n }
func (n *Node) RowGap(g int) *Node                  { n.style.RowGap = g; n.MarkDirty(DirtyLayout); return n }
func (n *Node) ColGap(g int) *Node                  { n.style.ColGap = g; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Align(a layout.Align) *Node          { n.style.Align = a; n.MarkDirty(DirtyLayout); return n }
func (n *Node) AlignSelf(a layout.AlignSelf) *Node  { n.style.AlignSelf = a; n.MarkDirty(DirtyLayout); return n }
func (n *Node) Justify(j layout.Justify) *Node      { n.style.Justify = j; n.MarkDirty(DirtyLayout); return n }
func (n *Node) ZIndex(z int) *Node                  { n.style.ZIndex = z; n.MarkDirty(DirtyPaint); return n }
func (n *Node) BG(c color.RGBA) *Node               { n.bg = c; n.MarkDirty(DirtyPaint); return n }
func (n *Node) TabIndex(idx int) *Node              { n.tabIndex = idx; return n }
func (n *Node) Focusable(on bool) *Node             { n.focusable = on; return n }
func (n *Node) WithFocusScope(sc *FocusScope) *Node { n.focusScope = sc; return n }

// Border sets the drawn border glyph style, color, and matching 1-cell border insets.
func (n *Node) Border(style buffer.BorderStyle, fg color.RGBA) *Node {
	n.borderStyle = style
	n.borderColor = fg
	switch style {
	case buffer.BorderNone:
		n.style.Border = layout.Insets{}
	case buffer.BorderLeftRail, buffer.BorderLeftThin:
		n.style.Border = layout.Insets{Left: 1}
	case buffer.BorderHairlineTB:
		n.style.Border = layout.Insets{Top: 1, Bottom: 1}
	default:
		n.style.Border = layout.PadAll(1)
	}
	n.MarkDirty(DirtyLayout | DirtyPaint)
	return n
}

// Opacity sets the node's compositing alpha in [0, 1].
func (n *Node) Opacity(alpha float32) *Node {
	if alpha < 0 {
		alpha = 0
	} else if alpha > 1 {
		alpha = 1
	}
	n.opacity = alpha
	n.hasOpacity = true
	n.MarkDirty(DirtyPaint)
	return n
}

// Hidden toggles visibility, releasing focus cleanly if the hidden subtree held it.
func (n *Node) Hidden(on bool) *Node {
	if n.style.Hidden == on {
		return n
	}
	if on && n.rt != nil && !n.bounds.Empty() {
		n.rt.markDamageRect(n.bounds)
	}
	n.style.Hidden = on
	if on && n.rt != nil {
		n.rt.focus.ensureFocusValid(time.Now())
	}
	n.MarkDirty(DirtyLayout | DirtyPaint)
	return n
}

// Disabled toggles interactive availability.
func (n *Node) Disabled(on bool) *Node {
	if n.disabled == on {
		return n
	}
	n.disabled = on
	if on && n.rt != nil {
		n.rt.focus.ensureFocusValid(time.Now())
	}
	n.MarkDirty(DirtyPaint)
	return n
}

// On attaches a Target/Bubble phase event listener to n.
func (n *Node) On(fn func(ctx *EventCtx, ev Event)) *Node {
	if fn != nil {
		n.listeners = append(n.listeners, listenerEntry{capture: false, fn: fn})
	}
	return n
}

// OnCapture attaches a Capture phase event listener to n.
func (n *Node) OnCapture(fn func(ctx *EventCtx, ev Event)) *Node {
	if fn != nil {
		n.listeners = append(n.listeners, listenerEntry{capture: true, fn: fn})
	}
	return n
}

// Effect binds a reactive state.Effect to n's mounted lifetime. Subscriptions are
// automatically created on mount and disposed on unmount (zero memory leaks).
func (n *Node) Effect(fn func(n *Node) func()) *Node {
	if fn == nil {
		return n
	}
	n.effectInits = append(n.effectInits, fn)
	if n.mounted && n.scope != nil {
		n.scope.Effect(func() func() { return fn(n) })
	}
	return n
}

// When builds a reactive container Node that mounts thenFn() when cond is true or
// optional elseFn() when false, automatically unmounting the inactive branch.
func When(cond state.Readonly[bool], thenFn func() *Node, elseFn ...func() *Node) *Node {
	slot := Box().SetDebugName("When")
	var alt func() *Node
	if len(elseFn) > 0 {
		alt = elseFn[0]
	}
	var initialized bool
	var lastVal bool
	slot.Effect(func(n *Node) func() {
		cur := cond.Get()
		if initialized && cur == lastVal {
			return nil
		}
		initialized = true
		lastVal = cur
		var child *Node
		if cur && thenFn != nil {
			child = thenFn()
		} else if !cur && alt != nil {
			child = alt()
		}
		if child == nil {
			n.ClearChildren()
		} else {
			n.SetChildren([]*Node{child})
		}
		return nil
	})
	return slot
}

// ForEach reconciles keyed child Nodes against a reactive slice signal, reusing
// existing mounted Nodes across reorders and updates to preserve focus and animations.
func ForEach[T any, K comparable](items state.Readonly[[]T], keyFn func(T) K, buildFn func(item T, idx int) *Node) *Node {
	container := VStack().SetDebugName("ForEach")
	byKey := make(map[K]*Node)
	container.Effect(func(n *Node) func() {
		list := items.Get()
		nextMap := make(map[K]*Node, len(list))
		nextNodes := make([]*Node, 0, len(list))
		for i, it := range list {
			k := keyFn(it)
			child, ok := byKey[k]
			if !ok {
				child = buildFn(it, i)
			}
			if child != nil {
				nextMap[k] = child
				nextNodes = append(nextNodes, child)
			}
		}
		byKey = nextMap
		n.SetChildren(nextNodes)
		return nil
	})
	return container
}
