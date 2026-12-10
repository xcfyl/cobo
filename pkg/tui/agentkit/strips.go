package agentkit

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

const (
	maxInlineTodos  = 6
	maxQueueVisible = 3
)

// TodoStrip serves as Chronicle Tape's unified Living Workbench & inline Todo strip
// above the Composer Cockpit (DESIGN.md §6). When idle with all tasks completed it
// occupies 0 rows (zero idle chrome). During active runs it merges Todo progress,
// cognitive phase, shared-grammar micro-counters, and a 1–2 line rolling subtitle
// or active tool preview into one steady focal surface — eliminating stacked strips.
type TodoStrip struct {
	items         []TodoItem
	status        RunStatus
	wb            WorkbenchState
	tools         *toolrender.Registry
	expanded      bool
	lastPulseStep int64
	onPinBeat     func(beatID string)
	node          *ui.Node
}

// NewTodoStrip constructs a unified collapsible TodoStrip / Living Workbench.
func NewTodoStrip() *TodoStrip {
	ts := &TodoStrip{
		tools:         toolrender.NewDefaultRegistry(),
		lastPulseStep: -1,
	}
	ts.node = ui.NewNode(ts).SetDebugName("TodoStrip")
	return ts
}

// SetTools binds the localized toolrender.Registry used to format active Workbench tools.
func (ts *TodoStrip) SetTools(reg *toolrender.Registry) {
	if reg != nil {
		ts.tools = reg
	}
}

// SetOnPinBeat installs a callback invoked when the user clicks the Living Workbench
// during execution so the settled WorkBeat stays expanded (Attention Lock).
func (ts *TodoStrip) SetOnPinBeat(fn func(beatID string)) {
	ts.onPinBeat = fn
}

// SetWorkbench updates the live in-flight Workbench telemetry.
func (ts *TodoStrip) SetWorkbench(wb WorkbenchState) {
	prevRows := ts.Rows()
	ts.wb = wb
	if ts.Rows() != prevRows {
		ts.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	} else if prevRows > 0 {
		ts.node.MarkDirty(ui.DirtyPaint)
	}
}

// Workbench returns the current Living Workbench snapshot.
func (ts *TodoStrip) Workbench() WorkbenchState { return ts.wb }

func (ts *TodoStrip) Node() *ui.Node { return ts.node }

