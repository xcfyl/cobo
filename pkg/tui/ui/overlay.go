package ui

import (
	"fmt"
	"sort"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/anim"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
)

// Placement selects preferred positioning of an anchored Popover relative to its anchor.
type Placement uint8

const (
	PlaceTopStart Placement = iota
	PlaceTop
	PlaceTopEnd
	PlaceBottomStart
	PlaceBottom
	PlaceBottomEnd
	PlaceLeftStart
	PlaceLeft
	PlaceLeftEnd
	PlaceRightStart
	PlaceRight
	PlaceRightEnd
)

func (p Placement) flip() Placement {
	switch p {
	case PlaceTopStart:
		return PlaceBottomStart
	case PlaceTop:
		return PlaceBottom
	case PlaceTopEnd:
		return PlaceBottomEnd
	case PlaceBottomStart:
		return PlaceTopStart
	case PlaceBottom:
		return PlaceTop
	case PlaceBottomEnd:
		return PlaceTopEnd
	case PlaceLeftStart:
		return PlaceRightStart
	case PlaceLeft:
		return PlaceRight
	case PlaceLeftEnd:
		return PlaceRightEnd
	case PlaceRightStart:
		return PlaceLeftStart
	case PlaceRight:
		return PlaceLeft
	case PlaceRightEnd:
		return PlaceLeftEnd
	default:
		return p
	}
}

func (p Placement) isTop() bool    { return p <= PlaceTopEnd }
func (p Placement) isBottom() bool { return p >= PlaceBottomStart && p <= PlaceBottomEnd }
func (p Placement) isLeft() bool   { return p >= PlaceLeftStart && p <= PlaceLeftEnd }
func (p Placement) isRight() bool  { return p >= PlaceRightStart && p <= PlaceRightEnd }

// PopoverSpec configures Floating UI-style collision-aware positioning inside terminal bounds.
type PopoverSpec struct {
	Anchor       *Node        // Target node to anchor against (ignored if AnchorRect is non-nil)
	AnchorRect   *buffer.Rect // Explicit anchor rectangle (e.g. exact text caret cell)
	Placement    Placement    // Preferred edge/alignment
	Offset       buffer.Point // Cross/main offset in cells
	Flip         bool         // Flip to opposite side when clipped and opposite offers more space
	Shift        bool         // Slide along cross axis to remain inside screen margin
	Margin       int          // Minimum viewport edge margin in cells
	MaxWidth     int          // Optional width cap (0 = unbounded)
	MaxHeight    int          // Optional height cap (0 = unbounded)
	ClampToAvail bool         // Shrink width/height to fit available space on the chosen side
}

