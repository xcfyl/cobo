package widget

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

// DiffMode selects how a DiffCard or DiffView chooses between Unified and Split presentation.
type DiffMode uint8

const (
	// DiffModeAuto picks Split when every changed line fits cleanly side-by-side,
	// and Unified otherwise so normal 65–95 col lines read completely without truncation.
	DiffModeAuto DiffMode = iota
	// DiffModeUnified forces single-column unified presentation across full card width.
	DiffModeUnified
	// DiffModeSplit prefers side-by-side presentation whenever width >= 60 and not pure-create.
	DiffModeSplit
)

// NextDiffMode flips from the currently resolved presentation into the opposite explicit mode.
func NextDiffMode(currentlySplit bool) DiffMode {
	if currentlySplit {
		return DiffModeUnified
	}
	return DiffModeSplit
}

// DiffCache caches precomputed unified/split rows and display width bounds for a
// diffview.Diff so 60fps vertical scrolling and horizontal panning do zero re-lexing.
type DiffCache struct {
	Diff          diffview.Diff
	PureCreate    bool
	GutterW       int
	MaxLineW      int
	MaxChangedW   int
	UnifiedRows   []diffview.UnifiedRow
	SplitRows     []diffview.SplitRow
	widthMode     text.WidthMode
}

// NewDiffCache builds a reusable row & metric cache for d under width mode wm.
func NewDiffCache(d diffview.Diff, wm text.WidthMode) *DiffCache {
	urows, _ := d.UnifiedRows(0)
	return &DiffCache{
		Diff:        d,
		PureCreate:  d.IsPureCreate(),
		GutterW:     d.GutterWidth(),
		MaxLineW:    d.MaxLineWidth(wm),
		MaxChangedW: d.MaxChangedLineWidth(wm),
		UnifiedRows: urows,
		SplitRows:   d.SplitRows(),
		widthMode:   wm,
	}
}

// ResolveDiffSplit determines whether side-by-side split mode should be used for d
// inside innerW columns, and whether split toggling is meaningful (canSplit).
func ResolveDiffSplit(d diffview.Diff, cache *DiffCache, mode DiffMode, innerW int, wm text.WidthMode) (useSplit, canSplit bool) {
	pureCreate := false
	gutterW := 1
	maxChangedW := 0
	if cache != nil && cache.widthMode == wm {
		pureCreate = cache.PureCreate
		gutterW = cache.GutterW
		maxChangedW = cache.MaxChangedW
	} else {
		pureCreate = d.IsPureCreate()
		gutterW = d.GutterWidth()
		maxChangedW = d.MaxChangedLineWidth(wm)
	}
	canSplit = innerW >= 60 && !pureCreate
	if !canSplit {
		return false, false
	}
	switch mode {
	case DiffModeSplit:
		return true, true
	case DiffModeUnified:
		return false, true
	default:
		// Scheme A: auto Split only when every changed line fits cleanly inside a half-pane.
		half := (innerW - 3) / 2
		splitCodeW := half - gutterW - 3
		return maxChangedW > 0 && splitCodeW >= 24 && maxChangedW <= splitCodeW, true
	}
}

// DiffCodeViewportWidth returns the visible code column width for one diff pane.
func DiffCodeViewportWidth(gutterW int, useSplit bool, innerW int) int {
	if useSplit {
		half := (innerW - 3) / 2
		return max(1, half-gutterW-3)
	}
	return max(1, innerW-gutterW-3)
}

// ClampDiffScrollX clamps scrollX into [0, maxScroll] for the given pane width and returns both.
func ClampDiffScrollX(d diffview.Diff, cache *DiffCache, useSplit bool, innerW, scrollX int, wm text.WidthMode) (clamped, maxScroll int) {
	gutterW := 1
	maxLineW := 0
	if cache != nil && cache.widthMode == wm {
		gutterW = cache.GutterW
		maxLineW = cache.MaxLineW
	} else {
		gutterW = d.GutterWidth()
		maxLineW = d.MaxLineWidth(wm)
	}
	codeW := DiffCodeViewportWidth(gutterW, useSplit, innerW)
	maxScroll = max(0, maxLineW-codeW)
	clamped = max(0, min(scrollX, maxScroll))
	return clamped, maxScroll
}

