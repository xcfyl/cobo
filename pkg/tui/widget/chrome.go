package widget

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/anim"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

var brailleSpinner = [10]string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// SpinnerFrame returns the current deterministic braille frame for timestamp now.
func SpinnerFrame(now time.Time) string {
	idx := (now.UnixMilli() / 85) % int64(len(brailleSpinner))
	if idx < 0 {
		idx += int64(len(brailleSpinner))
	}
	return brailleSpinner[idx]
}

const pulseStepMs = 200
const pulseSteps = 8

// PulseStep returns the discrete 8-step breathing phase index (advancing every 200ms).
// Tickable widgets should compare PulseStep(now) against their last painted step so
// steady ticks emit 0 redundant redraws between visual phase transitions.
func PulseStep(now time.Time) int64 {
	if now.IsZero() {
		return 0
	}
	step := (now.UnixMilli() / pulseStepMs) % pulseSteps
	if step < 0 {
		step += pulseSteps
	}
	return step
}

// PulseColor smoothly breathes between accent and dim over a calm 1.6s quantized
// 8-step cosine cycle (used for Chronicle Tape's single phosphor LED indicator
// instead of frantic spinners or high-frequency continuous RGB churn).
func PulseColor(now time.Time, accent, dim color.RGBA) color.RGBA {
	step := PulseStep(now)
	phase := float64(step) / float64(pulseSteps) * 2.0 * math.Pi
	t := float32(0.5 + 0.5*math.Cos(phase)) // 1.0 -> 0.0 -> 1.0
	return dim.Lerp(accent, 0.30+0.70*t)
}

// DrawFineMeter draws a sleek single-height horizontal hairline meter (`━` over `─`),
// avoiding chunky stippled block bars.
func DrawFineMeter(b *buffer.Buffer, x, y, w int, ratio float32, fg, trackFG color.RGBA) int {
	if w <= 0 {
		return 0
	}
	if ratio < 0 {
		ratio = 0
	} else if ratio > 1 {
		ratio = 1
	}
	filled := int(ratio*float32(w) + 0.5)
	if ratio > 0 && filled == 0 {
		filled = 1
	}
	for i := range w {
		if i < filled {
			b.SetRune(x+i, y, '━', fg, color.None, 0)
		} else {
			b.SetRune(x+i, y, '─', trackFG, color.None, 0)
		}
	}
	return w
}

// DrawRailSurface paints a frameless elevated luminance plane with a 1-cell left
// semantic light rail (`┃`), avoiding four-sided wireframe cages (DESIGN.md §1).
func DrawRailSurface(b *buffer.Buffer, r buffer.Rect, bg, railCol color.RGBA) {
	if r.Empty() {
		return
	}
	if !bg.IsNone() {
		b.FillRect(r, bg)
	}
	if !railCol.IsNone() {
		b.DrawVLine(r.X, r.Y, r.H, '┃', railCol, color.None)
	}
}

