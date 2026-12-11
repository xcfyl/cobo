package widget

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

// Tone classifies semantic emphasis across declarative UI widgets.
type Tone uint8

const (
	ToneNeutral Tone = iota
	ToneAccent
	ToneSuccess
	ToneWarning
	ToneDanger
)

func toneColor(t Tone, th theme.Theme) color.RGBA {
	switch t {
	case ToneAccent:
		return th.Accent
	case ToneSuccess:
		return th.Success
	case ToneWarning:
		return th.Warning
	case ToneDanger:
		return th.Danger
	default:
		return th.TextSecondary
	}
}

func toneRailColor(t Tone, th theme.Theme) color.RGBA {
	if t == ToneNeutral {
		return th.Rail
	}
	return toneColor(t, th)
}

func toneTintBG(t Tone, th theme.Theme) color.RGBA {
	if t == ToneNeutral {
		return th.Plane
	}
	base := th.Float
	if base.IsNone() {
		base = th.Plane
	}
	if base.IsNone() {
		base = th.Canvas
	}
	var alpha uint8 = 34
	if th.Light {
		alpha = 26
	}
	return toneColor(t, th).WithAlpha(alpha).Over(base)
}

// Layout container helpers forwarding directly to pkg/tui/ui.
func Box(children ...*ui.Node) *ui.Node    { return ui.Box(children...) }
func VStack(children ...*ui.Node) *ui.Node { return ui.VStack(children...) }
func HStack(children ...*ui.Node) *ui.Node { return ui.HStack(children...) }
func Spacer() *ui.Node                     { return ui.Spacer() }

// Divider renders a hairline horizontal or vertical rule with an optional centered/leading label.
func Divider(vertical bool, label ...string) *ui.Node {
	lbl := ""
	if len(label) > 0 {
		lbl = label[0]
	}
	el := &dividerElement{vertical: vertical, label: lbl}
	n := ui.NewNode(el).SetDebugName("Divider")
	if vertical {
		n.Width(layout.Px(1)).NoShrink()
	} else {
		n.Height(layout.Px(1)).NoShrink()
	}
	return n
}

type dividerElement struct {
	vertical bool
	label    string
}

func (d *dividerElement) Measure(ctx *ui.MeasureCtx, availW, availH int) (int, int) {
	if d.vertical {
		return 1, max(1, availH)
	}
	if d.label != "" {
		lw := text.StringWidth(d.label, ctx.WidthMode) + 6
		if availW > 0 {
			return max(min(availW, lw), availW), 1
		}
		return lw, 1
	}
	return max(1, availW), 1
}

func (d *dividerElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	b := ctx.Buf
	th := ctx.Theme
	if d.vertical {
		b.DrawVLine(r.X, r.Y, r.H, '│', th.Hairline, color.None)
		return
	}
	b.DrawHLine(r.X, r.Y, r.W, '─', th.Hairline, color.None)
	if d.label != "" && r.W >= 6 {
		tag := " " + d.label + " "
		tw := text.StringWidth(tag, b.WidthMode())
		maxW := r.W - 4
		if tw > maxW {
			tw = maxW
		}
		b.DrawTextTrunc(r.X+2, r.Y, tw, tag, th.TextMuted, color.None, 0)
	}
}

// Card wraps body inside a Cobo-styled elevated Plane surface with a semantic left rail
// and optional bold title header.
func Card(title string, body *ui.Node, tone ...Tone) *ui.Node {
	tn := ToneNeutral
	if len(tone) > 0 {
		tn = tone[0]
	}
	el := &cardElement{tone: tn}
	n := ui.NewNode(el).
		SetDebugName("Card").
		Direction(layout.Column).
		Padding(layout.Insets{Top: 1, Right: 2, Bottom: 1, Left: 2}).
		MinSize(4, 3).
		Gap(1)
	if title != "" {
		hdr := Text(title).Bold()
		if tn != ToneNeutral {
			hdr.Tone(tn)
		}
		n.Add(hdr.Node().Height(layout.Px(1)).NoShrink())
	}
	if body != nil {
		n.Add(body)
	}
	return n
}

type cardElement struct {
	tone Tone
}

func (c *cardElement) MeasureFromChildren() bool { return true }

func (c *cardElement) Measure(_ *ui.MeasureCtx, availW, availH int) (int, int) {
	return max(4, availW), max(3, availH)
}

