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

// PaintDialogFrame renders Cobo's signature floating surface: translucent drop shadow,
// elevated Float plane, left accent agency bar (┃), and closed hairline top/right/bottom rules
// so modal edges stay razor-sharp even on light themes and transparent glass terminals.
func PaintDialogFrame(ctx *scene.Context, box buffer.Rect, modalHitID uint32, accent color.RGBA) {
	t := ctx.Theme
	b := ctx.Buf
	if accent.IsNone() {
		accent = t.Accent
	}
	// On dark opaque themes, a subtle extra scrim halo keeps busy backdrop glyphs
	// from crowding the frame; on light themes, skip double-scrimming to avoid a
	// muddy dark ring around crisp paper dialogs (DESIGN.md §1.4).
	if !t.Light && !t.Transparent {
		b.Scrim(buffer.Rect{X: box.X - 2, Y: box.Y - 1, W: box.W + 4, H: box.H + 2}, t.Scrim)
	}
	shadowCol := t.Shadow
	if t.Light && !shadowCol.IsNone() {
		shadowCol = shadowCol.ScaleAlpha(0.35)
	}
	b.DrawDropShadow(box, shadowCol)
	b.FillRect(box, t.Float)
	b.DrawBorder(box, buffer.BorderLeftRail, accent, color.None)
	// Closing rules use Rail rather than Hairline: Hairline is tuned for in-surface
	// separators and nearly vanishes against Float on dark themes.
	edge := t.Rail
	if box.W > 2 {
		b.DrawHLine(box.X+1, box.Y, box.W-2, '─', edge, color.None)
		b.SetRune(box.Right()-1, box.Y, '┐', edge, color.None, 0)
		if box.H > 1 {
			b.DrawHLine(box.X+1, box.Bottom()-1, box.W-2, '─', edge, color.None)
			b.SetRune(box.Right()-1, box.Bottom()-1, '┘', edge, color.None, 0)
		}
		if box.H > 2 {
			b.DrawVLine(box.Right()-1, box.Y+1, box.H-2, '│', edge, color.None)
		}
	} else if box.W == 2 {
		b.SetRune(box.X+1, box.Y, '─', edge, color.None, 0)
	}
	if modalHitID != 0 {
		b.RegisterHit(box, modalHitID)
	}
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
	w := min(84, max(40, screen.W-6))
	visItems := max(1, min(len(cp.list.Items), 10))
	h := min(visItems+4, max(6, screen.H-4))
	box := layout.Center(screen, w, h)
	PaintDialogFrame(ctx, box, cp.modalHit, t.Accent)

	rightTag := "Esc"
	if len(cp.list.Items) > 0 {
		sel := max(0, min(len(cp.list.Items)-1, cp.list.Selected))
		rightTag = fmt.Sprintf("%d/%d · Esc", sel+1, len(cp.list.Items))
	}
	rtW := text.StringWidth(rightTag, mode)
	qMax := max(4, box.W-rtW-10)

	q := cp.query.Text()
	b.DrawText(box.X+3, box.Y+1, 2, "› ", t.Accent, color.None, buffer.AttrBold)
	if q == "" {
		ph := cp.Placeholder
		if ph == "" {
			ph = cp.Locale.T(i18n.KeyPaletteSearch)
		}
		b.DrawTextTrunc(box.X+5, box.Y+1, qMax, ph, t.TextMuted, color.None, 0)
	} else {
		b.DrawTextTrunc(box.X+5, box.Y+1, qMax, q, t.TextPrimary, color.None, 0)
	}
	b.DrawText(box.Right()-rtW-3, box.Y+1, rtW, rightTag, t.TextMuted, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	cp.list.Locale = cp.Locale
	cp.list.EmptyText = cp.Locale.T(i18n.KeyPaletteEmpty)
	cp.list.LabelWidth = min(28, max(16, (box.W-18)*40/100))
	listR := buffer.Rect{X: box.X + 1, Y: box.Y + 3, W: max(0, box.W-2), H: max(1, box.H-4)}
	cp.list.Paint(ctx, listR)
	b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), cp.Locale.T(i18n.KeyPaletteHints), t.TextMuted, t.Float, 0)

	beforeW := text.StringWidth(cp.query.Slice(0, cp.query.Cursor()), mode)
	cp.lastCursor = render.CursorSpec{
		X:       box.X + 5 + min(qMax, beforeW),
		Y:       box.Y + 1,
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
		// The chip is painted on the theme's own canvas so bg / text / accent read as
		// a miniature of the theme — and dark swatches never melt into a dark dialog.
		items[i] = ListItem{
			ID:       th.ID,
			Label:    th.Name,
			Swatches: []color.RGBA{th.TextPrimary, th.TextSecondary, th.Accent},
			ChipBG:   th.Canvas,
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

func (tp *ThemePicker) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	w := min(66, max(40, screen.W-8))
	// Layout: border · title · rule · list(n) · rule · description(1-2 rows) · border+hints.
	h := min(len(tp.Themes)+7, max(8, screen.H-4))
	box := layout.Center(screen, w, h)
	PaintDialogFrame(ctx, box, tp.modalHit, t.Accent)

	// Title row: the backdrop mode is shown as a state ("Backdrop · Solid"), and the
	// hint row below names the action ("g backdrop"), so the two never disagree.
	gTag := tp.Locale.T(i18n.KeyThemeOpaque)
	gCol := t.TextSecondary
	if tp.transparent {
		gTag = tp.Locale.T(i18n.KeyThemeGlass)
		gCol = t.Accent
	}
	gw := text.StringWidth(gTag, mode)
	b.DrawTextTrunc(box.X+3, box.Y+1, max(0, box.W-gw-7), tp.Locale.T(i18n.KeyThemeTitle), t.TextPrimary, color.None, buffer.AttrBold)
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
	listH := max(1, box.H-7)
	listR := buffer.Rect{X: box.X + 1, Y: box.Y + 3, W: max(0, box.W-2), H: listH}
	tp.list.Paint(ctx, listR)

	// Full localized description of the highlighted theme instead of per-row truncation.
	ruleY := listR.Bottom()
	b.DrawHLine(box.X+2, ruleY, max(0, box.W-4), '─', t.Hairline, color.None)
	if it, ok := tp.list.Current(); ok {
		if th, ok := it.Data.(theme.Theme); ok {
			desc := th.Description
			if th.ID != "" {
				key := i18n.Key("theme.desc." + th.ID)
				if locDesc := tp.Locale.T(key); locDesc != string(key) {
					desc = locDesc
				}
			}
			if desc != "" {
				descW := max(0, box.W-6)
				lines := text.Wrap(desc, descW, mode)
				for i := 0; i < len(lines) && i < 2; i++ {
					line := lines[i].Text
					if i == 1 && len(lines) > 2 {
						line = text.Truncate(line, descW, "…", mode)
					}
					b.DrawTextTrunc(box.X+3, ruleY+1+i, descW, line, t.TextSecondary, color.None, 0)
				}
			}
		}
	}
	b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), tp.Locale.T(i18n.KeyThemeHints), t.TextMuted, t.Float, 0)
}

