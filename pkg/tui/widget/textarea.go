package widget

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

// TextArea is Cobo's signature multi-line composer widget:
//   - backed by edit.Buffer (grapheme gap buffer, undo/redo, CJK word motion, selection)
//   - pluggable edit.AutocompleteProvider chain (/, @, custom extensions)
//   - recessed Input plane + crisp left agency rail (┃) + hairline top rule
//   - native hardware terminal cursor (CUP + DECSCUSR bar) for CJK IME accuracy
type TextArea struct {
	Buf            *edit.Buffer
	Providers      edit.ChainProvider
	MaxVisibleRows int
	MenuLimit      int
	Placeholder    string
	MetaLeft       string
	MetaRight      string
	Prompt         string // default "› " (or "❯ " in Borderless mode)
	Borderless     bool   // Chronicle Tape mode: zero box/fill/half-border, flush on r.X
	Steer          bool
	Focused        bool
	HitID          uint32
	Locale         i18n.Bundle

	OnSubmit      func(ctx *scene.Context, value string)
	OnToggleSteer func(ctx *scene.Context)
	OnOpenHelp    func(ctx *scene.Context)
	OnHistoryAdd  func(entry string)

	FoldPasteLines int // defaults to 6 (0 disables folding when explicitly < 0)
	FoldPasteBytes int // defaults to 500
	MaxHistory     int // defaults to 200

	menu           *SelectList
	activeMatch    *edit.CompletionMatch
	activeProvider edit.AutocompleteProvider
	dismissedToken string
	lastCursor     render.CursorSpec
	lastInnerW     int

	history     []string
	histIdx     int // -1 when not browsing history
	histDraft   string
	pastes      map[string]string
	nextPasteID int
}

// NewTextArea builds a TextArea with isolated HitGrid slots for the box and popup menu.
func NewTextArea(alloc *scene.HitAlloc) *TextArea {
	var id uint32
	if alloc != nil {
		id = alloc.One()
	}
	ta := &TextArea{
		Buf:            edit.NewBuffer(),
		MaxVisibleRows: 4,
		MenuLimit:      6,
		Prompt:         "› ",
		Focused:        true,
		HitID:          id,
		menu:           NewSelectList(alloc, 12),
		lastInnerW:     60,
		FoldPasteLines: 6,
		FoldPasteBytes: 500,
		MaxHistory:     200,
		histIdx:        -1,
	}
	ta.menu.LabelWidth = 15
	return ta
}

// SetHistory replaces the prompt recall history (oldest -> newest).
func (ta *TextArea) SetHistory(items []string) {
	maxH := ta.MaxHistory
	if maxH <= 0 {
		maxH = 200
	}
	clean := make([]string, 0, min(len(items), maxH))
	for _, it := range items {
		t := strings.TrimSpace(it)
		if t == "" {
			continue
		}
		if len(clean) > 0 && clean[len(clean)-1] == t {
			continue
		}
		clean = append(clean, t)
	}
	if len(clean) > maxH {
		clean = clean[len(clean)-maxH:]
	}
	ta.history = clean
	ta.histIdx = -1
	ta.histDraft = ""
}

// History returns a copy of stored prompt history (oldest -> newest).
func (ta *TextArea) History() []string {
	out := make([]string, len(ta.history))
	copy(out, ta.history)
	return out
}

// PushHistory appends entry to prompt history, skipping empty or consecutive duplicate entries.
func (ta *TextArea) PushHistory(entry string) {
	t := strings.TrimSpace(entry)
	if t == "" {
		return
	}
	maxH := ta.MaxHistory
	if maxH <= 0 {
		maxH = 200
	}
	if len(ta.history) == 0 || ta.history[len(ta.history)-1] != t {
		ta.history = append(ta.history, t)
		if len(ta.history) > maxH {
			ta.history = ta.history[len(ta.history)-maxH:]
		}
		if ta.OnHistoryAdd != nil {
			ta.OnHistoryAdd(t)
		}
	}
	ta.histIdx = -1
	ta.histDraft = ""
}