// brandGlyphs defines an architectural 3-row half-block geometric display typeface
// (4 columns wide × 6 vertical sub-pixels tall) so any brand name renders crisply
// across a 3-stop vertical gradient (BrandTop → BrandMid → BrandDeep).
var brandGlyphs = map[rune][3]string{
	'a': {"▄▀▀▄", "█▄▄█", "█  █"},
	'b': {"█▀▀▄", "█▀▀▄", "█▄▄▀"},
	'c': {"▄▀▀▀", "█   ", "▀▄▄▄"},
	'd': {"█▀▀▄", "█  █", "█▄▄▀"},
	'e': {"█▀▀▀", "█▀▀ ", "█▄▄▄"},
	'f': {"█▀▀▀", "█▀▀ ", "█   "},
	'g': {"▄▀▀▀", "█ ▀█", "▀▄▄▀"},
	'h': {"█  █", "█▀▀█", "█  █"},
	'i': {"▀█▀ ", " █  ", "▄█▄ "},
	'j': {"  ▀█", "   █", "▀▄▄▀"},
	'k': {"█ ▄▀", "█▀▄ ", "█  █"},
	'l': {"█   ", "█   ", "█▄▄▄"},
	'm': {"█▄ ▄█", "█ ▀ █", "█   █"},
	'n': {"█▄ █", "█ ▀█", "█  █"},
	'o': {"▄▀▀▄", "█  █", "▀▄▄▀"},
	'p': {"█▀▀▄", "█▄▄▀", "█   "},
	'q': {"▄▀▀▄", "█  █", "▀▄▄█"},
	'r': {"█▀▀▄", "█▀▀▄", "█  █"},
	's': {"▄▀▀▀", "▀▀▀▄", "▄▄▄▀"},
	't': {"▀█▀ ", " █  ", " █  "},
	'u': {"█  █", "█  █", "▀▄▄▀"},
	'v': {"█  █", "█  █", " ▀▀ "},
	'w': {"█   █", "█ ▄ █", "▀▄ ▄▀"},
	'x': {"▀▄ ▄▀", "  █  ", "▄▀ ▀▄"},
	'y': {"█  █", "▀▄▄▀", "  █ "},
	'z': {"▀▀▀█", " ▄▀ ", "█▄▄▄"},
	'0': {"▄▀▀▄", "█  █", "▀▄▄▀"},
	'1': {"▄█  ", " █  ", "▄█▄ "},
	'2': {"▀▀▀▄", "▄▀▀ ", "█▄▄▄"},
	'3': {"▀▀▀▄", " ▀▀▄", "▄▄▄▀"},
	'4': {"█  █", "▀▀▀█", "   █"},
	'5': {"█▀▀▀", "▀▀▀▄", "▄▄▄▀"},
	'6': {"▄▀▀▀", "█▀▀▄", "▀▄▄▀"},
	'7': {"▀▀▀█", "  █ ", " █  "},
	'8': {"▄▀▀▄", "▄▀▀▄", "▀▄▄▀"},
	'9': {"▄▀▀▄", "▀▄▄█", "▄▄▄▀"},
	'-': {"    ", "▀▀▀ ", "    "},
	'_': {"    ", "    ", "▄▄▄▄"},
	'.': {"  ", "  ", "▄ "},
	' ': {"  ", "  ", "  "},
}

func brandMarkRows(label string) ([3]string, int, bool) {
	clean := strings.TrimSpace(label)
	if clean == "" {
		return [3]string{}, 0, false
	}
	var b0, b1, b2 strings.Builder
	w := 0
	for i, r := range strings.ToLower(clean) {
		g, ok := brandGlyphs[r]
		if !ok {
			return [3]string{}, 0, false
		}
		if i > 0 {
			b0.WriteString("  ")
			b1.WriteString("  ")
			b2.WriteString("  ")
			w += 2
		}
		b0.WriteString(g[0])
		b1.WriteString(g[1])
		b2.WriteString(g[2])
		w += len([]rune(g[0]))
	}
	return [3]string{b0.String(), b1.String(), b2.String()}, w, true
}

// MeasureBrandMark returns the rendered cell dimensions of DrawBrandMark for label.
func MeasureBrandMark(label string) (w, h int) {
	if _, gw, ok := brandMarkRows(label); ok {
		return gw, 3
	}
	return len([]rune(strings.TrimSpace(label))), 1
}

// DrawBrandMark paints a 3-row architectural geometric wordmark using the theme's
// 3-stop vertical gradient (BrandTop → BrandMid → BrandDeep). Falls back cleanly to
// bold Accent text if label contains unsupported runes or exceeds maxW.
func DrawBrandMark(b *buffer.Buffer, x, y, maxW int, label string, th theme.Theme) (int, int) {
	if maxW <= 0 || strings.TrimSpace(label) == "" {
		return 0, 0
	}
	rows, gw, ok := brandMarkRows(label)
	if !ok || gw > maxW {
		w := b.DrawTextTrunc(x, y, maxW, strings.TrimSpace(label), th.Accent, color.None, buffer.AttrBold)
		return w, 1
	}
	stops := [3]color.RGBA{th.BrandTop, th.BrandMid, th.BrandDeep}
	for i := range 3 {
		col := stops[i]
		if col.IsNone() {
			col = th.Accent
		}
		b.DrawText(x, y+i, maxW, rows[i], col, color.None, 0)
	}
	return gw, 3
}