func (ts *TodoStrip) SetItems(items []TodoItem) {
	ts.items = append(ts.items[:0], items...)
	ts.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

func (ts *TodoStrip) SetStatus(st RunStatus) {
	prevRows := ts.Rows()
	ts.status = st
	if ts.Rows() != prevRows {
		ts.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	} else if prevRows > 0 {
		ts.node.MarkDirty(ui.DirtyPaint)
	}
}

func (ts *TodoStrip) Expanded() bool { return ts.expanded }

func (ts *TodoStrip) SetExpanded(on bool) {
	if ts.expanded == on {
		return
	}
	ts.expanded = on
	ts.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

func (ts *TodoStrip) Toggle() bool {
	ts.expanded = !ts.expanded
	ts.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	return ts.expanded
}

func (ts *TodoStrip) isQuiet() bool {
	return ts.node != nil && ts.node.Runtime() != nil && ts.node.Runtime().ReducedMotion()
}

func (ts *TodoStrip) NeedsTick(_ time.Time) bool {
	if ts.isQuiet() || (!ts.status.Running && !ts.wb.Active) || ts.Rows() == 0 {
		return false
	}
	if ts.wb.ActiveTool != nil || ts.wb.ThoughtLine != "" || !ts.status.HasActiveTool {
		return true
	}
	_, active, _, _ := ts.summarize()
	return active > 0
}

func (ts *TodoStrip) Tick(now time.Time) bool {
	if !ts.NeedsTick(now) {
		ts.lastPulseStep = -1
		return false
	}
	step := widget.PulseStep(now)
	if step == ts.lastPulseStep {
		return false
	}
	ts.lastPulseStep = step
	return true
}

func (ts *TodoStrip) summarize() (done, active, pending int, focus string) {
	for _, it := range ts.items {
		switch it.Status {
		case "completed":
			done++
		case "in_progress":
			active++
			if focus == "" {
				focus = cleanInline(it.Content)
			}
		case "pending":
			pending++
		}
	}
	if focus == "" {
		for _, it := range ts.items {
			if it.Status == "pending" {
				focus = cleanInline(it.Content)
				break
			}
		}
	}
	return done, active, pending, focus
}

func (ts *TodoStrip) hasLiveWorkbench() bool {
	if !ts.wb.Active {
		return false
	}
	return ts.wb.ActiveTool != nil || strings.TrimSpace(ts.wb.ThoughtLine) != "" || ts.wb.Phase == "compacting"
}

// Rows returns the exact row height currently required by the strip (0 when quiet/idle).
func (ts *TodoStrip) Rows() int {
	hasTodos := false
	if len(ts.items) > 0 {
		done, active, pending, _ := ts.summarize()
		if ts.expanded {
			extra := 0
			if ts.wb.Active && ts.wb.ActiveTool != nil {
				extra = 1
			}
			// header + inset hairline + items (+ optional live tool line) + 1 Canvas breathing row
			return 2 + min(len(ts.items), maxInlineTodos) + extra + 1
		}
		if active > 0 || pending > 0 || (ts.status.Running && done < len(ts.items)) {
			hasTodos = true
		}
	}
	if ts.hasLiveWorkbench() {
		body := 0
		if ts.wb.ActiveTool != nil {
			// When operating without a Todo list or explicit headline, promote the
			// live tool description directly onto row 0 (no generic filler row).
			inlineHead := !hasTodos && strings.TrimSpace(ts.wb.Headline) == ""
			if inlineHead {
				body = min(len(ts.wb.ActiveTool.Preview), 2)
			} else {
				body = 1 + min(len(ts.wb.ActiveTool.Preview), 2)
			}
		} else if strings.TrimSpace(ts.wb.ThoughtLine) != "" {
			body = 1
		}
		// Recessed Workbench card: header + live ticker rows + 1 Canvas breathing row below
		return 1 + body + 1
	}
	if hasTodos {
		return 2 // 1 recessed instrument strip + 1 Canvas breathing row below
	}
	if ts.status.Running && !ts.status.HasActiveTool && (ts.status.Phase == "requesting" || ts.status.Phase == "retrying") {
		return 2
	}
	return 0
}

func (ts *TodoStrip) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return availW, ts.Rows()
}

func (ts *TodoStrip) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	g := ComputeTapeGrid(r.W)
	stage := buffer.Rect{X: r.X + g.PadX, Y: r.Y, W: max(8, g.FrameW), H: r.H}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	spineX := max(stage.X+2, stage.X+g.SpineOff)
	textX := max(spineX+2, stage.X+g.TextOff)
	insetRight := stage.Right() - 2
	if insetRight <= textX+4 {
		spineX = stage.X + 2
		textX = stage.X + 4
		insetRight = stage.Right() - 1
	}

	done, active, pending, focus := ts.summarize()
	showTodos := len(ts.items) > 0 && (ts.expanded || active > 0 || pending > 0 || (ts.status.Running && done < len(ts.items)))
	if !showTodos && !ts.hasLiveWorkbench() {
		if !ts.status.Running || ts.status.HasActiveTool {
			return
		}
		var msg string
		switch ts.status.Phase {
		case "requesting":
			msg = ctx.T(i18n.KeyRequestingToken)
		case "retrying":
			att := max(1, ts.status.Attempt)
			msg = ctx.T(i18n.KeyRetryingAttempt, "attempt", att)
		default:
			return
		}
		dotCol := th.Accent
		if !ctx.ReducedMotion() {
			dotCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
		}
		buf.DrawText(spineX, stage.Y, 2, "● ", dotCol, color.None, 0)
		right := formatCompactDuration(ts.status.Elapsed)
		textW := max(0, insetRight-textX)
		if right != "" {
			rw := text.StringWidth(right, mode)
			if rw+6 < textW {
				buf.DrawText(insetRight-rw, stage.Y, rw, right, th.TextMuted, color.None, 0)
				textW -= rw + 2
			}
		}
		buf.DrawTextTrunc(textX, stage.Y, textW, msg, th.TextMuted, color.None, 0)
		return
	}

	// Reserve the last row as pure Canvas breathing space above the Composer Cockpit.
	cardH := stage.H
	if cardH > 1 {
		cardH--
	}
	card := buffer.Rect{X: stage.X, Y: stage.Y, W: stage.W, H: cardH}
	railCol := th.Rail
	if ts.wb.Active || active > 0 || ts.status.Running {
		railCol = th.Accent.WithAlpha(185)
	} else if done == len(ts.items) && len(ts.items) > 0 {
		railCol = th.Success.WithAlpha(185)
	}
	bg := th.Recess
	if ctx.Hovered && !ts.expanded {
		bg = th.Plane
	}
	widget.DrawRailSurface(buf, card, bg, railCol)

	rx := insetRight
	total := len(ts.items)
	if showTodos {
		// Right optical telemetry cluster: miniature hairline gauge + tabular done/total + ^X u hint.
		ratio := float32(done) / float32(max(1, total))
		meterCol := th.Accent
		if done == total && total > 0 {
			meterCol = th.Success
		}
		fracStr := fmt.Sprintf("%d/%d", done, total)
		fracW := len(fracStr)
		hintStr := "^X u"
		hintW := len(hintStr)

		showHint := stage.W >= 72
		if showHint && rx-hintW > textX+14 {
			rx -= hintW
			buf.DrawText(rx, card.Y, hintW, hintStr, th.TextMuted, color.None, 0)
			rx -= 3
			buf.DrawText(rx, card.Y, 3, " · ", th.Rail, color.None, 0)
		}
		if rx-fracW > textX+10 {
			rx -= fracW
			fracCol := th.TextSecondary
			if done == total && total > 0 {
				fracCol = th.Success
			}
			buf.DrawText(rx, card.Y, fracW, fracStr, fracCol, color.None, 0)
		}
		const barW = 6
		if stage.W >= 54 && rx-barW-2 > textX+10 {
			rx -= barW + 1
			widget.DrawFineMeter(buf, rx, card.Y, barW, ratio, meterCol, th.Hairline)
		}
	} else if ts.wb.Active {
		// Right elapsed clock when operating as pure Living Workbench (no active Todo list).
		el := ts.wb.Elapsed
		if el == 0 {
			el = ts.status.Elapsed
		}
		if right := formatCompactDuration(el); right != "" {
			rw := text.StringWidth(right, mode)
			if rx-rw > textX+10 {
				rx -= rw
				buf.DrawText(rx, card.Y, rw, right, th.AccentSoft, color.None, 0)
			}
		}
	}

	// Left header cluster on Chronicle axes: single clean geometric anchor (no redundant double glyph).
	if showTodos && ts.expanded {
		buf.DrawText(spineX, card.Y, 2, "◈ ", th.Accent, color.None, 0)
	} else if !showTodos || active > 0 || ts.wb.Active {
		dotCol := th.Accent
		if (ts.status.Running || ts.wb.Active) && !ctx.ReducedMotion() {
			dotCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
		}
		buf.DrawText(spineX, card.Y, 2, "● ", dotCol, color.None, 0)
	} else if done == total && total > 0 {
		buf.DrawText(spineX, card.Y, 2, "✓ ", th.Success, color.None, 0)
	} else {
		glyphCol := th.TextMuted
		if ctx.Hovered {
			glyphCol = th.Accent
		}
		buf.DrawText(spineX, card.Y, 2, "◇ ", glyphCol, color.None, 0)
	}

	leftMax := max(4, rx-textX-2)
	metrics := FormatWorkMetrics(ctx.Locale, ts.wb.Reads, ts.wb.Searches, ts.wb.Lists, ts.wb.Commands, ts.wb.Edits, ts.wb.RecoveredErrors)

	if ts.expanded && showTodos {
		title := ctx.T(i18n.KeyTodoTitle)
		if metrics != "" {
			title += " · " + metrics
		}
		buf.DrawTextTrunc(textX, card.Y, leftMax, title, th.TextPrimary, color.None, buffer.AttrBold)
	} else if showTodos {
		cx := textX
		rem := leftMax
		titleCol := th.TextSecondary
		var titleAttr buffer.Attr
		if active > 0 || ts.wb.Active {
			titleCol = th.TextPrimary
		}
		label := focus
		if label == "" {
			label = ctx.T(i18n.KeyTodoTitle)
		}
		if metrics != "" && rem > 16 {
			tail := " · " + metrics
			tw := text.StringWidth(tail, mode)
			if tw+10 < rem {
				drawn := buf.DrawTextTrunc(cx, card.Y, rem-tw, label, titleCol, color.None, titleAttr)
				buf.DrawTextTrunc(cx+drawn, card.Y, rem-drawn, tail, th.TextMuted, color.None, 0)
			} else {
				buf.DrawTextTrunc(cx, card.Y, rem, label, titleCol, color.None, titleAttr)
			}
		} else {
			buf.DrawTextTrunc(cx, card.Y, rem, label, titleCol, color.None, titleAttr)
		}
	} else {
		// Pure Living Workbench header (no active Todo): promote active tool label
		// directly onto row 0 when no custom headline is set, eliminating redundant filler.
		head := workbenchPhaseLabel(ts.wb, ctx.Locale)
		if ts.wb.ActiveTool != nil && strings.TrimSpace(ts.wb.Headline) == "" {
			head = ts.formatLiveToolLabel(*ts.wb.ActiveTool, ctx.Locale)
		}
		if metrics != "" {
			tail := " · " + metrics
			tw := text.StringWidth(tail, mode)
			if tw+6 < leftMax {
				drawn := buf.DrawTextTrunc(textX, card.Y, leftMax-tw, head, th.TextPrimary, color.None, buffer.AttrBold)
				buf.DrawTextTrunc(textX+drawn, card.Y, leftMax-drawn, tail, th.TextMuted, color.None, 0)
			} else {
				buf.DrawTextTrunc(textX, card.Y, leftMax, head+tail, th.TextPrimary, color.None, buffer.AttrBold)
			}
		} else {
			buf.DrawTextTrunc(textX, card.Y, leftMax, head, th.TextPrimary, color.None, buffer.AttrBold)
		}
	}

	// Render expanded Todo checklist when toggled open.
	if ts.expanded && showTodos && cardH > 1 {
		rowY := card.Y + 1
		if rowY+1 < card.Bottom() {
			buf.DrawHLine(spineX, rowY, max(0, insetRight-spineX), '─', th.Hairline, color.None)
			rowY++
		}
		availItems := card.Bottom() - rowY
		if ts.wb.Active && ts.wb.ActiveTool != nil && availItems > 1 {
			availItems--
		}
		shown := min(len(ts.items), min(maxInlineTodos, availItems))
		for i := range shown {
			it := ts.items[i]
			mark, markCol := "○ ", th.TextMuted
			itemCol := th.TextSecondary
			var itemAttr buffer.Attr
			switch it.Status {
			case "completed":
				mark, markCol = "✓ ", th.Success
				itemCol = th.TextMuted
			case "in_progress":
				mark = "● "
				if ts.status.Running && !ctx.ReducedMotion() {
					markCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
				} else {
					markCol = th.Accent
				}
				itemCol = th.TextPrimary
				itemAttr = buffer.AttrBold
			}
			buf.DrawText(textX, rowY+i, 2, mark, markCol, color.None, 0)
			buf.DrawTextTrunc(textX+2, rowY+i, max(0, insetRight-(textX+2)), cleanInline(it.Content), itemCol, color.None, itemAttr)
		}
		liveY := rowY + shown
		if ts.wb.Active && ts.wb.ActiveTool != nil && liveY < card.Bottom() {
			ts.paintLiveToolRow(buf, spineX, textX, insetRight, liveY, *ts.wb.ActiveTool, ctx)
		}
		return
	}

	// Render compact Living Workbench live ticker rows (1–2 rows max) below header.
	if ts.hasLiveWorkbench() && cardH > 1 {
		y := card.Y + 1
		if ts.wb.ActiveTool != nil && y < card.Bottom() {
			inlineHead := !showTodos && strings.TrimSpace(ts.wb.Headline) == ""
			if !inlineHead {
				ts.paintLiveToolRow(buf, spineX, textX, insetRight, y, *ts.wb.ActiveTool, ctx)
				y++
			}
			shownPrev := min(len(ts.wb.ActiveTool.Preview), min(2, card.Bottom()-y))
			for pi := range shownPrev {
				line := ts.wb.ActiveTool.Preview[pi]
				buf.SetRune(textX, y, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(textX+2, y, max(0, insetRight-(textX+2)), cleanInline(line), previewLineColor(line, th), color.None, 0)
				y++
			}
		} else if thought := strings.TrimSpace(ts.wb.ThoughtLine); thought != "" && y < card.Bottom() {
			buf.SetRune(spineX, y, '│', th.Rail, color.None, 0)
			buf.DrawTextTrunc(textX, y, max(0, insetRight-textX), cleanInline(thought), th.TextMuted, color.None, buffer.AttrItalic)
		}
	}
}

func (ts *TodoStrip) formatLiveToolLabel(c ToolCall, loc i18n.Bundle) string {
	info := c.ToCallInfo()
	if ts.tools.Locale().ID != loc.ID && loc.ID != "" {
		ts.tools.SetLocale(loc)
	}
	if lbl, _ := ts.tools.ShellHeadline(info); lbl != "" {
		return lbl
	}
	desc := ts.tools.Describe(info)
	if ts.tools.Lookup(c.Name).Category() == toolrender.CatCommand && desc != "" && !strings.HasPrefix(desc, "$ ") {
		desc = "$ " + desc
	}
	return desc
}

func (ts *TodoStrip) paintLiveToolRow(buf *buffer.Buffer, spineX, textX, insetRight, y int, c ToolCall, ctx *ui.PaintCtx) {
	th := ctx.Theme
	buf.DrawText(spineX, y, 3, "└─ ", th.Rail, color.None, 0)
	buf.DrawTextTrunc(textX, y, max(0, insetRight-textX), ts.formatLiveToolLabel(c, ctx.Locale), th.TextPrimary, color.None, 0)
}

func workbenchPhaseLabel(wb WorkbenchState, loc i18n.Bundle) string {
	if strings.TrimSpace(wb.Headline) != "" {
		return cleanInline(wb.Headline)
	}
	switch wb.Phase {
	case "compacting":
		return loc.T(i18n.KeyWorkbenchCompacting)
	case "verifying":
		return loc.T(i18n.KeyWorkbenchVerifying)
	case "exploring":
		return loc.T(i18n.KeyWorkbenchExploring)
	case "working":
		return loc.T(i18n.KeyWorkbenchWorking)
	case "thinking":
		return loc.T(i18n.KeyWorkbenchThinking)
	default:
		return loc.T(i18n.KeyWorkbenchWorking)
	}
}

func (ts *TodoStrip) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress && me.Button == input.ButtonLeft {
		if len(ts.items) > 0 {
			ts.Toggle()
			if ts.wb.Active && ts.wb.ActiveBeatID != "" && ts.onPinBeat != nil {
				ts.onPinBeat(ts.wb.ActiveBeatID)
			}
			ctx.StopPropagation()
			return
		}
		if ts.wb.Active && ts.wb.ActiveBeatID != "" && ts.onPinBeat != nil {
			ts.onPinBeat(ts.wb.ActiveBeatID)
			ctx.StopPropagation()
		}
	}
}