func (c *cardElement) Paint(ctx *ui.PaintCtx, _ buffer.Rect) {
	box := ctx.Node.Bounds()
	if box.Empty() {
		return
	}
	b := ctx.Buf
	th := ctx.Theme
	b.FillRect(box, th.Plane)
	b.DrawBorder(box, buffer.BorderLeftRail, toneRailColor(c.tone, th), color.None)
	if box.W > 1 {
		b.DrawHLine(box.X+1, box.Y, box.W-1, '─', th.Hairline, color.None)
		if box.H > 1 {
			b.DrawHLine(box.X+1, box.Bottom()-1, box.W-1, '─', th.Hairline, color.None)
		}
	}
}

// SplitPane is a horizontal or vertical two-pane container with ratio in (0..1),
// minimum pane constraints, pointer-captured drag resizing, and '[' / ']' keyboard nudge.
type SplitPane struct {
	MinFirst  int
	MinSecond int

	vertical bool
	ratio    float32
	dragging bool
	lastSpan int
	onResize func(ratio float32)

	root       *ui.Node
	firstSlot  *ui.Node
	handle     *ui.Node
	secondSlot *ui.Node
}

// NewSplitPane creates a two-pane resizable SplitPane.
// When vertical is false, panes sit side-by-side (left | right); when true, top / bottom.
func NewSplitPane(vertical bool, first, second *ui.Node, ratio float32) *SplitPane {
	if ratio <= 0 || ratio >= 1 {
		ratio = 0.5
	}
	sp := &SplitPane{
		MinFirst:  4,
		MinSecond: 4,
		vertical:  vertical,
		ratio:     ratio,
	}
	sp.firstSlot = ui.Box(first).SetDebugName("SplitFirst").Overflow(layout.OverflowHidden)
	sp.secondSlot = ui.Box(second).SetDebugName("SplitSecond").Overflow(layout.OverflowHidden)

	hEl := &splitHandleElement{sp: sp}
	sp.handle = ui.NewNode(hEl).SetDebugName("SplitHandle").Focusable(true).NoShrink()
	if vertical {
		sp.handle.Height(layout.Px(1))
	} else {
		sp.handle.Width(layout.Px(1))
	}

	dir := layout.Row
	if vertical {
		dir = layout.Column
	}
	sp.root = ui.NewNode(nil).
		SetDebugName("SplitPane").
		Direction(dir).
		Align(layout.AlignStretch).
		Add(sp.firstSlot, sp.handle, sp.secondSlot).
		On(func(ctx *ui.EventCtx, ev ui.Event) {
			ke, ok := ev.(ui.KeyEvent)
			if !ok || ke.Code != input.KeyText || ke.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) != 0 {
				return
			}
			switch ke.Text {
			case "[":
				sp.SetRatio(sp.ratio - 0.05)
				ctx.StopPropagation()
			case "]":
				sp.SetRatio(sp.ratio + 0.05)
				ctx.StopPropagation()
			}
		})
	sp.applyFlex()
	return sp
}

// Node returns the root retained ui.Node of the SplitPane.
func (sp *SplitPane) Node() *ui.Node { return sp.root }

// Handle returns the draggable/focusable divider handle Node.
func (sp *SplitPane) Handle() *ui.Node { return sp.handle }

// Ratio returns the current split ratio in [0, 1].
func (sp *SplitPane) Ratio() float32 { return sp.ratio }

// SetOnResize registers a callback invoked whenever the split ratio changes.
func (sp *SplitPane) SetOnResize(fn func(ratio float32)) { sp.onResize = fn }

// SetRatio updates the split ratio, clamping to [0.05, 0.95] and MinFirst/MinSecond constraints.
func (sp *SplitPane) SetRatio(r float32) {
	span := sp.availSpan()
	clamped := sp.clampRatio(r, span)
	if math.Abs(float64(clamped-sp.ratio)) < 1e-4 {
		return
	}
	sp.ratio = clamped
	sp.applyFlex()
	if sp.onResize != nil {
		sp.onResize(sp.ratio)
	}
}

func (sp *SplitPane) availSpan() int {
	cr := sp.root.ContentRect()
	if sp.vertical {
		if cr.H > 1 {
			return cr.H - 1
		}
	} else {
		if cr.W > 1 {
			return cr.W - 1
		}
	}
	return sp.lastSpan
}

func (sp *SplitPane) clampRatio(r float32, span int) float32 {
	if r < 0.05 {
		r = 0.05
	} else if r > 0.95 {
		r = 0.95
	}
	if span > 0 {
		minF := max(0, sp.MinFirst)
		minS := max(0, sp.MinSecond)
		if minF+minS >= span {
			if minF+minS > 0 {
				return float32(minF) / float32(minF+minS)
			}
			return 0.5
		}
		lo := float32(minF) / float32(span)
		hi := float32(span-minS) / float32(span)
		if r < lo {
			r = lo
		}
		if r > hi {
			r = hi
		}
	}
	return r
}

