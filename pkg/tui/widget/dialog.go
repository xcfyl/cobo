package widget

import (
	"fmt"
	"sort"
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
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

// PaintDialogFrame renders Cobo's seamless floating optical bezel: feathered sub-cell
// elevation shadow, elevated Float plane, and continuous rounded corners (╭ ╮ ╰ ╯)
// with 45° directional specular rim lighting (subtle brighter top/left bevel, softer
// right/bottom edge) — zero broken corner joints and zero double-scrim halos.
func PaintDialogFrame(ctx *scene.Context, box buffer.Rect, modalHitID uint32, accent color.RGBA) {
	t := ctx.Theme
	b := ctx.Buf
	if box.Empty() {
		return
	}
	if accent.IsNone() {
		accent = t.Accent
	}
	shadowCol := t.Shadow
	if t.Light && !shadowCol.IsNone() {
		shadowCol = shadowCol.ScaleAlpha(0.50)
	}
	b.DrawDropShadow(box, shadowCol)
	b.FillRect(box, t.Float)

	// 45° top-left key light rim shading: top & left edges catch a whisper of
	// specular lift while right & bottom edges settle softly into shade.
	var rimLit, cornerLit, rimDim color.RGBA
	if t.Light {
		rimLit = t.Rail.Lerp(t.TextSecondary, 0.14)
		cornerLit = rimLit.Lerp(accent, 0.42)
		rimDim = t.Hairline
	} else {
		rimLit = t.Rail.Lerp(t.TextSecondary, 0.30)
		cornerLit = rimLit.Lerp(accent, 0.44)
		rimDim = t.Hairline.Lerp(t.Rail, 0.48)
	}

	if box.W >= 2 && box.H >= 2 {
		b.SetRune(box.X, box.Y, '╭', cornerLit, color.None, 0)
		b.DrawHLine(box.X+1, box.Y, box.W-2, '─', rimLit, color.None)
		b.SetRune(box.Right()-1, box.Y, '╮', rimDim, color.None, 0)

		if box.H > 2 {
			b.DrawVLine(box.X, box.Y+1, box.H-2, '│', rimLit, color.None)
			b.DrawVLine(box.Right()-1, box.Y+1, box.H-2, '│', rimDim, color.None)
		}

		b.SetRune(box.X, box.Bottom()-1, '╰', rimLit, color.None, 0)
		b.DrawHLine(box.X+1, box.Bottom()-1, box.W-2, '─', rimDim, color.None)
		b.SetRune(box.Right()-1, box.Bottom()-1, '╯', rimDim, color.None, 0)
	} else {
		b.DrawBorder(box, buffer.BorderRounded, rimLit, color.None)
	}
	if modalHitID != 0 {
		b.RegisterHit(box, modalHitID)
	}
}

// dialogFooterBG computes a 1-step subtly recessed interior tray surface for modal footers.
func dialogFooterBG(t theme.Theme) color.RGBA {
	if t.Light {
		return t.Recess
	}
	return t.Float.Lerp(t.Plane, 0.72)
}

// PaintDialogFooter renders an interior 1-row recessed keycap bar at box.Bottom()-2
// above the intact ╰───╯ rounded bottom border, separating keys (crisp primary) from
// action descriptions (calm muted) with airy · dots.
func PaintDialogFooter(ctx *scene.Context, box buffer.Rect, hints []Hint) {
	if box.W < 6 || box.H < 4 {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	fy := box.Bottom() - 2
	tray := buffer.Rect{X: box.X + 1, Y: fy, W: box.W - 2, H: 1}
	b.FillRect(tray, dialogFooterBG(t))

	x := box.X + 3
	maxX := box.Right() - 3
	for i, h := range hints {
		if x >= maxX {
			break
		}
		if i > 0 {
			sep := " · "
			sw := text.StringWidth(sep, mode)
			if x+sw >= maxX {
				break
			}
			b.DrawText(x, fy, maxX-x, sep, t.Rail, color.None, 0)
			x += sw
		}
		if h.Key != "" {
			kw := text.StringWidth(h.Key, mode)
			if x+kw > maxX {
				break
			}
			b.DrawText(x, fy, maxX-x, h.Key, t.TextPrimary, color.None, 0)
			x += kw
			if h.Desc != "" && x+1 < maxX {
				x++ // 1-cell keycap breathing gap
			}
		}
		if h.Desc != "" && x < maxX {
			dw := text.StringWidth(h.Desc, mode)
			if x+dw > maxX {
				b.DrawTextTrunc(x, fy, maxX-x, h.Desc, t.TextMuted, color.None, 0)
				break
			}
			b.DrawText(x, fy, maxX-x, h.Desc, t.TextMuted, color.None, 0)
			x += dw
		}
	}
}

// PaintDialogFooterText parses a localized " · "-delimited hint string into two-tone
// keycap hints and renders it inside the recessed interior footer bar at box.Bottom()-2.
func PaintDialogFooterText(ctx *scene.Context, box buffer.Rect, line string) {
	raw := strings.TrimSpace(line)
	if raw == "" {
		return
	}
	segs := strings.Split(raw, "·")
	hints := make([]Hint, 0, len(segs))
	for _, seg := range segs {
		s := strings.TrimSpace(seg)
		if s == "" {
			continue
		}
		if k, d, ok := strings.Cut(s, " "); ok {
			hints = append(hints, Hint{Key: strings.TrimSpace(k), Desc: strings.TrimSpace(d)})
		} else {
			hints = append(hints, Hint{Desc: s})
		}
	}
	PaintDialogFooter(ctx, box, hints)
}

// DetailStripLines wraps the full untruncated text of a highlighted SelectList
// item whenever its Label or Description overflows its single-line row budget.
// Returns nil when the row already fits without truncation.
func DetailStripLines(boxW int, it ListItem, labelClipped, descClipped bool, maxLines int, mode text.WidthMode) []string {
	if !labelClipped && !descClipped {
		return nil
	}
	if maxLines <= 0 {
		maxLines = 2
	}
	var payload string
	switch {
	case labelClipped && it.Description != "":
		payload = strings.TrimSpace(it.Label) + " — " + strings.TrimSpace(it.Description)
	case labelClipped:
		payload = strings.TrimSpace(it.Label)
	default:
		payload = strings.TrimSpace(it.Description)
	}
	if payload == "" {
		return nil
	}
	innerW := max(12, boxW-6)
	wrapped := text.Wrap(payload, innerW, mode)
	if len(wrapped) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(wrapped), maxLines))
	for i := 0; i < len(wrapped) && i < maxLines; i++ {
		line := wrapped[i].Text
		if i == maxLines-1 && len(wrapped) > maxLines {
			line = text.Truncate(line, innerW, "…", mode)
		}
		out = append(out, line)
	}
	return out
}

