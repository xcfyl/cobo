package widget

import (
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

// ButtonVariant selects the visual hierarchy of a Button.
type ButtonVariant uint8

const (
	BtnDefault ButtonVariant = iota
	BtnPrimary
	BtnGhost
	BtnDanger
)

// ButtonBuilder configures and exposes a retained focusable button ui.Node.
type ButtonBuilder struct {
	node *ui.Node
	el   *buttonElement
}

type buttonElement struct {
	label   string
	variant ButtonVariant
	tone    Tone
	hasTone bool
	onClick func()
}

// Button creates a focusable, hover-highlighted button triggered by left-click, Enter, or Space.
func Button(label string, onClick func()) *ButtonBuilder {
	el := &buttonElement{label: label, variant: BtnDefault, onClick: onClick}
	n := ui.NewNode(el).
		SetDebugName("Button:" + label).
		Focusable(true).
		Height(layout.Px(1)).
		NoShrink()
	return &ButtonBuilder{node: n, el: el}
}

func (bb *ButtonBuilder) Primary() *ButtonBuilder {
	bb.el.variant = BtnPrimary
	bb.node.MarkDirty(ui.DirtyPaint)
	return bb
}

func (bb *ButtonBuilder) Ghost() *ButtonBuilder {
	bb.el.variant = BtnGhost
	bb.node.MarkDirty(ui.DirtyPaint)
	return bb
}

func (bb *ButtonBuilder) Danger() *ButtonBuilder {
	bb.el.variant = BtnDanger
	bb.node.MarkDirty(ui.DirtyPaint)
	return bb
}

func (bb *ButtonBuilder) Variant(v ButtonVariant) *ButtonBuilder {
	bb.el.variant = v
	bb.node.MarkDirty(ui.DirtyPaint)
	return bb
}

func (bb *ButtonBuilder) Tone(t Tone) *ButtonBuilder {
	bb.el.tone = t
	bb.el.hasTone = true
	bb.node.MarkDirty(ui.DirtyPaint)
	return bb
}

func (bb *ButtonBuilder) Disabled(on bool) *ButtonBuilder {
	bb.node.Disabled(on)
	return bb
}

func (bb *ButtonBuilder) Node() *ui.Node { return bb.node }

func (b *buttonElement) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	pad := 4
	if b.variant == BtnGhost {
		pad = 2
	}
	return text.StringWidth(b.label, ctx.WidthMode) + pad, 1
}

func (b *buttonElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	fg := th.TextPrimary
	bg := th.Plane
	var attr buffer.Attr

	switch b.variant {
	case BtnPrimary:
		bg = th.Accent
		fg = th.TextInverse
		attr = buffer.AttrBold
		if ctx.Hovered && !ctx.Focused {
			bg = th.AccentSoft
		}
		if ctx.Focused {
			attr |= buffer.AttrUnderline
		}
	case BtnDanger:
		bg = th.Danger
		fg = th.TextInverse
		attr = buffer.AttrBold
		if ctx.Focused {
			attr |= buffer.AttrUnderline
		}
	case BtnGhost:
		bg = color.None
		fg = th.Accent
		if b.hasTone {
			if b.tone == ToneNeutral {
				fg = th.TextMuted
			} else {
				fg = toneColor(b.tone, th)
				attr = buffer.AttrBold
			}
		}
		if ctx.Focused {
			bg = th.Selected
			if !b.hasTone {
				fg = th.AccentSoft
			}
			attr = buffer.AttrBold
		} else if ctx.Hovered {
			bg = th.Hover
			if b.hasTone && b.tone == ToneNeutral {
				fg = th.TextPrimary
			}
		}
	default: // BtnDefault
		if ctx.Focused {
			bg = th.Selected
			fg = th.AccentSoft
			attr = buffer.AttrBold
		} else if ctx.Hovered {
			bg = th.Hover
		}
	}
	if ctx.Disabled {
		fg = th.TextMuted
		bg = th.Recess
		attr = buffer.AttrDim
	}

	if !bg.IsNone() {
		ctx.Buf.FillRect(r, bg)
	}
	mode := ctx.Buf.WidthMode()
	lw := text.StringWidth(b.label, mode)
	tx := r.X + max(0, (r.W-lw)/2)
	ctx.Buf.DrawTextTrunc(tx, r.Y, max(0, r.W-(tx-r.X)), b.label, fg, color.None, attr)
	if ctx.Focused && !ctx.Disabled && r.W >= 4 && b.variant != BtnGhost {
		ctx.Buf.SetRune(r.X, r.Y, '›', fg, color.None, buffer.AttrBold)
	}
}

