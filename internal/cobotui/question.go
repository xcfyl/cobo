package cobotui

import (
	"encoding/json"
	"fmt"
	"strings"

	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

const (
	maxQuestionTabs = 5 // up to 4 questions + 1 confirm summary tab
	maxQuestionRows = 8 // max clickable option rows painted inside one dock frame
)

type parsedQuestion struct {
	Question    string   `json:"question"`
	Options     []string `json:"options"`
	MultiSelect bool     `json:"multiSelect"`
	AllowCustom *bool    `json:"allowCustom"`
}

func (q parsedQuestion) customAllowed() bool {
	return q.AllowCustom == nil || *q.AllowCustom
}

func isRecommendedOption(opt string) bool {
	low := strings.ToLower(opt)
	return strings.Contains(low, "(recommended)") || strings.Contains(low, "（推荐）") || strings.Contains(opt, "[推荐]")
}

type questionAnswerState struct {
	cursor   int          // 0..len(options)-1, or len(options) for custom row
	scroll   int          // first visible option index
	chosen   int          // single-select confirmed index (-1 if none)
	selected map[int]bool // multi-select checked option indices
	custom   *edit.Buffer
}

// questionCard manages interactive state for multi-question / multi-select ask_user pauses.
type questionCard struct {
	approvalID string
	questions  []parsedQuestion
	answers    []questionAnswerState
	step       int // 0..len(questions)-1, or len(questions) for confirm summary (multi-question only)
	lastVis    int // visible option slots from last paint
}

func newQuestionCard(appr *app.Approval) *questionCard {
	if !isQuestionApproval(appr) {
		return nil
	}
	var doc struct {
		Questions []parsedQuestion `json:"questions"`
	}
	if json.Unmarshal(appr.Args, &doc) != nil || len(doc.Questions) == 0 {
		// Graceful fallback for malformed/minimal question payload.
		doc.Questions = []parsedQuestion{{
			Question: appr.Reason,
			Options:  []string{"采用推荐方案继续"},
		}}
	}
	if len(doc.Questions) > 4 {
		doc.Questions = doc.Questions[:4]
	}
	ans := make([]questionAnswerState, len(doc.Questions))
	for i, q := range doc.Questions {
		initCursor := 0
		for oi, opt := range q.Options {
			if isRecommendedOption(opt) {
				initCursor = oi
				break
			}
		}
		ans[i] = questionAnswerState{
			cursor:   initCursor,
			chosen:   -1,
			selected: make(map[int]bool),
			custom:   edit.NewBuffer(),
		}
	}
	return &questionCard{
		approvalID: appr.ID,
		questions:  doc.Questions,
		answers:    ans,
		lastVis:    4,
	}
}

func (qc *questionCard) isMultiQuestion() bool {
	return len(qc.questions) > 1
}

func (qc *questionCard) onSummary() bool {
	return qc.isMultiQuestion() && qc.step == len(qc.questions)
}

func (qc *questionCard) totalTabs() int {
	if qc.isMultiQuestion() {
		return len(qc.questions) + 1
	}
	return 1
}

func (qc *questionCard) rowCount(qi int) int {
	q := qc.questions[qi]
	n := len(q.Options)
	if q.customAllowed() {
		n++
	}
	return max(1, n)
}

func (qc *questionCard) isCustomRow(qi, idx int) bool {
	return qc.questions[qi].customAllowed() && idx == len(qc.questions[qi].Options)
}

func (qc *questionCard) answered(qi int) bool {
	q := qc.questions[qi]
	a := qc.answers[qi]
	if strings.TrimSpace(a.custom.Text()) != "" {
		return true
	}
	if q.MultiSelect {
		for _, on := range a.selected {
			if on {
				return true
			}
		}
		return false
	}
	return a.chosen >= 0 && a.chosen < len(q.Options)
}

func (qc *questionCard) answerText(qi int) string {
	q := qc.questions[qi]
	a := qc.answers[qi]
	custom := strings.TrimSpace(a.custom.Text())
	if q.MultiSelect {
		var parts []string
		for oi, opt := range q.Options {
			if a.selected[oi] {
				parts = append(parts, opt)
			}
		}
		if custom != "" {
			parts = append(parts, custom)
		}
		if len(parts) > 0 {
			return strings.Join(parts, "; ")
		}
		if a.cursor >= 0 && a.cursor < len(q.Options) {
			return q.Options[a.cursor]
		}
		return ""
	}
	if a.chosen >= 0 && a.chosen < len(q.Options) {
		if custom != "" {
			return q.Options[a.chosen] + " (" + custom + ")"
		}
		return q.Options[a.chosen]
	}
	if custom != "" {
		return custom
	}
	if a.cursor >= 0 && a.cursor < len(q.Options) {
		return q.Options[a.cursor]
	}
	return ""
}

// formatSubmission produces the crisp note delivered back to ask_user.
func (qc *questionCard) formatSubmission() string {
	if !qc.isMultiQuestion() {
		return qc.answerText(0)
	}
	var b strings.Builder
	for i, q := range qc.questions {
		ans := qc.answerText(i)
		if ans == "" {
			ans = "(skipped)"
		}
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "Q%d: %s\nA%d: %s", i+1, strings.TrimSpace(q.Question), i+1, ans)
	}
	return b.String()
}