// ComputePopoverRect resolves a collision-free rectangle for a floating popup of
// desired size (contentW, contentH) relative to spec's anchor within screen.
func ComputePopoverRect(spec PopoverSpec, contentW, contentH int, screen buffer.Rect) buffer.Rect {
	if screen.Empty() {
		return buffer.Rect{}
	}
	vp := screen.Inset(spec.Margin, spec.Margin, spec.Margin, spec.Margin)
	if vp.Empty() {
		vp = screen
	}
	var anchor buffer.Rect
	switch {
	case spec.AnchorRect != nil:
		anchor = *spec.AnchorRect
	case spec.Anchor != nil:
		anchor = spec.Anchor.Bounds()
	default:
		anchor = buffer.Rect{X: vp.X + vp.W/2, Y: vp.Y + vp.H/2, W: 0, H: 0}
	}

	w := max(1, contentW)
	h := max(1, contentH)
	if spec.MaxWidth > 0 && w > spec.MaxWidth {
		w = spec.MaxWidth
	}
	if spec.MaxHeight > 0 && h > spec.MaxHeight {
		h = spec.MaxHeight
	}

	spaceAbove := max(0, anchor.Y-vp.Y-spec.Offset.Y)
	spaceBelow := max(0, vp.Bottom()-anchor.Bottom()-spec.Offset.Y)
	spaceLeft := max(0, anchor.X-vp.X-spec.Offset.X)
	spaceRight := max(0, vp.Right()-anchor.Right()-spec.Offset.X)

	pl := spec.Placement
	if spec.Flip {
		switch {
		case pl.isTop() && h > spaceAbove && spaceBelow > spaceAbove:
			pl = pl.flip()
		case pl.isBottom() && h > spaceBelow && spaceAbove > spaceBelow:
			pl = pl.flip()
		case pl.isLeft() && w > spaceLeft && spaceRight > spaceLeft:
			pl = pl.flip()
		case pl.isRight() && w > spaceRight && spaceLeft > spaceRight:
			pl = pl.flip()
		}
	}

	if spec.ClampToAvail {
		switch {
		case pl.isTop():
			h = min(h, max(1, spaceAbove))
			w = min(w, vp.W)
		case pl.isBottom():
			h = min(h, max(1, spaceBelow))
			w = min(w, vp.W)
		case pl.isLeft():
			w = min(w, max(1, spaceLeft))
			h = min(h, vp.H)
		case pl.isRight():
			w = min(w, max(1, spaceRight))
			h = min(h, vp.H)
		}
	} else {
		w = min(w, vp.W)
		h = min(h, vp.H)
	}

	var x, y int
	switch pl {
	case PlaceTopStart:
		x, y = anchor.X+spec.Offset.X, anchor.Y-h-spec.Offset.Y
	case PlaceTop:
		x, y = anchor.X+(anchor.W-w)/2+spec.Offset.X, anchor.Y-h-spec.Offset.Y
	case PlaceTopEnd:
		x, y = anchor.Right()-w+spec.Offset.X, anchor.Y-h-spec.Offset.Y
	case PlaceBottomStart:
		x, y = anchor.X+spec.Offset.X, anchor.Bottom()+spec.Offset.Y
	case PlaceBottom:
		x, y = anchor.X+(anchor.W-w)/2+spec.Offset.X, anchor.Bottom()+spec.Offset.Y
	case PlaceBottomEnd:
		x, y = anchor.Right()-w+spec.Offset.X, anchor.Bottom()+spec.Offset.Y
	case PlaceLeftStart:
		x, y = anchor.X-w-spec.Offset.X, anchor.Y+spec.Offset.Y
	case PlaceLeft:
		x, y = anchor.X-w-spec.Offset.X, anchor.Y+(anchor.H-h)/2+spec.Offset.Y
	case PlaceLeftEnd:
		x, y = anchor.X-w-spec.Offset.X, anchor.Bottom()-h+spec.Offset.Y
	case PlaceRightStart:
		x, y = anchor.Right()+spec.Offset.X, anchor.Y+spec.Offset.Y
	case PlaceRight:
		x, y = anchor.Right()+spec.Offset.X, anchor.Y+(anchor.H-h)/2+spec.Offset.Y
	case PlaceRightEnd:
		x, y = anchor.Right()+spec.Offset.X, anchor.Bottom()-h+spec.Offset.Y
	}

	if spec.Shift {
		if x+w > vp.Right() {
			x = vp.Right() - w
		}
		if x < vp.X {
			x = vp.X
		}
		if y+h > vp.Bottom() {
			y = vp.Bottom() - h
		}
		if y < vp.Y {
			y = vp.Y
		}
	}
	return buffer.Rect{X: x, Y: y, W: w, H: h}.Intersect(screen)
}

// OverlayOptions configures a portal entry mounted inside OverlayHost.
type OverlayOptions struct {
	Layer        LayerKind
	ZIndex       int
	Popover      *PopoverSpec // non-nil for anchored popovers; nil fills/centers within screen
	Scrim        bool         // draw translucent backdrop scrim (auto-enabled on LayerModal)
	Shadow       bool         // draw soft drop shadow behind entry bounds
	LightDismiss bool         // clicking outside or pressing Esc closes this overlay
	TrapFocus    bool         // trap Tab focus & restore focus on close
	FadeIn       time.Duration
	OnClose      func(cancelled bool)
}

type overlayEntry struct {
	seq      uint64
	node     *Node
	opts     OverlayOptions
	animKey  string
	rect     buffer.Rect
	closed   bool
}