// ExpandDraft substitutes any surviving folded paste placeholders back into verbatim text.
func (ta *TextArea) ExpandDraft(raw string) string {
	if len(ta.pastes) == 0 || raw == "" {
		return raw
	}
	out := raw
	for token, body := range ta.pastes {
		out = strings.ReplaceAll(out, token, body)
	}
	return out
}

// Clear resets the editor text, folded paste map, completion dismissal, and history cursor.
func (ta *TextArea) Clear() {
	ta.Buf.Clear()
	ta.pastes = nil
	ta.nextPasteID = 0
	ta.dismissedToken = ""
	ta.activeMatch = nil
	ta.activeProvider = nil
	ta.histIdx = -1
	ta.histDraft = ""
}

// DismissMenu closes an open autocomplete popup if any.
func (ta *TextArea) DismissMenu() bool {
	if ta.activeMatch == nil {
		return false
	}
	ta.dismissedToken = ta.activeMatch.TokenKey
	ta.activeMatch = nil
	return true
}

func (ta *TextArea) exitHistory() {
	ta.histIdx = -1
	ta.histDraft = ""
}

func (ta *TextArea) stepHistory(dir int) bool {
	if len(ta.history) == 0 {
		return false
	}
	if dir < 0 {
		if ta.histIdx == -1 {
			ta.histDraft = ta.ExpandDraft(ta.Buf.Text())
			ta.histIdx = len(ta.history) - 1
		} else if ta.histIdx > 0 {
			ta.histIdx--
		} else {
			return false
		}
		ta.pastes = nil
		ta.Buf.SetText(ta.history[ta.histIdx])
		ta.dismissedToken = ""
		ta.syncCompletion()
		return true
	}
	if ta.histIdx < 0 {
		return false
	}
	if ta.histIdx+1 < len(ta.history) {
		ta.histIdx++
		ta.pastes = nil
		ta.Buf.SetText(ta.history[ta.histIdx])
	} else {
		ta.histIdx = -1
		ta.pastes = nil
		ta.Buf.SetText(ta.histDraft)
		ta.histDraft = ""
	}
	ta.dismissedToken = ""
	ta.syncCompletion()
	return true
}

func (ta *TextArea) syncCompletion() {
	if !ta.Focused || len(ta.Providers) == 0 {
		ta.activeMatch = nil
		ta.activeProvider = nil
		return
	}
	m, prov := ta.Providers.Match(ta.Buf)
	if m == nil || m.TokenKey == ta.dismissedToken {
		ta.activeMatch = nil
		ta.activeProvider = nil
		return
	}
	prevKey := ""
	if ta.activeMatch != nil {
		prevKey = ta.activeMatch.TokenKey
	}
	ta.activeMatch = m
	ta.activeProvider = prov
	items := make([]ListItem, len(m.Items))
	for i, ci := range m.Items {
		items[i] = ListItem{
			ID:          ci.ID,
			Label:       ci.Label,
			Description: ci.Description,
			Tag:         ci.RightHint,
			Data:        ci,
		}
	}
	ta.menu.SetItems(items)
	if prevKey != m.TokenKey {
		ta.menu.Selected = 0
	}
}

// MenuRows returns how many rows the inline completion menu needs right now.
func (ta *TextArea) MenuRows() int {
	ta.syncCompletion()
	if ta.activeMatch == nil {
		return 0
	}
	limit := ta.MenuLimit
	if limit <= 0 {
		limit = 6
	}
	return min(limit, len(ta.activeMatch.Items))
}

// DesiredHeight returns total rows required for the composer (excluding popup menu).
func (ta *TextArea) DesiredHeight(width int, mode text.WidthMode) int {
	pad := 5
	if ta.Borderless {
		pad = max(2, text.StringWidth(ta.effectivePrompt(), mode))
	}
	innerW := max(4, width-pad)
	lay := ta.Buf.Layout(innerW, mode)
	maxR := ta.MaxVisibleRows
	if maxR <= 0 {
		maxR = 4
	}
	content := max(1, min(maxR, len(lay.Rows)))
	if ta.Borderless {
		return content
	}
	return content + 2 // top hairline + content lines + recessed bottom meta strip
}