// DiffCardProps configures rendering of Cobo's foundational two-tone architectural Diff Card.
type DiffCardProps struct {
	Diff          diffview.Diff
	Cache         *DiffCache // optional precomputed rows/metrics for O(visible) 60fps panning
	Mode          DiffMode
	ScrollX       int
	MaxLines      int      // maximum diff rows displayed (0 = unlimited)
	SpineOff      int      // spine icon offset from card left edge (default 2)
	TextOff       int      // reading axis offset from card left edge (default 4)
	VerbColWidth  int      // optional fixed Swiss verb column width (0 = natural compact)
	Duration       string   // optional formatted duration telemetry (e.g. "19ms")
	HasThinking    bool     // shows clickable localized "thinking" telemetry tag in header
	ThinkingActive bool     // highlights the "thinking" pill when its causal eyebrow is open
	ThinkingLines  []string // optional expanded thinking lines rendered ABOVE the header (Cause -> Effect)
	ThinkingOmit   int      // omitted thinking lines count
	ShowModePill   bool     // renders clickable split/unified switch chip on header
}

// DiffCardLayout reports exact hit regions and resolved metrics from PaintDiffCard.
type DiffCardLayout struct {
	HeaderRect         buffer.Rect
	BodyRect           buffer.Rect
	ModeToggleRect     buffer.Rect // non-empty when clickable split/unified pill is shown
	ResetPanRect       buffer.Rect // non-empty when clickable "◂ +N" reset pill is shown
	ThinkingToggleRect buffer.Rect // non-empty when clickable "thinking" tag is shown
	ThinkingBodyRect   buffer.Rect // non-empty when causal Thinking eyebrow is open above header
	UseSplit           bool
	CanSplit           bool
	ScrollX            int
	MaxScrollX         int
	TotalRows          int
	ShownRows          int
	OmittedRows        int
}

func (p DiffCardProps) normalizedOffsets() (spineOff, textOff int) {
	spineOff = p.SpineOff
	textOff = p.TextOff
	if spineOff <= 0 {
		spineOff = 2
	}
	if textOff <= spineOff+1 {
		textOff = spineOff + 2
	}
	return spineOff, textOff
}

func diffCardSliceRows(p DiffCardProps, useSplit bool) (uni []diffview.UnifiedRow, split []diffview.SplitRow, total, omitted int) {
	if useSplit {
		var all []diffview.SplitRow
		if p.Cache != nil {
			all = p.Cache.SplitRows
		} else {
			all = p.Diff.SplitRows()
		}
		total = len(all)
		if p.MaxLines > 0 && len(all) > p.MaxLines {
			split = all[:p.MaxLines]
			omitted = len(all) - p.MaxLines
		} else {
			split = all
		}
		return nil, split, total, omitted
	}
	if p.Cache != nil {
		all := p.Cache.UnifiedRows
		total = len(all)
		if p.MaxLines > 0 && len(all) > p.MaxLines {
			first := 0
			for i, r := range all {
				if !r.Sep && r.Line.Kind != diffview.LineContext {
					first = max(0, i-1)
					break
				}
			}
			end := min(len(all), first+p.MaxLines)
			uni = all[first:end]
			omitted = len(all) - (end - first)
		} else {
			uni = all
		}
		return uni, nil, total, omitted
	}
	uni, omitted = p.Diff.UnifiedRows(p.MaxLines)
	total = len(uni) + omitted
	return uni, nil, total, omitted
}

// MeasureDiffCard computes the exact vertical row height of a DiffCard at cardW columns.
func MeasureDiffCard(p DiffCardProps, cardW int, wm text.WidthMode) int {
	innerW := max(10, cardW-3)
	useSplit, _ := ResolveDiffSplit(p.Diff, p.Cache, p.Mode, innerW, wm)
	uni, split, _, omitted := diffCardSliceRows(p, useSplit)
	shown := len(uni)
	if useSplit {
		shown = len(split)
	}
	clampedX, maxScroll := ClampDiffScrollX(p.Diff, p.Cache, useSplit, innerW, p.ScrollX, wm)

	reasonRows := 0
	if len(p.ThinkingLines) > 0 {
		reasonRows = 1 + len(p.ThinkingLines) // causal Thinking eyebrow bonded directly above Plane header
	}
	bodyRows := max(1, shown)
	if omitted > 0 || (maxScroll > 0 && clampedX > 0) {
		bodyRows++ // recessed Vernier / overflow footer
	}
	return reasonRows + 1 + bodyRows
}

