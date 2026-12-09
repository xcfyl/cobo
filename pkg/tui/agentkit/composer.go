package agentkit

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

const (
	pasteFoldLineThreshold = 6
	pasteFoldRuneThreshold = 420
	maxComposerHistory     = 200
)

// AgentComposer is a retained multi-line prompt editor built on edit.Buffer with
// delta-undo, atomic paste-folding pills, ghost-text preview, multi-trigger
// completions (/, @, !) hosted in a collision-aware LayerPopover portal, staged
// attachments, command history, and external $EDITOR handoff.
type AgentComposer struct {
	Buf            *edit.Buffer
	Prompt         string
	Placeholder    string
	MaxVisibleRows int
	Providers      []edit.AutocompleteProvider
	SteerMode      bool // when true, submitted messages mark SubmitEvent.Steer=true

	OnSubmit      func(ev SubmitEvent)
	OnOpenEditor  func(draft string)
	OnChange      func(display string)
	OnPaste       func(raw string) bool // optional interceptor; return true if consumed (e.g. image drop)
	OnToggleSteer func()                // optional handler for plain Tab when menu/ghost inactive
	OnHistoryAdd  func(entry string)    // optional hook invoked whenever a prompt is recorded in history

	node        *ui.Node
	attachments []Attachment
	history     []string
	histIdx     int
	histDraft   string
	scrollY     int
	pasteSeq    int
	lastCursor  render.CursorSpec

	// Active completion popover state.
	compProvider edit.AutocompleteProvider
	compMatch    *edit.CompletionMatch
	compItems    []edit.CompletionItem
	compSel      int
	compHandle   ui.OverlayHandle
	compOpen     bool
	compListNode *ui.Node
}

// NewAgentComposer creates a focusable AgentComposer node.
func NewAgentComposer(providers ...edit.AutocompleteProvider) *AgentComposer {
	ac := &AgentComposer{
		Buf:            edit.NewBuffer(),
		Prompt:         "❯ ",
		Placeholder:    "Enter prompt (/ commands, @ files, ! shell)…",
		MaxVisibleRows: 5,
		Providers:      providers,
		histIdx:        -1,
	}
	ac.node = ui.NewNode(ac).SetDebugName("AgentComposer").Focusable(true)
	return ac
}

// Node returns the underlying retained ui.Node.
func (ac *AgentComposer) Node() *ui.Node { return ac.node }

// Attachments returns a copy of currently staged attachments.
func (ac *AgentComposer) Attachments() []Attachment {
	return append([]Attachment(nil), ac.attachments...)
}

// AddAttachment stages an image or file attachment chip above the editor line.
func (ac *AgentComposer) AddAttachment(att Attachment) {
	ac.attachments = append(ac.attachments, att)
	ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// ClearAttachments removes all staged attachments.
func (ac *AgentComposer) ClearAttachments() {
	if len(ac.attachments) == 0 {
		return
	}
	ac.attachments = ac.attachments[:0]
	ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// SetHistory loads persisted prompt history (oldest first).
func (ac *AgentComposer) SetHistory(items []string) {
	if len(items) > maxComposerHistory {
		items = items[len(items)-maxComposerHistory:]
	}
	ac.history = append(ac.history[:0], items...)
	ac.histIdx = -1
}

// History returns a copy of recorded prompt history.
func (ac *AgentComposer) History() []string { return append([]string(nil), ac.history...) }

// PushHistory records a non-empty submitted prompt deduplicating adjacent repeats.
func (ac *AgentComposer) PushHistory(entry string) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return
	}
	if n := len(ac.history); n > 0 && ac.history[n-1] == entry {
		ac.histIdx = -1
		return
	}
	ac.history = append(ac.history, entry)
	if len(ac.history) > maxComposerHistory {
		ac.history = ac.history[len(ac.history)-maxComposerHistory:]
	}
	ac.histIdx = -1
	if ac.OnHistoryAdd != nil {
		ac.OnHistoryAdd(entry)
	}
}