func (b *buttonElement) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if b.onClick == nil {
		return
	}
	switch e := ev.(type) {
	case ui.MouseEvent:
		if e.Kind == input.MousePress && e.Button == input.ButtonLeft {
			b.onClick()
			ctx.StopPropagation()
		}
	case ui.KeyEvent:
		if e.Code == input.KeyEnter || (e.Code == input.KeyText && e.Text == " " && e.Mod == 0) {
			b.onClick()
			ctx.StopPropagation()
		}
	}
}

// TextInput is a single-line retained input control backed by edit.Buffer with
// horizontal scrolling following the cursor, bracketed paste, secret masking with
// Ctrl+E reveal toggle, validation error display, and accurate hardware IME cursor.
type TextInput struct {
	Buf         *edit.Buffer
	Placeholder string
	Secret      bool
	Revealed    bool
	Error       string
	OnChange    func(value string)
	OnSubmit    func(value string)

	node       *ui.Node
	scrollX    int
	lastInnerX int
	lastInnerW int
	lastY      int
}

// NewTextInput constructs a focusable single-line TextInput.
func NewTextInput() *TextInput {
	ti := &TextInput{
		Buf: edit.NewBuffer(),
	}
	ti.node = ui.NewNode(ti).
		SetDebugName("TextInput").
		Focusable(true).
		Overflow(layout.OverflowHidden)
	return ti
}

// Node returns the retained ui.Node for this TextInput.
func (ti *TextInput) Node() *ui.Node { return ti.node }

// Value returns the current text content.
func (ti *TextInput) Value() string { return ti.Buf.Text() }

// SetValue replaces the buffer contents without firing OnChange.
func (ti *TextInput) SetValue(s string) {
	clean := sanitizeSingleLine(s)
	ti.Buf.SetText(clean)
	ti.scrollX = 0
	ti.node.MarkDirty(ui.DirtyPaint)
}

// SetError sets or clears the inline validation error displayed below the field.
func (ti *TextInput) SetError(msg string) {
	if ti.Error == msg {
		return
	}
	ti.Error = msg
	ti.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// ToggleReveal toggles plaintext visibility when Secret is true and returns the new state.
func (ti *TextInput) ToggleReveal() bool {
	ti.Revealed = !ti.Revealed
	ti.node.MarkDirty(ui.DirtyPaint)
	return ti.Revealed
}

func sanitizeSingleLine(s string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(s)
}

func (ti *TextInput) displayGraphemes(mode text.WidthMode) (gs []string, widths []int, cursorCol int) {
	n := ti.Buf.Len()
	cur := ti.Buf.Cursor()
	gs = make([]string, n)
	widths = make([]int, n)
	col := 0
	masked := ti.Secret && !ti.Revealed
	for i := range n {
		if i == cur {
			cursorCol = col
		}
		if masked {
			gs[i] = "•"
			widths[i] = 1
			col++
		} else {
			g := ti.Buf.At(i)
			w := text.MeasureGrapheme(g, mode).Width
			gs[i] = g
			widths[i] = w
			col += w
		}
	}
	if cur >= n {
		cursorCol = col
	}
	return gs, widths, cursorCol
}

func (ti *TextInput) syncScroll(cursorCol, innerW int) {
	if innerW <= 0 {
		ti.scrollX = 0
		return
	}
	if cursorCol < ti.scrollX {
		ti.scrollX = cursorCol
	} else if cursorCol >= ti.scrollX+innerW {
		ti.scrollX = cursorCol - innerW + 1
	}
	if ti.scrollX < 0 {
		ti.scrollX = 0
	}
}

// Measure implements ui.Element.
func (ti *TextInput) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	h := 1
	if ti.Error != "" {
		h = 2
	}
	if availW > 0 {
		return availW, h
	}
	return 24, h
}