type brandMarkEl struct{ label string }

func (b *brandMarkEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	w, h := MeasureBrandMark(b.label)
	if availW > 0 && w > availW {
		return availW, 1
	}
	return w, h
}

func (b *brandMarkEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	DrawBrandMark(ctx.Buf, r.X, r.Y, r.W, b.label, ctx.Theme)
}

func (b *brandMarkEl) OnEvent(*ui.EventCtx, ui.Event) {}

// BrandMark builds a declarative retained ui.Node rendering label as a 3-row
// architectural half-block geometric wordmark in the active theme's Brand gradient.
func BrandMark(label string) *ui.Node {
	return ui.NewNode(&brandMarkEl{label: label}).SetDebugName("BrandMark")
}

// RuleSeg is a single colored run inside a RuleBadge embedded on a graduated rule.
type RuleSeg struct {
	Text string
	FG   color.RGBA
	Attr buffer.Attr
}

// RuleBadge is an inline clickable telemetry chip embedded seamlessly into a horizontal rule.
// Priority controls deterministic graceful degradation on narrow terminals (higher survives longer).
type RuleBadge struct {
	Segs     []RuleSeg
	HitID    uint32
	Priority int
}

func measureBadge(rb RuleBadge, mode text.WidthMode) int {
	w := 0
	for _, s := range rb.Segs {
		w += text.StringWidth(s.Text, mode)
	}
	return w
}

// DrawGraduatedRule renders a full-width viewfinder hairline rule (`─`) with inline left
// and right telemetry badges cleanly separated by short hairlines. When width is tight,
// the lowest-Priority badges are shed first while preserving relative left/right order.
func DrawGraduatedRule(ctx *scene.Context, x, y, w int, lineCol color.RGBA, left, right []RuleBadge) {
	if w <= 0 {
		return
	}
	b := ctx.Buf
	mode := b.WidthMode()
	b.DrawHLine(x, y, w, '─', lineCol, color.None)

	if w < 16 {
		return
	}
	const edgeLead = 2
	const gapRule = 2

	leftW := make([]int, len(left))
	keepL := make([]bool, len(left))
	for i, lb := range left {
		leftW[i] = measureBadge(lb, mode)
		keepL[i] = leftW[i] > 0
	}
	rightW := make([]int, len(right))
	keepR := make([]bool, len(right))
	for i, rb := range right {
		rightW[i] = measureBadge(rb, mode)
		keepR[i] = rightW[i] > 0
	}

	totalUsed := func() int {
		sum := 0
		lCnt := 0
		for i, ok := range keepL {
			if ok {
				sum += leftW[i] + 2
				if lCnt > 0 {
					sum += gapRule
				}
				lCnt++
			}
		}
		rCnt := 0
		for i, ok := range keepR {
			if ok {
				sum += rightW[i] + 2
				if rCnt > 0 {
					sum += gapRule
				}
				rCnt++
			}
		}
		return sum
	}

	// Drop the lowest-priority badge repeatedly until all remaining badges fit with breathing room.
	// Ties break right-before-left and outer-index-first to stay deterministic.
	avail := w - edgeLead*2 - 2
	for totalUsed() > avail {
		dropSide := 0 // 1=left, 2=right
		dropIdx := -1
		minPrio := int(^uint(0) >> 1)
		for i := len(right) - 1; i >= 0; i-- {
			if keepR[i] && right[i].Priority < minPrio {
				minPrio = right[i].Priority
				dropSide, dropIdx = 2, i
			}
		}
		for i := len(left) - 1; i >= 0; i-- {
			if keepL[i] && left[i].Priority < minPrio {
				minPrio = left[i].Priority
				dropSide, dropIdx = 1, i
			}
		}
		if dropSide == 0 {
			break
		}
		if dropSide == 1 {
			keepL[dropIdx] = false
		} else {
			keepR[dropIdx] = false
		}
	}

	cx := x + edgeLead
	for i, ok := range keepL {
		if !ok {
			continue
		}
		startX := cx
		b.SetRune(cx, y, ' ', lineCol, color.None, 0)
		cx++
		for _, seg := range left[i].Segs {
			cx += b.DrawText(cx, y, x+w-cx, seg.Text, seg.FG, color.None, seg.Attr)
		}
		b.SetRune(cx, y, ' ', lineCol, color.None, 0)
		cx++
		if left[i].HitID != 0 {
			b.RegisterHit(buffer.Rect{X: startX, Y: y, W: cx - startX, H: 1}, left[i].HitID)
		}
		cx += gapRule
	}

	rx := x + w - edgeLead
	for i := len(right) - 1; i >= 0; i-- {
		if !keepR[i] {
			continue
		}
		total := rightW[i] + 2
		startX := rx - total
		px := startX
		b.SetRune(px, y, ' ', lineCol, color.None, 0)
		px++
		for _, seg := range right[i].Segs {
			px += b.DrawText(px, y, rx-px, seg.Text, seg.FG, color.None, seg.Attr)
		}
		b.SetRune(px, y, ' ', lineCol, color.None, 0)
		if right[i].HitID != 0 {
			b.RegisterHit(buffer.Rect{X: startX, Y: y, W: total, H: 1}, right[i].HitID)
		}
		rx = startX - gapRule
	}
}

