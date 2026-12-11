package widget

import (
	"fmt"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

// ListItem is a single displayable row in a SelectList.
type ListItem struct {
	ID             string
	Label          string
	Description    string
	Tag            string
	TagColor       color.RGBA // color.None -> TextMuted
	Swatches       []color.RGBA
	ChipBG         color.RGBA // optional: paint Swatches on this background as one padded chip
	Accent         bool
	MatchPositions []int // optional 0-based rune indices in Label highlighted in Accent+Bold
	Data           any
}

// SelectList is the unified, reusable windowed selection list widget supporting
// keyboard wrap/clamp navigation, mouse wheel, hover tint, single/double click,
// optional color swatches, right-aligned tags, and overflow scroll indicator.
type SelectList struct {
	Items      []ListItem
	Selected   int
	Hovered    int // -1 when none
	EmptyText  string
	Locale     i18n.Bundle
	WrapAround bool
	ShowCount  bool
	LabelWidth int // 0 = natural inline width
	HitBase    uint32
	HitCap     uint32

	OnChange  func(ctx *scene.Context, idx int, item ListItem)
	OnConfirm func(ctx *scene.Context, idx int, item ListItem)

	lastFirst  int
	lastHeight int
}

// NewSelectList allocates a SelectList with dedicated HitGrid ID slots.
func NewSelectList(alloc *scene.HitAlloc, maxVisible uint32) *SelectList {
	if maxVisible == 0 {
		maxVisible = 64
	}
	var base uint32
	if alloc != nil {
		base = alloc.Range(maxVisible)
	}
	return &SelectList{
		Hovered:    -1,
		WrapAround: true,
		ShowCount:  true,
		HitBase:    base,
		HitCap:     maxVisible,
	}
}

// SetItems updates the item list and clamps Selected safely.
func (l *SelectList) SetItems(items []ListItem) {
	l.Items = items
	if len(items) == 0 {
		l.Selected = 0
		return
	}
	if l.Selected < 0 {
		l.Selected = 0
	} else if l.Selected >= len(items) {
		l.Selected = len(items) - 1
	}
}

// Current returns the selected item and true when non-empty.
func (l *SelectList) Current() (ListItem, bool) {
	if len(l.Items) == 0 || l.Selected < 0 || l.Selected >= len(l.Items) {
		return ListItem{}, false
	}
	return l.Items[l.Selected], true
}

// Move shifts selection by delta.
func (l *SelectList) Move(ctx *scene.Context, delta int) bool {
	n := len(l.Items)
	if n == 0 {
		return false
	}
	next := l.Selected + delta
	if l.WrapAround {
		next = ((next % n) + n) % n
	} else {
		next = max(0, min(n-1, next))
	}
	if next == l.Selected {
		return false
	}
	l.Selected = next
	if l.OnChange != nil {
		l.OnChange(ctx, next, l.Items[next])
	}
	return true
}

// HandleKey processes ↑/↓/Home/End/PgUp/PgDn/Enter.
func (l *SelectList) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if len(l.Items) == 0 {
		return false
	}
	step := max(1, l.lastHeight-1)
	switch ev.Code {
	case input.KeyUp:
		return l.Move(ctx, -1)
	case input.KeyDown:
		return l.Move(ctx, 1)
	case input.KeyPageUp:
		prev := l.Selected
		l.Selected = max(0, l.Selected-step)
		if l.Selected != prev && l.OnChange != nil {
			l.OnChange(ctx, l.Selected, l.Items[l.Selected])
		}
		return l.Selected != prev
	case input.KeyPageDown:
		prev := l.Selected
		l.Selected = min(len(l.Items)-1, l.Selected+step)
		if l.Selected != prev && l.OnChange != nil {
			l.OnChange(ctx, l.Selected, l.Items[l.Selected])
		}
		return l.Selected != prev
	case input.KeyHome:
		if l.Selected != 0 {
			l.Selected = 0
			if l.OnChange != nil {
				l.OnChange(ctx, 0, l.Items[0])
			}
			return true
		}
	case input.KeyEnd:
		if last := len(l.Items) - 1; l.Selected != last {
			l.Selected = last
			if l.OnChange != nil {
				l.OnChange(ctx, last, l.Items[last])
			}
			return true
		}
	case input.KeyEnter:
		if l.OnConfirm != nil {
			l.OnConfirm(ctx, l.Selected, l.Items[l.Selected])
			return true
		}
	}
	return false
}