func (qc *questionCard) ensureVisible(qi, vis int) {
	if vis <= 0 {
		vis = 1
	}
	a := &qc.answers[qi]
	total := qc.rowCount(qi)
	if a.cursor < 0 {
		a.cursor = 0
	}
	if a.cursor >= total {
		a.cursor = total - 1
	}
	if a.cursor < a.scroll {
		a.scroll = a.cursor
	}
	if a.cursor >= a.scroll+vis {
		a.scroll = a.cursor - vis + 1
	}
	maxScroll := max(0, total-vis)
	if a.scroll > maxScroll {
		a.scroll = maxScroll
	}
	if a.scroll < 0 {
		a.scroll = 0
	}
}

func (qc *questionCard) desiredHeight(availH int) int {
	// rule(1) + header(1) + optional tabbar(1) + question(1-2) + options(2..6) + hint(1)
	extra := 0
	if qc.isMultiQuestion() {
		extra = 1
	}
	rows := 4
	if qc.onSummary() {
		rows = max(3, len(qc.questions)+1)
	} else if qc.step < len(qc.questions) {
		rows = min(6, max(2, qc.rowCount(qc.step)))
	}
	want := 1 + 1 + extra + 2 + rows + 1
	capH := min(16, max(8, availH*3/5))
	return min(capH, max(7, want))
}

func (r *Root) ensureQuestionCard(appr *app.Approval) *questionCard {
	if !isQuestionApproval(appr) {
		r.qCard = nil
		return nil
	}
	if r.qCard == nil || r.qCard.approvalID != appr.ID {
		r.qCard = newQuestionCard(appr)
	}
	return r.qCard
}

func (r *Root) submitQuestionAnswer(ctx *scene.Context, appr *app.Approval, note string) {
	if r.approvalSending || r.client == nil {
		return
	}
	r.approvalSending = true
	id := appr.ID
	go func() {
		_, err := r.client.AnswerApproval(r.appCtx, id, app.ApprovalAnswer{
			Approve: true,
			Scope:   "allow_once",
			Note:    strings.TrimSpace(note),
		})
		ctx.Post(func(c *scene.Context) {
			r.approvalSending = false
			if err != nil {
				c.ShowToast("提交回答失败："+err.Error(), scene.ToastError)
				return
			}
			r.qCard = nil
			c.ShowToast("已提交回答", scene.ToastOK)
		})
	}()
}