// PaintDetailStrip renders a hairline-separated full-text preview strip at topY
// inside box, returning the total number of rows painted (1 hairline + len(lines)).
func PaintDetailStrip(ctx *scene.Context, box buffer.Rect, topY int, lines []string) int {
	if len(lines) == 0 || topY >= box.Bottom()-2 {
		return 0
	}
	t := ctx.Theme
	b := ctx.Buf
	innerW := max(0, box.W-6)
	b.DrawHLine(box.X+2, topY, max(0, box.W-4), '─', t.Hairline, color.None)
	painted := 1
	for i, line := range lines {
		y := topY + 1 + i
		if y >= box.Bottom()-2 {
			break
		}
		b.DrawTextTrunc(box.X+3, y, innerW, line, t.TextSecondary, color.None, 0)
		painted++
	}
	return painted
}

// PaletteAction defines one searchable action inside CommandPalette.
type PaletteAction struct {
	ID          string
	Name        string
	Description string
	Shortcut    string
	Run         func(ctx *scene.Context)
}

// CommandPalette is a floating fuzzy action launcher (Ctrl+P) implementing scene.Overlay.
type CommandPalette struct {
	Actions     []PaletteAction
	Placeholder string
	Locale      i18n.Bundle
	query       *edit.Buffer
	list        *SelectList
	modalHit    uint32
	lastCursor  render.CursorSpec
}

// NewCommandPalette creates a reusable CommandPalette overlay.
func NewCommandPalette(alloc *scene.HitAlloc, actions []PaletteAction) *CommandPalette {
	cp := &CommandPalette{
		Actions:  actions,
		query:    edit.NewBuffer(),
		list:     NewSelectList(alloc, 24),
		modalHit: alloc.One(),
	}
	cp.list.LabelWidth = 28
	cp.list.ShowCount = false
	cp.list.OnConfirm = func(ctx *scene.Context, _ int, it ListItem) {
		act := it.Data.(PaletteAction)
		ctx.PopOverlay(false)
		if act.Run != nil {
			act.Run(ctx)
		}
	}
	cp.rebuild()
	return cp
}

func (cp *CommandPalette) rebuild() {
	q := strings.TrimSpace(cp.query.Text())
	if q == "" {
		items := make([]ListItem, len(cp.Actions))
		for i, a := range cp.Actions {
			items[i] = ListItem{
				ID:          a.ID,
				Label:       a.Name,
				Description: a.Description,
				Tag:         a.Shortcut,
				Data:        a,
			}
		}
		cp.list.SetItems(items)
		cp.list.Selected = 0
		return
	}

	type scored struct {
		item  ListItem
		score int
	}
	var matches []scored
	for _, a := range cp.Actions {
		bestScore := fuzzyNegInf
		var namePos []int
		matched := false

		if s, pos, ok := FuzzyMatch(q, a.Name); ok {
			// Favor direct matches in action name over description/ID.
			if s+40 > bestScore {
				bestScore = s + 40
				namePos = pos
				matched = true
			}
		}
		if s, _, ok := FuzzyMatch(q, a.Description); ok && s > bestScore {
			bestScore = s
			matched = true
		}
		if s, _, ok := FuzzyMatch(q, a.ID); ok && s+10 > bestScore {
			bestScore = s + 10
			matched = true
		}
		if !matched {
			combined := a.Name + " " + a.Description + " " + a.ID
			if s, pos, ok := FuzzyMatch(q, combined); ok {
				bestScore = s - 20
				nameRunes := len([]rune(a.Name))
				for _, p := range pos {
					if p < nameRunes {
						namePos = append(namePos, p)
					}
				}
				matched = true
			}
		}
		if !matched {
			continue
		}
		matches = append(matches, scored{
			item: ListItem{
				ID:             a.ID,
				Label:          a.Name,
				Description:    a.Description,
				Tag:            a.Shortcut,
				MatchPositions: namePos,
				Data:           a,
			},
			score: bestScore,
		})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return matches[i].score > matches[j].score
	})
	items := make([]ListItem, len(matches))
	for i, m := range matches {
		items[i] = m.item
	}
	cp.list.SetItems(items)
	cp.list.Selected = 0
}