// HelpModal shows a clean 2-column floating shortcut reference with live mouse toggle.
type HelpModal struct {
	Title    string
	Left     []Hint
	Right    []Hint
	Locale   i18n.Bundle
	modalHit uint32
}

func NewHelpModal(alloc *scene.HitAlloc, title string, left, right []Hint) *HelpModal {
	return &HelpModal{Title: title, Left: left, Right: right, modalHit: alloc.One()}
}

func (hm *HelpModal) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if ev.Code == input.KeyEscape || ev.Code == input.KeyEnter || (ev.Code == input.KeyText && ev.Text == "?") {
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
	if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft {
		ctx.PopOverlay(false)
		return true
	}
	return false
}

func (hm *HelpModal) OnClose(_ *scene.Context, _ bool) {}

func (hm *HelpModal) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	twoCol := screen.W >= 82
	rows := max(len(hm.Left), len(hm.Right))
	if !twoCol {
		rows = len(hm.Left) + len(hm.Right)
	}
	w := min(96, max(40, screen.W-6))
	h := min(rows+6, max(8, screen.H-4))
	box := layout.Center(screen, w, h)
	PaintDialogFrame(ctx, box, hm.modalHit, t.Accent)

	title := hm.Title
	if title == "" {
		title = hm.Locale.T(i18n.KeyHelpTitle)
	}
	escLabel := hm.Locale.T(i18n.KeyEscClose)
	escW := text.StringWidth(escLabel, mode)
	b.DrawTextTrunc(box.X+3, box.Y+1, max(0, box.W-escW-7), title, t.TextPrimary, color.None, buffer.AttrBold)
	b.DrawText(box.Right()-escW-3, box.Y+1, escW, escLabel, t.TextMuted, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	// Measure per-column key widths dynamically so shortcut names never truncate (DESIGN.md §1.6).
	colKeyW := func(items []Hint, colW int) int {
		kw := 8
		for _, p := range items {
			if pw := text.StringWidth(p.Key, mode) + 2; pw > kw {
				kw = pw
			}
		}
		return min(kw, max(10, colW*46/100))
	}
	drawPair := func(x, y, maxW, keyW int, p Hint) {
		b.DrawTextTrunc(x, y, keyW, p.Key, t.AccentSoft, color.None, 0)
		b.DrawTextTrunc(x+keyW, y, max(0, maxW-keyW), p.Desc, t.TextSecondary, color.None, 0)
	}

	bodyH := max(1, box.H-5)
	if twoCol {
		avail := box.W - 8
		leftW := avail * 44 / 100
		rightW := avail - leftW
		lKeyW := colKeyW(hm.Left, leftW)
		rKeyW := colKeyW(hm.Right, rightW)
		for i := 0; i < rows && i < bodyH; i++ {
			y := box.Y + 3 + i
			if i < len(hm.Left) {
				drawPair(box.X+3, y, leftW, lKeyW, hm.Left[i])
			}
			if i < len(hm.Right) {
				drawPair(box.X+5+leftW, y, rightW, rKeyW, hm.Right[i])
			}
		}
	} else {
		all := append(append([]Hint(nil), hm.Left...), hm.Right...)
		kw := colKeyW(all, box.W-6)
		for i := 0; i < len(all) && i < bodyH; i++ {
			drawPair(box.X+3, box.Y+3+i, box.W-6, kw, all[i])
		}
	}

	mStatus := hm.Locale.T(i18n.KeyMouseOnStatus)
	mCol := t.TextMuted
	if !ctx.MouseOn {
		mStatus = hm.Locale.T(i18n.KeyMouseOffStatus)
		mCol = t.Success
	}
	b.DrawTextTrunc(box.X+3, box.Bottom()-2, max(0, box.W-6), mStatus, mCol, color.None, 0)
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
		b.DrawTextTrunc(r.X+2, y, max(0, r.W-2), fm.Subtitle, t.TextMuted, color.None, 0)
		y += 2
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
			} else {
				b.DrawTextTrunc(vx, y, valW, masked, t.TextPrimary, color.None, 0)
			}
			if active {
				fm.lastCursor = render.CursorSpec{X: vx + min(valW-1, f.buf.Cursor()), Y: y, Visible: true, Style: render.CursorBar}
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
			} else {
				b.DrawTextTrunc(vx, y, valW, raw, t.TextPrimary, color.None, 0)
			}
			if active {
				bw := text.StringWidth(f.buf.Slice(0, f.buf.Cursor()), mode)
				fm.lastCursor = render.CursorSpec{X: vx + min(valW-1, bw), Y: y, Visible: true, Style: render.CursorBar}
			}
		}
		y++
	}
	if fm.Error != "" && y+1 < r.Bottom() {
		b.DrawTextTrunc(r.X+2, y+1, max(0, r.W-2), "✕ "+fm.Error, t.Danger, color.None, 0)
	}
}

func (fm *Form) Cursor(_ *scene.Context) render.CursorSpec { return fm.lastCursor }
