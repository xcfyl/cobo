package cobotui

import (
	"fmt"
	"strings"
	"time"

	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

const (
	maxQueueVisible = 3
	maxInlineTodos  = 6
)

// SetWorkspaceTrust updates the cached trust status for the active workspace
// (used by refreshSessionMeta, /trust, and headless tests).
func (r *Root) SetWorkspaceTrust(st app.WorkspaceTrust) {
	if st.Workspace != "" && r.wsTrust.Workspace != "" && st.Workspace != r.wsTrust.Workspace {
		r.trustDismissed = false
	}
	r.wsTrust = st
	if st.Trusted || !st.HasProject {
		r.trustDismissed = false
	}
}

func (r *Root) showTrustStrip() bool {
	return r.wsTrust.HasProject && !r.wsTrust.Trusted && !r.trustDismissed
}

func (r *Root) hasActiveTool() bool {
	if r.state == nil {
		return false
	}
	for _, tr := range r.state.Snap.Tools {
		if tr.State == "running" || tr.State == "pending" {
			return true
		}
	}
	return false
}

func parseRunTimestamp(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
	} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts
		}
	}
	return time.Time{}
}

func (r *Root) runElapsed(now time.Time) time.Duration {
	if r.state == nil {
		return 0
	}
	ar := r.state.ActiveRun()
	if ar == nil || ar.State == "waiting" {
		return 0
	}
	if now.IsZero() {
		now = time.Now()
	}
	start := r.activeRunStart
	if start.IsZero() {
		start = parseRunTimestamp(ar.Started)
	}
	if start.IsZero() {
		start = parseRunTimestamp(ar.Created)
	}
	if start.IsZero() {
		return 0
	}
	d := now.Sub(start)
	if d < 0 {
		return 0
	}
	return d
}

func formatElapsedCompact(d time.Duration) string {
	secs := int(d.Seconds())
	if secs < 1 {
		return ""
	}
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	rem := secs % 60
	if mins < 60 {
		return fmt.Sprintf("%dm%02ds", mins, rem)
	}
	hrs := mins / 60
	return fmt.Sprintf("%dh%02dm", hrs, mins%60)
}

func summarizeTodos(items []app.TodoItem) (done, active, pending int, focus string) {
	for _, td := range items {
		switch td.Status {
		case "completed":
			done++
		case "in_progress":
			active++
			if focus == "" {
				focus = CleanText(td.Content)
			}
		case "pending":
			pending++
		}
	}
	if focus == "" {
		for _, td := range items {
			if td.Status == "pending" {
				focus = CleanText(td.Content)
				break
			}
		}
	}
	return done, active, pending, focus
}

func (r *Root) pendingQueueCount() int {
	if r.state == nil {
		return 0
	}
	return len(r.state.Snap.PendingInputs)
}

// todoLiveStripRows returns how many lines the inline live-status / todo strip needs.
// Stays strictly 0 when idle with no incomplete todos (zero idle chrome) and never
// duplicates an active tool row when no todos are present.
func (r *Root) todoLiveStripRows() int {
	if r.state == nil {
		return 0
	}
	todos := r.state.Snap.Todos
	if len(todos) > 0 {
		done, active, pending, _ := summarizeTodos(todos)
		if r.todosExpanded {
			return 1 + min(maxInlineTodos, len(todos))
		}
		if active > 0 || pending > 0 || (r.state.ActiveRun() != nil && done < len(todos)) {
			return 1
		}
	}
	ar := r.state.ActiveRun()
	if ar != nil && ar.State != "waiting" && !r.hasActiveTool() {
		p := r.state.Snap.Partial
		if p.Phase == "retrying" || (p.Phase == "requesting" && strings.TrimSpace(p.Text) == "") {
			return 1
		}
	}
	return 0
}

func (r *Root) queueStripRows() int {
	n := r.pendingQueueCount()
	if n == 0 {
		return 0
	}
	return min(maxQueueVisible, n)
}

