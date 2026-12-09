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
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

const (
	maxInlineTodos  = 6
	maxQueueVisible = 3
)

// TodoStrip displays a compact 1-line inline checklist strip above the composer
// that expands up to 6 rows on click or Toggle(). When idle with all tasks
// completed it occupies 0 rows (zero idle chrome). When a run is active without
// incomplete tasks or active tool calls, it renders one quiet telemetry row
// (first-token wait or retry attempt + compact elapsed clock).
type TodoStrip struct {
	items    []TodoItem
	status   RunStatus
	expanded bool
	node     *ui.Node
}

// NewTodoStrip constructs a collapsible TodoStrip.
func NewTodoStrip() *TodoStrip {
	ts := &TodoStrip{}
	ts.node = ui.NewNode(ts).SetDebugName("TodoStrip")
	return ts
}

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

func (ts *TodoStrip) NeedsTick(_ time.Time) bool {
	return ts.status.Running && !ts.status.HasActiveTool && ts.Rows() > 0
}

func (ts *TodoStrip) Tick(_ time.Time) bool { return ts.NeedsTick(time.Time{}) }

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

// Rows returns the exact row height currently required by the strip (0 when quiet/idle).
func (ts *TodoStrip) Rows() int {
	if len(ts.items) > 0 {
		done, active, pending, _ := ts.summarize()
		if ts.expanded {
			return 1 + min(len(ts.items), maxInlineTodos)
		}
		if active > 0 || pending > 0 || (ts.status.Running && done < len(ts.items)) {
			return 1
		}
	}
	if ts.status.Running && !ts.status.HasActiveTool && (ts.status.Phase == "requesting" || ts.status.Phase == "retrying") {
		return 1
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
	th := ctx.Theme
	mode := ctx.Buf.WidthMode()
	done, active, pending, focus := ts.summarize()
	showTodos := len(ts.items) > 0 && (ts.expanded || active > 0 || pending > 0 || (ts.status.Running && done < len(ts.items)))
	if !showTodos {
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
		dotCol := widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
		ctx.Buf.DrawText(r.X, r.Y, 2, "● ", dotCol, color.None, 0)
		right := formatCompactDuration(ts.status.Elapsed)
		textW := max(0, r.W-2)
		if right != "" {
			rw := text.StringWidth(right, mode)
			if rw+6 < textW {
				ctx.Buf.DrawText(r.Right()-rw, r.Y, rw, right, th.TextMuted, color.None, 0)
				textW -= rw + 2
			}
		}
		ctx.Buf.DrawTextTrunc(r.X+2, r.Y, textW, msg, th.TextMuted, color.None, 0)
		return
	}

	caret := "▸"
	if ts.expanded {
		caret = "▾"
	}
	var hdr string
	if strings.HasPrefix(ctx.Locale.ID, "zh") {
		hdr = fmt.Sprintf("%s %d/%d", caret, done, len(ts.items))
		if focus != "" {
			hdr += " " + focus
		}
	} else {
		hdr = fmt.Sprintf("%s tasks %d/%d", caret, done, len(ts.items))
		if focus != "" {
			hdr += " · " + focus
		}
	}
	right := ""
	if ts.status.Running && !ts.status.HasActiveTool {
		right = formatCompactDuration(ts.status.Elapsed)
	}
	textW := r.W
	if right != "" {
		rw := text.StringWidth(right, mode)
		if rw+6 < textW {
			ctx.Buf.DrawText(r.Right()-rw, r.Y, rw, right, th.TextMuted, color.None, 0)
			textW -= rw + 2
		}
	}
	ctx.Buf.DrawTextTrunc(r.X, r.Y, textW, hdr, th.TextSecondary, color.None, 0)
	if !ts.expanded {
		return
	}
	shown := min(len(ts.items), min(maxInlineTodos, r.H-1))
	for i := range shown {
		it := ts.items[i]
		mark, col := "○ ", th.TextMuted
		switch it.Status {
		case "completed":
			mark, col = "✓ ", th.Success
		case "in_progress":
			mark, col = "● ", th.Accent
		}
		ctx.Buf.DrawText(r.X+2, r.Y+1+i, 2, mark, col, color.None, 0)
		ctx.Buf.DrawTextTrunc(r.X+4, r.Y+1+i, max(0, r.W-4), cleanInline(it.Content), th.TextSecondary, color.None, 0)
	}
}

func (ts *TodoStrip) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress && me.Button == input.ButtonLeft && len(ts.items) > 0 {
		ts.Toggle()
		ctx.StopPropagation()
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
	return availW, min(len(qs.items), maxQueueVisible)
}

func (qs *QueueStrip) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || len(qs.items) == 0 {
		return
	}
	th := ctx.Theme
	mode := ctx.Buf.WidthMode()
	btnLbl := "[" + ctx.T(i18n.KeyWithdraw) + "]"
	btnW := text.StringWidth(btnLbl, mode)
	shown := min(len(qs.items), min(maxQueueVisible, r.H))
	for i := range shown {
		it := qs.items[i]
		y := r.Y + i
		tag := "↳ " + ctx.T(i18n.KeyFollowUp)
		col := th.TextSecondary
		if it.Steer {
			tag = "» " + ctx.T(i18n.KeySteer)
			col = th.Accent
		}
		textW := max(0, r.W-btnW-2)
		ctx.Buf.DrawTextTrunc(r.X, y, textW, tag+" · "+cleanInline(it.Text), col, color.None, 0)
		if r.W > btnW+6 {
			bx := r.Right() - btnW
			ctx.Buf.DrawText(bx, y, btnW, btnLbl, th.TextMuted, color.None, 0)
			if id := qs.WithdrawHitID(i); id != 0 {
				ctx.Buf.RegisterHit(buffer.Rect{X: bx, Y: y, W: btnW, H: 1}, id)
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

// WelcomeView renders a clean, minimal blank-session landing view with recent sessions.
func WelcomeView(brand, subtitle string, recent []RecentSession, onOpen func(id string)) *ui.Node {
	if brand == "" {
		brand = "Agent"
	}
	col := widget.VStack(
		widget.Text(brand).Bold().Tone(widget.ToneAccent).Node(),
	).Gap(1).Padding(layout.PadXY(3, 2)).SetDebugName("WelcomeView")
	if subtitle != "" {
		col.Add(widget.Text(subtitle).Dim().Node())
	}
	if len(recent) > 0 {
		col.Add(widget.Divider(false))
		for i, rs := range recent {
			if i >= 5 {
				break
			}
			sess := rs
			lbl := sess.Title
			if sess.Updated != "" {
				lbl += "  " + sess.Updated
			}
			col.Add(widget.Button(lbl, func() {
				if onOpen != nil {
					onOpen(sess.ID)
				}
			}).Ghost().Node())
		}
	}
	return col
}
