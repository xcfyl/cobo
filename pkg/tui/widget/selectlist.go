package widget

import (
	"fmt"
	"strings"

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
	WrapRows   bool // wrap overflowing labels/descriptions cleanly onto continuation lines instead of truncating with "…"
	ShowCount  bool
	LabelWidth int // optional preferred label column ceiling (0 = auto)
	HitBase    uint32
	HitCap     uint32

	OnChange  func(ctx *scene.Context, idx int, item ListItem)
	OnConfirm func(ctx *scene.Context, idx int, item ListItem)

	lastFirst    int
	lastHeight   int
	lastVisCount int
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
		WrapRows:   true,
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
	visCount := l.lastVisCount
	if visCount <= 0 {
		visCount = l.lastHeight
	}
	step := max(1, visCount-1)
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

const maxSelectItemLines = 4

// IdealWidth measures the exact SelectList width needed so every item's label,
// description, swatches, and tag fit on one crisp row without truncation,
// along with the natural tight label column width across items.
func (l *SelectList) IdealWidth(mode text.WidthMode) (totalW, labelW int) {
	if len(l.Items) == 0 {
		return 36, 16
	}
	maxLblAll, maxLblDesc := 0, 0
	for _, it := range l.Items {
		lw := text.StringWidth(it.Label, mode)
		if lw > maxLblAll {
			maxLblAll = lw
		}
		if it.Description != "" && lw > maxLblDesc {
			maxLblDesc = lw
		}
	}
	colLbl := min(maxLblDesc, 36)
	maxRow := 36
	for _, it := range l.Items {
		sw := itemSwatchWidth(it)
		lw := text.StringWidth(it.Label, mode)
		dw := text.StringWidth(it.Description, mode)
		tw := text.StringWidth(it.Tag, mode)
		row := 2 + sw
		if it.Description != "" {
			row += max(colLbl, min(lw, 36)) + 2 + dw
		} else {
			row += lw
		}
		if tw > 0 {
			row += 2 + tw
		}
		row += 2 // right breathing margin + tag separation matching Paint
		if row > maxRow {
			maxRow = row
		}
	}
	return maxRow, max(12, min(maxLblAll, 36))
}

func (l *SelectList) effectiveLabelCol(listW int, mode text.WidthMode) int {
	maxLblDesc := 0
	for _, it := range l.Items {
		if it.Description != "" {
			if lw := text.StringWidth(it.Label, mode); lw > maxLblDesc {
				maxLblDesc = lw
			}
		}
	}
	if maxLblDesc == 0 {
		return 0
	}
	if !l.WrapRows && l.LabelWidth > 0 {
		return min(l.LabelWidth, max(12, (listW-10)*42/100))
	}
	desired := min(maxLblDesc, 36)
	maxAllowed := max(12, (listW-10)*42/100)
	return min(desired, maxAllowed)
}

func (l *SelectList) useStackedLayout(listW, colLbl int, mode text.WidthMode) bool {
	if !l.WrapRows || colLbl <= 0 {
		return false
	}
	for _, it := range l.Items {
		if it.Description == "" {
			continue
		}
		sw := itemSwatchWidth(it)
		rw := 0
		if it.Tag != "" {
			rw = text.StringWidth(it.Tag, mode) + 2
		}
		avail := max(0, listW-2-sw-rw-2)
		descBudget := avail - colLbl - 2
		if descBudget < 34 && text.StringWidth(it.Description, mode) > max(0, descBudget) {
			return true
		}
	}
	return false
}

type selectRowPlan struct {
	stacked    bool
	labelLines []string
	descLines  []string
	rightStr   string
	rightW     int
	swatchW    int
	colLbl     int
	descIndent int
	totalRows  int
}

func wrapSelectLines(s string, width, maxLines int, mode text.WidthMode) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if width <= 0 {
		width = 1
	}
	wl := text.Wrap(s, width, mode)
	if len(wl) == 0 {
		return []string{s}
	}
	if maxLines <= 0 || len(wl) <= maxLines {
		out := make([]string, len(wl))
		for i, line := range wl {
			out[i] = line.Text
		}
		return out
	}
	out := make([]string, maxLines)
	for i := 0; i < maxLines; i++ {
		out[i] = wl[i].Text
	}
	out[maxLines-1] = text.Truncate(out[maxLines-1], width, "…", mode)
	return out
}

