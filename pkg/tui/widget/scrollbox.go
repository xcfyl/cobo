package widget

import (
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/selection"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

// ScrollRow is a virtualized line painted lazily only when inside the viewport.
type ScrollRow struct {
	Paint   func(ctx *scene.Context, x, y, w int)
	HitID   uint32
	Wrapped bool
}

// ScrollBox is a reusable virtualized vertical viewport with:
//   - tail-sticky mode (auto-follows new lines when pinned to bottom)
//   - integrated ScissorStack clipping
//   - pane-scoped mouse drag + double/triple-click selection & copy toast
//   - subtle edge scrollbar thumb tucked at a specified X column
type ScrollBox struct {
	ScopeID    uint32
	TailSticky bool
	ScrollOff  int // lines from bottom (when TailSticky) or from top (when !TailSticky)
	Sel        selection.Controller
	ShowBar       bool
	BarX          int    // optional override (-1 = r.Right()-1)
	JumpPillHitID uint32 // optional HitID enabling floating "↓ jump to bottom" pill
	Locale        i18n.Bundle
	OnRowClick    func(ctx *scene.Context, hitID uint32) bool

	lastRect     buffer.Rect
	lastTotal    int
	prevTotal    int
	unreadRows   int
	lastWheelAt  time.Time
	lastWheelDir int
	wheelStreak  int
}

// NewScrollBox allocates a ScrollBox with a dedicated HitGrid scope ID.
func NewScrollBox(alloc *scene.HitAlloc, tailSticky bool) *ScrollBox {
	var id uint32
	if alloc != nil {
		id = alloc.One()
	}
	return &ScrollBox{
		ScopeID:    id,
		TailSticky: tailSticky,
		ShowBar:    true,
		BarX:       -1,
	}
}

// LastRect returns the viewport rect from the latest Paint call.
func (s *ScrollBox) LastRect() buffer.Rect { return s.lastRect }

// AtBottom reports whether a tail-sticky viewport is currently pinned to the latest row.
func (s *ScrollBox) AtBottom() bool {
	if s.TailSticky {
		return s.ScrollOff == 0
	}
	return s.ScrollOff >= max(0, s.lastTotal-s.lastRect.H)
}

// ScrollToBottom snaps directly to the latest row and clears unread counter.
func (s *ScrollBox) ScrollToBottom() {
	s.unreadRows = 0
	if s.TailSticky {
		s.ScrollOff = 0
	} else {
		s.ScrollOff = max(0, s.lastTotal-s.lastRect.H)
	}
}

// ResetTracking clears previous row totals (call when switching sessions).
func (s *ScrollBox) ResetTracking() {
	s.prevTotal = 0
	s.unreadRows = 0
	s.ScrollToBottom()
}

// UnreadRows reports how many new rows appended while the user was scrolled up.
func (s *ScrollBox) UnreadRows() int { return s.unreadRows }

// ScrollToRow brings 0-based row idx comfortably near the upper-middle of the viewport.
func (s *ScrollBox) ScrollToRow(idx int) {
	if s.lastTotal <= 0 || s.lastRect.H <= 0 {
		return
	}
	idx = max(0, min(s.lastTotal-1, idx))
	maxOff := max(0, s.lastTotal-s.lastRect.H)
	targetFirst := max(0, min(maxOff, idx-s.lastRect.H/3))
	if s.TailSticky {
		s.ScrollOff = max(0, min(maxOff, maxOff-targetFirst))
		if s.ScrollOff == 0 {
			s.unreadRows = 0
		}
	} else {
		s.ScrollOff = targetFirst
	}
}

// ScrollToTop jumps to row 0.
func (s *ScrollBox) ScrollToTop() {
	if s.TailSticky {
		s.ScrollOff = max(0, s.lastTotal-s.lastRect.H)
	} else {
		s.ScrollOff = 0
	}
}

// ScrollBy shifts the viewport vertically (delta < 0 scrolls toward older/top rows).
func (s *ScrollBox) ScrollBy(delta int) {
	maxOff := max(0, s.lastTotal-s.lastRect.H)
	if s.TailSticky {
		s.ScrollOff = max(0, min(maxOff, s.ScrollOff-delta))
		if s.ScrollOff == 0 {
			s.unreadRows = 0
		}
	} else {
		s.ScrollOff = max(0, min(maxOff, s.ScrollOff+delta))
	}
}

func (s *ScrollBox) wheelStep(now time.Time, dir int) int {
	if now.IsZero() {
		return 3
	}
	if dir == s.lastWheelDir && !s.lastWheelAt.IsZero() && now.Sub(s.lastWheelAt) <= 65*time.Millisecond {
		s.wheelStreak++
	} else {
		s.wheelStreak = 1
	}
	s.lastWheelAt = now
	s.lastWheelDir = dir
	switch {
	case s.wheelStreak >= 5:
		return 8
	case s.wheelStreak >= 3:
		return 5
	default:
		return 3
	}
}

// PageStep returns a comfortable page-scroll distance.
func (s *ScrollBox) PageStep() int {
	return max(1, s.lastRect.H-2)
}

// HandleMouse processes wheel scrolling, row clicks, and pane-scoped drag/multi-click selection.
func (s *ScrollBox) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	switch ev.Kind {
	case input.MouseWheelUp:
		if s.lastRect.Contains(ev.X, ev.Y) || hitID == s.ScopeID {
			s.ScrollBy(-s.wheelStep(ctx.Now, -1))
			return true
		}
	case input.MouseWheelDown:
		if s.lastRect.Contains(ev.X, ev.Y) || hitID == s.ScopeID {
			s.ScrollBy(s.wheelStep(ctx.Now, 1))
			return true
		}
	case input.MousePress:
		if ev.Button != input.ButtonLeft {
			return false
		}
		if s.JumpPillHitID != 0 && hitID == s.JumpPillHitID {
			s.ScrollToBottom()
			return true
		}
		if s.OnRowClick != nil && hitID != 0 && hitID != s.ScopeID && s.lastRect.Contains(ev.X, ev.Y) {
			if s.OnRowClick(ctx, hitID) {
				s.Sel.Clear()
				return true
			}
		}
		if s.lastRect.Contains(ev.X, ev.Y) {
			s.Sel.Begin(s.ScopeID, s.lastRect, buffer.Point{X: ev.X, Y: ev.Y}, ev.ClickCount, ctx.Buf)
			return true
		}
		if s.Sel.Active {
			s.Sel.Clear()
			return true
		}
	case input.MouseDrag:
		if s.Sel.Dragging {
			if edge := s.Sel.Update(buffer.Point{X: ev.X, Y: ev.Y}); edge != 0 {
				s.ScrollBy(edge)
			}
			return true
		}
	case input.MouseRelease:
		if s.Sel.Dragging || s.Sel.Active {
			wasDrag := s.Sel.Dragging
			s.Sel.Dragging = false
			if s.Sel.Active {
				copied := ctx.Buf.ExtractText(s.Sel.Scope, s.Sel.Anchor, s.Sel.Focus)
				if strings.TrimSpace(copied) != "" {
					method := ctx.Copy(copied)
					if method == "" {
						method = "buffer"
					}
					n := len(text.Graphemes(copied))
					ctx.ShowToast(s.Locale.T(i18n.KeyCopiedToast, "count", n, "method", method), scene.ToastOK)
				}
			}
			return wasDrag || s.Sel.Active
		}
	}
	return false
}