// PaintDiffCard renders Cobo's reusable two-tone darkroom Diff Card into buf inside r
// and returns exact hit-test rects and resolved pan/mode state.
func PaintDiffCard(buf *buffer.Buffer, r buffer.Rect, p DiffCardProps, th theme.Theme, loc i18n.Bundle) DiffCardLayout {
	var lay DiffCardLayout
	if r.Empty() || r.W < 12 || r.H < 1 {
		return lay
	}
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	wm := buf.WidthMode()
	innerW := max(10, r.W-3)
	pureCreate := p.Diff.IsPureCreate()
	if p.Cache != nil {
		pureCreate = p.Cache.PureCreate
	}
	useSplit, canSplit := ResolveDiffSplit(p.Diff, p.Cache, p.Mode, innerW, wm)
	uni, split, total, omitted := diffCardSliceRows(p, useSplit)
	shown := len(uni)
	if useSplit {
		shown = len(split)
	}
	scrollX, maxScroll := ClampDiffScrollX(p.Diff, p.Cache, useSplit, innerW, p.ScrollX, wm)

	spineOff, textOff := p.normalizedOffsets()
	spineX := r.X + spineOff
	textX := r.X + textOff

	// Optional Causal Thinking Eyebrow directly ABOVE the Plane header (Cause -> Effect):
	// airy Canvas lines with a delicate │ rail descending seamlessly into the card's ┃ rail.
	headerY := r.Y
	if len(p.ThinkingLines) > 0 && r.H > 2 {
		eyebrowCap := min(len(p.ThinkingLines), max(0, r.H-2))
		if eyebrowCap > 0 {
			eyebrowH := 1 + eyebrowCap
			lay.ThinkingBodyRect = buffer.Rect{X: r.X, Y: r.Y, W: r.W, H: eyebrowH}
			eyeRail := th.Accent.WithAlpha(115)
			eyeW := max(8, r.Right()-1-textX)
			buf.SetRune(r.X, headerY, '│', eyeRail, color.None, 0)
			buf.DrawText(spineX, headerY, 2, "◇ ", th.AccentSoft, color.None, 0)
			buf.DrawTextTrunc(textX, headerY, eyeW, loc.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, 0)
			headerY++
			for li := 0; li < eyebrowCap && headerY < r.Bottom()-1; li++ {
				buf.SetRune(r.X, headerY, '│', eyeRail, color.None, 0)
				lineW := eyeW
				if li == eyebrowCap-1 && p.ThinkingOmit > 0 {
					tag := formatDiffMoreLines(loc, p.ThinkingOmit)
					tw := text.StringWidth(tag, wm)
					if tw+10 < eyeW {
						buf.DrawText(r.Right()-1-tw, headerY, tw, tag, th.TextMuted, color.None, 0)
						lineW = eyeW - tw - 2
					}
				}
				buf.DrawTextTrunc(textX, headerY, lineW, p.ThinkingLines[li], th.TextSecondary, color.None, 0)
				headerY++
			}
		}
	}

	lay.HeaderRect = buffer.Rect{X: r.X, Y: headerY, W: r.W, H: 1}
	lay.UseSplit = useSplit
	lay.CanSplit = canSplit
	lay.ScrollX = scrollX
	lay.MaxScrollX = maxScroll
	lay.TotalRows = total
	lay.ShownRows = shown
	lay.OmittedRows = omitted

	railCol := th.Accent
	if pureCreate {
		railCol = th.Success
	}
	if railCol.IsNone() {
		railCol = th.Accent
	}

	// Card header row: Two-tone Plane header with crisp left ┃ rail + Swiss right-aligned telemetry.
	DrawRailSurface(buf, lay.HeaderRect, th.Plane, railCol)
	buf.DrawText(spineX, headerY, 2, "▪ ", railCol, color.None, 0)

	// Right-aligned telemetry rendered from right edge (r.Right()-1) leftward.
	rx := r.Right() - 1
	minRightX := textX + 14

	drawRightToken := func(s string, fg, bg color.RGBA, attr buffer.Attr, gapAfter int) (buffer.Rect, bool) {
		sw := text.StringWidth(s, wm)
		if sw <= 0 || rx-sw < minRightX {
			return buffer.Rect{}, false
		}
		x := rx - sw
		buf.DrawText(x, headerY, sw, s, fg, bg, attr)
		rect := buffer.Rect{X: x, Y: headerY, W: sw, H: 1}
		rx = x - gapAfter
		return rect, true
	}

	// 1. Optional duration (rightmost).
	if p.Duration != "" {
		if _, ok := drawRightToken(p.Duration, th.TextMuted, color.None, 0, 0); ok {
			if rx-3 >= minRightX {
				rx -= 3
				buf.DrawText(rx, headerY, 3, " · ", th.Rail, color.None, 0)
			}
		}
	}

	// 2. +N -M change counts (space separated, bold semantic polarity).
	if p.Diff.Removed > 0 {
		drawRightToken(fmt.Sprintf("-%d", p.Diff.Removed), th.Danger, color.None, buffer.AttrBold, 1)
	}
	drawRightToken(fmt.Sprintf("+%d", p.Diff.Added), th.Success, color.None, buffer.AttrBold, 0)

	// 3. Clickable localized "thinking" toggle when rationale is attached.
	if p.HasThinking {
		tag := loc.T(i18n.KeyTagThinking)
		tagFG := th.TextMuted
		tagBG := color.None
		if p.ThinkingActive {
			tag = " " + tag + " "
			tagFG = th.AccentSoft
			tagBG = th.Float
			if tagBG.IsNone() {
				tagBG = th.Hover
			}
		}
		tw := text.StringWidth(tag, wm)
		if rx-tw-3 >= minRightX {
			rx -= 3
			buf.DrawText(rx, headerY, 3, " · ", th.Rail, color.None, 0)
			rx -= tw
			buf.DrawText(rx, headerY, tw, tag, tagFG, tagBG, 0)
			lay.ThinkingToggleRect = buffer.Rect{X: max(minRightX, rx-1), Y: headerY, W: tw + 2, H: 1}
		}
	}

	// 4. Clickable hardware-style mode switch pill (" split " / " unified ").
	if p.ShowModePill && canSplit {
		lbl := loc.T(i18n.KeyDiffUnified)
		if useSplit {
			lbl = loc.T(i18n.KeyDiffSplit)
		}
		chip := " " + lbl + " "
		cw := text.StringWidth(chip, wm)
		if rx-cw-2 >= minRightX {
			rx -= 2
			chipX := rx - cw
			chipFG := th.TextSecondary
			if p.Mode != DiffModeAuto {
				chipFG = th.AccentSoft
			}
			chipBG := th.Float
			if chipBG.IsNone() {
				chipBG = th.Hover
			}
			buf.DrawText(chipX, headerY, cw, chip, chipFG, chipBG, 0)
			lay.ModeToggleRect = buffer.Rect{X: chipX, Y: headerY, W: cw, H: 1}
			rx = chipX
		}
	}

	// 5. Clickable pan-reset pill (" ◂ +N ") when horizontally panned.
	if scrollX > 0 {
		pan := fmt.Sprintf(" ◂ +%d ", scrollX)
		pw := text.StringWidth(pan, wm)
		if rx-pw-1 >= minRightX {
			rx--
			px := rx - pw
			panBG := th.Float
			if panBG.IsNone() {
				panBG = th.Hover
			}
			buf.DrawText(px, headerY, pw, pan, th.AccentSoft, panBG, 0)
			lay.ResetPanRect = buffer.Rect{X: px, Y: headerY, W: pw, H: 1}
			rx = px
		}
	}

	// Left header verb + file path.
	availW := max(4, rx-textX-1)
	verb := loc.T(i18n.KeyVerbEdit)
	if pureCreate {
		verb = loc.T(i18n.KeyVerbCreate)
	}
	paintDiffVerbTarget(buf, textX, headerY, availW, verb, p.Diff.Path, railCol, th.TextPrimary, p.VerbColWidth, wm)

	// Body plate below header.
	bodyY := headerY + 1
	bodyH := r.Bottom() - bodyY
	if bodyH <= 0 {
		return lay
	}
	bodyBottom := bodyY + bodyH
	lay.BodyRect = buffer.Rect{X: r.X, Y: bodyY, W: r.W, H: bodyH}

	bodyBG := th.Recess
	if bodyBG.IsNone() {
		bodyBG = th.Plane
	}
	buf.FillRect(lay.BodyRect, bodyBG)
	for i := range bodyH {
		buf.SetRune(r.X, bodyY+i, '│', th.Hairline, color.None, 0)
	}

	innerX := r.X + 2
	y := bodyY

	// Reserve 1 bottom row for recessed footer if vertically truncated or actively panned.
	needFooter := omitted > 0 || (maxScroll > 0 && scrollX > 0)
	rowLimitY := bodyBottom
	if needFooter && rowLimitY > y+1 {
		rowLimitY--
	}

	if useSplit {
		for i := 0; i < shown && y < rowLimitY; i++ {
			diffview.PaintSplitRowAt(buf, innerX, y, innerW, split[i], th, scrollX)
			y++
		}
	} else {
		for i := 0; i < shown && y < rowLimitY; i++ {
			diffview.PaintUnifiedRowAt(buf, innerX, y, innerW, uni[i], th, scrollX)
			y++
		}
	}

	if needFooter && y < bodyBottom {
		if maxScroll > 0 && scrollX > 0 {
			paintVernierPanTrack(buf, innerX, y, min(18, max(8, innerW/4)), scrollX, maxScroll, th)
		}
		if omitted > 0 {
			tag := formatDiffMoreLines(loc, omitted)
			tw := text.StringWidth(tag, wm)
			if tw < innerW {
				buf.DrawText(r.Right()-1-tw, y, tw, tag, th.TextMuted, color.None, 0)
			} else {
				buf.DrawTextTrunc(innerX, y, innerW, tag, th.TextMuted, color.None, 0)
			}
		}
	}
	return lay
}