// Paint implements ui.Element.
func (ti *TextInput) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	b := ctx.Buf
	th := ctx.Theme
	mode := b.WidthMode()

	fieldR := buffer.Rect{X: r.X, Y: r.Y, W: r.W, H: 1}
	b.FillRect(fieldR, th.Input)

	rail := th.Rail
	if ti.Error != "" {
		rail = th.Danger
	} else if ctx.Focused {
		rail = th.FocusBar
	}
	b.SetRune(r.X, r.Y, '┃', rail, color.None, 0)

	innerX := r.X + 2
	rightPad := 1
	if r.W <= 3 {
		innerX = r.X + 1
		rightPad = 0
	}
	innerW := max(1, r.W-(innerX-r.X)-rightPad)
	ti.lastInnerX = innerX
	ti.lastInnerW = innerW
	ti.lastY = r.Y

	if ti.Buf.Empty() {
		ti.scrollX = 0
		if ti.Placeholder != "" {
			b.DrawTextTrunc(innerX, r.Y, innerW, ti.Placeholder, th.TextMuted, color.None, 0)
		}
	} else {
		gs, widths, cursorCol := ti.displayGraphemes(mode)
		ti.syncScroll(cursorCol, innerW)
		selStart, selEnd := ti.Buf.SelectionRange()
		hasSel := ti.Buf.HasSelection()

		col := 0
		for i, g := range gs {
			gw := widths[i]
			if gw == 0 {
				continue
			}
			nextCol := col + gw
			if nextCol <= ti.scrollX {
				col = nextCol
				continue
			}
			screenCol := col - ti.scrollX
			if screenCol >= innerW {
				break
			}
			// If a wide grapheme is half-clipped on the left edge, draw a space instead.
			if screenCol < 0 {
				b.SetRune(innerX, r.Y, ' ', th.TextPrimary, color.None, 0)
				col = nextCol
				continue
			}
			if screenCol+gw > innerW {
				break
			}
			fg := th.TextPrimary
			if ctx.Disabled {
				fg = th.TextMuted
			}
			bg := color.None
			if hasSel && i >= selStart && i < selEnd {
				bg = th.Selection
			}
			b.DrawText(innerX+screenCol, r.Y, innerW-screenCol, g, fg, bg, 0)
			col = nextCol
		}
	}

	if ti.Error != "" && r.H >= 2 {
		b.DrawTextTrunc(r.X+2, r.Y+1, max(0, r.W-2), "✕ "+ti.Error, th.Danger, color.None, 0)
	}
}

// Cursor implements ui.CursorProvider for accurate hardware CJK IME placement.
func (ti *TextInput) Cursor(ctx *ui.PaintCtx) render.CursorSpec {
	if !ctx.Focused || ctx.Disabled || ti.lastInnerW <= 0 {
		return render.CursorSpec{}
	}
	mode := text.WidthUnicode2027
	if ctx.Buf != nil {
		mode = ctx.Buf.WidthMode()
	}
	_, _, cursorCol := ti.displayGraphemes(mode)
	ti.syncScroll(cursorCol, ti.lastInnerW)
	off := min(ti.lastInnerW-1, max(0, cursorCol-ti.scrollX))
	return render.CursorSpec{
		X:       ti.lastInnerX + off,
		Y:       ti.lastY,
		Visible: true,
		Style:   render.CursorBar,
	}
}

func (ti *TextInput) notifyChange(prev string) {
	cur := ti.Buf.Text()
	ti.node.MarkDirty(ui.DirtyPaint)
	if cur != prev && ti.OnChange != nil {
		ti.OnChange(cur)
	}
}

