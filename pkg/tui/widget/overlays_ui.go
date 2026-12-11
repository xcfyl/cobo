package widget

import (
	"sort"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

// DrawerSide anchors a slide-over Drawer panel to the left or right terminal edge.
type DrawerSide uint8

const (
	DrawerRight DrawerSide = iota
	DrawerLeft
)

// OpenModal mounts a centered, focus-trapped floating dialog inside rt.Overlays().
func OpenModal(rt *ui.Runtime, title string, body, footer *ui.Node, width, height int, onClose func(cancelled bool)) ui.OverlayHandle {
	if rt == nil {
		return ui.OverlayHandle{}
	}
	if width <= 0 {
		width = 60
	}
	if height <= 0 {
		height = 14
	}
	hdr := HStack(
		Text(title).Bold().Node(),
		Spacer(),
		Text(rt.Locale().T(i18n.KeyEscClose)).Dim().Node(),
	).Height(layout.Px(1)).Padding(layout.PadXY(1, 0))

	panel := VStack(hdr, Divider(false)).
		SetDebugName("Modal").
		Size(layout.Px(width), layout.Px(height)).
		Border(buffer.BorderRounded, rt.Theme().Rail).
		BG(rt.Theme().Float).
		Padding(layout.PadXY(1, 0)).
		Gap(1)
	if body != nil {
		body.Flex(1)
		panel.Add(body)
	}
	if footer != nil {
		panel.Add(footer)
	}
	wrapper := VStack(panel).
		Align(layout.AlignCenter).
		Justify(layout.JustifyCenter)

	return rt.Overlays().Open(wrapper, ui.OverlayOptions{
		Layer:        ui.LayerModal,
		Scrim:        true,
		Shadow:       true,
		LightDismiss: true,
		TrapFocus:    true,
		OnClose:      onClose,
	}, nil, time.Now())
}

// OpenDrawer mounts a full-height side inspector panel on DrawerLeft or DrawerRight.
func OpenDrawer(rt *ui.Runtime, title string, body *ui.Node, side DrawerSide, width int, onClose func(cancelled bool)) ui.OverlayHandle {
	if rt == nil {
		return ui.OverlayHandle{}
	}
	if width <= 0 {
		width = 42
	}
	hdr := HStack(
		Text(title).Bold().Node(),
		Spacer(),
		Text(rt.Locale().T(i18n.KeyEscClose)).Dim().Node(),
	).Height(layout.Px(1))

	panel := VStack(hdr, Divider(false)).
		SetDebugName("Drawer").
		Width(layout.Px(width)).
		Height(layout.Pct(100)).
		Border(buffer.BorderLeftRail, rt.Theme().Accent).
		BG(rt.Theme().Float).
		Padding(layout.PadXY(2, 1)).
		Gap(1)
	if body != nil {
		body.Flex(1)
		panel.Add(body)
	}
	align := layout.AlignEnd
	if side == DrawerLeft {
		align = layout.AlignStart
	}
	wrapper := VStack(panel).Align(align)
	return rt.Overlays().Open(wrapper, ui.OverlayOptions{
		Layer:        ui.LayerDrawer,
		Scrim:        true,
		Shadow:       true,
		LightDismiss: true,
		TrapFocus:    true,
		OnClose:      onClose,
	}, nil, time.Now())
}

// OpenConfirmDialog presents a two-button OK / Cancel confirmation modal.
func OpenConfirmDialog(rt *ui.Runtime, title, message string, onConfirm, onCancel func()) ui.OverlayHandle {
	if rt == nil {
		return ui.OverlayHandle{}
	}
	var handle ui.OverlayHandle
	confirmed := false
	okBtn := Button(rt.Locale().T(i18n.KeyConfirm), func() {
		confirmed = true
		handle.Close(false)
		if onConfirm != nil {
			onConfirm()
		}
	}).Primary().Node()
	cancelBtn := Button(rt.Locale().T(i18n.KeyCancel), func() {
		handle.Close(true)
	}).Ghost().Node()

	body := Text(message).Wrap(true).Node()
	footer := HStack(Spacer(), cancelBtn, okBtn).Height(layout.Px(1)).Gap(2)
	handle = OpenModal(rt, title, body, footer, 54, 9, func(cancelled bool) {
		if (cancelled || !confirmed) && onCancel != nil {
			onCancel()
		}
	})
	return handle
}

type fuzzyListRow[T any] struct {
	item      T
	label     string
	positions []int
	score     int
	origIdx   int
}

type fuzzyListRenderer[T any] struct {
	onPick func(T)
}

func (r *fuzzyListRenderer[T]) Measure(row fuzzyListRow[T], width int, ctx *ui.MeasureCtx) int {
	mode := text.WidthUnicode2027
	if ctx != nil {
		mode = ctx.WidthMode
	}
	innerW := max(8, width-2)
	lines := text.Wrap(row.label, innerW, mode)
	return max(1, min(3, len(lines)))
}

func (r *fuzzyListRenderer[T]) Paint(row fuzzyListRow[T], _ int, rect buffer.Rect, st ItemState, ctx *ui.PaintCtx) {
	fg := ctx.Theme.TextPrimary
	if st.Selected {
		ctx.Buf.FillRect(rect, ctx.Theme.Selected)
		fg = ctx.Theme.AccentSoft
	} else if st.Hovered {
		ctx.Buf.FillRect(rect, ctx.Theme.Hover)
	}
	for ry := rect.Y; ry < rect.Bottom(); ry++ {
		if st.Selected {
			ctx.Buf.SetRune(rect.X, ry, '▎', ctx.Theme.Accent, color.None, 0)
		}
	}
	innerW := max(1, rect.W-2)
	lines := wrapSelectLines(row.label, innerW, max(1, rect.H), ctx.Buf.WidthMode())
	runeOff := 0
	for i, line := range lines {
		ry := rect.Y + i
		if ry >= rect.Bottom() {
			break
		}
		shifted := make([]int, 0, len(row.positions))
		lineRunes := len([]rune(line))
		for _, p := range row.positions {
			rel := p - runeOff
			if rel >= 0 && rel < lineRunes {
				shifted = append(shifted, rel)
			}
		}
		paintFuzzyText(ctx.Buf, rect.X+2, ry, innerW, line, shifted, fg, ctx.Theme.Accent)
		runeOff += lineRunes
	}
}

func paintFuzzyText(b *buffer.Buffer, x, y, maxW int, s string, positions []int, fg, hi color.RGBA) {
	if maxW <= 0 || s == "" {
		return
	}
	if len(positions) == 0 {
		b.DrawTextTrunc(x, y, maxW, s, fg, color.None, 0)
		return
	}
	posSet := make(map[int]bool, len(positions))
	for _, p := range positions {
		posSet[p] = true
	}
	cx := x
	rem := maxW
	ri := 0
	for _, r := range s {
		if rem <= 0 {
			break
		}
		col := fg
		var attr buffer.Attr
		if posSet[ri] {
			col = hi
			attr = buffer.AttrBold
		}
		n := b.DrawText(cx, y, rem, string(r), col, color.None, attr)
		cx += n
		rem -= n
		ri++
	}
}

func (r *fuzzyListRenderer[T]) OnClick(row fuzzyListRow[T], _ int, _ uint32, ctx *ui.EventCtx) {
	if r.onPick != nil {
		r.onPick(row.item)
	}
	ctx.StopPropagation()
}

// OpenListDialog mounts a fuzzy-searchable modal picker over items.
func OpenListDialog[T any](rt *ui.Runtime, title string, items []T, labelFn func(T) string, onSelect func(T)) ui.OverlayHandle {
	if rt == nil {
		return ui.OverlayHandle{}
	}
	var handle ui.OverlayHandle
	pick := func(it T) {
		handle.Close(false)
		if onSelect != nil {
			onSelect(it)
		}
	}
	search := NewTextInput()
	search.Placeholder = rt.Locale().T(i18n.KeySearch)
	vl := NewVirtualList[fuzzyListRow[T], int](&fuzzyListRenderer[T]{onPick: pick})

	rebuild := func(q string) {
		q = strings.TrimSpace(q)
		rows := make([]fuzzyListRow[T], 0, len(items))
		for i, it := range items {
			lbl := labelFn(it)
			if q == "" {
				rows = append(rows, fuzzyListRow[T]{item: it, label: lbl, origIdx: i})
				continue
			}
			if score, pos, ok := FuzzyMatch(q, lbl); ok {
				rows = append(rows, fuzzyListRow[T]{item: it, label: lbl, positions: pos, score: score, origIdx: i})
			}
		}
		if q != "" {
			sort.SliceStable(rows, func(i, j int) bool { return rows[i].score > rows[j].score })
		}
		vl.SetItems(rows, func(r fuzzyListRow[T]) int { return r.origIdx })
		if len(rows) > 0 {
			vl.Select(0)
		}
	}
	search.OnChange = rebuild
	search.OnSubmit = func(_ string) {
		if row, ok := vl.Item(vl.Selected()); ok {
			pick(row.item)
		}
	}
	search.Node().OnCapture(func(ctx *ui.EventCtx, ev ui.Event) {
		ke, ok := ev.(ui.KeyEvent)
		if !ok {
			return
		}
		switch ke.Code {
		case input.KeyDown:
			vl.Select(min(max(0, vl.Len()-1), vl.Selected()+1))
			ctx.StopPropagation()
		case input.KeyUp:
			vl.Select(max(0, vl.Selected()-1))
			ctx.StopPropagation()
		}
	})
	rebuild("")

	body := VStack(search.Node().Height(layout.Px(1)), vl.Node().Flex(1)).Gap(1)
	h := min(18, max(8, len(items)+6))
	handle = OpenModal(rt, title, body, nil, 60, h, nil)
	rt.Focus().Focus(search.Node(), time.Now())
	return handle
}