// MeterBar paints an animated sub-cell fractional optical progress bar (▏▎▍▌▋▊▉█).
type MeterBar struct {
	TrackName string
	Ratio     float32
	WarnAt    float32 // 0 disables threshold recoloring (default 0.80)
	DangerAt  float32
	ShowPct   bool
}

// SetRatio smoothly eases the meter toward target via ctx.Timeline.
func (m *MeterBar) SetRatio(tl *anim.Timeline, target float32, now time.Time) {
	if target < 0 {
		target = 0
	} else if target > 1 {
		target = 1
	}
	prev := m.Ratio
	m.Ratio = target
	if tl != nil && m.TrackName != "" {
		tl.To(m.TrackName, prev, target, 420*time.Millisecond, anim.OutCubic, now)
	}
}

// Paint renders the meter bar onto ctx.Buf within r.
func (m *MeterBar) Paint(ctx *scene.Context, r buffer.Rect) {
	if r.Empty() {
		return
	}
	t := ctx.Theme
	val := m.Ratio
	if ctx.Timeline != nil && m.TrackName != "" {
		val = ctx.Timeline.Value(m.TrackName, m.Ratio)
	}
	warnAt := m.WarnAt
	if warnAt == 0 {
		warnAt = 0.80
	}
	fg := t.Accent
	pctFG := t.TextSecondary
	if m.DangerAt > 0 && val >= m.DangerAt {
		fg, pctFG = t.Danger, t.Danger
	} else if val >= warnAt {
		fg, pctFG = t.Warning, t.Warning
	}
	barW := r.W
	if m.ShowPct && r.W >= 10 {
		barW = r.W - 5
	}
	ctx.Buf.DrawMeter(r.X, r.Y, barW, val, fg, t.Hairline, color.None)
	if m.ShowPct && r.W >= 10 {
		pct := int(val*100 + 0.5)
		ctx.Buf.DrawText(r.X+barW+1, r.Y, 4, fmt.Sprintf("%3d%%", pct), pctFG, color.None, 0)
	}
}

// Hint represents a quiet keybinding pair inside a status bar or footer.
type Hint struct {
	Key  string
	Desc string
}