func (cp *CommandPalette) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if ev.Code == input.KeyEscape {
		ctx.PopOverlay(true)
		return true
	}
	if cp.list.HandleKey(ctx, ev) {
		return true
	}
	switch ev.Code {
	case input.KeyBackspace:
		if cp.query.Backspace(ctx.Now) {
			cp.rebuild()
			return true
		}
	case input.KeyLeft:
		cp.query.MoveLeft(false)
		return true
	case input.KeyRight:
		cp.query.MoveRight(false)
		return true
	case input.KeyText:
		if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 {
			cp.query.Insert(ev.Text, ctx.Now)
			cp.rebuild()
			return true
		}
	}
	return true
}

func (cp *CommandPalette) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	clean := strings.ReplaceAll(ev.Text, "\n", " ")
	cp.query.Insert(clean, ctx.Now)
	cp.rebuild()
	return true
}

func (cp *CommandPalette) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	return cp.list.HandleMouse(ctx, ev, hitID)
}

func (cp *CommandPalette) OnClose(_ *scene.Context, _ bool) {}

func (cp *CommandPalette) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	idealW, _ := cp.list.IdealWidth(mode)
	maxModalW := min(102, max(40, screen.W-6))
	w := min(maxModalW, max(min(72, maxModalW), idealW+2))
	cp.list.Locale = cp.Locale
	cp.list.EmptyText = cp.Locale.T(i18n.KeyPaletteEmpty)

	totalRows := cp.list.TotalHeight(max(0, w-2), mode)
	visRows := max(1, min(totalRows, 14))
	// Layout: top-bezel + recessed-search + hairline + wrapped list(visRows) + footer-tray + bottom-bezel.
	h := min(visRows+5, max(7, screen.H-4))
	box := layout.Center(screen, w, h)
	PaintDialogFrame(ctx, box, cp.modalHit, t.Accent)

	rightTag := "Esc"
	if len(cp.list.Items) > 0 {
		sel := max(0, min(len(cp.list.Items)-1, cp.list.Selected))
		rightTag = fmt.Sprintf("%d/%d · Esc", sel+1, len(cp.list.Items))
	}
	rtW := text.StringWidth(rightTag, mode)
	qMax := max(4, box.W-rtW-10)

	// Subtly recessed search well with precision left ▎ accent bar and cursor-following scroll.
	well := buffer.Rect{X: box.X + 2, Y: box.Y + 1, W: max(0, box.W-4), H: 1}
	b.FillRect(well, t.Recess)
	b.SetRune(well.X, well.Y, '▎', t.Accent, color.None, 0)
	q := cp.query.Text()
	curOffset := 0
	if q == "" {
		ph := cp.Placeholder
		if ph == "" {
			ph = cp.Locale.T(i18n.KeyPaletteSearch)
		}
		b.DrawTextTrunc(well.X+2, well.Y, qMax, ph, t.TextMuted, color.None, 0)
	} else {
		beforeW := text.StringWidth(cp.query.Slice(0, cp.query.Cursor()), mode)
		win := text.VisibleWindow(q, beforeW, qMax, mode)
		b.DrawText(well.X+2, well.Y, qMax, win.Text, t.TextPrimary, color.None, 0)
		curOffset = win.CursorX
	}
	b.DrawText(well.Right()-rtW-1, well.Y, rtW, rightTag, t.TextMuted, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	listH := max(1, box.H-5)
	listR := buffer.Rect{X: box.X + 1, Y: box.Y + 3, W: max(0, box.W-2), H: listH}
	cp.list.Paint(ctx, listR)
	PaintDialogFooterText(ctx, box, cp.Locale.T(i18n.KeyPaletteHints))

	cp.lastCursor = render.CursorSpec{
		X:       well.X + 2 + curOffset,
		Y:       well.Y,
		Visible: true,
		Style:   render.CursorBar,
	}
}

func (cp *CommandPalette) Cursor(_ *scene.Context) render.CursorSpec { return cp.lastCursor }