// QueueStrip renders up to 3 pending steering/follow-up inputs with click-to-withdraw.
type QueueStrip struct {
	items      []QueuedInput
	onWithdraw func(QueuedInput)
	node       *ui.Node
}

// NewQueueStrip constructs a QueueStrip.
func NewQueueStrip(onWithdraw func(QueuedInput)) *QueueStrip {
	qs := &QueueStrip{onWithdraw: onWithdraw}
	qs.node = ui.NewNode(qs).SetDebugName("QueueStrip")
	return qs
}

func (qs *QueueStrip) Node() *ui.Node { return qs.node }

// HitSpan reserves per-row withdraw hit offsets [0..maxQueueVisible-1].
func (qs *QueueStrip) HitSpan() uint32 { return maxQueueVisible }

// WithdrawHitID returns the HitGrid ID registered for visible row i's [Withdraw] button.
func (qs *QueueStrip) WithdrawHitID(row int) uint32 {
	if row < 0 || row >= maxQueueVisible || qs.node == nil {
		return 0
	}
	return uint32(qs.node.ID()) + uint32(row)
}

func (qs *QueueStrip) SetItems(items []QueuedInput) {
	qs.items = append(qs.items[:0], items...)
	qs.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

func (qs *QueueStrip) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	n := min(len(qs.items), maxQueueVisible)
	if n == 0 {
		return availW, 0
	}
	return availW, n + 1 // +1 Canvas breathing row below
}