func paintDiffVerbTarget(buf *buffer.Buffer, x, y, availW int, verb, target string, verbFG, targetFG color.RGBA, colW int, wm text.WidthMode) {
	if availW <= 0 {
		return
	}
	vw := text.StringWidth(verb, wm)
	if colW > 0 && availW >= colW+6 {
		buf.DrawTextTrunc(x, y, colW, verb, verbFG, color.None, buffer.AttrBold)
		tx := x + max(colW, vw+1)
		if rem := x + availW - tx; rem > 0 && target != "" {
			buf.DrawTextTrunc(tx, y, rem, target, targetFG, color.None, buffer.AttrBold)
		}
		return
	}
	drawn := buf.DrawTextTrunc(x, y, availW, verb, verbFG, color.None, buffer.AttrBold)
	if target != "" && availW-drawn > 2 {
		buf.DrawTextTrunc(x+drawn+1, y, availW-drawn-1, target, targetFG, color.None, buffer.AttrBold)
	}
}

func paintVernierPanTrack(buf *buffer.Buffer, x, y, trackW, scrollX, maxScroll int, th theme.Theme) {
	if trackW < 4 || maxScroll <= 0 {
		return
	}
	thumbW := max(2, min(trackW-2, trackW/3))
	travel := max(1, trackW-thumbW)
	thumbOff := (scrollX * travel) / maxScroll
	if thumbOff > travel {
		thumbOff = travel
	}
	buf.DrawHLine(x, y, trackW, '─', th.Hairline, color.None)
	buf.DrawHLine(x+thumbOff, y, thumbW, '━', th.AccentSoft, color.None)
}