// ThemePicker is a live-preview floating theme switcher with optical color swatches
// and glass/transparent toggle (`g`), reverting cleanly on Esc.
type ThemePicker struct {
	Themes      []theme.Theme
	Locale      i18n.Bundle
	list        *SelectList
	modalHit    uint32
	origTheme   theme.Theme
	origIdx     int
	transparent bool
	OnApply     func(ctx *scene.Context, chosen theme.Theme)
}

func NewThemePicker(alloc *scene.HitAlloc, current theme.Theme, themes []theme.Theme, onApply func(*scene.Context, theme.Theme)) *ThemePicker {
	if len(themes) == 0 {
		themes = theme.Builtins
	}
	tp := &ThemePicker{
		Themes:      themes,
		list:        NewSelectList(alloc, uint32(len(themes)+2)),
		modalHit:    alloc.One(),
		origTheme:   current,
		transparent: current.Transparent,
		OnApply:     onApply,
	}
	tp.list.LabelWidth = 15
	items := make([]ListItem, len(themes))
	sel := 0
	for i, th := range themes {
		if th.ID == current.ID {
			sel = i
		}
		// Render airy 3-dot palette tokens (Canvas polarity, Hero Accent, Secondary Ink)
		// so both dark and paper-light themes remain clearly legible on every Float surface.
		items[i] = ListItem{
			ID:       th.ID,
			Label:    th.Name,
			Swatches: []color.RGBA{th.Canvas, th.Accent, th.TextSecondary},
			Data:     th,
		}
	}
	tp.origIdx = sel
	tp.list.SetItems(items)
	tp.list.Selected = sel
	tp.list.OnChange = func(ctx *scene.Context, _ int, it ListItem) {
		th := it.Data.(theme.Theme).WithTransparent(tp.transparent)
		ctx.SetTheme(th)
		if tp.transparent {
			ctx.ForceFull()
		}
	}
	tp.list.OnConfirm = func(ctx *scene.Context, _ int, it ListItem) {
		th := it.Data.(theme.Theme).WithTransparent(tp.transparent)
		ctx.SetTheme(th)
		ctx.PopOverlay(false)
		if tp.OnApply != nil {
			tp.OnApply(ctx, th)
		}
	}
	return tp
}

func (tp *ThemePicker) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if ev.Code == input.KeyEscape {
		ctx.PopOverlay(true)
		return true
	}
	if ev.Code == input.KeyText && ev.Text == "g" && ev.Mod == 0 {
		tp.transparent = !tp.transparent
		if it, ok := tp.list.Current(); ok {
			ctx.SetTheme(it.Data.(theme.Theme).WithTransparent(tp.transparent))
			ctx.ForceFull()
		}
		return true
	}
	tp.list.HandleKey(ctx, ev)
	return true
}

func (tp *ThemePicker) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	return tp.list.HandleMouse(ctx, ev, hitID)
}

func (tp *ThemePicker) OnClose(ctx *scene.Context, cancelled bool) {
	if cancelled {
		ctx.SetTheme(tp.origTheme)
		ctx.ForceFull()
	}
}

func (tp *ThemePicker) themeDescription(th theme.Theme) string {
	desc := th.Description
	if th.ID != "" {
		key := i18n.Key("theme.desc." + th.ID)
		if locDesc := tp.Locale.T(key); locDesc != string(key) {
			desc = locDesc
		}
	}
	return desc
}