func (sp *SplitPane) applyFlex() {
	r := sp.ratio
	if r < 0.001 {
		r = 0.001
	} else if r > 0.999 {
		r = 0.999
	}
	if sp.vertical {
		sp.firstSlot.Height(layout.Flex(r)).Width(layout.Auto())
		sp.secondSlot.Height(layout.Flex(1 - r)).Width(layout.Auto())
	} else {
		sp.firstSlot.Width(layout.Flex(r)).Height(layout.Auto())
		sp.secondSlot.Width(layout.Flex(1 - r)).Height(layout.Auto())
	}
	sp.root.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

type splitHandleElement struct {
	sp *SplitPane
}

func (h *splitHandleElement) Measure(_ *ui.MeasureCtx, availW, availH int) (int, int) {
	if h.sp.vertical {
		return max(1, availW), 1
	}
	return 1, max(1, availH)
}

func (h *splitHandleElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	cr := h.sp.root.ContentRect()
	span := cr.W - 1
	if h.sp.vertical {
		span = cr.H - 1
	}
	if span > 0 {
		h.sp.lastSpan = span
		clamped := h.sp.clampRatio(h.sp.ratio, span)
		if math.Abs(float64(clamped-h.sp.ratio)) >= 1e-3 {
			h.sp.ratio = clamped
			h.sp.applyFlex()
		}
	}
	th := ctx.Theme
	fg := th.Hairline
	if h.sp.dragging || ctx.Focused {
		fg = th.Accent
	} else if ctx.Hovered {
		fg = th.AccentSoft
	}
	if h.sp.vertical {
		ch := '─'
		if h.sp.dragging || ctx.Focused {
			ch = '━'
		}
		ctx.Buf.DrawHLine(r.X, r.Y, r.W, ch, fg, color.None)
		return
	}
	ch := '│'
	if h.sp.dragging || ctx.Focused {
		ch = '┃'
	}
	ctx.Buf.DrawVLine(r.X, r.Y, r.H, ch, fg, color.None)
}

func (h *splitHandleElement) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	sp := h.sp
	switch e := ev.(type) {
	case ui.MouseEvent:
		switch e.Kind {
		case input.MousePress:
			if e.Button == input.ButtonLeft {
				sp.dragging = true
				ctx.CapturePointer(sp.handle)
				sp.handle.MarkDirty(ui.DirtyPaint)
				ctx.StopPropagation()
			}
		case input.MouseDrag:
			if sp.dragging {
				cr := sp.root.ContentRect()
				var pos, span int
				if sp.vertical {
					span = cr.H - 1
					pos = e.Y - cr.Y
				} else {
					span = cr.W - 1
					pos = e.X - cr.X
				}
				if span > 0 {
					sp.lastSpan = span
					sp.SetRatio(float32(pos) / float32(span))
				}
				ctx.StopPropagation()
			}
		case input.MouseRelease:
			if sp.dragging {
				sp.dragging = false
				ctx.ReleasePointer()
				sp.handle.MarkDirty(ui.DirtyPaint)
				ctx.StopPropagation()
			}
		}
	case ui.KeyEvent:
		switch e.Code {
		case input.KeyLeft:
			if !sp.vertical {
				sp.SetRatio(sp.ratio - 0.05)
				ctx.StopPropagation()
			}
		case input.KeyRight:
			if !sp.vertical {
				sp.SetRatio(sp.ratio + 0.05)
				ctx.StopPropagation()
			}
		case input.KeyUp:
			if sp.vertical {
				sp.SetRatio(sp.ratio - 0.05)
				ctx.StopPropagation()
			}
		case input.KeyDown:
			if sp.vertical {
				sp.SetRatio(sp.ratio + 0.05)
				ctx.StopPropagation()
			}
		}
	}
}

// TextBuilder builds a styled, optionally wrapped or reactive text ui.Node.
type TextBuilder struct {
	node    *ui.Node
	el      *textElement
	hasTone bool
}

type textElement struct {
	text    string
	fg      color.RGBA
	tone    Tone
	hasTone bool
	attr    buffer.Attr
	wrap    bool
	align   layout.Align
}

// Text creates a static styled TextBuilder.
func Text(s string) *TextBuilder {
	el := &textElement{text: s, align: layout.AlignStart}
	n := ui.NewNode(el).SetDebugName("Text")
	return &TextBuilder{node: n, el: el}
}