func (ta *TextArea) effectivePrompt() string {
	if ta.Steer {
		return "» "
	}
	if ta.Prompt != "" {
		return ta.Prompt
	}
	if ta.Borderless {
		return "❯ "
	}
	return "› "
}

// HandlePaste inserts atomic Bracketed Paste text cleanly without submitting newlines.
// Multi-line / large pastes fold into a compact `[Pasted #N · M lines]` placeholder
// that transparently expands back to verbatim text on submit or ExpandDraft.
func (ta *TextArea) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	if !ta.Focused {
		return false
	}
	raw := strings.ReplaceAll(ev.Text, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, "\r", "\n")
	if raw == "" {
		return false
	}
	ta.dismissedToken = ""
	ta.exitHistory()

	lineThresh := ta.FoldPasteLines
	byteThresh := ta.FoldPasteBytes
	lines := strings.Count(raw, "\n") + 1
	shouldFold := (lineThresh > 0 && lines >= lineThresh) || (byteThresh > 0 && len(raw) >= byteThresh)
	if shouldFold {
		ta.nextPasteID++
		if ta.pastes == nil {
			ta.pastes = make(map[string]string)
		}
		var label string
		if lines >= 2 {
			label = fmt.Sprintf("[Pasted #%d · %d lines]", ta.nextPasteID, lines)
		} else {
			label = fmt.Sprintf("[Pasted #%d · %.1f KB]", ta.nextPasteID, float64(len(raw))/1024.0)
		}
		ta.pastes[label] = raw
		ta.Buf.Insert(label, ctx.Now)
		ctx.ShowToast(ta.Locale.T(i18n.KeyPasteFolded, "label", label), scene.ToastInfo)
	} else {
		ta.Buf.Insert(raw, ctx.Now)
	}
	ta.syncCompletion()
	return true
}