func (tp *ThemePicker) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	w := min(76, max(40, screen.W-8))
	descW := max(12, w-6)
	descH := 2
	for _, th := range tp.Themes {
		if d := tp.themeDescription(th); d != "" {
			if n := len(text.Wrap(d, descW, mode)); n > descH {
				descH = min(4, n)
			}
		}
	}
	// Layout: top-bezel · title · rule · list(n) · rule · description(descH) · footer-tray · bottom-bezel.
	chromeH := 6 + descH
	h := min(len(tp.Themes)+chromeH, max(9, screen.H-4))
	box := layout.Center(screen, w, h)
	PaintDialogFrame(ctx, box, tp.modalHit, t.Accent)

	// Title row: jewel anchor + bold title + right-aligned backdrop state.
	gTag := tp.Locale.T(i18n.KeyThemeOpaque)
	gCol := t.TextSecondary
	if tp.transparent {
		gTag = tp.Locale.T(i18n.KeyThemeGlass)
		gCol = t.Accent
	}
	gw := text.StringWidth(gTag, mode)
	b.DrawText(box.X+3, box.Y+1, 2, "◆ ", t.Accent, color.None, 0)
	b.DrawTextTrunc(box.X+5, box.Y+1, max(0, box.W-gw-9), tp.Locale.T(i18n.KeyThemeTitle), t.TextPrimary, color.None, buffer.AttrBold)
	b.DrawText(box.Right()-gw-3, box.Y+1, gw, gTag, gCol, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	// Mark the theme that was active when the picker opened, so it stays findable
	// while arrow keys live-preview other themes.
	curTag := tp.Locale.T(i18n.KeyThemeCurrent)
	for i := range tp.list.Items {
		if i == tp.origIdx {
			tp.list.Items[i].Tag = curTag
			tp.list.Items[i].TagColor = t.Accent
		} else {
			tp.list.Items[i].Tag = ""
			tp.list.Items[i].TagColor = color.None
		}
	}
	tp.list.Locale = tp.Locale
	listH := max(1, box.H-chromeH)
	listR := buffer.Rect{X: box.X + 1, Y: box.Y + 3, W: max(0, box.W-2), H: listH}
	tp.list.Paint(ctx, listR)

	// Full localized description of the highlighted theme in a fixed-height pane (zero jump, zero truncation).
	ruleY := listR.Bottom()
	b.DrawHLine(box.X+2, ruleY, max(0, box.W-4), '─', t.Hairline, color.None)
	if it, ok := tp.list.Current(); ok {
		if th, ok := it.Data.(theme.Theme); ok {
			if desc := tp.themeDescription(th); desc != "" {
				lines := text.Wrap(desc, max(12, box.W-6), mode)
				availDesc := max(0, box.Bottom()-2-(ruleY+1))
				for i := 0; i < len(lines) && i < availDesc; i++ {
					line := lines[i].Text
					if i == availDesc-1 && len(lines) > availDesc {
						line = text.Truncate(line, max(12, box.W-6), "…", mode)
					}
					b.DrawTextTrunc(box.X+3, ruleY+1+i, max(0, box.W-6), line, t.TextSecondary, color.None, 0)
				}
			}
		}
	}
	PaintDialogFooterText(ctx, box, tp.Locale.T(i18n.KeyThemeHints))
}

// HelpModal shows an adaptive 1- or 2-column floating shortcut reference with
// dynamic width sizing, vertical scrolling on compact screens, and live mouse toggle.
type HelpModal struct {
	Title    string
	Left     []Hint
	Right    []Hint
	Locale   i18n.Bundle
	scroll   int
	maxScr   int
	modalHit uint32
}

func NewHelpModal(alloc *scene.HitAlloc, title string, left, right []Hint) *HelpModal {
	return &HelpModal{Title: title, Left: left, Right: right, modalHit: alloc.One()}
}

func (hm *HelpModal) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	switch ev.Code {
	case input.KeyEscape, input.KeyEnter:
		ctx.PopOverlay(false)
		return true
	case input.KeyUp:
		if hm.scroll > 0 {
			hm.scroll--
		}
		return true
	case input.KeyDown:
		if hm.scroll < hm.maxScr {
			hm.scroll++
		}
		return true
	case input.KeyPageUp:
		hm.scroll = max(0, hm.scroll-6)
		return true
	case input.KeyPageDown:
		hm.scroll = min(hm.maxScr, hm.scroll+6)
		return true
	case input.KeyHome:
		hm.scroll = 0
		return true
	case input.KeyEnd:
		hm.scroll = hm.maxScr
		return true
	}
	if ev.Code == input.KeyText && ev.Text == "?" {
		ctx.PopOverlay(false)
		return true
	}
	if ev.Code == input.KeyText && ev.Text == "m" && ev.Mod == 0 {
		ctx.SetMouse(!ctx.MouseOn)
		if ctx.MouseOn {
			ctx.ShowToast(hm.Locale.T(i18n.KeyMouseOnToast), scene.ToastInfo)
		} else {
			ctx.ShowToast(hm.Locale.T(i18n.KeyMouseOffToast), scene.ToastOK)
		}
		return true
	}
	return true
}

func (hm *HelpModal) HandleMouse(ctx *scene.Context, ev input.MouseEvent, _ uint32) bool {
	switch ev.Kind {
	case input.MouseWheelUp:
		if hm.scroll > 0 {
			hm.scroll--
			return true
		}
	case input.MouseWheelDown:
		if hm.scroll < hm.maxScr {
			hm.scroll++
			return true
		}
	case input.MousePress:
		if ev.Button == input.ButtonLeft {
			ctx.PopOverlay(false)
			return true
		}
	}
	return false
}

func (hm *HelpModal) OnClose(_ *scene.Context, _ bool) {}