func (l *SelectList) planItem(it ListItem, listW, colLbl int, stacked bool, counter string, mode text.WidthMode) selectRowPlan {
	rightStr := it.Tag
	if counter != "" {
		if rightStr == "" {
			rightStr = counter
		} else {
			rightStr = rightStr + "  " + counter
		}
	}
	rightW := 0
	if rightStr != "" {
		rightW = text.StringWidth(rightStr, mode) + 2
	}
	sw := itemSwatchWidth(it)
	avail := max(0, listW-2-sw-rightW-2)
	plan := selectRowPlan{
		rightStr: rightStr,
		rightW:   rightW,
		swatchW:  sw,
		colLbl:   colLbl,
	}

	if !l.WrapRows {
		plan.labelLines = []string{it.Label}
		if it.Description != "" {
			plan.descLines = []string{it.Description}
		}
		plan.totalRows = 1
		return plan
	}

	if it.Description == "" {
		plan.labelLines = wrapSelectLines(it.Label, max(6, avail), maxSelectItemLines, mode)
		if len(plan.labelLines) == 0 {
			plan.labelLines = []string{""}
		}
		plan.totalRows = len(plan.labelLines)
		return plan
	}

	lblW := text.StringWidth(it.Label, mode)
	descBudget := avail - colLbl - 2
	if stacked || colLbl <= 0 || lblW > colLbl || descBudget < 20 {
		plan.stacked = true
		plan.labelLines = wrapSelectLines(it.Label, max(6, avail), 2, mode)
		if len(plan.labelLines) == 0 {
			plan.labelLines = []string{""}
		}
		descIndent := 4 + sw
		if sw > 0 {
			descIndent = 2 + sw
		}
		plan.descIndent = descIndent
		descW := max(8, listW-descIndent-2)
		plan.descLines = wrapSelectLines(it.Description, descW, maxSelectItemLines, mode)
		plan.totalRows = len(plan.labelLines) + len(plan.descLines)
		return plan
	}

	plan.labelLines = []string{it.Label}
	plan.descLines = wrapSelectLines(it.Description, descBudget, maxSelectItemLines, mode)
	if len(plan.descLines) == 0 {
		plan.descLines = []string{""}
	}
	plan.totalRows = max(1, len(plan.descLines))
	return plan
}