// TextBind creates a reactive TextBuilder automatically subscribed to sig while mounted.
func TextBind(sig state.Readonly[string]) *TextBuilder {
	initial := ""
	if sig != nil {
		initial = sig.Peek()
	}
	tb := Text(initial)
	if sig != nil {
		tb.node.Effect(func(n *ui.Node) func() {
			next := sig.Get()
			if next != tb.el.text {
				tb.el.text = next
				n.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			}
			return nil
		})
	}
	return tb
}

func (tb *TextBuilder) Bold() *TextBuilder {
	tb.el.attr |= buffer.AttrBold
	tb.node.MarkDirty(ui.DirtyPaint)
	return tb
}

func (tb *TextBuilder) Dim() *TextBuilder {
	tb.el.attr |= buffer.AttrDim
	tb.node.MarkDirty(ui.DirtyPaint)
	return tb
}

func (tb *TextBuilder) Italic() *TextBuilder {
	tb.el.attr |= buffer.AttrItalic
	tb.node.MarkDirty(ui.DirtyPaint)
	return tb
}

func (tb *TextBuilder) Color(c color.RGBA) *TextBuilder {
	tb.el.fg = c
	tb.el.hasTone = false
	tb.node.MarkDirty(ui.DirtyPaint)
	return tb
}

func (tb *TextBuilder) Tone(t Tone) *TextBuilder {
	tb.el.tone = t
	tb.el.hasTone = true
	tb.el.fg = color.None
	tb.node.MarkDirty(ui.DirtyPaint)
	return tb
}

func (tb *TextBuilder) Wrap(on bool) *TextBuilder {
	tb.el.wrap = on
	tb.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	return tb
}

func (tb *TextBuilder) Align(a layout.Align) *TextBuilder {
	tb.el.align = a
	tb.node.MarkDirty(ui.DirtyPaint)
	return tb
}

func (tb *TextBuilder) SetText(s string) *TextBuilder {
	if tb.el.text != s {
		tb.el.text = s
		tb.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	}
	return tb
}

func (tb *TextBuilder) Node() *ui.Node { return tb.node }

func (t *textElement) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	mode := ctx.WidthMode
	if !t.wrap {
		lines := strings.Split(t.text, "\n")
		maxW := 0
		for _, ln := range lines {
			maxW = max(maxW, text.StringWidth(ln, mode))
		}
		if availW > 0 && maxW > availW {
			maxW = availW
		}
		return maxW, max(1, len(lines))
	}
	w := availW
	if w <= 0 {
		w = max(1, text.StringWidth(t.text, mode))
	}
	wrapped := text.Wrap(t.text, w, mode)
	maxW := 0
	for _, wl := range wrapped {
		maxW = max(maxW, wl.Width)
	}
	return min(w, maxW), max(1, len(wrapped))
}

func (t *textElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || t.text == "" {
		return
	}
	b := ctx.Buf
	mode := b.WidthMode()
	fg := t.fg
	if fg.IsNone() {
		if t.hasTone {
			fg = toneColor(t.tone, ctx.Theme)
		} else {
			fg = ctx.Theme.TextPrimary
		}
	}
	drawAligned := func(y int, s string, sw int) {
		dx := r.X
		switch t.align {
		case layout.AlignCenter:
			if sw < r.W {
				dx += (r.W - sw) / 2
			}
		case layout.AlignEnd:
			if sw < r.W {
				dx += r.W - sw
			}
		}
		b.DrawTextTrunc(dx, y, r.W-(dx-r.X), s, fg, color.None, t.attr)
	}
	if t.wrap {
		wrapped := text.Wrap(t.text, r.W, mode)
		for i := 0; i < len(wrapped) && i < r.H; i++ {
			drawAligned(r.Y+i, wrapped[i].Text, wrapped[i].Width)
		}
		return
	}
	lines := strings.Split(t.text, "\n")
	for i := 0; i < len(lines) && i < r.H; i++ {
		sw := text.StringWidth(lines[i], mode)
		drawAligned(r.Y+i, lines[i], sw)
	}
}

// RichSpan describes a single inline styled text run inside RichText,
// including optional OSC 8 terminal hyperlink URLs.
type RichSpan struct {
	Text string
	FG   color.RGBA
	BG   color.RGBA
	Tone Tone
	Attr buffer.Attr
	Link string // OSC 8 hyperlink URL
}

// RichText builds a retained Node painting inline styled spans with OSC 8 link support.
func RichText(spans ...RichSpan) *ui.Node {
	cp := make([]RichSpan, len(spans))
	copy(cp, spans)
	return ui.NewNode(&richTextElement{spans: cp}).SetDebugName("RichText")
}

type richTextElement struct {
	spans []RichSpan
}