func (r *Root) handleQuestionKey(ctx *scene.Context, appr *app.Approval, ev input.KeyEvent) bool {
	qc := r.ensureQuestionCard(appr)
	if qc == nil || r.approvalSending {
		return true
	}
	if ev.Code == input.KeyEscape {
		r.sendApprovalCancel(ctx, appr)
		return true
	}
	if ev.Code == input.KeyText && ev.Mod == input.ModCtrl && strings.EqualFold(ev.Text, "s") {
		r.submitQuestionAnswer(ctx, appr, qc.formatSubmission())
		return true
	}
	if ev.Code == input.KeyTab && qc.isMultiQuestion() {
		if ev.Mod&input.ModShift != 0 {
			qc.step = (qc.step + qc.totalTabs() - 1) % qc.totalTabs()
		} else {
			qc.step = (qc.step + 1) % qc.totalTabs()
		}
		return true
	}
	if qc.onSummary() {
		switch ev.Code {
		case input.KeyLeft, input.KeyUp:
			qc.step = len(qc.questions) - 1
		case input.KeyEnter:
			r.submitQuestionAnswer(ctx, appr, qc.formatSubmission())
		case input.KeyText:
			if ev.Mod == 0 && len(ev.Text) == 1 && ev.Text[0] >= '1' && int(ev.Text[0]-'1') < len(qc.questions) {
				qc.step = int(ev.Text[0] - '1')
			}
		}
		return true
	}

	qi := qc.step
	q := qc.questions[qi]
	a := &qc.answers[qi]
	inCustom := qc.isCustomRow(qi, a.cursor)
	total := qc.rowCount(qi)

	advanceStep := func() {
		if !qc.isMultiQuestion() {
			r.submitQuestionAnswer(ctx, appr, qc.formatSubmission())
			return
		}
		for next := qi + 1; next < len(qc.questions); next++ {
			if !qc.answered(next) {
				qc.step = next
				return
			}
		}
		qc.step = len(qc.questions) // confirm summary tab
	}

	switch ev.Code {
	case input.KeyUp:
		a.cursor = (a.cursor + total - 1) % total
		qc.ensureVisible(qi, qc.lastVis)
	case input.KeyDown:
		a.cursor = (a.cursor + 1) % total
		qc.ensureVisible(qi, qc.lastVis)
	case input.KeyLeft:
		if inCustom && !a.custom.Empty() {
			a.custom.MoveLeft(false)
		} else if qc.isMultiQuestion() {
			qc.step = (qc.step + qc.totalTabs() - 1) % qc.totalTabs()
		}
	case input.KeyRight:
		if inCustom && !a.custom.Empty() {
			a.custom.MoveRight(false)
		} else if qc.isMultiQuestion() {
			qc.step = (qc.step + 1) % qc.totalTabs()
		}
	case input.KeyBackspace:
		if inCustom {
			a.custom.Backspace(ctx.Now)
		}
	case input.KeyEnter:
		if q.MultiSelect {
			if !inCustom && !qc.answered(qi) {
				a.selected[a.cursor] = true
			}
			advanceStep()
		} else if inCustom {
			if strings.TrimSpace(a.custom.Text()) == "" {
				ctx.ShowToast("请输入回答内容，或按 ↑ 选择预设选项", scene.ToastInfo)
				return true
			}
			a.chosen = -1
			advanceStep()
		} else {
			a.chosen = a.cursor
			advanceStep()
		}
	case input.KeyText:
		if ev.Mod != 0 {
			return true
		}
		if ev.Text == " " && q.MultiSelect && !inCustom {
			a.selected[a.cursor] = !a.selected[a.cursor]
			return true
		}
		if len(ev.Text) == 1 && ev.Text[0] >= '1' && ev.Text[0] <= '6' && (!inCustom || a.custom.Empty()) {
			idx := int(ev.Text[0] - '1')
			if idx < len(q.Options) {
				a.cursor = idx
				qc.ensureVisible(qi, qc.lastVis)
				if q.MultiSelect {
					a.selected[idx] = !a.selected[idx]
				} else {
					a.chosen = idx
					advanceStep()
				}
				return true
			}
			if q.customAllowed() && idx == len(q.Options) {
				a.cursor = idx
				qc.ensureVisible(qi, qc.lastVis)
				return true
			}
		}
		if q.customAllowed() {
			a.cursor = len(q.Options)
			qc.ensureVisible(qi, qc.lastVis)
			a.custom.Insert(ev.Text, ctx.Now)
		}
	}
	return true
}