// HandleKey processes editor navigation, autocomplete, undo/redo, steer toggle, and submit.
func (ta *TextArea) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if !ta.Focused {
		return false
	}
	ta.syncCompletion()
	mode := ctx.Buf.WidthMode()
	keepSel := ev.Mod&input.ModShift != 0

	// Active autocomplete menu takes priority for ↑/↓/Tab/Enter/Esc.
	if ta.activeMatch != nil && ta.activeProvider != nil {
		switch ev.Code {
		case input.KeyEscape:
			ta.dismissedToken = ta.activeMatch.TokenKey
			ta.activeMatch = nil
			return true
		case input.KeyUp, input.KeyDown:
			return ta.menu.HandleKey(ctx, ev)
		case input.KeyTab:
			if ev.Mod&input.ModShift == 0 {
				if it, ok := ta.menu.Current(); ok {
					res := ta.activeProvider.Apply(ta.Buf, ta.activeMatch, it.Data.(edit.CompletionItem), edit.ApplyTab)
					if res.Handled {
						ta.dismissedToken = ""
						ta.syncCompletion()
						return true
					}
				}
			}
		case input.KeyEnter:
			if ev.Mod&(input.ModAlt|input.ModShift) == 0 {
				if it, ok := ta.menu.Current(); ok {
					res := ta.activeProvider.Apply(ta.Buf, ta.activeMatch, it.Data.(edit.CompletionItem), edit.ApplyEnter)
					if res.Submit != "" && ta.OnSubmit != nil {
						ta.Buf.Clear()
						ta.activeMatch = nil
						ta.OnSubmit(ctx, res.Submit)
						return true
					}
					if res.Handled {
						ta.dismissedToken = ""
						ta.syncCompletion()
						return true
					}
				}
			}
		}
	}

	switch ev.Code {
	case input.KeyTab:
		if ev.Mod&input.ModShift == 0 && ta.OnToggleSteer != nil {
			ta.OnToggleSteer(ctx)
			return true
		}
	case input.KeyEnter:
		if ev.Mod&(input.ModAlt|input.ModShift) != 0 {
			ta.dismissedToken = ""
			ta.exitHistory()
			ta.Buf.Insert("\n", ctx.Now)
			return true
		}
		rawText := ta.Buf.Text()
		// Universal backslash-Enter newline continuation for terminals without Shift+Enter.
		if strings.HasSuffix(rawText, "\\") && ta.Buf.Cursor() == ta.Buf.Len() {
			ta.dismissedToken = ""
			ta.exitHistory()
			ta.Buf.Backspace(ctx.Now)
			ta.Buf.Insert("\n", ctx.Now)
			return true
		}
		val := strings.TrimSpace(ta.ExpandDraft(rawText))
		if val == "" {
			return false
		}
		if ta.OnSubmit != nil {
			ta.PushHistory(val)
			ta.Clear()
			ta.OnSubmit(ctx, val)
			return true
		}
	case input.KeyLeft:
		if ev.Mod&input.ModAlt != 0 {
			ta.Buf.MoveWordLeft(keepSel)
		} else {
			ta.Buf.MoveLeft(keepSel)
		}
		return true
	case input.KeyRight:
		if ev.Mod&input.ModAlt != 0 {
			ta.Buf.MoveWordRight(keepSel)
		} else {
			ta.Buf.MoveRight(keepSel)
		}
		return true
	case input.KeyUp:
		if ta.Buf.MoveVertical(-1, ta.lastInnerW, mode, keepSel) {
			return true
		}
		if !keepSel {
			return ta.stepHistory(-1)
		}
		return false
	case input.KeyDown:
		if ta.Buf.MoveVertical(1, ta.lastInnerW, mode, keepSel) {
			return true
		}
		if !keepSel {
			return ta.stepHistory(1)
		}
		return false
	case input.KeyHome:
		if ta.Buf.Empty() {
			return false
		}
		ta.Buf.MoveLineStart(keepSel)
		return true
	case input.KeyEnd:
		if ta.Buf.Empty() {
			return false
		}
		ta.Buf.MoveLineEnd(keepSel)
		return true
	case input.KeyBackspace:
		ta.dismissedToken = ""
		ta.exitHistory()
		if ev.Mod&input.ModAlt != 0 {
			return ta.Buf.DeleteWordLeft(ctx.Now)
		}
		return ta.Buf.Backspace(ctx.Now)
	case input.KeyDelete:
		ta.dismissedToken = ""
		ta.exitHistory()
		if ev.Mod&input.ModAlt != 0 {
			return ta.Buf.DeleteWordRight(ctx.Now)
		}
		return ta.Buf.Delete(ctx.Now)
	case input.KeyText:
		if ev.Mod&input.ModCtrl != 0 {
			switch strings.ToLower(ev.Text) {
			case "a":
				ta.Buf.MoveLineStart(false)
				return true
			case "e":
				ta.Buf.MoveLineEnd(false)
				return true
			case "j":
				ta.dismissedToken = ""
				ta.exitHistory()
				ta.Buf.Insert("\n", ctx.Now)
				return true
			case "u":
				ta.dismissedToken = ""
				ta.exitHistory()
				return ta.Buf.KillToLineStart(ctx.Now)
			case "k":
				ta.dismissedToken = ""
				ta.exitHistory()
				return ta.Buf.KillToLineEnd(ctx.Now)
			case "w":
				ta.dismissedToken = ""
				ta.exitHistory()
				return ta.Buf.DeleteWordLeft(ctx.Now)
			case "z":
				return ta.Buf.Undo()
			case "y":
				return ta.Buf.Redo()
			}
			return false
		}
		if ev.Mod&input.ModAlt != 0 {
			switch strings.ToLower(ev.Text) {
			case "b":
				ta.Buf.MoveWordLeft(false)
				return true
			case "f":
				ta.Buf.MoveWordRight(false)
				return true
			case "d":
				ta.dismissedToken = ""
				return ta.Buf.DeleteWordRight(ctx.Now)
			}
			return false
		}
		if ev.Mod&input.ModSuper == 0 {
			if ev.Text == "?" && ta.Buf.Empty() && ta.OnOpenHelp != nil {
				ta.OnOpenHelp(ctx)
				return true
			}
			ta.dismissedToken = ""
			ta.exitHistory()
			ta.Buf.Insert(ev.Text, ctx.Now)
			return true
		}
	}
	return false
}