func (hm *HelpModal) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	colNeed := func(items []Hint) (keyW, totalW int) {
		keyW = 8
		maxDesc := 0
		for _, p := range items {
			if pw := text.StringWidth(p.Key, mode) + 2; pw > keyW {
				keyW = pw
			}
			if dw := text.StringWidth(p.Desc, mode); dw > maxDesc {
				maxDesc = dw
			}
		}
		return keyW, keyW + maxDesc
	}
	lKeyNeed, lColNeed := colNeed(hm.Left)
	rKeyNeed, rColNeed := colNeed(hm.Right)
	w := min(102, max(40, screen.W-6))
	// Use two columns strictly when both columns fit 100% without clipping any description.
	twoCol := len(hm.Left) > 0 && len(hm.Right) > 0 && (w-8) >= lColNeed+rColNeed+2

	type singleRow struct {
		key  string
		desc string
	}
	var singleRows []singleRow
	singleKeyW := 10
	if !twoCol {
		all := append(append([]Hint(nil), hm.Left...), hm.Right...)
		singleKeyW, _ = colNeed(all)
		singleKeyW = min(singleKeyW, max(10, (w-6)*44/100))
		descW := max(12, (w-6)-singleKeyW)
		for _, p := range all {
			wrapped := text.Wrap(p.Desc, descW, mode)
			if len(wrapped) == 0 {
				singleRows = append(singleRows, singleRow{key: p.Key})
				continue
			}
			for i, wl := range wrapped {
				k := ""
				if i == 0 {
					k = p.Key
				}
				singleRows = append(singleRows, singleRow{key: k, desc: wl.Text})
			}
		}
	}

	mStatus := hm.Locale.T(i18n.KeyMouseOnStatus)
	mCol := t.TextMuted
	if !ctx.MouseOn {
		mStatus = hm.Locale.T(i18n.KeyMouseOffStatus)
		mCol = t.Success
	}
	footerLines := text.Wrap(mStatus, max(12, w-6), mode)
	footerH := max(1, min(2, len(footerLines)))
	chromeH := 6 + footerH

	rows := max(len(hm.Left), len(hm.Right))
	if !twoCol {
		rows = len(singleRows)
	}
	h := min(rows+chromeH, max(9, screen.H-4))
	box := layout.Center(screen, w, h)
	PaintDialogFrame(ctx, box, hm.modalHit, t.Accent)

	title := hm.Title
	if title == "" {
		title = hm.Locale.T(i18n.KeyHelpTitle)
	}
	escLabel := hm.Locale.T(i18n.KeyEscClose)
	escW := text.StringWidth(escLabel, mode)
	b.DrawText(box.X+3, box.Y+1, 2, "◆ ", t.Accent, color.None, 0)
	b.DrawTextTrunc(box.X+5, box.Y+1, max(0, box.W-escW-9), title, t.TextPrimary, color.None, buffer.AttrBold)
	b.DrawText(box.Right()-escW-3, box.Y+1, escW, escLabel, t.TextMuted, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	drawPair := func(x, y, maxW, keyW int, p Hint) {
		b.DrawTextTrunc(x, y, keyW, p.Key, t.AccentSoft, color.None, 0)
		b.DrawTextTrunc(x+keyW, y, max(0, maxW-keyW), p.Desc, t.TextSecondary, color.None, 0)
	}

	bodyH := max(1, box.H-chromeH)
	hm.maxScr = max(0, rows-bodyH)
	if hm.scroll > hm.maxScr {
		hm.scroll = hm.maxScr
	}
	if twoCol {
		avail := box.W - 8
		leftW := avail * lColNeed / max(1, lColNeed+rColNeed)
		leftW = max(min(lColNeed, avail/2), min(leftW, avail-16))
		rightW := avail - leftW
		lKeyW := min(lKeyNeed, max(10, leftW*48/100))
		rKeyW := min(rKeyNeed, max(10, rightW*48/100))
		for i := 0; i < bodyH && hm.scroll+i < rows; i++ {
			idx := hm.scroll + i
			y := box.Y + 3 + i
			if idx < len(hm.Left) {
				drawPair(box.X+3, y, leftW, lKeyW, hm.Left[idx])
			}
			if idx < len(hm.Right) {
				drawPair(box.X+5+leftW, y, rightW, rKeyW, hm.Right[idx])
			}
		}
	} else {
		for i := 0; i < bodyH && hm.scroll+i < len(singleRows); i++ {
			sr := singleRows[hm.scroll+i]
			y := box.Y + 3 + i
			if sr.key != "" {
				b.DrawTextTrunc(box.X+3, y, singleKeyW, sr.key, t.AccentSoft, color.None, 0)
			}
			b.DrawTextTrunc(box.X+3+singleKeyW, y, max(0, box.W-6-singleKeyW), sr.desc, t.TextSecondary, color.None, 0)
		}
	}
	if hm.scroll > 0 {
		b.DrawText(box.Right()-3, box.Y+3, 1, "↑", t.TextMuted, color.None, 0)
	}
	if hm.scroll < hm.maxScr {
		b.DrawText(box.Right()-3, box.Y+2+bodyH, 1, "↓", t.TextMuted, color.None, 0)
	}

	// Dedicated recessed footer tray for mouse-capture toggle status (wraps cleanly on narrow screens).
	fy := box.Bottom() - 1 - footerH
	b.FillRect(buffer.Rect{X: box.X + 1, Y: fy, W: max(0, box.W-2), H: footerH}, dialogFooterBG(t))
	for i := 0; i < footerH && i < len(footerLines); i++ {
		line := footerLines[i].Text
		if i == footerH-1 && len(footerLines) > footerH {
			line = text.Truncate(line, max(12, box.W-6), "…", mode)
		}
		b.DrawTextTrunc(box.X+3, fy+i, max(0, box.W-6), line, mCol, color.None, 0)
	}
}