func (r *Root) aboveDockStripHeight(availH int) int {
	if availH < 8 {
		return 0
	}
	h := 0
	if r.showTrustStrip() {
		h++
	}
	h += r.todoLiveStripRows()
	h += r.queueStripRows()
	// Always keep generous breathing room for transcript feed.
	maxStrip := max(0, availH/3)
	return min(h, maxStrip)
}

func (r *Root) paintAboveDockStrips(ctx *scene.Context, area buffer.Rect, g tapeGrid) {
	if area.Empty() {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	y := area.Y
	endY := area.Bottom()

	// 1. Untrusted project config gentle non-blocking banner.
	if r.showTrustStrip() && y < endY {
		rowR := buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}
		b.FillRect(rowR, t.Float)
		b.SetRune(g.padX, y, '▎', t.Warning, color.None, 0)
		dismissLbl := " × "
		dw := text.StringWidth(dismissLbl, mode)
		msg := "已跳过未信任的项目配置（.cobo / .mcp.json）· 点击或 /trust 启用"
		if g.frameW < 56 {
			msg = "未信任 .cobo 配置 · /trust 启用"
		}
		msgW := max(0, g.frameW-2-dw)
		b.DrawTextTrunc(g.padX+2, y, msgW, "⚠ "+msg, t.Warning, color.None, 0)
		b.RegisterHit(buffer.Rect{X: g.padX, Y: y, W: max(1, g.frameW-dw), H: 1}, r.hitTrustOpen)
		if g.frameW > dw+8 {
			dx := g.padX + g.frameW - dw
			b.DrawText(dx, y, dw, dismissLbl, t.TextMuted, color.None, 0)
			b.RegisterHit(buffer.Rect{X: dx, Y: y, W: dw, H: 1}, r.hitTrustDismiss)
		}
		y++
	}

	// 2. Inline live status / expandable Todo checklist.
	if want := r.todoLiveStripRows(); want > 0 && y < endY {
		todos := r.state.Snap.Todos
		if len(todos) > 0 {
			done, active, _, focus := summarizeTodos(todos)
			total := len(todos)
			caret := "▸"
			if r.todosExpanded {
				caret = "▾"
			}
			icon, iCol := "○ ", t.TextSecondary
			if active > 0 {
				icon, iCol = "● ", widget.PulseColor(ctx.Now, t.Accent, t.TextMuted)
			} else if done == total {
				icon, iCol = "✓ ", t.Success
			}
			rightLbl := ""
			if el := formatElapsedCompact(r.runElapsed(ctx.Now)); el != "" {
				rightLbl = el + " · "
			}
			if g.frameW >= 54 {
				rightLbl += "Ctrl+X u " + caret
			} else {
				rightLbl += caret
			}
			rw := text.StringWidth(rightLbl, mode) + 1
			rowR := buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}
			b.FillRect(rowR, t.Plane)
			b.RegisterHit(rowR, r.hitTodoStrip)
			cx := g.padX + 1
			cx += b.DrawText(cx, y, 2, icon, iCol, color.None, 0)
			cnt := fmt.Sprintf("%d/%d ", done, total)
			cx += b.DrawText(cx, y, len(cnt), cnt, t.TextPrimary, color.None, buffer.AttrBold)
			if focus != "" && g.padX+g.frameW-rw > cx+2 {
				b.DrawTextTrunc(cx, y, max(0, g.padX+g.frameW-rw-cx), focus, t.TextSecondary, color.None, 0)
			}
			if g.frameW > rw+10 {
				b.DrawText(g.padX+g.frameW-rw+1, y, rw-1, rightLbl, t.TextMuted, color.None, 0)
			}
			y++
			if r.todosExpanded {
				shown := 0
				for i, td := range todos {
					if y >= endY || shown >= maxInlineTodos {
						break
					}
					mark, mCol, txtCol := "○ ", t.TextMuted, t.TextSecondary
					switch td.Status {
					case "in_progress":
						mark, mCol, txtCol = "● ", t.AccentSoft, t.TextPrimary
					case "completed":
						mark, mCol, txtCol = "✓ ", t.Success, t.TextMuted
					case "cancelled":
						mark, mCol, txtCol = "✕ ", t.TextMuted, t.TextMuted
					}
					itemR := buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}
					b.FillRect(itemR, t.Plane)
					b.RegisterHit(itemR, r.hitTodoStrip)
					b.DrawText(g.padX+3, y, 2, mark, mCol, color.None, 0)
					line := CleanText(td.Content)
					if shown == maxInlineTodos-1 && i < len(todos)-1 {
						line = fmt.Sprintf("… 还有 %d 项（Ctrl+B 查看全部）", len(todos)-i)
						txtCol = t.TextMuted
					}
					b.DrawTextTrunc(g.padX+5, y, max(0, g.frameW-6), line, txtCol, color.None, 0)
					y++
					shown++
				}
			}
		} else {
			// Quiet wait/retry phase telemetry when no tool row is active.
			p := r.state.Snap.Partial
			dotCol := widget.PulseColor(ctx.Now, t.Accent, t.TextMuted)
			msg := "等待模型首字…"
			if p.Phase == "retrying" {
				dotCol = t.Warning
				msg = fmt.Sprintf("连接波动，第 %d 次重试中…", max(1, p.Attempt))
			}
			el := formatElapsedCompact(r.runElapsed(ctx.Now))
			rowR := buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}
			b.FillRect(rowR, t.Plane)
			b.DrawText(g.padX+1, y, 2, "● ", dotCol, color.None, 0)
			ew := 0
			if el != "" {
				ew = text.StringWidth(el, mode) + 2
			}
			b.DrawTextTrunc(g.padX+3, y, max(0, g.frameW-3-ew), msg, t.TextSecondary, color.None, 0)
			if el != "" && g.frameW > ew+12 {
				b.DrawText(g.padX+g.frameW-ew+1, y, ew-1, el, t.TextMuted, color.None, 0)
			}
			y++
		}
	}

	// 3. Pending queued followup / steering inputs with one-click [撤回].
	if r.state != nil && len(r.state.Snap.PendingInputs) > 0 && y < endY {
		pending := r.state.Snap.PendingInputs
		showN := min(maxQueueVisible, len(pending))
		for i := 0; i < showN && y < endY; i++ {
			pi := pending[i]
			rowR := buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}
			b.FillRect(rowR, t.Float)
			tag, tagCol := "↳ 追问  ", t.AccentSoft
			barCol := t.Accent
			if pi.Kind == "steering" {
				tag, tagCol = "» 转向  ", t.Warning
				barCol = t.Warning
			}
			b.SetRune(g.padX, y, '▎', barCol, color.None, 0)
			actionLbl := "[撤回]"
			if i == showN-1 && len(pending) > showN {
				actionLbl = fmt.Sprintf("+%d [撤回]", len(pending)-showN)
			}
			aw := text.StringWidth(actionLbl, mode) + 1
			cx := g.padX + 2
			tw := text.StringWidth(tag, mode)
			cx += b.DrawText(cx, y, min(tw, max(0, g.frameW-2-aw)), tag, tagCol, color.None, buffer.AttrBold)
			snip := singleLineSnippet(CleanText(pi.Text), max(8, g.padX+g.frameW-aw-cx-1))
			if snip == "" && len(pi.Attachments) > 0 {
				snip = fmt.Sprintf("[%d 张图片]", len(pi.Attachments))
			}
			b.DrawTextTrunc(cx, y, max(0, g.padX+g.frameW-aw-cx-1), snip, t.TextPrimary, color.None, 0)
			if g.frameW > aw+10 {
				ax := g.padX + g.frameW - aw
				b.DrawText(ax, y, aw, actionLbl, t.TextMuted, color.None, 0)
				b.RegisterHit(buffer.Rect{X: ax, Y: y, W: aw, H: 1}, r.queueWithdrawBase+uint32(i))
			}
			y++
		}
	}
}