func (qs *QueueStrip) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || len(qs.items) == 0 {
		return
	}
	g := ComputeTapeGrid(r.W)
	stage := buffer.Rect{X: r.X + g.PadX, Y: r.Y, W: max(8, g.FrameW), H: r.H}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	spineX := max(stage.X+2, stage.X+g.SpineOff)
	textX := max(spineX+2, stage.X+g.TextOff)
	insetRight := stage.Right() - 2
	if insetRight <= textX+4 {
		spineX = stage.X + 2
		textX = stage.X + 4
		insetRight = stage.Right() - 1
	}

	btnLbl := "[" + ctx.T(i18n.KeyWithdraw) + "]"
	btnW := text.StringWidth(btnLbl, mode)
	shown := min(len(qs.items), min(maxQueueVisible, max(1, stage.H-1)))
	if stage.H == 1 {
		shown = min(len(qs.items), 1)
	}
	card := buffer.Rect{X: stage.X, Y: stage.Y, W: stage.W, H: shown}
	railCol := th.Rail
	for i := range shown {
		if qs.items[i].Steer {
			railCol = th.AccentSoft
			break
		}
	}
	widget.DrawRailSurface(buf, card, th.Recess, railCol)
	for i := range shown {
		it := qs.items[i]
		y := card.Y + i
		glyph, tag, col := "↳", ctx.T(i18n.KeyFollowUp), th.TextSecondary
		if it.Steer {
			glyph, tag, col = "»", ctx.T(i18n.KeySteer), th.AccentSoft
		}
		buf.DrawText(spineX, y, 2, glyph, col, color.None, buffer.AttrBold)
		textW := max(0, insetRight-textX-btnW-2)
		buf.DrawTextTrunc(textX, y, textW, tag+" · "+cleanInline(it.Text), col, color.None, 0)
		if insetRight-textX > btnW+6 {
			bx := insetRight - btnW
			buf.DrawText(bx, y, btnW, btnLbl, th.TextMuted, color.None, 0)
			if id := qs.WithdrawHitID(i); id != 0 {
				buf.RegisterHit(buffer.Rect{X: bx, Y: y, W: btnW, H: 1}, id)
			}
		}
	}
}