// HandleMouse handles wheel scrolling, hover, and click selection/confirmation.
func (l *SelectList) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	switch ev.Kind {
	case input.MouseWheelUp:
		return l.Move(ctx, -1)
	case input.MouseWheelDown:
		return l.Move(ctx, 1)
	}
	idx, ok := l.indexFromHit(hitID)
	if !ok {
		if ev.Kind == input.MouseMove && l.Hovered != -1 {
			l.Hovered = -1
			return true
		}
		return false
	}
	switch ev.Kind {
	case input.MouseMove:
		if l.Hovered != idx {
			l.Hovered = idx
			return true
		}
	case input.MousePress:
		if ev.Button != input.ButtonLeft {
			return false
		}
		wasSelected := l.Selected == idx
		l.Selected = idx
		if !wasSelected && l.OnChange != nil {
			l.OnChange(ctx, idx, l.Items[idx])
		}
		if l.OnConfirm != nil {
			l.OnConfirm(ctx, idx, l.Items[idx])
		}
		return true
	}
	return false
}

func (l *SelectList) indexFromHit(hitID uint32) (int, bool) {
	if l.HitBase == 0 || hitID < l.HitBase || hitID >= l.HitBase+l.HitCap {
		return -1, false
	}
	idx := l.lastFirst + int(hitID-l.HitBase)
	if idx < 0 || idx >= len(l.Items) {
		return -1, false
	}
	return idx, true
}

// IdealWidth measures the natural total row width (including left gutter, optional
// swatches, label, description, and right tag) and the natural label column width
// across all items, enabling floating dialogs to size themselves to fit content
// without premature truncation.
func (l *SelectList) IdealWidth(mode text.WidthMode) (totalW, labelW int) {
	if len(l.Items) == 0 {
		return 36, 16
	}
	maxLbl, maxDesc, maxTag, maxSwatch := 0, 0, 0, 0
	for _, it := range l.Items {
		if sw := itemSwatchWidth(it); sw > maxSwatch {
			maxSwatch = sw
		}
		if lw := text.StringWidth(it.Label, mode); lw > maxLbl {
			maxLbl = lw
		}
		if dw := text.StringWidth(it.Description, mode); dw > maxDesc {
			maxDesc = dw
		}
		if tw := text.StringWidth(it.Tag, mode); tw > maxTag {
			maxTag = tw
		}
	}
	labelW = min(maxLbl, 34)
	row := 2 + maxSwatch + labelW // left gutter (▎ + space) + swatches + label
	if maxDesc > 0 {
		row += 2 + maxDesc
	}
	if maxTag > 0 {
		row += 2 + maxTag
	}
	row += 2 // right breathing padding
	return max(36, row), max(12, labelW)
}

func itemSwatchWidth(it ListItem) int {
	if len(it.Swatches) == 0 {
		return 0
	}
	if !it.ChipBG.IsNone() {
		return len(it.Swatches) + 4
	}
	return len(it.Swatches)*2 + 1
}

// SelectedOverflow reports whether the currently selected item's Label or
// Description would be truncated when rendered inside a SelectList of width listW.
func (l *SelectList) SelectedOverflow(listW int, mode text.WidthMode) (labelClipped, descClipped bool, item ListItem) {
	it, ok := l.Current()
	if !ok || listW <= 0 {
		return false, false, ListItem{}
	}
	rightW := 0
	if it.Tag != "" {
		rightW = text.StringWidth(it.Tag, mode) + 2
	}
	avail := max(0, listW-2-itemSwatchWidth(it)-rightW-1)
	lblW := text.StringWidth(it.Label, mode)
	if it.Description == "" {
		return lblW > avail, false, it
	}
	lblBudget := avail
	if l.LabelWidth > 0 && l.LabelWidth < avail {
		lblBudget = l.LabelWidth
	}
	labelClipped = lblW > lblBudget
	drawn := min(lblW, lblBudget)
	if l.LabelWidth > 0 {
		drawn = max(drawn, min(l.LabelWidth, avail))
	}
	descBudget := max(0, avail-drawn-2)
	descClipped = text.StringWidth(it.Description, mode) > descBudget
	return labelClipped, descClipped, it
}

