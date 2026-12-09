package selection

import (
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/term"
)

// Controller manages pane-scoped mouse drag selection with double-click word
// selection, triple-click logical-line selection, edge auto-scroll signals,
// soft-wrap rejoining, and dual-channel clipboard copy (pbcopy + OSC 52).
type Controller struct {
	ScopeID  uint32
	Scope    buffer.Rect
	Anchor   buffer.Point
	Focus    buffer.Point
	Dragging bool
	Active   bool
}

// Clear resets any active or in-progress selection.
func (c *Controller) Clear() {
	c.Dragging = false
	c.Active = false
	c.ScopeID = 0
}

// Begin starts a selection constrained to scope.
// clickCount 2 selects the word under pt; clickCount 3 selects the full logical line.
func (c *Controller) Begin(scopeID uint32, scope buffer.Rect, pt buffer.Point, clickCount int, buf *buffer.Buffer) {
	if scope.Empty() {
		c.Clear()
		return
	}
	p := clamp(pt, scope)
	c.ScopeID = scopeID
	c.Scope = scope

	switch clickCount {
	case 2:
		if buf != nil {
			x0, x1 := wordBounds(buf, scope, p.X, p.Y)
			c.Anchor = buffer.Point{X: x0, Y: p.Y}
			c.Focus = buffer.Point{X: x1, Y: p.Y}
			c.Dragging = false
			c.Active = true
			return
		}
	case 3:
		if buf != nil {
			y0, y1 := logicalLineBounds(buf, scope, p.Y)
			c.Anchor = buffer.Point{X: scope.X, Y: y0}
			c.Focus = buffer.Point{X: scope.Right() - 1, Y: y1}
			c.Dragging = false
			c.Active = true
			return
		}
	}

	c.Anchor = p
	c.Focus = p
	c.Dragging = true
	c.Active = false
}

// Update advances an active drag clamped strictly inside Scope.
// Returns an auto-scroll delta (-1 up, +1 down, 0 inside).
func (c *Controller) Update(pt buffer.Point) (scrollDelta int) {
	if !c.Dragging {
		return 0
	}
	if pt.Y < c.Scope.Y {
		scrollDelta = -1
	} else if pt.Y >= c.Scope.Bottom() {
		scrollDelta = 1
	}
	c.Focus = clamp(pt, c.Scope)
	c.Active = c.Anchor != c.Focus
	return scrollDelta
}

// Finish completes a drag (or double/triple click) and copies selected text if non-empty.
func (c *Controller) Finish(buf *buffer.Buffer, out io.Writer, caps term.Capabilities) (copied, method string) {
	c.Dragging = false
	if !c.Active || buf == nil || c.Scope.Empty() {
		return "", ""
	}
	raw := strings.TrimSpace(buf.ExtractText(c.Scope, c.Anchor, c.Focus))
	if raw == "" {
		c.Active = false
		return "", ""
	}
	method, _ = term.CopyClipboard(out, raw, caps)
	return raw, method
}

// Paint applies translucent selection tinting inside Scope.
func (c *Controller) Paint(buf *buffer.Buffer, selBG color.RGBA) {
	if !c.Active || buf == nil || c.Scope.Empty() {
		return
	}
	buf.ApplySelection(c.Scope, c.Anchor, c.Focus, selBG)
}

func wordBounds(buf *buffer.Buffer, scope buffer.Rect, x, y int) (int, int) {
	cell := buf.CellAt(x, y)
	if cell.Width == 0 && x > scope.X {
		x--
		cell = buf.CellAt(x, y)
	}
	cls := cellClass(cell.Text)
	x0 := x
	for x0 > scope.X {
		prev := x0 - 1
		pc := buf.CellAt(prev, y)
		if pc.Width == 0 && prev > scope.X {
			prev--
			pc = buf.CellAt(prev, y)
		}
		if cellClass(pc.Text) != cls {
			break
		}
		x0 = prev
	}
	x1 := x
	if cell.Width == 2 && x1+1 < scope.Right() {
		x1++
	}
	for x1+1 < scope.Right() {
		next := x1 + 1
		nc := buf.CellAt(next, y)
		if cellClass(nc.Text) != cls {
			break
		}
		x1 = next
		if nc.Width == 2 && x1+1 < scope.Right() {
			x1++
		}
	}
	return x0, x1
}

func logicalLineBounds(buf *buffer.Buffer, scope buffer.Rect, y int) (int, int) {
	y0 := y
	for y0 > scope.Y && buf.RowWrapped(y0-1) {
		y0--
	}
	y1 := y
	for y1+1 < scope.Bottom() && buf.RowWrapped(y1) {
		y1++
	}
	return y0, y1
}

func cellClass(s string) uint8 {
	if s == "" || s == " " {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(s)
	if unicode.IsSpace(r) {
		return 0
	}
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
		return 1
	}
	if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '/' || r == '.' {
		return 2
	}
	return 3
}

func clamp(p buffer.Point, r buffer.Rect) buffer.Point {
	if p.X < r.X {
		p.X = r.X
	} else if p.X >= r.Right() {
		p.X = r.Right() - 1
	}
	if p.Y < r.Y {
		p.Y = r.Y
	} else if p.Y >= r.Bottom() {
		p.Y = r.Bottom() - 1
	}
	return p
}