func (qs *QueueStrip) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft || qs.onWithdraw == nil {
		return
	}
	row := me.Y - qs.node.ContentRect().Y
	if row >= 0 && row < min(len(qs.items), maxQueueVisible) {
		qs.onWithdraw(qs.items[row])
		ctx.StopPropagation()
	}
}

// TrustBanner constructs a non-blocking warning strip for untrusted workspace configs.
// Clicking the banner text or action button triggers onTrust; clicking × triggers onDismiss.
func TrustBanner(loc i18n.Bundle, onTrust, onDismiss func()) *ui.Node {
	n := widget.Banner(loc.T(i18n.KeyTrustBanner), widget.ToneWarning, loc.T(i18n.KeyTrustAction), onTrust, onDismiss)
	n.SetDebugName("TrustBanner")
	if onTrust != nil {
		n.On(func(ctx *ui.EventCtx, ev ui.Event) {
			if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress && me.Button == input.ButtonLeft {
				onTrust()
				ctx.StopPropagation()
			}
		})
	}
	return n
}

// ContextMeter paints compact context-window usage, cache hit ratio, and optional USD cost.
type ContextMeter struct {
	status RunStatus
	node   *ui.Node
}

// NewContextMeter creates a single-row ContextMeter widget.
func NewContextMeter() *ContextMeter {
	cm := &ContextMeter{}
	cm.node = ui.NewNode(cm).SetDebugName("ContextMeter").Height(layout.Px(1))
	return cm
}