// OnEvent implements ui.EventHandler.
func (ti *TextInput) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	switch e := ev.(type) {
	case ui.PasteEvent:
		clean := sanitizeSingleLine(e.Text)
		if clean == "" {
			return
		}
		prev := ti.Buf.Text()
		ti.Buf.Insert(clean, ctx.Now)
		ti.notifyChange(prev)
		ctx.StopPropagation()
	case ui.MouseEvent:
		if e.Kind == input.MousePress && e.Button == input.ButtonLeft {
			// Position cursor near clicked column.
			if ti.lastInnerW > 0 {
				targetCol := ti.scrollX + max(0, e.X-ti.lastInnerX)
				_, widths, _ := ti.displayGraphemes(text.WidthUnicode2027)
				col := 0
				pos := len(widths)
				for i, w := range widths {
					if col+w/2 >= targetCol {
						pos = i
						break
					}
					col += w
				}
				ti.Buf.SetCursor(pos, false)
				ti.node.MarkDirty(ui.DirtyPaint)
			}
			ctx.MarkHandled()
		}
	case ui.KeyEvent:
		keepSel := e.Mod&input.ModShift != 0
		prev := ti.Buf.Text()
		switch e.Code {
		case input.KeyEnter:
			if ti.OnSubmit != nil {
				ti.OnSubmit(prev)
			}
			ctx.StopPropagation()
		case input.KeyLeft:
			if e.Mod&input.ModAlt != 0 {
				ti.Buf.MoveWordLeft(keepSel)
			} else {
				ti.Buf.MoveLeft(keepSel)
			}
			ti.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyRight:
			if e.Mod&input.ModAlt != 0 {
				ti.Buf.MoveWordRight(keepSel)
			} else {
				ti.Buf.MoveRight(keepSel)
			}
			ti.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyHome:
			ti.Buf.MoveLineStart(keepSel)
			ti.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyEnd:
			ti.Buf.MoveLineEnd(keepSel)
			ti.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyBackspace:
			if e.Mod&input.ModAlt != 0 {
				ti.Buf.DeleteWordLeft(ctx.Now)
			} else {
				ti.Buf.Backspace(ctx.Now)
			}
			ti.notifyChange(prev)
			ctx.StopPropagation()
		case input.KeyDelete:
			if e.Mod&input.ModAlt != 0 {
				ti.Buf.DeleteWordRight(ctx.Now)
			} else {
				ti.Buf.Delete(ctx.Now)
			}
			ti.notifyChange(prev)
			ctx.StopPropagation()
		case input.KeyText:
			if e.Mod&input.ModCtrl != 0 {
				switch strings.ToLower(e.Text) {
				case "a":
					ti.Buf.MoveLineStart(false)
					ti.node.MarkDirty(ui.DirtyPaint)
					ctx.StopPropagation()
				case "e":
					if ti.Secret {
						ti.ToggleReveal()
					} else {
						ti.Buf.MoveLineEnd(false)
						ti.node.MarkDirty(ui.DirtyPaint)
					}
					ctx.StopPropagation()
				case "u":
					ti.Buf.KillToLineStart(ctx.Now)
					ti.notifyChange(prev)
					ctx.StopPropagation()
				case "k":
					ti.Buf.KillToLineEnd(ctx.Now)
					ti.notifyChange(prev)
					ctx.StopPropagation()
				case "w":
					ti.Buf.DeleteWordLeft(ctx.Now)
					ti.notifyChange(prev)
					ctx.StopPropagation()
				case "z":
					if ti.Buf.Undo() {
						ti.notifyChange(prev)
					}
					ctx.StopPropagation()
				case "y":
					if ti.Buf.Redo() {
						ti.notifyChange(prev)
					}
					ctx.StopPropagation()
				}
				return
			}
			if e.Mod&(input.ModAlt|input.ModSuper) == 0 {
				ti.Buf.Insert(sanitizeSingleLine(e.Text), ctx.Now)
				ti.notifyChange(prev)
				ctx.StopPropagation()
			}
		}
	}
}

// Checkbox creates a reactive focusable checkbox bound to checked.
func Checkbox(label string, checked *state.Signal[bool]) *ui.Node {
	el := &checkboxElement{label: label, checked: checked}
	n := ui.NewNode(el).
		SetDebugName("Checkbox:" + label).
		Focusable(true).
		Height(layout.Px(1)).
		NoShrink()
	if checked != nil {
		n.Effect(func(nd *ui.Node) func() {
			_ = checked.Get()
			nd.MarkDirty(ui.DirtyPaint)
			return nil
		})
	}
	return n
}

type checkboxElement struct {
	label   string
	checked *state.Signal[bool]
}

func (c *checkboxElement) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	w := 3
	if c.label != "" {
		w += 1 + text.StringWidth(c.label, ctx.WidthMode)
	}
	return w, 1
}