// FieldKind identifies the interaction style of a Form/SettingsList row.
type FieldKind uint8

const (
	FieldText FieldKind = iota
	FieldSecret
	FieldBool
	FieldEnum
)

// FormField defines a single editable text, secret, toggle, or enum-cycle setting.
type FormField struct {
	Name        string
	Label       string
	Kind        FieldKind
	Options     []string // for FieldEnum
	Value       string
	Placeholder string
	buf         *edit.Buffer
}

// Form combines classic forms and Pi-style SettingsList rows (text, secret, bool toggle, enum cycle).
type Form struct {
	Title    string
	Subtitle string
	Fields   []*FormField
	Selected int
	Error    string
	Working  bool
	Locale   i18n.Bundle
	OnSave   func(ctx *scene.Context, values map[string]string)
	OnCancel func(ctx *scene.Context)

	lastCursor render.CursorSpec
}

// NewForm initializes edit buffers for all text/secret fields.
func NewForm(title string, fields []*FormField) *Form {
	for _, f := range fields {
		if f.Kind == FieldText || f.Kind == FieldSecret {
			f.buf = edit.NewBuffer()
			f.buf.SetText(f.Value)
		}
	}
	return &Form{Title: title, Fields: fields}
}

// Values extracts the current string map keyed by Field.Name.
func (fm *Form) Values() map[string]string {
	out := make(map[string]string, len(fm.Fields))
	for _, f := range fm.Fields {
		if f.buf != nil {
			out[f.Name] = f.buf.Text()
		} else {
			out[f.Name] = f.Value
		}
	}
	return out
}

func (fm *Form) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if fm.Working || len(fm.Fields) == 0 {
		return false
	}
	if ev.Code == input.KeyEscape {
		if fm.OnCancel != nil {
			fm.OnCancel(ctx)
		}
		return true
	}
	if ev.String() == "ctrl+s" {
		if fm.OnSave != nil {
			fm.OnSave(ctx, fm.Values())
		}
		return true
	}
	f := fm.Fields[fm.Selected]
	switch ev.Code {
	case input.KeyUp:
		fm.Selected = (fm.Selected - 1 + len(fm.Fields)) % len(fm.Fields)
		return true
	case input.KeyDown:
		fm.Selected = (fm.Selected + 1) % len(fm.Fields)
		return true
	case input.KeyTab:
		if ev.Mod&input.ModShift != 0 {
			fm.Selected = (fm.Selected - 1 + len(fm.Fields)) % len(fm.Fields)
		} else {
			fm.Selected = (fm.Selected + 1) % len(fm.Fields)
		}
		return true
	case input.KeyEnter:
		if f.Kind == FieldBool {
			if f.Value == "true" {
				f.Value = "false"
			} else {
				f.Value = "true"
			}
			return true
		}
		if f.Kind == FieldEnum && len(f.Options) > 0 {
			fm.cycleEnum(f, 1)
			return true
		}
		if fm.Selected == len(fm.Fields)-1 {
			if fm.OnSave != nil {
				fm.OnSave(ctx, fm.Values())
			}
		} else {
			fm.Selected++
		}
		return true
	}

	if f.Kind == FieldBool {
		if ev.Code == input.KeyText && ev.Text == " " {
			if f.Value == "true" {
				f.Value = "false"
			} else {
				f.Value = "true"
			}
			return true
		}
		return false
	}
	if f.Kind == FieldEnum && len(f.Options) > 0 {
		if ev.Code == input.KeyLeft {
			fm.cycleEnum(f, -1)
			return true
		}
		if ev.Code == input.KeyRight || (ev.Code == input.KeyText && ev.Text == " ") {
			fm.cycleEnum(f, 1)
			return true
		}
		return false
	}
	if f.buf == nil {
		return false
	}
	switch ev.Code {
	case input.KeyLeft:
		f.buf.MoveLeft(false)
		return true
	case input.KeyRight:
		f.buf.MoveRight(false)
		return true
	case input.KeyHome:
		f.buf.MoveLineStart(false)
		return true
	case input.KeyEnd:
		f.buf.MoveLineEnd(false)
		return true
	case input.KeyBackspace:
		return f.buf.Backspace(ctx.Now)
	case input.KeyDelete:
		return f.buf.Delete(ctx.Now)
	case input.KeyText:
		if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 {
			f.buf.Insert(ev.Text, ctx.Now)
			return true
		}
	}
	return false
}

// HandlePaste inserts single-line clipboard text into the focused text/secret field
// (essential for pasting API keys and base URLs under bracketed paste mode).
func (fm *Form) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	if fm.Working || len(fm.Fields) == 0 || fm.Selected < 0 || fm.Selected >= len(fm.Fields) {
		return false
	}
	f := fm.Fields[fm.Selected]
	if f.buf == nil || (f.Kind != FieldText && f.Kind != FieldSecret) {
		return false
	}
	clean := strings.TrimSpace(strings.NewReplacer("\r\n", "", "\n", "", "\r", "").Replace(ev.Text))
	if clean == "" {
		return true
	}
	f.buf.Insert(clean, ctx.Now)
	return true
}