// TotalHeight returns the exact total number of terminal rows required to render all items
// inside listW (independent of Selected, guaranteeing zero dialog height jitter).
func (l *SelectList) TotalHeight(listW int, mode text.WidthMode) int {
	if len(l.Items) == 0 || listW <= 0 {
		return max(1, len(l.Items))
	}
	if !l.WrapRows {
		return len(l.Items)
	}
	colLbl := l.effectiveLabelCol(listW, mode)
	stacked := l.useStackedLayout(listW, colLbl, mode)
	total := 0
	for _, it := range l.Items {
		total += l.planItem(it, listW, colLbl, stacked, "", mode).totalRows
	}
	return max(1, total)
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
	if l.WrapRows {
		colLbl := l.effectiveLabelCol(listW, mode)
		stacked := l.useStackedLayout(listW, colLbl, mode)
		plan := l.planItem(it, listW, colLbl, stacked, "", mode)
		if len(plan.labelLines) > 0 && strings.HasSuffix(plan.labelLines[len(plan.labelLines)-1], "…") && !strings.HasSuffix(strings.TrimSpace(it.Label), "…") {
			labelClipped = true
		}
		if len(plan.descLines) > 0 && strings.HasSuffix(plan.descLines[len(plan.descLines)-1], "…") && !strings.HasSuffix(strings.TrimSpace(it.Description), "…") {
			descClipped = true
		}
		return labelClipped, descClipped, it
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
	colLbl := l.effectiveLabelCol(listW, mode)
	lblBudget := avail
	if colLbl > 0 && colLbl < avail {
		lblBudget = colLbl
	}
	labelClipped = lblW > lblBudget
	drawn := min(lblW, lblBudget)
	if colLbl > 0 {
		drawn = max(drawn, min(colLbl, avail))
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
		l.lastVisCount = 0
		empty := l.EmptyText
		if empty == "" {
			empty = l.Locale.T(i18n.KeyEmptyList)
		}
		b.DrawTextTrunc(r.X+2, r.Y, max(0, r.W-3), empty, t.TextMuted, color.None, 0)
		return
	}

	sel := max(0, min(len(l.Items)-1, l.Selected))
	l.Selected = sel

	colLbl := l.effectiveLabelCol(r.W, mode)
	stacked := l.useStackedLayout(r.W, colLbl, mode)

	heights := make([]int, len(l.Items))
	totalRows := 0
	for i, it := range l.Items {
		h := l.planItem(it, r.W, colLbl, stacked, "", mode).totalRows
		heights[i] = h
		totalRows += h
	}

	first := l.lastFirst
	if first < 0 || first >= len(l.Items) {
		first = 0
	}
	if sel < first {
		first = sel
	}
	// Advance first until sel fits completely inside the viewport height r.H.
	usedToSel := 0
	for i := first; i <= sel; i++ {
		usedToSel += heights[i]
	}
	for usedToSel > r.H && first < sel {
		usedToSel -= heights[first]
		first++
	}
	// Pull first back when viewport has slack below the last item.
	if first > 0 {
		tailRows := 0
		for i := first; i < len(l.Items); i++ {
			tailRows += heights[i]
		}
		for first > 0 && tailRows+heights[first-1] <= r.H {
			first--
			tailRows += heights[first]
		}
	}
	l.lastFirst = first

	counter := ""
	if l.ShowCount && totalRows > r.H {
		counter = fmt.Sprintf("%d/%d", sel+1, len(l.Items))
	}

	b.PushScissor(r)
	y := r.Y
	visCount := 0
	for idx := first; idx < len(l.Items) && y < r.Bottom(); idx++ {
		it := l.Items[idx]
		rowCounter := ""
		if idx == first {
			rowCounter = counter
		}
		plan := l.planItem(it, r.W, colLbl, stacked, rowCounter, mode)
		itemH := plan.totalRows
		drawH := min(itemH, r.Bottom()-y)
		if drawH <= 0 {
			break
		}
		itemR := buffer.Rect{X: r.X, Y: y, W: r.W, H: drawH}
		if l.HitBase != 0 && uint32(visCount) < l.HitCap {
			b.RegisterHit(itemR, l.HitBase+uint32(visCount))
		}
		visCount++

		active := idx == sel
		if active {
			b.FillRect(itemR, t.Selected)
		} else if idx == l.Hovered {
			b.FillRect(itemR, t.Hover)
		}

		// Precision 1/4-width vertical light bar (▎) spans all lines of the active item.
		if active {
			for ry := y; ry < y+drawH; ry++ {
				b.SetRune(r.X, ry, '▎', t.Accent, color.None, 0)
			}
		}

		cx := r.X + 2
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

		rightColor := it.TagColor
		if rightColor.IsNone() {
			rightColor = t.TextSecondary
		}
		if idx == first && counter != "" && it.Tag == "" {
			rightColor = t.TextMuted
		}

		avail := max(0, r.Right()-cx-plan.rightW-2)
		lblFG := t.TextPrimary
		var lblAttr buffer.Attr
		if active {
			lblFG = t.AccentSoft
			lblAttr = buffer.AttrBold
		} else if it.Accent {
			lblFG = t.Accent
		}

		descFG := t.TextMuted
		if active {
			descFG = t.TextSecondary
		}

		if !l.WrapRows {
			lblBudget := avail
			if it.Description != "" && colLbl > 0 && colLbl < avail {
				lblBudget = colLbl
			}
			drawn := drawTextTruncHighlighted(b, cx, y, lblBudget, it.Label, it.MatchPositions, lblFG, lblAttr, t.Accent, buffer.AttrBold)
			if it.Description != "" && colLbl > 0 {
				drawn = max(drawn, min(colLbl, avail))
			}
			if it.Description != "" && avail-drawn > 3 {
				b.DrawTextTrunc(cx+drawn+2, y, avail-drawn-2, it.Description, descFG, color.None, 0)
			}
		} else if plan.stacked {
			runeOff := 0
			curY := y
			for li, line := range plan.labelLines {
				if curY >= y+drawH {
					break
				}
				lineAvail := avail
				if li > 0 {
					lineAvail = max(0, r.Right()-cx-1)
				}
				drawTextTruncHighlightedOffset(b, cx, curY, lineAvail, line, it.MatchPositions, runeOff, lblFG, lblAttr, t.Accent, buffer.AttrBold)
				runeOff += len([]rune(line))
				curY++
			}
			descX := r.X + plan.descIndent
			descW := max(0, r.Right()-descX-2)
			for _, dline := range plan.descLines {
				if curY >= y+drawH {
					break
				}
				b.DrawTextTrunc(descX, curY, descW, dline, descFG, color.None, 0)
				curY++
			}
		} else if len(plan.descLines) == 0 {
			runeOff := 0
			for li, line := range plan.labelLines {
				ry := y + li
				if ry >= y+drawH {
					break
				}
				lineAvail := avail
				if li > 0 {
					lineAvail = max(0, r.Right()-cx-1)
				}
				drawTextTruncHighlightedOffset(b, cx, ry, lineAvail, line, it.MatchPositions, runeOff, lblFG, lblAttr, t.Accent, buffer.AttrBold)
				runeOff += len([]rune(line))
			}
		} else {
			lblBudget := min(colLbl, avail)
			drawTextTruncHighlighted(b, cx, y, lblBudget, it.Label, it.MatchPositions, lblFG, lblAttr, t.Accent, buffer.AttrBold)
			descX := cx + colLbl + 2
			descW := max(0, avail-colLbl-2)
			for di, dline := range plan.descLines {
				ry := y + di
				if ry >= y+drawH {
					break
				}
				b.DrawTextTrunc(descX, ry, descW, dline, descFG, color.None, 0)
			}
		}

		if plan.rightStr != "" && r.W > plan.rightW+4 {
			b.DrawText(r.Right()-plan.rightW, y, plan.rightW-1, plan.rightStr, rightColor, color.None, 0)
		}
		y += drawH
	}
	l.lastVisCount = visCount
	b.PopScissor()
}

func drawTextTruncHighlightedOffset(
	b *buffer.Buffer, x, y, maxW int, s string, positions []int, runeOffset int,
	baseFG color.RGBA, baseAttr buffer.Attr, hiFG color.RGBA, hiAttr buffer.Attr,
) int {
	if len(positions) == 0 {
		return b.DrawTextTrunc(x, y, maxW, s, baseFG, color.None, baseAttr)
	}
	shifted := make([]int, 0, len(positions))
	lineRunes := len([]rune(s))
	for _, p := range positions {
		rel := p - runeOffset
		if rel >= 0 && rel < lineRunes {
			shifted = append(shifted, rel)
		}
	}
	return drawTextTruncHighlighted(b, x, y, maxW, s, shifted, baseFG, baseAttr, hiFG, hiAttr)
}
