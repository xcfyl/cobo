package ui

import (
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

// EventPhase identifies the current stage of DOM-style event propagation.
type EventPhase uint8

const (
	PhaseCapture EventPhase = iota + 1 // Root -> ... -> Parent
	PhaseTarget                        // Target node itself
	PhaseBubble                        // Parent -> ... -> Root
)

// Event is implemented by all UI events routed through a Runtime tree.
type Event interface {
	uiEvent()
	bubbles() bool
}

// KeyEvent wraps a decoded keyboard event targeted at the focused Node.
type KeyEvent struct{ input.KeyEvent }

func (KeyEvent) uiEvent()      {}
func (KeyEvent) bubbles() bool { return true }

// MouseEvent wraps a decoded pointer press/release/drag/move/wheel event.
type MouseEvent struct{ input.MouseEvent }

func (MouseEvent) uiEvent()      {}
func (MouseEvent) bubbles() bool { return true }

// MouseEnterEvent fires on a Node when the pointer enters its bounds (non-bubbling).
type MouseEnterEvent struct{ X, Y int }

func (MouseEnterEvent) uiEvent()      {}
func (MouseEnterEvent) bubbles() bool { return false }

// MouseLeaveEvent fires on a Node when the pointer leaves its bounds (non-bubbling).
type MouseLeaveEvent struct{ X, Y int }

func (MouseLeaveEvent) uiEvent()      {}
func (MouseLeaveEvent) bubbles() bool { return false }

// PasteEvent wraps an atomic bracketed paste payload targeted at the focused Node.
type PasteEvent struct{ input.PasteEvent }

func (PasteEvent) uiEvent()      {}
func (PasteEvent) bubbles() bool { return true }

// ResizeEvent signals a terminal viewport dimension change (non-bubbling).
type ResizeEvent struct{ input.ResizeEvent }

func (ResizeEvent) uiEvent()      {}
func (ResizeEvent) bubbles() bool { return false }

// FocusEvent reports OS terminal window focus gain/loss (non-bubbling).
type FocusEvent struct{ input.FocusEvent }

func (FocusEvent) uiEvent()      {}
func (FocusEvent) bubbles() bool { return false }

// FocusInEvent fires on a Node when it acquires keyboard focus (non-bubbling).
type FocusInEvent struct{ Previous *Node }

func (FocusInEvent) uiEvent()      {}
func (FocusInEvent) bubbles() bool { return false }

// FocusOutEvent fires on a Node when it loses keyboard focus (non-bubbling).
type FocusOutEvent struct{ Next *Node }

func (FocusOutEvent) uiEvent()      {}
func (FocusOutEvent) bubbles() bool { return false }

// ThemeChangeEvent reports a host terminal dark/light change via DEC mode 2031.
type ThemeChangeEvent struct{ Light bool }

func (ThemeChangeEvent) uiEvent()      {}
func (ThemeChangeEvent) bubbles() bool { return false }

// ActionEvent carries a resolved named shortcut action from a FocusScope or global Keymap.
type ActionEvent struct{ Name string }

func (ActionEvent) uiEvent()      {}
func (ActionEvent) bubbles() bool { return true }

// EventCtx provides propagation controls and runtime utilities during event handling.
type EventCtx struct {
	Phase         EventPhase
	Target        *Node
	CurrentTarget *Node
	SubHit        uint32 // offset within SubHitOwner's range (0 for normal nodes)
	Now           time.Time
	Runtime       *Runtime

	sceneCtx      *scene.Context
	stopProp      bool
	stopImmediate bool
	preventDef    bool
	handled       bool
}

// StopPropagation halts further propagation after the current node finishes.
func (c *EventCtx) StopPropagation() {
	c.stopProp = true
	c.handled = true
}

// StopImmediatePropagation halts all remaining listeners even on the current node.
func (c *EventCtx) StopImmediatePropagation() {
	c.stopImmediate = true
	c.stopProp = true
	c.handled = true
}

// PreventDefault suppresses Runtime default actions (such as Tab focus traversal).
func (c *EventCtx) PreventDefault() {
	c.preventDef = true
	c.handled = true
}

// MarkHandled records that the event triggered a state change requiring repaint.
func (c *EventCtx) MarkHandled() { c.handled = true }

// PropagationStopped reports whether StopPropagation was called.
func (c *EventCtx) PropagationStopped() bool { return c.stopProp }

// DefaultPrevented reports whether PreventDefault was called.
func (c *EventCtx) DefaultPrevented() bool { return c.preventDef }

// Handled reports whether any listener handled or consumed the event.
func (c *EventCtx) Handled() bool { return c.handled }

// Focus moves keyboard focus to target.
func (c *EventCtx) Focus(target *Node) bool {
	if c.Runtime == nil {
		return false
	}
	return c.Runtime.focus.Focus(target, c.Now)
}

// Blur clears keyboard focus.
func (c *EventCtx) Blur() {
	if c.Runtime != nil {
		c.Runtime.focus.Blur(c.Now)
	}
}

// CapturePointer locks subsequent mouse drag/move/release events to n until ReleasePointer.
func (c *EventCtx) CapturePointer(n *Node) {
	if c.Runtime != nil {
		c.Runtime.pointerCapture = n
	}
}

// ReleasePointer clears any active pointer capture.
func (c *EventCtx) ReleasePointer() {
	if c.Runtime != nil {
		c.Runtime.pointerCapture = nil
	}
}

// ShowToast displays a floating toast when hosted by a scene.App.
func (c *EventCtx) ShowToast(msg string, tone scene.ToastTone) {
	if c.sceneCtx != nil {
		c.sceneCtx.ShowToast(msg, tone)
	}
}

// ShowToastKey displays or updates a keyed floating toast in-place.
func (c *EventCtx) ShowToastKey(key, msg string, tone scene.ToastTone) {
	if c.sceneCtx != nil {
		c.sceneCtx.ShowToastKey(key, msg, tone)
	}
}

// SetTheme swaps the active theme on both the Runtime and host scene.App,
// forcing a full repaint so every retained subtree reflects the new palette.
func (c *EventCtx) SetTheme(th theme.Theme) {
	var transChanged bool
	if c.Runtime != nil {
		transChanged = c.Runtime.theme.Transparent != th.Transparent
		c.Runtime.theme = th
		if c.Runtime.root != nil {
			c.Runtime.markSubtreeDirty(c.Runtime.root, DirtyPaint)
		}
		for _, ov := range c.Runtime.overlays.entries {
			c.Runtime.markSubtreeDirty(ov.node, DirtyPaint)
		}
		c.Runtime.markAllDamage()
		c.Runtime.invalidate()
	}
	if c.sceneCtx != nil {
		c.sceneCtx.SetTheme(th)
		if transChanged {
			c.sceneCtx.ForceFull()
		}
	}
}

// Copy writes text via dual-channel host clipboard when hosted by a scene.App.
func (c *EventCtx) Copy(s string) string {
	if c.sceneCtx != nil {
		return c.sceneCtx.Copy(s)
	}
	return ""
}

// ExtractSelection reads UTF-8 text between cell points a and b from the latest
// rendered framebuffer, joining soft-wrapped rows cleanly.
func (c *EventCtx) ExtractSelection(a, b buffer.Point) string {
	if c.sceneCtx == nil {
		return ""
	}
	if buf := c.sceneCtx.RenderedBuffer(); buf != nil {
		return buf.ExtractSelection(a, b)
	}
	return ""
}

// Invalidate marks the Runtime dirty so the next frame repaints.
func (c *EventCtx) Invalidate() {
	if c.Runtime != nil {
		c.Runtime.invalidate()
	}
}

func (rt *Runtime) dispatchNodeEvent(sc *scene.Context, target *Node, subHit uint32, ev Event, now time.Time) *EventCtx {
	ec := &EventCtx{
		Target:   target,
		SubHit:   subHit,
		Now:      now,
		Runtime:  rt,
		sceneCtx: sc,
	}
	if target == nil {
		return ec
	}

	// Build ancestor path [topRoot, ..., parent, target].
	path := rt.pathScratch[:0]
	for cur := target; cur != nil; cur = cur.parent {
		path = append(path, cur)
	}
	for l, r := 0, len(path)-1; l < r; l, r = l+1, r-1 {
		path[l], path[r] = path[r], path[l]
	}
	rt.pathScratch = path

	invoke := func(node *Node, phase EventPhase) {
		if node.disabled {
			return
		}
		ec.Phase = phase
		ec.CurrentTarget = node
		wantCapture := phase == PhaseCapture
		for _, ls := range node.listeners {
			if phase == PhaseTarget || ls.capture == wantCapture {
				if phase == PhaseTarget && ls.capture {
					continue // capture listeners run before element/bubble on target below
				}
				ls.fn(ec, ev)
				if ec.stopImmediate {
					return
				}
			}
		}
		if phase != PhaseCapture {
			if eh, ok := node.element.(EventHandler); ok {
				eh.OnEvent(ec, ev)
				if ec.stopImmediate {
					return
				}
			}
		}
	}

	// Phase 1: Capture (ancestors from root down to parent).
	for i := 0; i < len(path)-1; i++ {
		invoke(path[i], PhaseCapture)
		if ec.stopProp {
			return ec
		}
	}

	// Phase 2: Target (capture listeners on target first, then bubble listeners + Element).
	if !target.disabled {
		ec.Phase = PhaseTarget
		ec.CurrentTarget = target
		for _, ls := range target.listeners {
			if ls.capture {
				ls.fn(ec, ev)
				if ec.stopImmediate {
					return ec
				}
			}
		}
		for _, ls := range target.listeners {
			if !ls.capture {
				ls.fn(ec, ev)
				if ec.stopImmediate {
					return ec
				}
			}
		}
		if eh, ok := target.element.(EventHandler); ok {
			eh.OnEvent(ec, ev)
		}
	}
	if ec.stopProp || !ev.bubbles() {
		return ec
	}

	// Phase 3: Bubble (parent up to root).
	for i := len(path) - 2; i >= 0; i-- {
		invoke(path[i], PhaseBubble)
		if ec.stopProp {
			return ec
		}
	}
	return ec
}