func (c *checkboxElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	on := c.checked != nil && c.checked.Peek()
	boxStr := "[ ]"
	boxFG := th.TextMuted
	if on {
		boxStr = "[✓]"
		boxFG = th.Accent
	}
	lblFG := th.TextPrimary
	var attr buffer.Attr
	if ctx.Focused {
		ctx.Buf.FillRect(r, th.Selected)
		lblFG = th.AccentSoft
		attr = buffer.AttrBold
	} else if ctx.Hovered {
		ctx.Buf.FillRect(r, th.Hover)
	}
	ctx.Buf.DrawText(r.X, r.Y, r.W, boxStr, boxFG, color.None, buffer.AttrBold)
	if c.label != "" && r.W > 4 {
		ctx.Buf.DrawTextTrunc(r.X+4, r.Y, r.W-4, c.label, lblFG, color.None, attr)
	}
}

func (c *checkboxElement) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if c.checked == nil {
		return
	}
	toggle := false
	switch e := ev.(type) {
	case ui.MouseEvent:
		toggle = e.Kind == input.MousePress && e.Button == input.ButtonLeft
	case ui.KeyEvent:
		toggle = e.Code == input.KeyEnter || (e.Code == input.KeyText && e.Text == " " && e.Mod == 0)
	}
	if toggle {
		c.checked.Update(func(v bool) bool { return !v })
		ctx.StopPropagation()
	}
}

// Switch creates a reactive focusable binary toggle switch bound to on.
func Switch(label string, on *state.Signal[bool]) *ui.Node {
	el := &switchElement{label: label, on: on}
	n := ui.NewNode(el).
		SetDebugName("Switch:" + label).
		Focusable(true).
		Height(layout.Px(1)).
		NoShrink()
	if on != nil {
		n.Effect(func(nd *ui.Node) func() {
			_ = on.Get()
			nd.MarkDirty(ui.DirtyPaint)
			return nil
		})
	}
	return n
}

type switchElement struct {
	label string
	on    *state.Signal[bool]
}

func (s *switchElement) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	w := 3
	if s.label != "" {
		w += 1 + text.StringWidth(s.label, ctx.WidthMode)
	}
	return w, 1
}

func (s *switchElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	active := s.on != nil && s.on.Peek()
	glyph := "○──"
	fg := th.TextMuted
	if active {
		glyph = "──●"
		fg = th.Success
	}
	lblFG := th.TextPrimary
	var attr buffer.Attr
	if ctx.Focused {
		ctx.Buf.FillRect(r, th.Selected)
		lblFG = th.AccentSoft
		attr = buffer.AttrBold
	} else if ctx.Hovered {
		ctx.Buf.FillRect(r, th.Hover)
	}
	ctx.Buf.DrawText(r.X, r.Y, r.W, glyph, fg, color.None, buffer.AttrBold)
	if s.label != "" && r.W > 4 {
		ctx.Buf.DrawTextTrunc(r.X+4, r.Y, r.W-4, s.label, lblFG, color.None, attr)
	}
}

func (s *switchElement) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if s.on == nil {
		return
	}
	toggle := false
	switch e := ev.(type) {
	case ui.MouseEvent:
		toggle = e.Kind == input.MousePress && e.Button == input.ButtonLeft
	case ui.KeyEvent:
		toggle = e.Code == input.KeyEnter || (e.Code == input.KeyText && e.Text == " " && e.Mod == 0)
	}
	if toggle {
		s.on.Update(func(v bool) bool { return !v })
		ctx.StopPropagation()
	}
}

// RadioOption defines a single mutually exclusive option in a RadioGroup.
type RadioOption[T comparable] struct {
	Value T
	Label string
}

// RadioGroup builds a reactive vertical mutually-exclusive selector supporting
// arrow-key cycling and direct row clicks.
func RadioGroup[T comparable](opts []RadioOption[T], selected *state.Signal[T]) *ui.Node {
	cp := make([]RadioOption[T], len(opts))
	copy(cp, opts)
	el := &radioGroupElement[T]{opts: cp, selected: selected, hovered: -1}
	n := ui.NewNode(el).
		SetDebugName("RadioGroup").
		Focusable(true).
		Height(layout.Px(max(1, len(cp)))).
		NoShrink()
	if selected != nil {
		n.Effect(func(nd *ui.Node) func() {
			_ = selected.Get()
			nd.MarkDirty(ui.DirtyPaint)
			return nil
		})
	}
	return n
}

type radioGroupElement[T comparable] struct {
	opts     []RadioOption[T]
	selected *state.Signal[T]
	hovered  int
	lastRect buffer.Rect
}

func (rg *radioGroupElement[T]) HitSpan() uint32 {
	return uint32(max(1, len(rg.opts)+1))
}