func (rt *richTextElement) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	w := 0
	for _, sp := range rt.spans {
		w += text.StringWidth(sp.Text, ctx.WidthMode)
	}
	if availW > 0 && w > availW {
		w = availW
	}
	return w, 1
}

func (rt *richTextElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	b := ctx.Buf
	th := ctx.Theme
	cx := r.X
	for _, sp := range rt.spans {
		rem := r.Right() - cx
		if rem <= 0 {
			break
		}
		fg := sp.FG
		attr := sp.Attr
		if fg.IsNone() {
			if sp.Link != "" {
				fg = th.Accent
				attr |= buffer.AttrUnderline
			} else if sp.Tone != ToneNeutral {
				fg = toneColor(sp.Tone, th)
			} else {
				fg = th.TextPrimary
			}
		}
		cx += b.DrawLinkedText(cx, r.Y, rem, sp.Text, fg, sp.BG, attr, sp.Link)
	}
}

// Badge renders a compact single-line semantic status pill.
func Badge(label string, tone Tone) *ui.Node {
	return ui.NewNode(&badgeElement{label: label, tone: tone}).
		SetDebugName("Badge").
		Height(layout.Px(1)).
		NoShrink()
}

type badgeElement struct {
	label string
	tone  Tone
}

func (bg *badgeElement) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	return text.StringWidth(bg.label, ctx.WidthMode) + 2, 1
}

func (bg *badgeElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	fill := toneTintBG(bg.tone, th)
	fg := toneColor(bg.tone, th)
	if bg.tone == ToneNeutral {
		fg = th.TextPrimary
	}
	pill := " " + bg.label + " "
	w := min(r.W, text.StringWidth(pill, ctx.Buf.WidthMode()))
	ctx.Buf.FillRect(buffer.Rect{X: r.X, Y: r.Y, W: w, H: 1}, fill)
	ctx.Buf.DrawTextTrunc(r.X, r.Y, w, pill, fg, color.None, buffer.AttrBold)
}

// Tag renders a compact chip with an optional removable close action ('×').
func Tag(label string, onRemove func()) *ui.Node {
	el := &tagElement{label: label, onRemove: onRemove}
	n := ui.NewNode(el).
		SetDebugName("Tag").
		Height(layout.Px(1)).
		NoShrink()
	if onRemove != nil {
		n.Focusable(true)
	}
	return n
}

type tagElement struct {
	label    string
	onRemove func()
}

func (tg *tagElement) text() string {
	if tg.onRemove != nil {
		return " " + tg.label + " × "
	}
	return " " + tg.label + " "
}

func (tg *tagElement) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	return text.StringWidth(tg.text(), ctx.WidthMode), 1
}

func (tg *tagElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	bg := th.Plane
	fg := th.TextSecondary
	if ctx.Focused {
		bg = th.Selected
		fg = th.AccentSoft
	} else if ctx.Hovered && tg.onRemove != nil {
		bg = th.Hover
		fg = th.TextPrimary
	}
	s := tg.text()
	w := min(r.W, text.StringWidth(s, ctx.Buf.WidthMode()))
	ctx.Buf.FillRect(buffer.Rect{X: r.X, Y: r.Y, W: w, H: 1}, bg)
	ctx.Buf.DrawTextTrunc(r.X, r.Y, w, s, fg, color.None, 0)
}

func (tg *tagElement) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if tg.onRemove == nil {
		return
	}
	switch e := ev.(type) {
	case ui.MouseEvent:
		if e.Kind == input.MousePress && e.Button == input.ButtonLeft {
			tg.onRemove()
			ctx.StopPropagation()
		}
	case ui.KeyEvent:
		if e.Code == input.KeyEnter || e.Code == input.KeyBackspace || e.Code == input.KeyDelete ||
			(e.Code == input.KeyText && e.Text == " ") {
			tg.onRemove()
			ctx.StopPropagation()
		}
	}
}

// Spinner renders an animated braille spinner (implementing ui.Tickable) with an optional label.
func Spinner(label ...string) *ui.Node {
	lbl := ""
	if len(label) > 0 {
		lbl = label[0]
	}
	return ui.NewNode(&spinnerElement{label: lbl, lastBucket: -1}).
		SetDebugName("Spinner").
		Height(layout.Px(1)).
		NoShrink()
}

type spinnerElement struct {
	label      string
	lastBucket int64
}

func (s *spinnerElement) NeedsTick(_ time.Time) bool { return true }

func (s *spinnerElement) Tick(now time.Time) bool {
	bucket := now.UnixMilli() / 85
	if bucket != s.lastBucket {
		s.lastBucket = bucket
		return true
	}
	return false
}