func (r *Root) handleQuestionMouse(ctx *scene.Context, appr *app.Approval, ev input.MouseEvent, hitID uint32) bool {
	qc := r.ensureQuestionCard(appr)
	if qc == nil || r.approvalSending {
		return false
	}
	if !qc.onSummary() {
		qi := qc.step
		a := &qc.answers[qi]
		switch ev.Kind {
		case input.MouseWheelUp:
			if a.scroll > 0 {
				a.scroll--
			}
			return true
		case input.MouseWheelDown:
			maxScroll := max(0, qc.rowCount(qi)-max(1, qc.lastVis))
			if a.scroll < maxScroll {
				a.scroll++
			}
			return true
		}
	}
	if ev.Kind != input.MousePress || ev.Button != input.ButtonLeft {
		return false
	}
	if hitID >= r.qTabBase && hitID < r.qTabBase+maxQuestionTabs {
		idx := int(hitID - r.qTabBase)
		if idx < qc.totalTabs() {
			qc.step = idx
			return true
		}
	}
	if hitID >= r.qOptBase && hitID < r.qOptBase+maxQuestionRows {
		slot := int(hitID - r.qOptBase)
		if qc.onSummary() {
			if slot == len(qc.questions) {
				r.submitQuestionAnswer(ctx, appr, qc.formatSubmission())
			} else if slot < len(qc.questions) {
				qc.step = slot
			}
			return true
		}
		qi := qc.step
		q := qc.questions[qi]
		a := &qc.answers[qi]
		idx := a.scroll + slot
		if idx < qc.rowCount(qi) {
			a.cursor = idx
			if qc.isCustomRow(qi, idx) {
				return true
			}
			if q.MultiSelect {
				a.selected[idx] = !a.selected[idx]
			} else {
				a.chosen = idx
				if !qc.isMultiQuestion() {
					r.submitQuestionAnswer(ctx, appr, qc.formatSubmission())
				} else if qi+1 < len(qc.questions) {
					qc.step = qi + 1
				} else {
					qc.step = len(qc.questions)
				}
			}
			return true
		}
	}
	return false
}