// OverlayHandle lets callers dismiss a specific mounted portal overlay.
type OverlayHandle struct {
	host  *OverlayHost
	entry *overlayEntry
}

// Close removes the overlay from the host and invokes its OnClose hook once.
func (h OverlayHandle) Close(cancelled bool) {
	if h.host != nil && h.entry != nil {
		h.host.remove(h.entry, cancelled, time.Now())
	}
}

// OverlayHost manages floating portals (popovers, drawers, modals, toasts) sorted by
// (LayerKind, ZIndex, insertion order) with automatic focus scoping and fade tweens.
type OverlayHost struct {
	rt      *Runtime
	entries []*overlayEntry
	nextSeq uint64
}

func newOverlayHost(rt *Runtime) *OverlayHost {
	return &OverlayHost{rt: rt}
}

// Open mounts node as a floating portal according to opts.
func (oh *OverlayHost) Open(node *Node, opts OverlayOptions, tl *anim.Timeline, now time.Time) OverlayHandle {
	if node == nil {
		return OverlayHandle{}
	}
	if opts.Layer == LayerBase {
		opts.Layer = LayerModal
	}
	if opts.Layer == LayerModal {
		if !opts.Scrim {
			opts.Scrim = true
		}
		if !opts.TrapFocus {
			opts.TrapFocus = true
		}
	}
	if opts.TrapFocus && node.focusScope == nil {
		node.focusScope = &FocusScope{Trap: true, RestoreOnUnmount: true}
	}
	oh.nextSeq++
	entry := &overlayEntry{
		seq:     oh.nextSeq,
		node:    node,
		opts:    opts,
		animKey: fmt.Sprintf("ui:overlay:%d", oh.nextSeq),
	}
	oh.entries = append(oh.entries, entry)
	sort.SliceStable(oh.entries, func(i, j int) bool {
		a, b := oh.entries[i], oh.entries[j]
		if a.opts.Layer != b.opts.Layer {
			return a.opts.Layer < b.opts.Layer
		}
		if a.opts.ZIndex != b.opts.ZIndex {
			return a.opts.ZIndex < b.opts.ZIndex
		}
		return a.seq < b.seq
	})
	oh.rt.mountSubtree(node)
	if opts.TrapFocus {
		oh.rt.focus.FocusFirst(node, now)
	}
	if tl != nil && opts.FadeIn > 0 {
		tl.Start(entry.animKey, 0, 1, opts.FadeIn, anim.OutCubic, now)
	}
	oh.rt.invalidate()
	return OverlayHandle{host: oh, entry: entry}
}

// Len reports how many overlays are currently mounted.
func (oh *OverlayHost) Len() int { return len(oh.entries) }

// HasModal reports whether a blocking modal/drawer overlay is currently active.
func (oh *OverlayHost) HasModal() bool {
	for _, e := range oh.entries {
		if e.opts.Layer == LayerModal || e.opts.Layer == LayerDrawer || e.opts.TrapFocus {
			return true
		}
	}
	return false
}

// Top returns the highest-z overlay entry, or nil.
func (oh *OverlayHost) top() *overlayEntry {
	if len(oh.entries) == 0 {
		return nil
	}
	return oh.entries[len(oh.entries)-1]
}

// CloseTop dismisses the top-most overlay if any exist.
func (oh *OverlayHost) CloseTop(cancelled bool, now time.Time) bool {
	top := oh.top()
	if top == nil {
		return false
	}
	oh.remove(top, cancelled, now)
	return true
}

func (oh *OverlayHost) remove(target *overlayEntry, cancelled bool, now time.Time) {
	if target == nil || target.closed {
		return
	}
	for i, e := range oh.entries {
		if e == target {
			target.closed = true
			if !target.rect.Empty() {
				oh.rt.markDamageRect(target.rect)
			}
			if target.opts.Scrim {
				oh.rt.markAllDamage()
			}
			oh.entries = append(oh.entries[:i], oh.entries[i+1:]...)
			oh.rt.unmountSubtreeAt(target.node, now)
			if target.opts.OnClose != nil {
				target.opts.OnClose(cancelled)
			}
			oh.rt.invalidate()
			return
		}
	}
}