func (s *spinnerElement) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	w := 1
	if s.label != "" {
		w += 1 + text.StringWidth(s.label, ctx.WidthMode)
	}
	return w, 1
}

func (s *spinnerElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	s.lastBucket = ctx.Now.UnixMilli() / 85
	frame := SpinnerFrame(ctx.Now)
	used := ctx.Buf.DrawText(r.X, r.Y, r.W, frame, ctx.Theme.Accent, color.None, buffer.AttrBold)
	if s.label != "" && used+1 < r.W {
		ctx.Buf.DrawTextTrunc(r.X+used+1, r.Y, r.W-used-1, s.label, ctx.Theme.TextSecondary, color.None, 0)
	}
}

// PulseLED renders a calm sine-breathing status LED using PulseColor (0% CPU when inactive).
func PulseLED(active state.Readonly[bool], label ...string) *ui.Node {
	lbl := ""
	if len(label) > 0 {
		lbl = label[0]
	}
	el := &pulseLEDElement{active: active, label: lbl, lastStep: -1}
	n := ui.NewNode(el).
		SetDebugName("PulseLED").
		Height(layout.Px(1)).
		NoShrink()
	el.node = n
	if active != nil {
		n.Effect(func(nd *ui.Node) func() {
			_ = active.Get()
			nd.MarkDirty(ui.DirtyPaint)
			return nil
		})
	}
	return n
}

type pulseLEDElement struct {
	node     *ui.Node
	active   state.Readonly[bool]
	label    string
	lastStep int64
}

func (p *pulseLEDElement) isActive() bool {
	return p.active != nil && p.active.Peek()
}

func (p *pulseLEDElement) isQuiet() bool {
	return p.node != nil && p.node.Runtime() != nil && p.node.Runtime().ReducedMotion()
}

func (p *pulseLEDElement) NeedsTick(_ time.Time) bool {
	return p.isActive() && !p.isQuiet()
}

func (p *pulseLEDElement) Tick(now time.Time) bool {
	if !p.isActive() || p.isQuiet() {
		p.lastStep = -1
		return false
	}
	step := PulseStep(now)
	if step == p.lastStep {
		return false
	}
	p.lastStep = step
	return true
}

func (p *pulseLEDElement) Measure(ctx *ui.MeasureCtx, _, _ int) (int, int) {
	w := 1
	if p.label != "" {
		w += 1 + text.StringWidth(p.label, ctx.WidthMode)
	}
	return w, 1
}

func (p *pulseLEDElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	ch := '○'
	fg := th.TextMuted
	if p.isActive() {
		ch = '●'
		if ctx.ReducedMotion() {
			fg = th.Accent
		} else {
			fg = PulseColor(ctx.Now, th.Accent, th.TextMuted)
		}
	}
	ctx.Buf.SetRune(r.X, r.Y, ch, fg, color.None, 0)
	if p.label != "" && r.W > 2 {
		lblFG := th.TextMuted
		if p.isActive() {
			lblFG = th.TextPrimary
		}
		ctx.Buf.DrawTextTrunc(r.X+2, r.Y, r.W-2, p.label, lblFG, color.None, 0)
	}
}

// ProgressBar renders a reactive sub-cell fractional bar (▏▎▍▌▋▊▉█) with optional label.
func ProgressBar(ratio state.Readonly[float32], label ...string) *ui.Node {
	lbl := ""
	if len(label) > 0 {
		lbl = label[0]
	}
	el := &progressBarElement{ratio: ratio, label: lbl}
	n := ui.NewNode(el).
		SetDebugName("ProgressBar").
		Height(layout.Px(1)).
		NoShrink()
	if ratio != nil {
		n.Effect(func(nd *ui.Node) func() {
			_ = ratio.Get()
			nd.MarkDirty(ui.DirtyPaint)
			return nil
		})
	}
	return n
}

type progressBarElement struct {
	ratio state.Readonly[float32]
	label string
}

func (pb *progressBarElement) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	minW := 16
	if pb.label != "" {
		minW += text.StringWidth(pb.label, ctx.WidthMode) + 1
	}
	if availW > 0 {
		return availW, 1
	}
	return minW, 1
}