// DrawHints draws compact separated hints starting at x, stopping cleanly within maxW.
func DrawHints(ctx *scene.Context, x, y, maxW int, hints []Hint) int {
	t := ctx.Theme
	mode := ctx.Buf.WidthMode()
	used := 0
	for i, h := range hints {
		sep := ""
		if i > 0 {
			sep = " · "
		}
		need := text.StringWidth(sep+h.Key, mode)
		if h.Desc != "" {
			need += 1 + text.StringWidth(h.Desc, mode)
		}
		if used+need > maxW {
			break
		}
		if sep != "" {
			used += ctx.Buf.DrawText(x+used, y, maxW-used, sep, t.Hairline, color.None, 0)
		}
		used += ctx.Buf.DrawText(x+used, y, maxW-used, h.Key, t.TextSecondary, color.None, 0)
		if h.Desc != "" {
			used += ctx.Buf.DrawText(x+used, y, maxW-used, " "+h.Desc, t.TextMuted, color.None, 0)
		}
	}
	return used
}

// MeasureHints returns the exact column width of hints.
func MeasureHints(hints []Hint, mode text.WidthMode) int {
	total := 0
	for i, h := range hints {
		if i > 0 {
			total += 3
		}
		total += text.StringWidth(h.Key, mode)
		if h.Desc != "" {
			total += 1 + text.StringWidth(h.Desc, mode)
		}
	}
	return total
}

// StatusBar renders a single quiet recessed strip with left metadata and right-aligned hints.
type StatusBar struct {
	Left  string
	Hints []Hint
}

func (s StatusBar) Paint(ctx *scene.Context, r buffer.Rect) {
	if r.Empty() {
		return
	}
	t := ctx.Theme
	mode := ctx.Buf.WidthMode()
	ctx.Buf.FillRect(r, t.Recess)

	// Fit as many right-aligned hints as comfortably leave breathing room after Left.
	leftPad := "  " + s.Left
	leftW := text.StringWidth(leftPad, mode)
	fit := s.Hints
	for len(fit) > 0 {
		hw := MeasureHints(fit, mode) + 2
		if leftW+hw+4 <= r.W {
			break
		}
		fit = fit[:len(fit)-1]
	}
	rightW := 0
	if len(fit) > 0 {
		rightW = MeasureHints(fit, mode) + 2
	}
	ctx.Buf.DrawTextTrunc(r.X, r.Y, max(0, r.W-rightW-2), leftPad, t.TextSecondary, color.None, 0)
	if len(fit) > 0 {
		DrawHints(ctx, r.Right()-rightW, r.Y, rightW-2, fit)
	}
}

// Breadcrumb renders a clickable single-line navigation header (← Back · Title   right).
type Breadcrumb struct {
	BackLabel string
	Title     string
	Right     string
	BackHitID uint32
}

func (bc Breadcrumb) Paint(ctx *scene.Context, r buffer.Rect) {
	if r.Empty() {
		return
	}
	t := ctx.Theme
	mode := ctx.Buf.WidthMode()
	x := r.X
	if bc.BackLabel != "" {
		lbl := "← " + bc.BackLabel
		w := ctx.Buf.DrawText(x, r.Y, r.W, lbl, t.Accent, color.None, 0)
		if bc.BackHitID != 0 {
			ctx.Buf.RegisterHit(buffer.Rect{X: x, Y: r.Y, W: w, H: 1}, bc.BackHitID)
		}
		x += w
		x += ctx.Buf.DrawText(x, r.Y, max(0, r.Right()-x), "  ·  ", t.Hairline, color.None, 0)
	}
	rw := 0
	if bc.Right != "" {
		rw = text.StringWidth(bc.Right, mode) + 2
	}
	ctx.Buf.DrawTextTrunc(x, r.Y, max(0, r.Right()-x-rw), bc.Title, t.TextPrimary, color.None, buffer.AttrBold)
	if bc.Right != "" && r.W > rw+4 {
		ctx.Buf.DrawText(r.Right()-rw+2, r.Y, rw-2, bc.Right, t.TextMuted, color.None, 0)
	}
}