func (rg *radioGroupElement[T]) currentIndex() int {
	if rg.selected == nil || len(rg.opts) == 0 {
		return 0
	}
	cur := rg.selected.Peek()
	for i, o := range rg.opts {
		if o.Value == cur {
			return i
		}
	}
	return 0
}

func (rg *radioGroupElement[T]) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	maxW := 4
	for _, o := range rg.opts {
		maxW = max(maxW, 2+text.StringWidth(o.Label, ctx.WidthMode))
	}
	return maxW, max(1, len(rg.opts))
}

func (rg *radioGroupElement[T]) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	rg.lastRect = r
	if r.Empty() || len(rg.opts) == 0 {
		return
	}
	th := ctx.Theme
	b := ctx.Buf
	base := uint32(ctx.Node.ID())
	var curVal T
	hasSel := rg.selected != nil
	if hasSel {
		curVal = rg.selected.Peek()
	}
	for i := 0; i < len(rg.opts) && i < r.H; i++ {
		o := rg.opts[i]
		y := r.Y + i
		rowR := buffer.Rect{X: r.X, Y: y, W: r.W, H: 1}
		if base != 0 {
			b.RegisterHit(rowR, base+uint32(i+1))
		}
		isSel := hasSel && o.Value == curVal
		if isSel && ctx.Focused {
			b.FillRect(rowR, th.Selected)
		} else if i == rg.hovered {
			b.FillRect(rowR, th.Hover)
		}
		dot := "○"
		dotFG := th.TextMuted
		lblFG := th.TextPrimary
		var attr buffer.Attr
		if isSel {
			dot = "◉"
			dotFG = th.Accent
			if ctx.Focused {
				lblFG = th.AccentSoft
				attr = buffer.AttrBold
			}
		}
		b.DrawText(r.X, y, r.W, dot, dotFG, color.None, buffer.AttrBold)
		if r.W > 2 {
			b.DrawTextTrunc(r.X+2, y, r.W-2, o.Label, lblFG, color.None, attr)
		}
	}
}

func (rg *radioGroupElement[T]) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if len(rg.opts) == 0 {
		return
	}
	switch e := ev.(type) {
	case ui.MouseLeaveEvent:
		if rg.hovered != -1 {
			rg.hovered = -1
			ctx.CurrentTarget.MarkDirty(ui.DirtyPaint)
		}
	case ui.MouseEvent:
		idx := -1
		if ctx.SubHit > 0 && int(ctx.SubHit-1) < len(rg.opts) {
			idx = int(ctx.SubHit - 1)
		} else if !rg.lastRect.Empty() && e.Y >= rg.lastRect.Y && e.Y < rg.lastRect.Y+len(rg.opts) {
			idx = e.Y - rg.lastRect.Y
		}
		switch e.Kind {
		case input.MouseMove:
			if idx != rg.hovered {
				rg.hovered = idx
				ctx.CurrentTarget.MarkDirty(ui.DirtyPaint)
			}
		case input.MousePress:
			if e.Button == input.ButtonLeft && idx >= 0 && rg.selected != nil {
				rg.selected.Set(rg.opts[idx].Value)
				ctx.StopPropagation()
			}
		}
	case ui.KeyEvent:
		if rg.selected == nil {
			return
		}
		cur := rg.currentIndex()
		switch e.Code {
		case input.KeyUp, input.KeyLeft:
			next := (cur - 1 + len(rg.opts)) % len(rg.opts)
			rg.selected.Set(rg.opts[next].Value)
			ctx.StopPropagation()
		case input.KeyDown, input.KeyRight:
			next := (cur + 1) % len(rg.opts)
			rg.selected.Set(rg.opts[next].Value)
			ctx.StopPropagation()
		case input.KeyHome:
			rg.selected.Set(rg.opts[0].Value)
			ctx.StopPropagation()
		case input.KeyEnd:
			rg.selected.Set(rg.opts[len(rg.opts)-1].Value)
			ctx.StopPropagation()
		case input.KeyEnter:
			rg.selected.Set(rg.opts[cur].Value)
			ctx.StopPropagation()
		case input.KeyText:
			if e.Text == " " && e.Mod == 0 {
				rg.selected.Set(rg.opts[cur].Value)
				ctx.StopPropagation()
			}
		}
	}
}