func (pb *progressBarElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	var val float32
	if pb.ratio != nil {
		val = pb.ratio.Peek()
	}
	if val < 0 {
		val = 0
	} else if val > 1 {
		val = 1
	}
	b := ctx.Buf
	th := ctx.Theme
	x := r.X
	rem := r.W
	if pb.label != "" && rem > 10 {
		lw := min(rem-8, text.StringWidth(pb.label, b.WidthMode()))
		drawn := b.DrawTextTrunc(x, r.Y, lw, pb.label, th.TextSecondary, color.None, 0)
		x += drawn + 1
		rem -= drawn + 1
	}
	pctW := 0
	if rem >= 10 {
		pctW = 5
	}
	barW := max(1, rem-pctW)
	b.DrawMeter(x, r.Y, barW, val, th.Accent, th.Hairline, color.None)
	if pctW > 0 {
		pct := int(val*100 + 0.5)
		b.DrawText(x+barW+1, r.Y, 4, fmt.Sprintf("%3d%%", pct), th.TextSecondary, color.None, 0)
	}
}

var sparkBlocks = [8]rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

// Sparkline renders a single-row Unicode block sparkline (▁▂▃▄▅▆▇█) bound to values.
func Sparkline(values state.Readonly[[]float64], tone ...Tone) *ui.Node {
	tn := ToneAccent
	if len(tone) > 0 {
		tn = tone[0]
	}
	el := &sparklineElement{values: values, tone: tn}
	n := ui.NewNode(el).
		SetDebugName("Sparkline").
		Height(layout.Px(1)).
		NoShrink()
	if values != nil {
		n.Effect(func(nd *ui.Node) func() {
			_ = values.Get()
			nd.MarkDirty(ui.DirtyPaint)
			return nil
		})
	}
	return n
}

type sparklineElement struct {
	values state.Readonly[[]float64]
	tone   Tone
}

func (sp *sparklineElement) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	n := 8
	if sp.values != nil {
		if l := len(sp.values.Peek()); l > 0 {
			n = l
		}
	}
	if availW > 0 {
		return min(availW, n), 1
	}
	return n, 1
}

func (sp *sparklineElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || sp.values == nil {
		return
	}
	vals := sp.values.Peek()
	if len(vals) == 0 {
		return
	}
	if len(vals) > r.W {
		vals = vals[len(vals)-r.W:]
	}
	lo, hi := vals[0], vals[0]
	for _, v := range vals[1:] {
		if v < lo {
			lo = v
		}
		if v > hi {
			hi = v
		}
	}
	fg := toneColor(sp.tone, ctx.Theme)
	span := hi - lo
	for i, v := range vals {
		level := 0
		if span > 0 {
			norm := (v - lo) / span
			level = int(norm*7 + 0.5)
		} else if v > 0 {
			level = 3
		}
		level = max(0, min(7, level))
		ctx.Buf.SetRune(r.X+i, r.Y, sparkBlocks[level], fg, color.None, 0)
	}
}

// BarItem defines one labeled horizontal datum inside BarChart.
type BarItem struct {
	Label string
	Value float64
	Tone  Tone
}

// BarChart renders a reactive horizontal bar chart with sub-cell proportional bars.
func BarChart(items state.Readonly[[]BarItem]) *ui.Node {
	el := &barChartElement{items: items}
	n := ui.NewNode(el).SetDebugName("BarChart")
	if items != nil {
		n.Effect(func(nd *ui.Node) func() {
			_ = items.Get()
			nd.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			return nil
		})
	}
	return n
}

type barChartElement struct {
	items state.Readonly[[]BarItem]
}

func (bc *barChartElement) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	rows := 1
	if bc.items != nil {
		rows = max(1, len(bc.items.Peek()))
	}
	return max(12, availW), rows
}

func (bc *barChartElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || bc.items == nil {
		return
	}
	items := bc.items.Peek()
	if len(items) == 0 {
		return
	}
	b := ctx.Buf
	th := ctx.Theme
	mode := b.WidthMode()
	maxVal := 0.0
	labelW := 0
	valW := 0
	valStrs := make([]string, len(items))
	for i, it := range items {
		if it.Value > maxVal {
			maxVal = it.Value
		}
		labelW = max(labelW, text.StringWidth(it.Label, mode))
		if it.Value == math.Trunc(it.Value) {
			valStrs[i] = fmt.Sprintf("%.0f", it.Value)
		} else {
			valStrs[i] = fmt.Sprintf("%.1f", it.Value)
		}
		valW = max(valW, len(valStrs[i]))
	}
	labelW = min(labelW, max(4, r.W/3))
	barW := max(1, r.W-labelW-valW-3)
	for i := 0; i < len(items) && i < r.H; i++ {
		it := items[i]
		y := r.Y + i
		b.DrawTextTrunc(r.X, y, labelW, it.Label, th.TextSecondary, color.None, 0)
		ratio := float32(0)
		if maxVal > 0 && it.Value > 0 {
			ratio = float32(it.Value / maxVal)
		}
		fg := th.Accent
		if it.Tone != ToneNeutral {
			fg = toneColor(it.Tone, th)
		}
		bx := r.X + labelW + 1
		b.DrawMeter(bx, y, barW, ratio, fg, th.Hairline, color.None)
		vx := bx + barW + 1
		if vx < r.Right() {
			s := fmt.Sprintf("%*s", valW, valStrs[i])
			b.DrawTextTrunc(vx, y, r.Right()-vx, s, th.TextMuted, color.None, 0)
		}
	}
}

