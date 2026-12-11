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
	"github.com/xcfyl/cobo/pkg/tui/widget"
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
	UseStageGrid   bool // when true (Shell host), aligns the elevated cockpit to ComputeTapeGrid

	OnSubmit      func(ev SubmitEvent)
	OnOpenEditor  func(draft string)
	OnChange      func(display string)
	OnPaste       func(raw string) bool // optional interceptor; return true if consumed (e.g. image drop)
	OnToggleSteer func()                // optional handler for plain Tab when menu/ghost inactive
	OnHistoryAdd  func(entry string)    // optional hook invoked whenever a prompt is recorded in history

	onVisualChange func()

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
	if ac.onVisualChange != nil {
		ac.onVisualChange()
	}
}

// IsShellMode reports whether the current draft targets local shell execution (`!cmd`).
func (ac *AgentComposer) IsShellMode() bool {
	return !ac.SteerMode && strings.HasPrefix(ac.Buf.Text(), "!")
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

func (ac *AgentComposer) stageBounds(r buffer.Rect) (box buffer.Rect, spineX, textX, innerW int) {
	if ac.UseStageGrid {
		g := ComputeTapeGrid(r.W)
		box = buffer.Rect{X: r.X + g.PadX, Y: r.Y, W: max(10, g.FrameW), H: r.H}
		if g.SpineOff >= 2 {
			spineX = box.X + g.SpineOff
			textX = box.X + g.TextOff
		} else {
			spineX = box.X + 2
			textX = box.X + 4
		}
		innerW = max(4, box.Right()-textX-2)
		return box, spineX, textX, innerW
	}
	box = r
	spineX = box.X + 2
	textX = box.X + 4
	innerW = max(4, box.Right()-textX-2)
	return box, spineX, textX, innerW
}

func (ac *AgentComposer) Measure(ctx *ui.MeasureCtx, availW, availH int) (int, int) {
	_, _, _, innerW := ac.stageBounds(buffer.Rect{W: max(12, availW), H: 3})
	vl := ac.Buf.Layout(innerW, ctx.WidthMode)
	maxR := ac.MaxVisibleRows
	if maxR <= 0 {
		maxR = 5
	}
	textRows := max(1, min(maxR, len(vl.Rows)))
	if ac.UseStageGrid {
		// Frameless elevated cockpit: 1 top breathing row (also hosts attachments) + text rows + 1 bottom breathing row.
		h := textRows + 2
		if availH > 0 && availH < h {
			h = max(1, availH)
		}
		return availW, h
	}
	rows := textRows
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
	box, spineX, textX, innerW := ac.stageBounds(r)

	shellMode := ac.IsShellMode()
	railCol := th.Accent
	pCol := th.Accent
	if !ctx.Focused {
		railCol = th.Rail
		pCol = th.TextMuted
	} else if ac.SteerMode {
		railCol = th.AccentSoft
		pCol = th.AccentSoft
	} else if shellMode {
		railCol = th.Warning
		pCol = th.Warning
	}

	// Frameless elevated cockpit plane + left semantic light rail (DESIGN.md §4).
	if ac.UseStageGrid {
		widget.DrawRailSurface(buf, box, th.Plane, railCol)
	} else {
		widget.DrawRailSurface(buf, box, th.Input, railCol)
	}

	topPad := 0
	botPad := 0
	if ac.UseStageGrid && box.H >= 3 {
		topPad = 1
		botPad = 1
	}

	y := box.Y + topPad
	if len(ac.attachments) > 0 {
		attY := box.Y
		if topPad == 0 {
			attY = y
			y++
		}
		cx := textX
		for _, att := range ac.attachments {
			chip := fmt.Sprintf(" [%s] ", att.Label)
			cw := text.StringWidth(chip, mode)
			if cx+cw > box.Right()-1 {
				break
			}
			buf.DrawText(cx, attY, cw, chip, th.AccentSoft, th.Float, 0)
			cx += cw + 1
		}
	}

	// Optional subtle right-aligned mode badge inside the cockpit for shell/steer certainty.
	modeBadge := ""
	modeBadgeCol := color.None
	if ac.SteerMode {
		modeBadge = " " + ctx.T(i18n.KeySteer) + " "
		modeBadgeCol = th.AccentSoft
	} else if shellMode {
		modeBadge = " " + ctx.T(i18n.KeyShellModeTag) + " "
		modeBadgeCol = th.Warning
	}
	if modeBadge != "" && box.W >= 32 {
		bw := text.StringWidth(modeBadge, mode)
		bx := box.Right() - bw - 1
		by := box.Y
		if topPad == 0 {
			by = y
		}
		if bx > textX+12 {
			buf.DrawText(bx, by, bw, modeBadge, modeBadgeCol, th.Float, buffer.AttrBold)
		}
	}

	visH := max(1, box.Bottom()-botPad-y)
	pw := ac.promptWidth(mode)
	vl := ac.Buf.Layout(innerW, mode)

	if vl.CursorRow < ac.scrollY {
		ac.scrollY = vl.CursorRow
	} else if vl.CursorRow >= ac.scrollY+visH {
		ac.scrollY = vl.CursorRow - visH + 1
	}
	if maxOff := max(0, len(vl.Rows)-visH); ac.scrollY > maxOff {
		ac.scrollY = maxOff
	}

	buf.DrawText(spineX, y, pw, ac.activePrompt(), pCol, color.None, buffer.AttrBold)

	if ac.Buf.Empty() {
		ph := ac.Placeholder
		buf.DrawTextTrunc(textX, y, innerW, ph, th.TextMuted, color.None, 0)
		if ctx.Focused {
			ac.lastCursor = render.CursorSpec{X: textX, Y: y, Visible: true, Style: render.CursorBar}
		}
		return
	}

	for row := 0; row < visH && ac.scrollY+row < len(vl.Rows); row++ {
		vr := vl.Rows[ac.scrollY+row]
		ry := y + row
		textCol := th.TextPrimary
		buf.DrawText(textX, ry, innerW, vr.Text, textCol, color.None, 0)
		// Tint atomic inline pills (folded pastes, @file chips) softly.
		for _, ps := range vr.Pills {
			w := max(0, min(innerW, ps.EndCol)-ps.StartCol)
			if w > 0 {
				buf.TintBackground(buffer.Rect{X: textX + ps.StartCol, Y: ry, W: w, H: 1}, th.Accent.WithAlpha(42))
			}
		}
		if vr.HasSel && vr.SelEndCol > vr.SelStartCol {
			w := min(innerW, vr.SelEndCol) - vr.SelStartCol
			if w > 0 {
				buf.TintBackground(buffer.Rect{X: textX + vr.SelStartCol, Y: ry, W: w, H: 1}, th.Selection)
			}
		}
		if vr.HasCursor {
			if ghost := ac.Buf.Ghost(); ghost != "" && vr.CursorCol < innerW {
				firstLine, _, _ := strings.Cut(ghost, "\n")
				buf.DrawTextTrunc(textX+vr.CursorCol, ry, innerW-vr.CursorCol, firstLine, th.TextMuted, color.None, 0)
			}
			if ctx.Focused {
				ac.lastCursor = render.CursorSpec{
					X:       textX + min(vr.CursorCol, max(0, innerW-1)),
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
			ac.openOrUpdatePopover(ctx)
			return true
		case input.KeyUp:
			ac.compSel = (ac.compSel - 1 + len(ac.compItems)) % len(ac.compItems)
			ac.openOrUpdatePopover(ctx)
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
	if ac.onVisualChange != nil {
		ac.onVisualChange()
	}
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
	if ac.onVisualChange != nil {
		ac.onVisualChange()
	}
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

func (ac *AgentComposer) popoverSize(mode text.WidthMode) (w, h, offsetX int) {
	visRows := min(10, len(ac.compItems))
	h = visRows + 2 // top & bottom hairline rules
	nodeW := ac.node.Bounds().W
	maxW := 86
	if ac.UseStageGrid && nodeW > 0 {
		g := ComputeTapeGrid(nodeW)
		offsetX = g.PadX
		maxW = min(102, max(32, g.FrameW))
	} else if nodeW > 0 {
		maxW = min(100, max(32, nodeW))
	}
	maxLbl, maxDesc, maxHint := 0, 0, 0
	for _, it := range ac.compItems {
		if lw := text.StringWidth(it.Label, mode); lw > maxLbl {
			maxLbl = lw
		}
		if dw := text.StringWidth(it.Description, mode); dw > maxDesc {
			maxDesc = dw
		}
		hText := itemHint(it)
		if hw := text.StringWidth(hText, mode); hw > maxHint {
			maxHint = hw
		}
	}
	need := 5 + min(maxLbl, 36)
	if maxDesc > 0 {
		need += 2 + min(maxDesc, 64)
	}
	if maxHint > 0 {
		need += 2 + min(maxHint, 16)
	}
	need += 2 // right breathing + closing rail
	w = min(maxW, max(min(36, maxW), need))
	if ac.selectedCompletionOverflows(w, mode) != "" {
		h += 2 // hairline + full detail preview row for selected item
	}
	return w, h, offsetX
}

func (ac *AgentComposer) selectedCompletionOverflows(popW int, mode text.WidthMode) string {
	if ac.compSel < 0 || ac.compSel >= len(ac.compItems) || popW <= 12 {
		return ""
	}
	it := ac.compItems[ac.compSel]
	innerRight := popW - 2
	availTotal := max(0, innerRight-4)
	maxLblW := 0
	for _, x := range ac.compItems {
		if lw := text.StringWidth(x.Label, mode); lw > maxLblW {
			maxLblW = lw
		}
	}
	labelColW := min(maxLblW, max(10, availTotal*42/100))
	hintW := 0
	if hint := itemHint(it); hint != "" {
		hw := text.StringWidth(hint, mode)
		if popW > hw+labelColW+10 {
			hintW = hw + 2
		}
	}
	rowLimit := max(0, innerRight-hintW-4)
	if it.Description == "" {
		if text.StringWidth(it.Label, mode) > rowLimit {
			return it.Label
		}
		return ""
	}
	lw := min(labelColW, rowLimit)
	lblClip := text.StringWidth(it.Label, mode) > lw
	descW := max(0, innerRight-hintW-(4+lw+2))
	descClip := text.StringWidth(it.Description, mode) > descW
	if !lblClip && !descClip {
		return ""
	}
	if lblClip {
		return it.Label + " — " + it.Description
	}
	return it.Description
}

func itemHint(it edit.CompletionItem) string {
	if it.RightHint != "" {
		return it.RightHint
	}
	if strings.HasSuffix(it.Label, "/") {
		return "Tab ↵"
	}
	return ""
}

func (ac *AgentComposer) openOrUpdatePopover(ctx *ui.EventCtx) {
	popW, popH, offsetX := ac.popoverSize(text.WidthUnicode2027)
	if ac.compOpen && ac.compListNode != nil {
		ac.compListNode.Size(layout.Px(popW), layout.Px(popH)).MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
		return
	}
	el := &completionPopupEl{ac: ac}
	pop := ui.NewNode(el).SetDebugName("CompletionPopover").
		Size(layout.Px(popW), layout.Px(popH))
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
			Offset:       buffer.Point{X: offsetX, Y: 0},
			Flip:         true,
			Shift:        true,
			ClampToAvail: true,
			MaxWidth:     104,
			MaxHeight:    14,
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

func (p *completionPopupEl) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	mode := text.WidthUnicode2027
	if ctx != nil {
		mode = ctx.WidthMode
	}
	w, h, _ := p.ac.popoverSize(mode)
	return min(availW, w), max(3, h)
}

func (p *completionPopupEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || len(p.ac.compItems) == 0 {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()

	// Seamless 45° specular rounded popover bezel matching floating dialogs.
	buf.FillRect(r, th.Float)
	var rimLit, cornerLit, rimDim color.RGBA
	if th.Light {
		rimLit = th.Rail.Lerp(th.TextSecondary, 0.14)
		cornerLit = rimLit.Lerp(th.Accent, 0.42)
		rimDim = th.Hairline
	} else {
		rimLit = th.Rail.Lerp(th.TextSecondary, 0.30)
		cornerLit = rimLit.Lerp(th.Accent, 0.44)
		rimDim = th.Hairline.Lerp(th.Rail, 0.48)
	}
	if r.W >= 2 && r.H >= 2 {
		buf.SetRune(r.X, r.Y, '╭', cornerLit, color.None, 0)
		buf.DrawHLine(r.X+1, r.Y, r.W-2, '─', rimLit, color.None)
		buf.SetRune(r.Right()-1, r.Y, '╮', rimDim, color.None, 0)
		if r.H > 2 {
			buf.DrawVLine(r.X, r.Y+1, r.H-2, '│', rimLit, color.None)
			buf.DrawVLine(r.Right()-1, r.Y+1, r.H-2, '│', rimDim, color.None)
		}
		buf.SetRune(r.X, r.Bottom()-1, '╰', rimLit, color.None, 0)
		buf.DrawHLine(r.X+1, r.Bottom()-1, r.W-2, '─', rimDim, color.None)
		buf.SetRune(r.Right()-1, r.Bottom()-1, '╯', rimDim, color.None, 0)
	}

	detailText := p.ac.selectedCompletionOverflows(r.W, mode)
	detailH := 0
	if detailText != "" && r.H > 5 {
		detailH = 2 // hairline + full detail row
	}
	vis := max(1, r.H-2-detailH)
	if r.H <= 2 {
		vis = r.H
	}
	startY := r.Y + 1
	if r.H <= 2 {
		startY = r.Y
	}
	start := 0
	if p.ac.compSel >= vis {
		start = p.ac.compSel - vis + 1
	}

	// Tuck list counter cleanly into the top rule so it never collides with row shortcuts.
	if len(p.ac.compItems) > vis && r.H > 2 {
		cnt := fmt.Sprintf(" %d/%d ", p.ac.compSel+1, len(p.ac.compItems))
		cw := len(cnt)
		if r.W > cw+6 {
			buf.DrawText(r.Right()-cw-2, r.Y, cw, cnt, th.TextMuted, th.Float, 0)
		}
	}

	// Compute one shared label column width across visible items so descriptions stay razor-aligned.
	innerRight := r.Right() - 2
	maxLblW := 0
	for i := 0; i < vis && start+i < len(p.ac.compItems); i++ {
		if lw := text.StringWidth(p.ac.compItems[start+i].Label, mode); lw > maxLblW {
			maxLblW = lw
		}
	}
	availTotal := max(0, innerRight-(r.X+4))
	labelColW := min(maxLblW, max(10, availTotal*42/100))

	for i := 0; i < vis && start+i < len(p.ac.compItems); i++ {
		idx := start + i
		it := p.ac.compItems[idx]
		y := startY + i
		fg := th.TextPrimary
		var attr buffer.Attr
		if idx == p.ac.compSel {
			buf.FillRect(buffer.Rect{X: r.X + 1, Y: y, W: max(0, r.W-2), H: 1}, th.Selected)
			fg = th.AccentSoft
			attr = buffer.AttrBold
			buf.SetRune(r.X+1, y, '▎', th.Accent, color.None, 0)
		}

		// Right-aligned shortcut / folder hint reserved first (DESIGN.md §1.6).
		hint := itemHint(it)
		hintW := 0
		if hint != "" {
			hw := text.StringWidth(hint, mode)
			if r.W > hw+labelColW+10 {
				hintW = hw + 2
				buf.DrawText(innerRight-hw, y, hw, hint, th.TextMuted, color.None, 0)
			}
		}

		rowLimit := max(0, innerRight-hintW-(r.X+4))
		if it.Description == "" {
			buf.DrawTextTrunc(r.X+4, y, rowLimit, it.Label, fg, color.None, attr)
			continue
		}
		lw := min(labelColW, rowLimit)
		buf.DrawTextTrunc(r.X+4, y, lw, it.Label, fg, color.None, attr)
		descX := r.X + 4 + lw + 2
		descW := innerRight - hintW - descX
		if descW > 2 {
			buf.DrawTextTrunc(descX, y, descW, it.Description, th.TextMuted, color.None, 0)
		}
	}
	if detailH > 0 {
		ruleY := r.Bottom() - 3
		buf.DrawHLine(r.X+1, ruleY, max(0, r.W-2), '─', th.Hairline, color.None)
		buf.DrawTextTrunc(r.X+3, ruleY+1, max(0, r.W-5), detailText, th.TextSecondary, color.None, 0)
	}
}

func (p *completionPopupEl) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft {
		return
	}
	r := ctx.CurrentTarget.ContentRect()
	row := me.Y - r.Y
	detailH := 0
	if p.ac.selectedCompletionOverflows(r.W, text.WidthUnicode2027) != "" && r.H > 5 {
		detailH = 2
	}
	vis := r.H
	if r.H > 2 {
		row--
		vis = max(1, r.H-2-detailH)
	}
	if row < 0 || row >= vis {
		return
	}
	start := 0
	if p.ac.compSel >= vis {
		start = p.ac.compSel - vis + 1
	}
	if idx := start + row; idx >= 0 && idx < len(p.ac.compItems) {
		p.ac.applyCompletion(ctx, p.ac.compItems[idx], edit.ApplyTab)
		ctx.StopPropagation()
	}
}