// SetDraft replaces the current draft text and moves the cursor to the end.
func (ac *AgentComposer) SetDraft(s string) {
	ac.Buf.SetText(s)
	ac.Buf.SetCursor(ac.Buf.Len(), false)
	ac.dismissCompletion()
	ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// Clear resets draft text, staged attachments, and active completion menu.
func (ac *AgentComposer) Clear() {
	ac.Buf.Clear()
	ac.attachments = ac.attachments[:0]
	ac.histIdx = -1
	ac.scrollY = 0
	ac.dismissCompletion()
	ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// CompletionOpen reports whether the anchored completion popover is currently visible.
func (ac *AgentComposer) CompletionOpen() bool { return ac.compOpen }

// DismissCompletion closes the anchored completion popover if open and reports whether it was open.
func (ac *AgentComposer) DismissCompletion() bool {
	if !ac.compOpen {
		return false
	}
	ac.dismissCompletion()
	return true
}

func (ac *AgentComposer) activePrompt() string {
	if ac.SteerMode && (ac.Prompt == "" || ac.Prompt == "❯ ") {
		return "» "
	}
	return ac.Prompt
}

func (ac *AgentComposer) promptWidth(mode text.WidthMode) int {
	return text.StringWidth(ac.activePrompt(), mode)
}

func (ac *AgentComposer) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	pw := ac.promptWidth(ctx.WidthMode)
	innerW := max(8, availW-pw)
	vl := ac.Buf.Layout(innerW, ctx.WidthMode)
	maxR := ac.MaxVisibleRows
	if maxR <= 0 {
		maxR = 5
	}
	rows := max(1, min(maxR, len(vl.Rows)))
	if len(ac.attachments) > 0 {
		rows++
	}
	return availW, rows
}

func (ac *AgentComposer) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	ac.lastCursor = render.CursorSpec{}
	if r.Empty() {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	y := r.Y

	if len(ac.attachments) > 0 {
		cx := r.X
		for _, att := range ac.attachments {
			chip := fmt.Sprintf(" [%s] ", att.Label)
			cw := text.StringWidth(chip, mode)
			if cx+cw > r.Right() {
				break
			}
			buf.DrawText(cx, y, cw, chip, th.AccentSoft, th.Plane, 0)
			cx += cw + 1
		}
		y++
	}

	visH := max(1, r.Bottom()-y)
	pw := ac.promptWidth(mode)
	innerW := max(1, r.W-pw)
	vl := ac.Buf.Layout(innerW, mode)

	if vl.CursorRow < ac.scrollY {
		ac.scrollY = vl.CursorRow
	} else if vl.CursorRow >= ac.scrollY+visH {
		ac.scrollY = vl.CursorRow - visH + 1
	}
	if maxOff := max(0, len(vl.Rows)-visH); ac.scrollY > maxOff {
		ac.scrollY = maxOff
	}

	pCol := th.Accent
	if !ctx.Focused {
		pCol = th.TextMuted
	}
	buf.DrawText(r.X, y, pw, ac.activePrompt(), pCol, color.None, buffer.AttrBold)

	if ac.Buf.Empty() {
		ph := ac.Placeholder
		buf.DrawTextTrunc(r.X+pw, y, innerW, ph, th.TextMuted, color.None, 0)
		if ctx.Focused {
			ac.lastCursor = render.CursorSpec{X: r.X + pw, Y: y, Visible: true, Style: render.CursorBar}
		}
		return
	}

	for row := 0; row < visH && ac.scrollY+row < len(vl.Rows); row++ {
		vr := vl.Rows[ac.scrollY+row]
		ry := y + row
		buf.DrawText(r.X+pw, ry, innerW, vr.Text, th.TextPrimary, color.None, 0)
		// Tint atomic inline pills (folded pastes, @file chips) softly.
		for _, ps := range vr.Pills {
			w := max(0, min(innerW, ps.EndCol)-ps.StartCol)
			if w > 0 {
				buf.TintBackground(buffer.Rect{X: r.X + pw + ps.StartCol, Y: ry, W: w, H: 1}, th.Accent.WithAlpha(42))
			}
		}
		if vr.HasSel && vr.SelEndCol > vr.SelStartCol {
			w := min(innerW, vr.SelEndCol) - vr.SelStartCol
			if w > 0 {
				buf.TintBackground(buffer.Rect{X: r.X + pw + vr.SelStartCol, Y: ry, W: w, H: 1}, th.Selection)
			}
		}
		if vr.HasCursor {
			if ghost := ac.Buf.Ghost(); ghost != "" && vr.CursorCol < innerW {
				firstLine, _, _ := strings.Cut(ghost, "\n")
				buf.DrawTextTrunc(r.X+pw+vr.CursorCol, ry, innerW-vr.CursorCol, firstLine, th.TextMuted, color.None, buffer.AttrItalic)
			}
			if ctx.Focused {
				ac.lastCursor = render.CursorSpec{
					X:       r.X + pw + min(vr.CursorCol, max(0, innerW-1)),
					Y:       ry,
					Visible: true,
					Style:   render.CursorBar,
				}
			}
		}
	}
}

func (ac *AgentComposer) Cursor(_ *ui.PaintCtx) render.CursorSpec { return ac.lastCursor }

func (ac *AgentComposer) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	switch e := ev.(type) {
	case ui.PasteEvent:
		ac.handlePaste(ctx, e.Text)
		ctx.StopPropagation()
	case ui.KeyEvent:
		if ac.handleKey(ctx, e.KeyEvent) {
			ctx.StopPropagation()
			ctx.PreventDefault()
		}
	case ui.FocusOutEvent:
		ac.dismissCompletion()
	}
}