// Paint renders the visible window of items inside r.
func (l *SelectList) Paint(ctx *scene.Context, r buffer.Rect) {
	if r.Empty() {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	l.lastHeight = r.H

	if len(l.Items) == 0 {
		l.lastFirst = 0
		empty := l.EmptyText
		if empty == "" {
			empty = l.Locale.T(i18n.KeyEmptyList)
		}
		b.DrawTextTrunc(r.X+2, r.Y, max(0, r.W-3), empty, t.TextMuted, color.None, 0)
		return
	}

	sel := max(0, min(len(l.Items)-1, l.Selected))
	l.Selected = sel
	first := max(0, sel-r.H+1)
	l.lastFirst = first

	counter := ""
	if l.ShowCount && len(l.Items) > r.H {
		counter = fmt.Sprintf("%d/%d", sel+1, len(l.Items))
	}

	b.PushScissor(r)
	for i := 0; i < r.H && first+i < len(l.Items); i++ {
		idx := first + i
		it := l.Items[idx]
		y := r.Y + i
		rowR := buffer.Rect{X: r.X, Y: y, W: r.W, H: 1}
		if l.HitBase != 0 && uint32(i) < l.HitCap {
			b.RegisterHit(rowR, l.HitBase+uint32(i))
		}
		active := idx == sel
		if active {
			b.FillRect(rowR, t.Selected)
		} else if idx == l.Hovered {
			b.FillRect(rowR, t.Hover)
		}

		// Precision 1/4-width vertical light bar (▎) on active row instead of coarse '>'.
		cx := r.X
		if active {
			b.SetRune(cx, y, '▎', t.Accent, color.None, 0)
		}
		cx += 2

		if len(it.Swatches) > 0 {
			if !it.ChipBG.IsNone() {
				b.SetRune(cx, y, ' ', color.None, it.ChipBG, 0)
				cx++
				for _, sw := range it.Swatches {
					b.SetRune(cx, y, '■', sw, it.ChipBG, 0)
					cx++
				}
				b.SetRune(cx, y, ' ', color.None, it.ChipBG, 0)
				cx += 2
			} else {
				// Airy circular micro-jewels (● ● ●) with breathing space between rows.
				for si, sw := range it.Swatches {
					if si > 0 {
						cx++
					}
					b.SetRune(cx, y, '●', sw, color.None, 0)
					cx++
				}
				cx += 2
			}
		}

		rightStr := it.Tag
		rightColor := it.TagColor
		if rightColor.IsNone() {
			rightColor = t.TextSecondary
		}
		if i == 0 && counter != "" {
			if rightStr == "" {
				rightStr = counter
				rightColor = t.TextMuted
			} else {
				rightStr = rightStr + "  " + counter
			}
		}
		rightW := 0
		if rightStr != "" {
			rightW = text.StringWidth(rightStr, mode) + 2
		}

		avail := max(0, r.Right()-cx-rightW-1)
		lblFG := t.TextPrimary
		var lblAttr buffer.Attr
		if active {
			lblFG = t.AccentSoft
			lblAttr = buffer.AttrBold
		} else if it.Accent {
			lblFG = t.Accent
		}

		lblBudget := avail
		if it.Description != "" && l.LabelWidth > 0 && l.LabelWidth < avail {
			lblBudget = l.LabelWidth
		}
		drawn := drawTextTruncHighlighted(b, cx, y, lblBudget, it.Label, it.MatchPositions, lblFG, lblAttr, t.Accent, buffer.AttrBold)
		if it.Description != "" && l.LabelWidth > 0 {
			drawn = max(drawn, min(l.LabelWidth, avail))
		}
		if it.Description != "" && avail-drawn > 3 {
			b.DrawTextTrunc(cx+drawn+2, y, avail-drawn-2, it.Description, t.TextMuted, color.None, 0)
		}
		if rightStr != "" && r.W > rightW+4 {
			b.DrawText(r.Right()-rightW, y, rightW-1, rightStr, rightColor, color.None, 0)
		}
	}
	b.PopScissor()
}