// Tabs renders a quiet horizontal tab strip with subtle underline indicator on
// the active item, automatic horizontal scrolling when labels exceed the
// available width, and clickable ◂ / ▸ overflow cues.
type Tabs struct {
	Labels   []string
	Active   int
	HitBase  uint32 // legacy direct mapping when HitCap == 0; windowed slots + arrows via NewTabs
	HitCap   uint32
	OnSelect func(ctx *scene.Context, idx int)

	scrollOff int
	lastFirst int
	lastLast  int
	hasLeft   bool
	hasRight  bool
}

// NewTabs allocates a Tabs widget with dedicated HitGrid IDs for clickable ◂/▸
// overflow cues plus up to maxVisible simultaneously rendered tabs (supporting
// arbitrarily many total tabs via horizontal scrolling).
func NewTabs(alloc *scene.HitAlloc, maxVisible uint32) *Tabs {
	if maxVisible == 0 {
		maxVisible = 64
	}
	capIDs := maxVisible + 2 // +0: left cue, +1: right cue, +2..: visible tab slots
	var base uint32
	if alloc != nil {
		base = alloc.Range(capIDs)
	}
	return &Tabs{
		HitBase:  base,
		HitCap:   capIDs,
		lastLast: -1,
	}
}

// SetLabels replaces the tab labels, clamps active, and resets scroll state.
func (tb *Tabs) SetLabels(labels []string, active int) {
	tb.Labels = labels
	tb.scrollOff = 0
	tb.lastFirst = 0
	tb.lastLast = -1
	tb.hasLeft = false
	tb.hasRight = false
	if len(labels) == 0 {
		tb.Active = 0
		return
	}
	tb.Active = max(0, min(len(labels)-1, active))
}

// VisibleRange returns the inclusive [first, last] tab index range rendered on
// the most recent Paint call (last < first when empty).
func (tb *Tabs) VisibleRange() (first, last int) {
	return tb.lastFirst, tb.lastLast
}

func (tb *Tabs) selectIndex(ctx *scene.Context, idx int) {
	if idx < 0 || idx >= len(tb.Labels) {
		return
	}
	tb.Active = idx
	if tb.OnSelect != nil {
		tb.OnSelect(ctx, idx)
	}
}

// HandleMouse handles left clicks on visible tabs and ◂/▸ overflow cues.
func (tb *Tabs) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	if ev.Kind != input.MousePress || ev.Button != input.ButtonLeft {
		return false
	}
	if len(tb.Labels) == 0 || tb.HitBase == 0 {
		return false
	}
	if tb.HitCap >= 3 {
		if hitID == tb.HitBase && tb.hasLeft {
			tb.selectIndex(ctx, max(0, tb.lastFirst-1))
			return true
		}
		if hitID == tb.HitBase+1 && tb.hasRight {
			tb.selectIndex(ctx, min(len(tb.Labels)-1, tb.lastLast+1))
			return true
		}
		if hitID >= tb.HitBase+2 && hitID < tb.HitBase+tb.HitCap {
			idx := tb.lastFirst + int(hitID-(tb.HitBase+2))
			if idx >= tb.lastFirst && idx <= tb.lastLast && idx < len(tb.Labels) {
				tb.selectIndex(ctx, idx)
				return true
			}
		}
		return false
	}
	if tb.HitCap == 0 && hitID >= tb.HitBase && hitID < tb.HitBase+uint32(len(tb.Labels)) {
		tb.selectIndex(ctx, int(hitID-tb.HitBase))
		return true
	}
	return false
}