func (r *Root) paintQuestionDock(ctx *scene.Context, appr *app.Approval, area buffer.Rect, g tapeGrid) {
	qc := r.ensureQuestionCard(appr)
	if qc == nil || area.Empty() {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()

	b.FillRect(area, t.Plane)
	b.DrawHLine(g.padX, area.Y, g.frameW, '─', t.Accent, color.None)

	y := area.Y + 1
	// Header row
	hdr := "需要澄清"
	if qc.isMultiQuestion() {
		done := 0
		for i := range qc.questions {
			if qc.answered(i) {
				done++
			}
		}
		hdr = fmt.Sprintf("需要澄清（已答 %d/%d）", done, len(qc.questions))
	}
	hx := g.padX
	hx += b.DrawText(hx, y, 2, "? ", t.Accent, color.None, buffer.AttrBold)
	hx += b.DrawTextTrunc(hx, y, max(0, g.padX+g.frameW-hx), hdr, t.TextPrimary, color.None, buffer.AttrBold)
	if r.approvalSending && g.padX+g.frameW-hx > 8 {
		b.DrawTextTrunc(g.padX+g.frameW-8, y, 8, "提交中…", t.TextMuted, color.None, 0)
	}
	y++

	// Multi-question step tab bar
	if qc.isMultiQuestion() && y < area.Bottom()-2 {
		tx := g.padX
		for i := range qc.questions {
			mark := "○"
			fg := t.TextMuted
			if qc.answered(i) {
				mark = "✓"
				fg = t.Success
			}
			var attr buffer.Attr
			if qc.step == i {
				fg = t.AccentSoft
				attr = buffer.AttrBold
			}
			lbl := fmt.Sprintf(" %s Q%d ", mark, i+1)
			lw := text.StringWidth(lbl, mode)
			if tx+lw > g.padX+g.frameW {
				break
			}
			if qc.step == i {
				b.FillRect(buffer.Rect{X: tx, Y: y, W: lw, H: 1}, t.Selected)
			}
			b.DrawText(tx, y, lw, lbl, fg, color.None, attr)
			b.RegisterHit(buffer.Rect{X: tx, Y: y, W: lw, H: 1}, r.qTabBase+uint32(i))
			tx += lw + 1
		}
		sumLbl := " 确认提交 "
		sw := text.StringWidth(sumLbl, mode)
		if tx+sw <= g.padX+g.frameW {
			fg := t.TextSecondary
			var attr buffer.Attr
			if qc.onSummary() {
				b.FillRect(buffer.Rect{X: tx, Y: y, W: sw, H: 1}, t.Selected)
				fg = t.AccentSoft
				attr = buffer.AttrBold
			}
			b.DrawText(tx, y, sw, sumLbl, fg, color.None, attr)
			b.RegisterHit(buffer.Rect{X: tx, Y: y, W: sw, H: 1}, r.qTabBase+uint32(len(qc.questions)))
		}
		y++
	}

	hintY := area.Bottom() - 1

	if qc.onSummary() {
		if y < hintY {
			b.DrawTextTrunc(g.padX, y, g.frameW, "确认以下回答后按 Enter 提交（或按 1–4 返回修改）：", t.TextSecondary, color.None, 0)
			y++
		}
		for i, q := range qc.questions {
			if y >= hintY-1 || i >= maxQuestionRows-1 {
				break
			}
			ans := qc.answerText(i)
			ansCol := t.TextPrimary
			if !qc.answered(i) && ans != "" {
				ans += "（默认）"
				ansCol = t.TextMuted
			}
			line := fmt.Sprintf("  %d. %s → %s", i+1, CleanText(q.Question), CleanText(ans))
			b.DrawTextTrunc(g.padX, y, g.frameW, line, ansCol, color.None, 0)
			b.RegisterHit(buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}, r.qOptBase+uint32(i))
			y++
		}
		if y < hintY {
			b.FillRect(buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}, t.Selected)
			b.DrawTextTrunc(g.padX, y, g.frameW, "❯ 确认并提交全部回答（Enter / Ctrl+S）", t.AccentSoft, color.None, buffer.AttrBold)
			b.RegisterHit(buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: 1}, r.qOptBase+uint32(len(qc.questions)))
		}
		widget.DrawHints(ctx, g.padX, hintY, g.frameW, []widget.Hint{
			{Key: "Enter", Desc: "提交"},
			{Key: "Tab/1–4", Desc: "返回修改"},
			{Key: "Esc", Desc: "跳过"},
		})
		return
	}

	qi := qc.step
	q := qc.questions[qi]
	a := &qc.answers[qi]

	// Question prompt (up to 2 wrapped lines on narrow terminals).
	modeTag := ""
	if q.MultiSelect {
		modeTag = " [多选 · Space]"
	}
	wrappedQ := text.Wrap(CleanText(q.Question)+modeTag, max(10, g.frameW-2), mode)
	maxQLines := min(2, len(wrappedQ))
	if hintY-y <= 4 {
		maxQLines = 1
	}
	for i := 0; i < maxQLines && y < hintY-1; i++ {
		b.DrawTextTrunc(g.padX+1, y, max(0, g.frameW-1), wrappedQ[i].Text, t.TextPrimary, color.None, buffer.AttrBold)
		y++
	}

	vis := min(maxQuestionRows, max(1, hintY-y))
	qc.lastVis = vis
	qc.ensureVisible(qi, vis)
	total := qc.rowCount(qi)

	for slot := 0; slot < vis; slot++ {
		idx := a.scroll + slot
		if idx >= total {
			break
		}
		ry := y + slot
		active := idx == a.cursor
		if active {
			b.FillRect(buffer.Rect{X: g.padX, Y: ry, W: g.frameW, H: 1}, t.Selected)
		}
		b.RegisterHit(buffer.Rect{X: g.padX, Y: ry, W: g.frameW, H: 1}, r.qOptBase+uint32(slot))

		prefix := "  "
		fg := t.TextSecondary
		var attr buffer.Attr
		if active {
			prefix = "❯ "
			fg = t.AccentSoft
			attr = buffer.AttrBold
		}

		if qc.isCustomRow(qi, idx) {
			numLbl := fmt.Sprintf("%d  自定义回答：", idx+1)
			if idx >= 6 {
				numLbl = "·  自定义回答："
			}
			used := b.DrawTextTrunc(g.padX, ry, g.frameW, prefix+numLbl, fg, color.None, attr)
			nx := g.padX + used
			nw := max(0, g.padX+g.frameW-nx)
			txt := a.custom.Text()
			if txt == "" {
				b.DrawTextTrunc(nx, ry, nw, "直接打字输入…", t.TextMuted, color.None, 0)
			} else {
				b.DrawTextTrunc(nx, ry, nw, txt, t.TextPrimary, color.None, 0)
			}
			if active && nw > 0 {
				bw := text.StringWidth(a.custom.Slice(0, a.custom.Cursor()), mode)
				r.lastCursor = render.CursorSpec{X: nx + min(nw-1, bw), Y: ry, Visible: true, Style: render.CursorBar}
			}
			continue
		}

		opt := CleanText(q.Options[idx])
		box := ""
		if q.MultiSelect {
			if a.selected[idx] {
				box = "[x] "
				if !active {
					fg = t.Success
				}
			} else {
				box = "[ ] "
			}
		} else if a.chosen == idx {
			box = "● "
			if !active {
				fg = t.Success
			}
		}
		numTag := "·  "
		if idx < 6 {
			numTag = fmt.Sprintf("%d  ", idx+1)
		}
		if !active && isRecommendedOption(opt) && box == "" {
			fg = t.TextPrimary
		}
		scrollHint := ""
		if slot == 0 && a.scroll > 0 {
			scrollHint = " ↑"
		} else if slot == vis-1 && a.scroll+vis < total {
			scrollHint = " ↓"
		}
		availW := g.frameW - text.StringWidth(scrollHint, mode)
		b.DrawTextTrunc(g.padX, ry, max(0, availW), prefix+numTag+box+opt, fg, color.None, attr)
		if scrollHint != "" {
			b.DrawText(g.padX+g.frameW-2, ry, 2, scrollHint, t.TextMuted, color.None, 0)
		}
	}

	hints := []widget.Hint{{Key: "↑↓", Desc: "选择"}}
	if q.MultiSelect {
		hints = append(hints, widget.Hint{Key: "Space", Desc: "勾选"})
	}
	if qc.isMultiQuestion() {
		hints = append(hints, widget.Hint{Key: "Tab", Desc: "切题"}, widget.Hint{Key: "Enter", Desc: "下一题"})
	} else {
		hints = append(hints, widget.Hint{Key: "Enter", Desc: "提交"})
	}
	if g.frameW >= 58 {
		hints = append(hints, widget.Hint{Key: "Esc", Desc: "跳过"})
	}
	widget.DrawHints(ctx, g.padX, hintY, g.frameW, hints)
}