// Paint draws the visible slice of rows inside r with scissor clipping, selection
// highlight tinting, and an optional sleek edge scrollbar thumb.
func (s *ScrollBox) PaintRows(ctx *scene.Context, r buffer.Rect, rows []ScrollRow) {
	// Anchor the visible content when new streaming lines arrive while user scrolled up.
	if s.TailSticky && s.ScrollOff > 0 && s.prevTotal > 0 && len(rows) > s.prevTotal {
		delta := len(rows) - s.prevTotal
		s.ScrollOff += delta
		s.unreadRows += delta
	}
	s.lastRect = r
	s.lastTotal = len(rows)
	s.prevTotal = len(rows)
	if r.Empty() {
		return
	}
	b := ctx.Buf
	maxOff := max(0, len(rows)-r.H)
	if s.ScrollOff > maxOff {
		s.ScrollOff = maxOff
	}
	if s.ScrollOff <= 0 {
		s.ScrollOff = 0
		if s.TailSticky {
			s.unreadRows = 0
		}
	}
	first := s.ScrollOff
	if s.TailSticky {
		first = max(0, len(rows)-r.H-s.ScrollOff)
	}

	if s.ScopeID != 0 {
		b.RegisterHit(r, s.ScopeID)
	}

	b.PushScissor(r)
	for i := 0; i < r.H && first+i < len(rows); i++ {
		row := rows[first+i]
		y := r.Y + i
		if row.Paint != nil {
			row.Paint(ctx, r.X, y, r.W)
		}
		b.SetRowWrapped(y, row.Wrapped)
		if row.HitID != 0 {
			b.RegisterHit(buffer.Rect{X: r.X, Y: y, W: r.W, H: 1}, row.HitID)
		}
	}
	s.Sel.Paint(b, ctx.Theme.Selection)
	b.PopScissor()

	if s.ShowBar && len(rows) > r.H && r.H >= 3 && (!s.TailSticky || !s.AtBottom()) {
		sbX := s.BarX
		if sbX < 0 {
			sbX = r.Right() - 1
		}
		thumbH := max(1, r.H*r.H/len(rows))
		ratio := float32(first) / float32(max(1, maxOff))
		thumbY := r.Y + int(ratio*float32(r.H-thumbH)+0.5)
		b.DrawVLine(sbX, thumbY, thumbH, '│', ctx.Theme.Rail, color.None)
	}

	// Floating "jump to latest" pill when scrolled away from bottom.
	if s.TailSticky && s.JumpPillHitID != 0 && !s.AtBottom() && r.H >= 4 && r.W >= 24 && (s.unreadRows > 0 || s.ScrollOff >= 6) {
		var label string
		fg := ctx.Theme.TextSecondary
		if s.unreadRows > 0 {
			label = s.Locale.T(i18n.KeyNewOutput, "count", s.unreadRows)
			fg = ctx.Theme.AccentSoft
		} else {
			label = s.Locale.T(i18n.KeyScrollBottom)
		}
		pw := text.StringWidth(label, b.WidthMode())
		if pw < r.W-4 {
			px := r.Right() - pw - 2
			py := r.Bottom() - 1
			pillRect := buffer.Rect{X: px, Y: py, W: pw, H: 1}
			b.FillRect(pillRect, ctx.Theme.Float)
			b.DrawTextTrunc(px, py, pw, label, fg, color.None, buffer.AttrBold)
			b.RegisterHit(pillRect, s.JumpPillHitID)
		}
	}
}