func (cm *ContextMeter) Node() *ui.Node { return cm.node }

func (cm *ContextMeter) SetStatus(st RunStatus) {
	cm.status = st
	cm.node.MarkDirty(ui.DirtyPaint)
}

func (cm *ContextMeter) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return min(availW, 38), 1
}

func (cm *ContextMeter) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || cm.status.ContextWindow <= 0 {
		return
	}
	th := ctx.Theme
	mode := ctx.Buf.WidthMode()
	ratio := float32(cm.status.ContextUsed) / float32(cm.status.ContextWindow)
	col := th.Accent
	if ratio >= 0.85 {
		col = th.Danger
	} else if ratio >= 0.65 {
		col = th.Warning
	}
	var parts []string
	parts = append(parts, fmt.Sprintf("%s/%s", formatCompactTokens(cm.status.ContextUsed), formatCompactTokens(cm.status.ContextWindow)))
	if cm.status.CacheHitRatio > 0.01 {
		parts = append(parts, fmt.Sprintf("cache %.0f%%", cm.status.CacheHitRatio*100))
	}
	if cm.status.ShowCost && cm.status.CostUSD > 0 {
		parts = append(parts, fmt.Sprintf("$%.4f", cm.status.CostUSD))
	}
	label := strings.Join(parts, " · ")
	barW := min(10, max(0, r.W-text.StringWidth(label, mode)-2))
	cx := r.X
	if barW >= 4 {
		widget.DrawFineMeter(ctx.Buf, cx, r.Y, barW, ratio, col, th.Hairline)
		cx += barW + 1
	}
	ctx.Buf.DrawTextTrunc(cx, r.Y, max(0, r.Right()-cx), label, th.TextMuted, color.None, 0)
}

// WelcomeView renders an editorial blank-session landing stage with a 3-stop
// gradient geometric BrandMark, environment telemetry, and left-aligned recent sessions.
func WelcomeView(brand, subtitle string, recent []RecentSession, onOpen func(id string)) *ui.Node {
	return newShellWelcomeNode(brand, subtitle, nil, recent, onOpen, nil)
}

func newShellWelcomeNode(
	brand, subtitle string,
	status state.Readonly[RunStatus],
	recent []RecentSession,
	onOpen func(id string),
	onSetup func(),
) *ui.Node {
	if brand == "" {
		brand = "Agent"
	}
	we := &welcomeEl{
		brand:    brand,
		subtitle: subtitle,
		status:   status,
		recent:   append([]RecentSession(nil), recent...),
		onOpen:   onOpen,
		onSetup:  onSetup,
		hovered:  -1,
	}
	we.node = ui.NewNode(we).SetDebugName("WelcomeView")
	return we.node
}

type welcomeEl struct {
	brand    string
	subtitle string
	status   state.Readonly[RunStatus]
	recent   []RecentSession
	onOpen   func(id string)
	onSetup  func()

	node       *ui.Node
	hovered    int
	setupHover bool
	setupRect  buffer.Rect
	recentRows []buffer.Rect
}