func formatDiffMoreLines(loc i18n.Bundle, n int) string {
	if n == 1 {
		return loc.T(i18n.KeyMoreLineShort)
	}
	return loc.T(i18n.KeyMoreLinesShort, "n", n)
}

// DiffCard is a standalone reusable declarative ui.Element rendering Cobo's two-tone
// architectural Diff Card with smart Auto Unified/Split selection, 1-click header mode
// toggle, expand/collapse, and smooth sticky-gutter horizontal panning (trackpad swipe,
// Shift+wheel, or ←/→ keys).
type DiffCard struct {
	cache    *DiffCache
	mode     DiffMode
	scrollX  int
	maxLines int
	expanded bool
	locale   i18n.Bundle
	lastLay  DiffCardLayout
	onToggle func(expanded bool)
	node     *ui.Node
}

// NewDiffCard constructs a focusable standalone DiffCard widget.
func NewDiffCard(d diffview.Diff) *DiffCard {
	dc := &DiffCard{
		mode:     DiffModeAuto,
		maxLines: 14,
		locale:   i18n.EnUS,
	}
	dc.node = ui.NewNode(dc).SetDebugName("DiffCard").Focusable(true)
	dc.SetDiff(d)
	return dc
}

// Node returns the underlying ui.Node.
func (dc *DiffCard) Node() *ui.Node { return dc.node }

