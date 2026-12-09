package agentkit

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// TodoStrip displays a compact 1-line inline checklist strip above the composer
// that expands up to 6 rows on click or Toggle().
type TodoStrip struct {
	items    []TodoItem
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

func (ts *TodoStrip) Toggle() bool {
	ts.expanded = !ts.expanded
	ts.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
	return ts.expanded
}

func (ts *TodoStrip) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	if len(ts.items) == 0 {
		return availW, 0
	}
	if ts.expanded {
		return availW, 1 + min(len(ts.items), 6)
	}
	return availW, 1
}

func (ts *TodoStrip) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || len(ts.items) == 0 {
		return
	}
	th := ctx.Theme
	done := 0
	focus := ""
	for _, it := range ts.items {
		if it.Status == "completed" {
			done++
		} else if it.Status == "in_progress" && focus == "" {
			focus = cleanInline(it.Content)
		}
	}
	caret := "▸"
	if ts.expanded {
		caret = "▾"
	}
	hdr := fmt.Sprintf("%s tasks %d/%d", caret, done, len(ts.items))
	if focus != "" {
		hdr += " · " + focus
	}
	ctx.Buf.DrawTextTrunc(r.X, r.Y, r.W, hdr, th.TextSecondary, color.None, 0)
	if !ts.expanded {
		return
	}
	shown := min(len(ts.items), min(6, r.H-1))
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
	if me, ok := ev.(ui.MouseEvent); ok && me.Kind == input.MousePress && me.Button == input.ButtonLeft {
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

func (qs *QueueStrip) SetItems(items []QueuedInput) {
	qs.items = append(qs.items[:0], items...)
	qs.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

func (qs *QueueStrip) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return availW, min(len(qs.items), 3)
}

func (qs *QueueStrip) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || len(qs.items) == 0 {
		return
	}
	th := ctx.Theme
	btnLbl := "[" + ctx.T(i18n.KeyWithdraw) + "]"
	shown := min(len(qs.items), min(3, r.H))
	for i := range shown {
		it := qs.items[i]
		y := r.Y + i
		tag := "↳ " + ctx.T(i18n.KeyFollowUp)
		col := th.TextSecondary
		if it.Steer {
			tag = "» " + ctx.T(i18n.KeySteer)
			col = th.Accent
		}
		textW := max(0, r.W-len(btnLbl)-2)
		ctx.Buf.DrawTextTrunc(r.X, y, textW, tag+" · "+cleanInline(it.Text), col, color.None, 0)
		if r.W > len(btnLbl)+6 {
			ctx.Buf.DrawText(r.Right()-len(btnLbl), y, len(btnLbl), btnLbl, th.TextMuted, color.None, 0)
		}
	}
}

func (qs *QueueStrip) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft || qs.onWithdraw == nil {
		return
	}
	row := me.Y - qs.node.ContentRect().Y
	if row >= 0 && row < min(len(qs.items), 3) {
		qs.onWithdraw(qs.items[row])
		ctx.StopPropagation()
	}
}

// TrustBanner constructs a non-blocking warning strip for untrusted workspace configs.
func TrustBanner(loc i18n.Bundle, onTrust, onDismiss func()) *ui.Node {
	return widget.Banner(loc.T(i18n.KeyTrustBanner), widget.ToneWarning, loc.T(i18n.KeyTrustAction), onTrust, onDismiss)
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
	barW := min(10, max(0, r.W-len(label)-2))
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
		col.Add(widget.Divider(false, "Recent"))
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