// HandleMouse lets users click completion menu entries or refocus the composer.
func (ta *TextArea) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	if ta.activeMatch != nil && ta.activeProvider != nil {
		ta.menu.OnConfirm = func(c *scene.Context, _ int, it ListItem) {
			res := ta.activeProvider.Apply(ta.Buf, ta.activeMatch, it.Data.(edit.CompletionItem), edit.ApplyEnter)
			if res.Submit != "" && ta.OnSubmit != nil {
				ta.Buf.Clear()
				ta.activeMatch = nil
				ta.OnSubmit(c, res.Submit)
			} else {
				ta.dismissedToken = ""
				ta.syncCompletion()
			}
		}
		if ta.menu.HandleMouse(ctx, ev, hitID) {
			return true
		}
	}
	if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft && hitID == ta.HitID {
		ta.Focused = true
		return true
	}
	return false
}

// PaintMenu draws the inline autocomplete popup directly above the composer box inside menuRect.
func (ta *TextArea) PaintMenu(ctx *scene.Context, menuRect buffer.Rect) {
	if menuRect.Empty() || ta.activeMatch == nil {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	b.FillRect(menuRect, t.Float)
	b.DrawVLine(menuRect.X, menuRect.Y, menuRect.H, '▎', t.Accent, color.None)
	inner := buffer.Rect{X: menuRect.X + 1, Y: menuRect.Y, W: max(0, menuRect.W-1), H: menuRect.H}
	// Size the label column dynamically so long filenames aren't crushed to 15 cols,
	// and use full natural width (LabelWidth=0) when rows have no Description column.
	maxLabel := 0
	hasDesc := false
	for _, it := range ta.menu.Items {
		if w := text.StringWidth(it.Label, mode); w > maxLabel {
			maxLabel = w
		}
		if it.Description != "" {
			hasDesc = true
		}
	}
	if !hasDesc {
		ta.menu.LabelWidth = 0
	} else {
		capW := max(16, inner.W*52/100)
		if strings.HasPrefix(ta.activeMatch.TokenKey, "slash:") {
			capW = min(capW, 24)
		}
		ta.menu.LabelWidth = min(max(12, maxLabel), capW)
	}
	ta.menu.Locale = ta.Locale
	ta.menu.Paint(ctx, inner)
}

// Paint draws the composer inside r and updates the hardware cursor spec.
func (ta *TextArea) Paint(ctx *scene.Context, r buffer.Rect) {
	ta.lastCursor = render.CursorSpec{}
	if r.Empty() {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	if ta.HitID != 0 {
		b.RegisterHit(r, ta.HitID)
	}

	if ta.Borderless {
		prompt := ta.effectivePrompt()
		pw := max(2, text.StringWidth(prompt, mode))
		pCol := t.Rail
		if ta.Focused {
			pCol = t.Accent
		}
		if ta.Steer {
			pCol = t.Warning
		}
		innerW := max(4, r.W-pw)
		ta.lastInnerW = innerW
		lay := ta.Buf.Layout(innerW, mode)
		vis := max(1, r.H)
		first := max(0, min(lay.CursorRow-vis+1, len(lay.Rows)-vis))
		cursor := render.CursorSpec{
			X:       r.X + pw,
			Y:       r.Y,
			Visible: ta.Focused,
			Style:   render.CursorBar,
		}
		for i := 0; i < vis && first+i < len(lay.Rows); i++ {
			vr := lay.Rows[first+i]
			y := r.Y + i
			if first+i == 0 {
				b.DrawText(r.X, y, pw, prompt, pCol, color.None, buffer.AttrBold)
			} else {
				b.DrawText(r.X, y, pw, "· ", t.Hairline, color.None, 0)
			}
			if ta.Buf.Empty() && i == 0 {
				b.DrawTextTrunc(r.X+pw, y, innerW, ta.Placeholder, t.TextMuted, color.None, 0)
			} else {
				b.DrawText(r.X+pw, y, innerW, vr.Text, t.TextPrimary, color.None, 0)
				if vr.HasSel && vr.SelEndCol > vr.SelStartCol {
					b.TintBackground(buffer.Rect{
						X: r.X + pw + vr.SelStartCol,
						Y: y,
						W: min(innerW-vr.SelStartCol, vr.SelEndCol-vr.SelStartCol),
						H: 1,
					}, t.Selection)
				}
			}
			if vr.HasCursor {
				cursor.X = r.X + pw + min(innerW-1, vr.CursorCol)
				cursor.Y = y
			}
		}
		ta.lastCursor = cursor
		return
	}

	b.FillRect(r, t.Input)

	rail := t.Rail
	prompt := ta.Prompt
	if prompt == "" {
		prompt = "› "
	}
	if ta.Focused {
		rail = t.FocusBar
	}
	if ta.Steer {
		rail = t.Warning
		prompt = "» "
	}
	b.DrawVLine(r.X, r.Y, r.H, '┃', rail, color.None)
	topRule := t.Hairline
	if ta.Steer {
		topRule = t.Warning.WithAlpha(140)
	}
	if r.H >= 2 {
		b.DrawHLine(r.X+1, r.Y, max(0, r.W-1), '─', topRule, color.None)
	}

	innerW := max(4, r.W-5)
	ta.lastInnerW = innerW
	lay := ta.Buf.Layout(innerW, mode)

	contentY := r.Y
	vis := r.H
	hasMeta := false
	if r.H >= 3 {
		contentY = r.Y + 1
		vis = r.H - 2
		hasMeta = true
	} else if r.H == 2 {
		contentY = r.Y + 1
		vis = 1
	}

	first := max(0, min(lay.CursorRow-vis+1, len(lay.Rows)-vis))
	cursor := render.CursorSpec{
		X:       r.X + 4,
		Y:       contentY,
		Visible: ta.Focused,
		Style:   render.CursorBar,
	}

	for i := 0; i < vis && first+i < len(lay.Rows); i++ {
		vr := lay.Rows[first+i]
		y := contentY + i
		if first+i == 0 {
			b.DrawText(r.X+2, y, 2, prompt, rail, color.None, buffer.AttrBold)
		}
		if ta.Buf.Empty() && i == 0 {
			b.DrawTextTrunc(r.X+4, y, innerW, ta.Placeholder, t.TextMuted, color.None, 0)
		} else {
			b.DrawText(r.X+4, y, innerW, vr.Text, t.TextPrimary, color.None, 0)
			if vr.HasSel && vr.SelEndCol > vr.SelStartCol {
				b.TintBackground(buffer.Rect{
					X: r.X + 4 + vr.SelStartCol,
					Y: y,
					W: min(innerW-vr.SelStartCol, vr.SelEndCol-vr.SelStartCol),
					H: 1,
				}, t.Selection)
			}
		}
		if vr.HasCursor {
			cursor.X = r.X + 4 + min(innerW-1, vr.CursorCol)
			cursor.Y = y
		}
	}

	if hasMeta {
		by := r.Bottom() - 1
		rw := 0
		if ta.MetaRight != "" {
			rw = text.StringWidth(ta.MetaRight, mode) + 2
		}
		metaFG := t.TextMuted
		if ta.Steer {
			metaFG = t.Warning
		}
		if ta.MetaLeft != "" {
			b.DrawTextTrunc(r.X+4, by, max(0, r.W-5-rw), ta.MetaLeft, metaFG, color.None, 0)
		}
		if ta.MetaRight != "" && r.W > rw+8 {
			b.DrawText(r.Right()-rw+1, by, rw-1, ta.MetaRight, t.TextMuted, color.None, 0)
		}
	}

	ta.lastCursor = cursor
}

// Cursor returns the exact hardware cursor specification for CJK IME alignment.
func (ta *TextArea) Cursor(_ *scene.Context) render.CursorSpec {
	return ta.lastCursor
}