// Banner builds a full-width semantic alert strip with optional inline action and dismiss buttons.
func Banner(msg string, tone Tone, actionLabel string, onAction, onDismiss func()) *ui.Node {
	el := &bannerElement{tone: tone}
	icon := "ℹ"
	switch tone {
	case ToneSuccess:
		icon = "✓"
	case ToneWarning:
		icon = "⚠"
	case ToneDanger:
		icon = "✕"
	}
	row := ui.NewNode(el).
		SetDebugName("Banner").
		Direction(layout.Row).
		Align(layout.AlignCenter).
		Padding(layout.Insets{Left: 2, Right: 1}).
		Gap(1).
		Height(layout.Px(1)).
		NoShrink()

	row.Add(Text(icon).Tone(tone).Bold().Node().Width(layout.Px(1)).NoShrink())
	row.Add(Text(msg).Node().Flex(1).Width(layout.Flex(1)))
	if actionLabel != "" && onAction != nil {
		row.Add(Button(actionLabel, onAction).Ghost().Tone(tone).Node())
	}
	if onDismiss != nil {
		row.Add(Button("×", onDismiss).Ghost().Tone(ToneNeutral).Node())
	}
	return row
}

type bannerElement struct {
	tone Tone
}

func (bn *bannerElement) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return max(8, availW), 1
}

func (bn *bannerElement) Paint(ctx *ui.PaintCtx, _ buffer.Rect) {
	box := ctx.Node.Bounds()
	if box.Empty() {
		return
	}
	th := ctx.Theme
	ctx.Buf.FillRect(box, toneTintBG(bn.tone, th))
	ctx.Buf.DrawBorder(box, buffer.BorderLeftRail, toneRailColor(bn.tone, th), color.None)
}

// EmptyState renders a quiet centered placeholder with title and optional muted subtitle.
func EmptyState(title, subtitle string) *ui.Node {
	return ui.NewNode(&emptyStateElement{title: title, subtitle: subtitle}).
		SetDebugName("EmptyState")
}

type emptyStateElement struct {
	title    string
	subtitle string
}

func (e *emptyStateElement) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	w := text.StringWidth(e.title, ctx.WidthMode)
	h := 1
	if e.subtitle != "" {
		w = max(w, text.StringWidth(e.subtitle, ctx.WidthMode))
		h = 2
	}
	if availW > 0 {
		return max(min(availW, w), availW), h
	}
	return w, h
}

func (e *emptyStateElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	b := ctx.Buf
	th := ctx.Theme
	mode := b.WidthMode()
	lines := 1
	if e.subtitle != "" && r.H >= 2 {
		lines = 2
	}
	topY := r.Y + max(0, (r.H-lines)/2)
	tw := min(r.W, text.StringWidth(e.title, mode))
	tx := r.X + max(0, (r.W-tw)/2)
	b.DrawTextTrunc(tx, topY, r.W, e.title, th.TextSecondary, color.None, buffer.AttrBold)
	if lines == 2 {
		sw := min(r.W, text.StringWidth(e.subtitle, mode))
		sx := r.X + max(0, (r.W-sw)/2)
		b.DrawTextTrunc(sx, topY+1, r.W, e.subtitle, th.TextMuted, color.None, 0)
	}
}

// Skeleton renders a subtle placeholder block of size (w, h) cells while content loads.
func Skeleton(w, h int) *ui.Node {
	w = max(1, w)
	h = max(1, h)
	return ui.NewNode(&skeletonElement{w: w, h: h}).
		SetDebugName("Skeleton").
		Size(layout.Px(w), layout.Px(h)).
		NoShrink()
}

type skeletonElement struct {
	w, h int
}

func (sk *skeletonElement) Measure(_ *ui.MeasureCtx, _, _ int) (int, int) {
	return sk.w, sk.h
}

func (sk *skeletonElement) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	ctx.Buf.FillRect(r, th.Plane)
	for y := r.Y; y < r.Bottom(); y++ {
		ctx.Buf.DrawHLine(r.X, y, r.W, '░', th.Hairline, color.None)
	}
}