func (we *welcomeEl) Measure(_ *ui.MeasureCtx, availW, availH int) (int, int) {
	return max(12, availW), max(8, availH)
}

func (we *welcomeEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	we.setupRect = buffer.Rect{}
	we.recentRows = we.recentRows[:0]
	if r.Empty() {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	g := ComputeTapeGrid(r.W)
	x := r.X + g.PadX
	w := max(12, g.FrameW)

	var st RunStatus
	hasStatus := we.status != nil
	if hasStatus {
		st = we.status.Peek()
	}
	needsSetup := hasStatus && st.Model == "" && !st.Running && st.ConnState != "error" && st.ConnState != "reconnecting"

	markW, markH := widget.MeasureBrandMark(we.brand)
	sideBySide := markH == 3 && w >= markW+32
	heroH := markH
	if !sideBySide {
		heroH += 2
	}

	shownRecent := min(len(we.recent), 5)
	midH := 2 // quick-start 2 rows
	if needsSetup {
		midH = 3 // setup callout card
	} else if shownRecent > 0 {
		midH = 1 + shownRecent
	}

	// Total editorial block height: hero + 1 gap + 1 hairline + 1 gap + mid + (optional footer hint).
	extraHintH := 0
	if !needsSetup && shownRecent > 0 {
		extraHintH = 2 // 1 gap + 1 quick hint row
	}
	totalH := heroH + 3 + midH + extraHintH
	startY := r.Y + max(1, (r.H-totalH)*36/100)
	if startY+totalH > r.Bottom() {
		startY = max(r.Y, r.Bottom()-totalH)
	}
	y := startY

	// 1. 3-stop gradient architectural brand wordmark + telemetry meta.
	gw, gh := widget.DrawBrandMark(buf, x, y, w, we.brand, th)

	envParts := make([]string, 0, 4)
	if st.Workspace != "" {
		ws := st.Workspace
		if st.Branch != "" {
			ws += " (" + st.Branch + ")"
		}
		envParts = append(envParts, ws)
	}
	if st.Model != "" {
		envParts = append(envParts, st.Model)
	}
	if st.Mode != "" {
		envParts = append(envParts, st.Mode)
	}
	envLine := strings.Join(envParts, " · ")

	tagLine := strings.TrimSpace(we.subtitle)
	if tagLine == "" || strings.Contains(tagLine, "Ctrl+P") || strings.Contains(tagLine, "/ commands") {
		tagLine = ctx.T(i18n.KeyWelcomeTagline)
	}

	if sideBySide && gh == 3 {
		mx := x + gw + 4
		mw := max(0, x+w-mx)
		buf.DrawTextTrunc(mx, y+1, mw, tagLine, th.TextSecondary, color.None, 0)
		if envLine != "" {
			buf.DrawTextTrunc(mx, y+2, mw, envLine, th.TextMuted, color.None, 0)
		}
		y += gh
	} else {
		y += gh
		if y < r.Bottom() {
			y++
			buf.DrawTextTrunc(x, y, w, tagLine, th.TextSecondary, color.None, 0)
			y++
		}
		if envLine != "" && y < r.Bottom() {
			buf.DrawTextTrunc(x, y, w, envLine, th.TextMuted, color.None, 0)
			y++
		}
	}

	// 2. Quiet hairline separator spanning the full editorial stage.
	y++
	if y >= r.Bottom() {
		return
	}
	buf.DrawHLine(x, y, w, '─', th.Hairline, color.None)
	y += 2
	if y >= r.Bottom() {
		return
	}

	// 3. Context-sensitive center section: Setup onboarding / Recent sessions / Quick keys.
	if needsSetup {
		cardH := min(3, r.Bottom()-y)
		cardW := w
		card := buffer.Rect{X: x, Y: y, W: cardW, H: cardH}
		bg := th.Plane
		if we.setupHover {
			bg = th.Hover
		}
		widget.DrawRailSurface(buf, card, bg, th.Warning)
		we.setupRect = card
		if cardH >= 1 {
			badge := " /setup "
			bw := text.StringWidth(badge, mode)
			titleMax := max(8, cardW-bw-5)
			buf.DrawTextTrunc(x+3, y, titleMax, ctx.T(i18n.KeyWelcomeSetupTitle), th.TextPrimary, color.None, buffer.AttrBold)
			if cardW > bw+12 {
				buf.DrawText(x+cardW-bw-1, y, bw, badge, th.Warning, th.Float, buffer.AttrBold)
			}
		}
		if cardH >= 2 {
			buf.DrawTextTrunc(x+3, y+1, max(8, cardW-4), ctx.T(i18n.KeyWelcomeSetupBody), th.TextSecondary, color.None, 0)
		}
		return
	}

	if shownRecent > 0 {
		secW := min(w, 96)
		secTitle := ctx.T(i18n.KeyRecentSessions)
		buf.DrawTextTrunc(x, y, max(8, secW-12), secTitle, th.TextMuted, color.None, 0)
		allHint := "Ctrl+X s"
		if secW > text.StringWidth(secTitle, mode)+len(allHint)+4 {
			buf.DrawText(x+secW-len(allHint), y, len(allHint), allHint, th.TextMuted, color.None, 0)
		}
		y++
		for i := range shownRecent {
			if y >= r.Bottom() {
				break
			}
			rs := we.recent[i]
			rowR := buffer.Rect{X: x, Y: y, W: secW, H: 1}
			we.recentRows = append(we.recentRows, rowR)
			hov := we.hovered == i
			if hov {
				buf.FillRect(rowR, th.Hover)
			}
			glyphCol := th.Rail
			titleCol := th.TextSecondary
			var attr buffer.Attr
			if hov {
				glyphCol = th.Accent
				titleCol = th.TextPrimary
				attr = buffer.AttrBold
			}
			buf.DrawText(x, y, 2, "› ", glyphCol, color.None, attr)
			rightW := 0
			if rs.Updated != "" {
				uw := text.StringWidth(rs.Updated, mode)
				if secW > uw+14 {
					rightW = uw + 2
					buf.DrawText(x+secW-uw, y, uw, rs.Updated, th.TextMuted, color.None, 0)
				}
			}
			buf.DrawTextTrunc(x+2, y, max(6, secW-2-rightW), cleanInline(rs.Title), titleCol, color.None, attr)
			y++
		}
		y++
		if y < r.Bottom() {
			buf.DrawTextTrunc(x, y, min(w, 84), ctx.T(i18n.KeyWelcomeQuickHint), th.TextMuted, color.None, 0)
		}
		return
	}

	// Clean editorial 2-row keycap primer when workspace is fresh and ready.
	type primer struct {
		key  string
		desc string
	}
	row1 := []primer{
		{"/", ctx.T(i18n.KeyWelcomeCmdDesc)},
		{"@", ctx.T(i18n.KeyWelcomeFileDesc)},
		{"!", ctx.T(i18n.KeyWelcomeShellDesc)},
	}
	row2 := []primer{
		{"^T", ctx.T(i18n.KeyWelcomeThemeDesc)},
		{"^P", ctx.T(i18n.KeyWelcomePaletteDesc)},
		{"?", ctx.T(i18n.KeyWelcomeHelpDesc)},
	}
	paintRow := func(py int, items []primer) {
		if py >= r.Bottom() {
			return
		}
		cx := x
		colStep := max(16, min(26, w/3))
		for idx, it := range items {
			px := x + idx*colStep
			if px >= x+w-4 {
				break
			}
			kw := buf.DrawText(px, py, max(0, x+w-px), it.key, th.AccentSoft, color.None, buffer.AttrBold)
			cx = px + kw + 1
			buf.DrawTextTrunc(cx, py, max(0, min(colStep-kw-2, x+w-cx)), it.desc, th.TextMuted, color.None, 0)
		}
	}
	paintRow(y, row1)
	paintRow(y+1, row2)
}

func (we *welcomeEl) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	switch e := ev.(type) {
	case ui.MouseLeaveEvent:
		if we.hovered != -1 || we.setupHover {
			we.hovered = -1
			we.setupHover = false
			we.node.MarkDirty(ui.DirtyPaint)
		}
	case ui.MouseEvent:
		switch e.Kind {
		case input.MouseMove:
			sh := !we.setupRect.Empty() && we.setupRect.Contains(e.X, e.Y)
			hv := -1
			for i, rr := range we.recentRows {
				if rr.Contains(e.X, e.Y) {
					hv = i
					break
				}
			}
			if sh != we.setupHover || hv != we.hovered {
				we.setupHover = sh
				we.hovered = hv
				we.node.MarkDirty(ui.DirtyPaint)
			}
		case input.MousePress:
			if e.Button != input.ButtonLeft {
				return
			}
			if !we.setupRect.Empty() && we.setupRect.Contains(e.X, e.Y) && we.onSetup != nil {
				we.onSetup()
				ctx.StopPropagation()
				return
			}
			for i, rr := range we.recentRows {
				if rr.Contains(e.X, e.Y) && i < len(we.recent) && we.onOpen != nil {
					we.onOpen(we.recent[i].ID)
					ctx.StopPropagation()
					return
				}
			}
		}
	}
}