// SetDiff replaces the displayed diff and resets horizontal pan offset.
func (dc *DiffCard) SetDiff(d diffview.Diff) {
	dc.cache = NewDiffCache(d, text.WidthUnicode2027)
	dc.scrollX = 0
	dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// SetLocale configures localized labels ("split"/"unified", "Edit"/"Create").
func (dc *DiffCard) SetLocale(loc i18n.Bundle) *DiffCard {
	if loc.ID != "" {
		dc.locale = loc
		dc.node.MarkDirty(ui.DirtyPaint)
	}
	return dc
}

// SetMode explicitly selects DiffModeAuto, DiffModeUnified, or DiffModeSplit.
func (dc *DiffCard) SetMode(m DiffMode) *DiffCard {
	if dc.mode == m {
		return dc
	}
	dc.mode = m
	dc.scrollX = 0
	dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	return dc
}

// Mode returns the current DiffMode.
func (dc *DiffCard) Mode() DiffMode { return dc.mode }

// SetMaxLines sets the collapsed vertical row limit (0 = unlimited).
func (dc *DiffCard) SetMaxLines(n int) *DiffCard {
	dc.maxLines = max(0, n)
	dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	return dc
}

// ScrollX returns the current horizontal pan column offset.
func (dc *DiffCard) ScrollX() int { return dc.scrollX }

// PanBy shifts horizontal scroll by delta columns, clamped cleanly to content bounds.
func (dc *DiffCard) PanBy(delta int) bool {
	if dc.cache == nil || dc.lastLay.MaxScrollX <= 0 {
		return false
	}
	next := max(0, min(dc.lastLay.MaxScrollX, dc.scrollX+delta))
	if next == dc.scrollX {
		return false
	}
	dc.scrollX = next
	dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	return true
}

func (dc *DiffCard) props(wm text.WidthMode) DiffCardProps {
	if dc.cache != nil && dc.cache.widthMode != wm {
		dc.cache = NewDiffCache(dc.cache.Diff, wm)
	}
	limit := dc.maxLines
	if dc.expanded {
		limit = 0
	}
	var d diffview.Diff
	if dc.cache != nil {
		d = dc.cache.Diff
	}
	return DiffCardProps{
		Diff:         d,
		Cache:        dc.cache,
		Mode:         dc.mode,
		ScrollX:      dc.scrollX,
		MaxLines:     limit,
		ShowModePill: true,
	}
}

func (dc *DiffCard) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	w := max(16, availW)
	h := MeasureDiffCard(dc.props(ctx.WidthMode), w, ctx.WidthMode)
	return w, h
}

func (dc *DiffCard) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	loc := dc.locale
	if ctx.Locale.ID != "" {
		loc = ctx.Locale
	}
	dc.lastLay = PaintDiffCard(ctx.Buf, r, dc.props(ctx.Buf.WidthMode()), ctx.Theme, loc)
	dc.scrollX = dc.lastLay.ScrollX
}

func (dc *DiffCard) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	switch e := ev.(type) {
	case ui.MouseEvent:
		switch e.Kind {
		case input.MouseWheelLeft:
			if dc.PanBy(-6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelRight:
			if dc.PanBy(6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelUp:
			if e.Mod&input.ModShift != 0 && dc.PanBy(-6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelDown:
			if e.Mod&input.ModShift != 0 && dc.PanBy(6) {
				ctx.StopPropagation()
			}
		case input.MousePress:
			if e.Button != input.ButtonLeft {
				return
			}
			if !dc.lastLay.ModeToggleRect.Empty() && dc.lastLay.ModeToggleRect.Contains(e.X, e.Y) {
				dc.SetMode(NextDiffMode(dc.lastLay.UseSplit))
				ctx.StopPropagation()
				return
			}
			if !dc.lastLay.ResetPanRect.Empty() && dc.lastLay.ResetPanRect.Contains(e.X, e.Y) {
				dc.scrollX = 0
				dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
				ctx.StopPropagation()
				return
			}
			dc.expanded = !dc.expanded
			if dc.onToggle != nil {
				dc.onToggle(dc.expanded)
			}
			dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			ctx.StopPropagation()
		}
	case ui.KeyEvent:
		if e.Code == input.KeyText && e.Mod == 0 {
			switch strings.ToLower(e.Text) {
			case "s":
				if dc.lastLay.CanSplit {
					dc.SetMode(NextDiffMode(dc.lastLay.UseSplit))
					ctx.StopPropagation()
				}
			case "h":
				if dc.PanBy(-4) {
					ctx.StopPropagation()
				}
			case "l":
				if dc.PanBy(4) {
					ctx.StopPropagation()
				}
			case "0":
				if dc.scrollX != 0 {
					dc.scrollX = 0
					dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
					ctx.StopPropagation()
				}
			}
			return
		}
		switch e.Code {
		case input.KeyLeft:
			if dc.PanBy(-4) {
				ctx.StopPropagation()
			}
		case input.KeyRight:
			if dc.PanBy(4) {
				ctx.StopPropagation()
			}
		case input.KeyEnter:
			dc.expanded = !dc.expanded
			dc.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			ctx.StopPropagation()
		}
	}
}