func (tb *Tabs) Paint(ctx *scene.Context, r buffer.Rect) {
	if r.Empty() || len(tb.Labels) == 0 {
		tb.scrollOff = 0
		tb.lastFirst = 0
		tb.lastLast = -1
		tb.hasLeft = false
		tb.hasRight = false
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	n := len(tb.Labels)

	widths := make([]int, n)
	for i, lbl := range tb.Labels {
		widths[i] = text.StringWidth(lbl, mode) + 2 // " " + lbl + " "
	}
	spanWidth := func(a, z int) int {
		if a > z {
			return 0
		}
		total := z - a // 1-col gap between adjacent tabs
		for i := a; i <= z; i++ {
			total += widths[i]
		}
		return total
	}

	cw := 0
	switch {
	case r.W >= 8:
		cw = 2
	case r.W >= 4:
		cw = 1
	}

	computeWindow := func(first int) (last int, hasLeft, hasRight bool, budget int) {
		hasLeft = first > 0
		leftW := 0
		if hasLeft {
			leftW = cw
		}
		budgetNoRight := max(0, r.W-leftW)
		if first == n-1 || spanWidth(first, n-1) <= budgetNoRight {
			return n - 1, hasLeft, false, budgetNoRight
		}
		budget = max(0, budgetNoRight-cw)
		last = first
		used := widths[first]
		for last+1 < n && used+1+widths[last+1] <= budget {
			last++
			used += 1 + widths[last]
		}
		return last, hasLeft, true, budget
	}

	first := max(0, min(n-1, tb.scrollOff))
	hasActive := tb.Active >= 0 && tb.Active < n
	if hasActive && tb.Active < first {
		first = tb.Active
	}
	last, hasLeft, hasRight, budget := computeWindow(first)
	if hasActive {
		for last < tb.Active && first < tb.Active {
			first++
			last, hasLeft, hasRight, budget = computeWindow(first)
		}
	}
	// Pull first back when viewport has slack after the last tab (e.g. terminal widened).
	for first > 0 && !hasRight {
		candLast, _, candRight, _ := computeWindow(first - 1)
		if candRight || candLast < n-1 {
			break
		}
		first--
		last, hasLeft, hasRight, budget = computeWindow(first)
	}

	tb.scrollOff = first
	tb.lastFirst = first
	tb.lastLast = last
	tb.hasLeft = hasLeft && cw > 0
	tb.hasRight = hasRight && cw > 0

	x := r.X
	if tb.hasLeft {
		b.SetRune(r.X, r.Y, '◂', t.Accent, color.None, 0)
		if tb.HitBase != 0 && tb.HitCap >= 3 {
			b.RegisterHit(buffer.Rect{X: r.X, Y: r.Y, W: cw, H: 1}, tb.HitBase)
		}
		x += cw
	}
	tabRight := x + budget
	if tb.hasRight {
		b.SetRune(r.Right()-1, r.Y, '▸', t.Accent, color.None, 0)
		if tb.HitBase != 0 && tb.HitCap >= 3 {
			b.RegisterHit(buffer.Rect{X: r.Right() - cw, Y: r.Y, W: cw, H: 1}, tb.HitBase+1)
		}
	}

	for i := first; i <= last; i++ {
		if x >= tabRight {
			break
		}
		active := i == tb.Active
		fg := t.TextMuted
		var attr buffer.Attr
		if active {
			fg = t.AccentSoft
			attr = buffer.AttrBold
		}
		avail := tabRight - x
		pill := " " + tb.Labels[i] + " "
		var w int
		if widths[i] <= avail {
			w = b.DrawText(x, r.Y, avail, pill, fg, color.None, attr)
		} else {
			w = b.DrawTextTrunc(x, r.Y, avail, pill, fg, color.None, attr)
		}
		if active && r.H >= 2 && w > 0 {
			b.DrawHLine(x, r.Y+1, w, '─', t.Accent, color.None)
		}
		if tb.HitBase != 0 && w > 0 {
			if tb.HitCap >= 3 {
				slot := uint32(i - first)
				if slot < tb.HitCap-2 {
					b.RegisterHit(buffer.Rect{X: x, Y: r.Y, W: w, H: 1}, tb.HitBase+2+slot)
				}
			} else if tb.HitCap == 0 {
				b.RegisterHit(buffer.Rect{X: x, Y: r.Y, W: w, H: 1}, tb.HitBase+uint32(i))
			}
		}
		x += w + 1
	}
}