func (fm *Form) cycleEnum(f *FormField, delta int) {
	idx := 0
	for i, opt := range f.Options {
		if opt == f.Value {
			idx = i
			break
		}
	}
	f.Value = f.Options[(idx+delta+len(f.Options))%len(f.Options)]
}

func (fm *Form) Paint(ctx *scene.Context, r buffer.Rect) {
	fm.lastCursor = render.CursorSpec{}
	if r.Empty() {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	labelW := 10
	for _, f := range fm.Fields {
		labelW = max(labelW, text.StringWidth(f.Label, mode)+2)
	}
	labelW = min(labelW, max(10, r.W*45/100))
	valW := max(6, r.W-labelW-3)

	y := r.Y
	if fm.Subtitle != "" && y < r.Bottom() {
		subLines := text.Wrap(fm.Subtitle, max(12, r.W-2), mode)
		for i := 0; i < len(subLines) && i < 2 && y < r.Bottom(); i++ {
			b.DrawTextTrunc(r.X+2, y, max(0, r.W-2), subLines[i].Text, t.TextMuted, color.None, 0)
			y++
		}
		if y < r.Bottom() {
			y++
		}
	}
	for i, f := range fm.Fields {
		if y >= r.Bottom() {
			break
		}
		active := i == fm.Selected
		rowR := buffer.Rect{X: r.X, Y: y, W: r.W, H: 1}
		if active {
			b.FillRect(rowR, t.Plane)
		}
		rail, rCol := '│', t.Rail
		lCol := t.TextSecondary
		var lAttr buffer.Attr
		if active {
			rail, rCol = '┃', t.Accent
			lCol = t.AccentSoft
			lAttr = buffer.AttrBold
		}
		b.SetRune(r.X, y, rail, rCol, color.None, 0)
		b.DrawTextTrunc(r.X+2, y, labelW-1, f.Label, lCol, color.None, lAttr)

		vx := r.X + 2 + labelW
		switch f.Kind {
		case FieldBool:
			if f.Value == "true" {
				b.DrawText(vx, y, valW, fm.Locale.T(i18n.KeyOn), t.Success, color.None, 0)
			} else {
				b.DrawText(vx, y, valW, fm.Locale.T(i18n.KeyOff), t.TextMuted, color.None, 0)
			}
		case FieldEnum:
			b.DrawTextTrunc(vx, y, valW, "◂ "+f.Value+" ▸", lCol, color.None, 0)
		case FieldSecret:
			raw := f.buf.Text()
			masked := strings.Repeat("•", len(text.Graphemes(raw)))
			if masked == "" {
				ph := "—"
				if active && f.Placeholder != "" {
					ph = f.Placeholder
				}
				b.DrawTextTrunc(vx, y, valW, ph, t.TextMuted, color.None, 0)
				if active {
					fm.lastCursor = render.CursorSpec{X: vx, Y: y, Visible: true, Style: render.CursorBar}
				}
			} else {
				curCol := len(text.Graphemes(f.buf.Slice(0, f.buf.Cursor())))
				win := text.VisibleWindow(masked, curCol, valW, mode)
				b.DrawText(vx, y, valW, win.Text, t.TextPrimary, color.None, 0)
				if active {
					fm.lastCursor = render.CursorSpec{X: vx + win.CursorX, Y: y, Visible: true, Style: render.CursorBar}
				}
			}
		default:
			raw := f.buf.Text()
			if raw == "" {
				ph := ""
				if !active {
					ph = "—"
				} else if f.Placeholder != "" {
					ph = f.Placeholder
				}
				if ph != "" {
					b.DrawTextTrunc(vx, y, valW, ph, t.TextMuted, color.None, 0)
				}
				if active {
					fm.lastCursor = render.CursorSpec{X: vx, Y: y, Visible: true, Style: render.CursorBar}
				}
			} else {
				curCol := text.StringWidth(f.buf.Slice(0, f.buf.Cursor()), mode)
				win := text.VisibleWindow(raw, curCol, valW, mode)
				b.DrawText(vx, y, valW, win.Text, t.TextPrimary, color.None, 0)
				if active {
					fm.lastCursor = render.CursorSpec{X: vx + win.CursorX, Y: y, Visible: true, Style: render.CursorBar}
				}
			}
		}
		y++
	}
	if fm.Error != "" && y+1 < r.Bottom() {
		errLines := text.Wrap("✕ "+fm.Error, max(12, r.W-2), mode)
		for i := 0; i < len(errLines) && i < 3 && y+1+i < r.Bottom(); i++ {
			b.DrawTextTrunc(r.X+2, y+1+i, max(0, r.W-2), errLines[i].Text, t.Danger, color.None, 0)
		}
	}
}

func (fm *Form) Cursor(_ *scene.Context) render.CursorSpec { return fm.lastCursor }