func (ac *AgentComposer) handlePaste(ctx *ui.EventCtx, raw string) {
	if ac.OnPaste != nil && ac.OnPaste(raw) {
		ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
		return
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	if norm == "" {
		return
	}
	lines := strings.Count(norm, "\n") + 1
	runes := len([]rune(norm))
	if lines >= pasteFoldLineThreshold || runes >= pasteFoldRuneThreshold {
		ac.pasteSeq++
		label := fmt.Sprintf("[paste #%d · %d lines]", ac.pasteSeq, lines)
		ac.Buf.InsertPill(edit.Pill{
			ID:      fmt.Sprintf("paste-%d", ac.pasteSeq),
			Kind:    "paste",
			Label:   label,
			Payload: norm,
		}, ctx.Now)
		if ctx.Runtime != nil {
			ctx.ShowToast(ctx.Runtime.Locale().T(i18n.KeyPasteFolded, "label", label), scene.ToastInfo)
		}
	} else {
		ac.Buf.Insert(norm, ctx.Now)
	}
	ac.afterEdit(ctx)
}

func (ac *AgentComposer) handleKey(ctx *ui.EventCtx, ev input.KeyEvent) bool {
	// Completion popup key routing while open.
	if ac.compOpen && len(ac.compItems) > 0 {
		switch ev.Code {
		case input.KeyEscape:
			ac.dismissCompletion()
			return true
		case input.KeyDown:
			ac.compSel = (ac.compSel + 1) % len(ac.compItems)
			if ac.compListNode != nil {
				ac.compListNode.MarkDirty(ui.DirtyPaint)
			}
			return true
		case input.KeyUp:
			ac.compSel = (ac.compSel - 1 + len(ac.compItems)) % len(ac.compItems)
			if ac.compListNode != nil {
				ac.compListNode.MarkDirty(ui.DirtyPaint)
			}
			return true
		case input.KeyTab, input.KeyEnter:
			if ev.Mod == 0 {
				mode := edit.ApplyTab
				if ev.Code == input.KeyEnter {
					mode = edit.ApplyEnter
				}
				ac.applyCompletion(ctx, ac.compItems[ac.compSel], mode)
				return true
			}
		}
	}

	// Ghost-text acceptance on Tab / Right at end of buffer.
	if ac.Buf.Ghost() != "" && ev.Mod == 0 {
		if ev.Code == input.KeyTab && ac.Buf.AcceptGhost(ctx.Now) {
			ac.afterEdit(ctx)
			return true
		}
		if ev.Code == input.KeyRight && ac.Buf.Cursor() == ac.Buf.Len() && ac.Buf.AcceptGhostWord(ctx.Now) {
			ac.afterEdit(ctx)
			return true
		}
	}

	// Control chords.
	if ev.Mod&input.ModCtrl != 0 && ev.Code == input.KeyText {
		switch strings.ToLower(ev.Text) {
		case "j":
			ac.Buf.Insert("\n", ctx.Now)
			ac.afterEdit(ctx)
			return true
		case "z":
			if ac.Buf.Undo() {
				ac.afterEdit(ctx)
			}
			return true
		case "y":
			if ac.Buf.Redo() {
				ac.afterEdit(ctx)
			}
			return true
		case "a":
			ac.Buf.MoveLineStart(false)
			ac.node.MarkDirty(ui.DirtyPaint)
			return true
		case "e":
			ac.Buf.MoveLineEnd(false)
			ac.node.MarkDirty(ui.DirtyPaint)
			return true
		case "u":
			if ac.Buf.KillToLineStart(ctx.Now) {
				ac.afterEdit(ctx)
			}
			return true
		case "k":
			if ac.Buf.KillToLineEnd(ctx.Now) {
				ac.afterEdit(ctx)
			}
			return true
		case "w":
			if ac.Buf.DeleteWordLeft(ctx.Now) {
				ac.afterEdit(ctx)
			}
			return true
		case "g":
			if ac.OnOpenEditor != nil {
				ac.OnOpenEditor(ac.Buf.Expand())
				return true
			}
		}
	}

	switch ev.Code {
	case input.KeyEnter:
		if ev.Mod&(input.ModShift|input.ModAlt) != 0 {
			ac.Buf.Insert("\n", ctx.Now)
			ac.afterEdit(ctx)
			return true
		}
		ac.submit()
		return true
	case input.KeyBackspace:
		if ev.Mod&input.ModAlt != 0 {
			if ac.Buf.DeleteWordLeft(ctx.Now) {
				ac.afterEdit(ctx)
			}
			return true
		}
		if ac.Buf.Backspace(ctx.Now) {
			ac.afterEdit(ctx)
		}
		return true
	case input.KeyDelete:
		if ac.Buf.Delete(ctx.Now) {
			ac.afterEdit(ctx)
		}
		return true
	case input.KeyLeft:
		if ev.Mod&input.ModAlt != 0 {
			ac.Buf.MoveWordLeft(ev.Mod&input.ModShift != 0)
		} else {
			ac.Buf.MoveLeft(ev.Mod&input.ModShift != 0)
		}
		ac.syncCompletion(ctx)
		ac.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyRight:
		if ev.Mod&input.ModAlt != 0 {
			ac.Buf.MoveWordRight(ev.Mod&input.ModShift != 0)
		} else {
			ac.Buf.MoveRight(ev.Mod&input.ModShift != 0)
		}
		ac.syncCompletion(ctx)
		ac.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyTab:
		if ev.Mod == 0 && ac.OnToggleSteer != nil {
			ac.OnToggleSteer()
			ac.node.MarkDirty(ui.DirtyPaint)
			return true
		}
		return false
	case input.KeyHome:
		if ac.Buf.Empty() {
			return false
		}
		ac.Buf.MoveLineStart(ev.Mod&input.ModShift != 0)
		ac.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyEnd:
		if ac.Buf.Empty() {
			return false
		}
		ac.Buf.MoveLineEnd(ev.Mod&input.ModShift != 0)
		ac.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyUp:
		if ac.stepHistory(-1) {
			ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			return true
		}
		return false
	case input.KeyDown:
		if ac.stepHistory(1) {
			ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			return true
		}
		return false
	case input.KeyText:
		if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 && ev.Text != "" {
			ac.Buf.Insert(ev.Text, ctx.Now)
			ac.afterEdit(ctx)
			return true
		}
	}
	return false
}

func (ac *AgentComposer) stepHistory(dir int) bool {
	if len(ac.history) == 0 {
		return false
	}
	if dir < 0 {
		if ac.histIdx == -1 {
			ac.histDraft = ac.Buf.Text()
			ac.histIdx = len(ac.history) - 1
		} else if ac.histIdx > 0 {
			ac.histIdx--
		} else {
			return false
		}
		ac.Buf.SetText(ac.history[ac.histIdx])
		ac.Buf.SetCursor(ac.Buf.Len(), false)
		return true
	}
	if ac.histIdx == -1 {
		return false
	}
	ac.histIdx++
	if ac.histIdx >= len(ac.history) {
		ac.histIdx = -1
		ac.Buf.SetText(ac.histDraft)
	} else {
		ac.Buf.SetText(ac.history[ac.histIdx])
	}
	ac.Buf.SetCursor(ac.Buf.Len(), false)
	return true
}

func (ac *AgentComposer) submit() {
	expanded := strings.TrimSpace(ac.Buf.Expand())
	display := strings.TrimSpace(ac.Buf.Text())
	if expanded == "" && len(ac.attachments) == 0 {
		return
	}
	atts := ac.Attachments()
	if expanded != "" {
		ac.PushHistory(expanded)
	}
	ac.Clear()
	if ac.OnSubmit != nil {
		ac.OnSubmit(SubmitEvent{
			Text:        expanded,
			DisplayText: display,
			Steer:       ac.SteerMode,
			Attachments: atts,
		})
	}
}

func (ac *AgentComposer) afterEdit(ctx *ui.EventCtx) {
	ac.histIdx = -1
	ac.syncCompletion(ctx)
	ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	if ac.OnChange != nil {
		ac.OnChange(ac.Buf.Text())
	}
}

func (ac *AgentComposer) applyCompletion(ctx *ui.EventCtx, item edit.CompletionItem, mode edit.ApplyMode) {
	if ac.compProvider != nil && ac.compMatch != nil {
		res := ac.compProvider.Apply(ac.Buf, ac.compMatch, item, mode)
		if res.Submit != "" {
			ac.PushHistory(res.Submit)
			atts := ac.Attachments()
			ac.Clear()
			if ac.OnSubmit != nil {
				ac.OnSubmit(SubmitEvent{Text: res.Submit, DisplayText: res.Submit, Steer: ac.SteerMode, Attachments: atts})
			}
			return
		}
	}
	ac.syncCompletion(ctx)
	ac.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

func (ac *AgentComposer) syncCompletion(ctx *ui.EventCtx) {
	if len(ac.Providers) == 0 || ctx == nil || ctx.Runtime == nil {
		ac.dismissCompletion()
		return
	}
	for _, p := range ac.Providers {
		if p == nil {
			continue
		}
		if m := p.Match(ac.Buf); m != nil && len(m.Items) > 0 {
			ac.compProvider = p
			ac.compMatch = m
			ac.compItems = m.Items
			if ac.compSel >= len(m.Items) {
				ac.compSel = 0
			}
			ac.openOrUpdatePopover(ctx)
			return
		}
	}
	ac.dismissCompletion()
}

func (ac *AgentComposer) openOrUpdatePopover(ctx *ui.EventCtx) {
	rows := min(10, len(ac.compItems))
	if ac.compOpen && ac.compListNode != nil {
		ac.compListNode.Height(layout.Px(rows)).MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
		return
	}
	el := &completionPopupEl{ac: ac}
	pop := ui.NewNode(el).SetDebugName("CompletionPopover").
		Size(layout.Px(min(84, max(32, ac.node.Bounds().W))), layout.Px(rows))
	ac.compListNode = pop
	ac.compOpen = true
	ac.compHandle = ctx.Runtime.Overlays().Open(pop, ui.OverlayOptions{
		Layer:        ui.LayerPopover,
		Shadow:       true,
		LightDismiss: true,
		TrapFocus:    false,
		Popover: &ui.PopoverSpec{
			Anchor:       ac.node,
			Placement:    ui.PlaceTopStart,
			Offset:       buffer.Point{X: 0, Y: 1},
			Flip:         true,
			Shift:        true,
			ClampToAvail: true,
			MaxWidth:     92,
			MaxHeight:    10,
		},
		OnClose: func(bool) {
			ac.compOpen = false
			ac.compListNode = nil
		},
	}, nil, ctx.Now)
}

func (ac *AgentComposer) dismissCompletion() {
	if ac.compOpen {
		ac.compOpen = false
		ac.compHandle.Close(true)
	}
	ac.compProvider = nil
	ac.compMatch = nil
	ac.compItems = nil
	ac.compSel = 0
	ac.compListNode = nil
}

type completionPopupEl struct {
	ac *AgentComposer
}

func (p *completionPopupEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return min(availW, 92), max(1, min(10, len(p.ac.compItems)))
}

func (p *completionPopupEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || len(p.ac.compItems) == 0 {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	buf.FillRect(r, th.Float)
	buf.DrawBorder(r, buffer.BorderLeftRail, th.Accent, color.None)

	vis := r.H
	start := 0
	if p.ac.compSel >= vis {
		start = p.ac.compSel - vis + 1
	}
	for i := 0; i < vis && start+i < len(p.ac.compItems); i++ {
		idx := start + i
		it := p.ac.compItems[idx]
		y := r.Y + i
		fg := th.TextPrimary
		if idx == p.ac.compSel {
			buf.FillRect(buffer.Rect{X: r.X + 1, Y: y, W: max(0, r.W-1), H: 1}, th.Selected)
			fg = th.Accent
			buf.DrawText(r.X+2, y, 2, "› ", th.Accent, color.None, buffer.AttrBold)
		}
		avail := max(0, r.W-5)
		labelW := avail
		if it.Description != "" && avail > 20 {
			labelW = min(max(12, avail*48/100), text.StringWidth(it.Label, buf.WidthMode())+2)
		}
		buf.DrawTextTrunc(r.X+4, y, labelW, it.Label, fg, color.None, 0)
		if it.Description != "" && avail > labelW+2 {
			buf.DrawTextTrunc(r.X+4+labelW+1, y, avail-labelW-1, it.Description, th.TextMuted, color.None, 0)
		}
		if i == 0 && len(p.ac.compItems) > vis {
			cnt := fmt.Sprintf("%d/%d", p.ac.compSel+1, len(p.ac.compItems))
			cw := len(cnt)
			if r.W > cw+6 {
				buf.DrawText(r.Right()-cw-1, y, cw, cnt, th.TextMuted, color.None, 0)
			}
		}
	}
}

func (p *completionPopupEl) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft {
		return
	}
	r := ctx.CurrentTarget.ContentRect()
	row := me.Y - r.Y
	start := 0
	if p.ac.compSel >= r.H {
		start = p.ac.compSel - r.H + 1
	}
	if idx := start + row; idx >= 0 && idx < len(p.ac.compItems) {
		p.ac.applyCompletion(ctx, p.ac.compItems[idx], edit.ApplyTab)
		ctx.StopPropagation()
	}
}
