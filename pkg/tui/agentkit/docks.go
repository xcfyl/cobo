package agentkit

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// ApprovalDock renders an inline human-in-the-loop confirmation dock with
// Allow Once / Always Allow / Deny choices plus an optional inline reject note.
type ApprovalDock struct {
	req      ApprovalRequest
	onDecide func(id string, d Decision)
	note     *widget.TextInput
	root     *ui.Node
	selected int // 0=once, 1=always, 2=deny
}

// NewApprovalDock builds a focusable ApprovalDock for req.
func NewApprovalDock(req ApprovalRequest, loc i18n.Bundle, onDecide func(id string, d Decision)) *ApprovalDock {
	ad := &ApprovalDock{
		req:      req,
		onDecide: onDecide,
		note:     widget.NewTextInput(),
	}
	ad.note.Placeholder = "Optional note when denying…"
	decide := func(kind DecisionKind) {
		if ad.onDecide != nil {
			ad.onDecide(ad.req.ID, Decision{Kind: kind, Note: strings.TrimSpace(ad.note.Value())})
		}
	}
	bOnce := widget.Button("1 · "+loc.T(i18n.KeyAllowOnce), func() { decide(DecisionAllowOnce) }).Primary().Node()
	bAlways := widget.Button("2 · "+loc.T(i18n.KeyAllowAlways), func() { decide(DecisionAllowAlways) }).Node()
	bDeny := widget.Button("3 · "+loc.T(i18n.KeyDeny), func() { decide(DecisionDeny) }).Danger().Node()

	title := req.Headline
	if title == "" {
		title = req.ToolName
	}
	col := widget.VStack(
		widget.Text("◆ "+title).Bold().Tone(req.Risk).Node(),
	).Gap(0).Padding(layout.PadXY(2, 1)).SetDebugName("ApprovalDock")
	if req.Detail != "" {
		col.Add(widget.Text(req.Detail).Dim().Wrap(true).Node())
	}
	if req.Diff != nil {
		dv := widget.NewDiffView(*req.Diff, false)
		col.Add(dv.Node().Height(layout.Px(min(6, max(1, len(req.Diff.Hunks)*3)))))
	}
	btnRow := widget.HStack(bOnce, bAlways, bDeny).Gap(2).Height(layout.Px(1))
	col.Add(btnRow, ad.note.Node().Height(layout.Px(1)))
	col.WithFocusScope(&ui.FocusScope{Nav: ui.NavLinearTab})
	col.On(func(ctx *ui.EventCtx, ev ui.Event) {
		ke, ok := ev.(ui.KeyEvent)
		if !ok || ke.Mod != 0 || ad.note.Node().IsFocused() {
			return
		}
		switch {
		case ke.Code == input.KeyEscape:
			decide(DecisionDeny)
			ctx.StopPropagation()
		case ke.Code == input.KeyText && (ke.Text == "1" || strings.EqualFold(ke.Text, "y")):
			decide(DecisionAllowOnce)
			ctx.StopPropagation()
		case ke.Code == input.KeyText && (ke.Text == "2" || strings.EqualFold(ke.Text, "a")):
			decide(DecisionAllowAlways)
			ctx.StopPropagation()
		case ke.Code == input.KeyText && (ke.Text == "3" || strings.EqualFold(ke.Text, "n")):
			decide(DecisionDeny)
			ctx.StopPropagation()
		}
	})
	ad.root = col
	return ad
}

// Node returns the underlying ui.Node.
func (ad *ApprovalDock) Node() *ui.Node { return ad.root }

// NoteInput returns the inline reject-reason TextInput.
func (ad *ApprovalDock) NoteInput() *widget.TextInput { return ad.note }

type answerState struct {
	cursor   int
	chosen   int // -1 unset
	selected map[int]bool
	custom   *edit.Buffer
}

// QuestionWizard renders a 1..N multi-question tabbed pause card supporting single
// select, multi-select ("; " joined), automatic (Recommended) focus, direct custom
// text typing, and a confirmation summary tab for multi-question flows.
type QuestionWizard struct {
	set        QuestionSet
	answers    []answerState
	step       int // 0..len(Items)-1, or len(Items) for summary tab
	onSubmit   func(id string, answers []string)
	onSkip     func(id string)
	lastCursor render.CursorSpec
	node       *ui.Node
}

// NewQuestionWizard creates a focusable QuestionWizard for qs.
func NewQuestionWizard(qs QuestionSet, onSubmit func(id string, answers []string), onSkip func(id string)) *QuestionWizard {
	ans := make([]answerState, len(qs.Items))
	for i, q := range qs.Items {
		initCur := 0
		for oi, opt := range q.Options {
			if isRecommendedOption(opt) {
				initCur = oi
				break
			}
		}
		ans[i] = answerState{
			cursor:   initCur,
			chosen:   -1,
			selected: make(map[int]bool),
			custom:   edit.NewBuffer(),
		}
	}
	qw := &QuestionWizard{
		set:      qs,
		answers:  ans,
		onSubmit: onSubmit,
		onSkip:   onSkip,
	}
	qw.node = ui.NewNode(qw).SetDebugName("QuestionWizard").Focusable(true)
	return qw
}

// Node returns the underlying ui.Node.
func (qw *QuestionWizard) Node() *ui.Node { return qw.node }

// Step returns the active 0-based tab index.
func (qw *QuestionWizard) Step() int { return qw.step }

func (qw *QuestionWizard) isMulti() bool   { return len(qw.set.Items) > 1 }
func (qw *QuestionWizard) onSummary() bool { return qw.isMulti() && qw.step == len(qw.set.Items) }
func (qw *QuestionWizard) totalTabs() int {
	if qw.isMulti() {
		return len(qw.set.Items) + 1
	}
	return max(1, len(qw.set.Items))
}

func (qw *QuestionWizard) rowCount(qi int) int {
	q := qw.set.Items[qi]
	n := len(q.Options)
	if q.AllowCustom {
		n++
	}
	return max(1, n)
}

func (qw *QuestionWizard) onCustomRow(qi int) bool {
	q := qw.set.Items[qi]
	return q.AllowCustom && qw.answers[qi].cursor == len(q.Options)
}

// Answers collects formatted answers for every question (joining multi-select with "; ").
func (qw *QuestionWizard) Answers() []string {
	out := make([]string, len(qw.set.Items))
	for i, q := range qw.set.Items {
		a := qw.answers[i]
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
			if len(parts) == 0 && a.cursor >= 0 && a.cursor < len(q.Options) {
				parts = append(parts, q.Options[a.cursor])
			}
			out[i] = strings.Join(parts, "; ")
		} else {
			if custom != "" && (a.chosen == -1 || a.cursor == len(q.Options)) {
				out[i] = custom
			} else if a.chosen >= 0 && a.chosen < len(q.Options) {
				out[i] = q.Options[a.chosen]
			} else if a.cursor >= 0 && a.cursor < len(q.Options) {
				out[i] = q.Options[a.cursor]
			}
		}
	}
	return out
}

func (qw *QuestionWizard) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	if len(qw.set.Items) == 0 {
		return availW, 3
	}
	bodyRows := len(qw.set.Items) + 1
	if !qw.onSummary() {
		bodyRows = min(8, qw.rowCount(qw.step))
	}
	tabsRow := 0
	if qw.isMulti() {
		tabsRow = 1
	}
	return availW, 2 + tabsRow + bodyRows + 1
}

func (qw *QuestionWizard) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	qw.lastCursor = render.CursorSpec{}
	if r.Empty() || len(qw.set.Items) == 0 {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	buf.FillRect(r, th.Recess)
	buf.DrawBorder(r, buffer.BorderLeftRail, th.Accent, color.None)
	x := r.X + 2
	w := max(1, r.W-3)
	y := r.Y

	if qw.isMulti() && y < r.Bottom() {
		cx := x
		for i := range qw.totalTabs() {
			lbl := fmt.Sprintf(" Q%d ", i+1)
			if i == len(qw.set.Items) {
				lbl = " " + ctx.T(i18n.KeySummaryTab) + " "
			}
			fg, bg := th.TextMuted, color.None
			var attr buffer.Attr
			if i == qw.step {
				fg, bg, attr = th.Accent, th.Selected, buffer.AttrBold
			}
			n := buf.DrawText(cx, y, max(0, x+w-cx), lbl, fg, bg, attr)
			cx += n + 1
		}
		y++
	}

	if qw.onSummary() {
		if y < r.Bottom() {
			buf.DrawTextTrunc(x, y, w, ctx.T(i18n.KeySummaryTab), th.TextPrimary, color.None, buffer.AttrBold)
			y++
		}
		vals := qw.Answers()
		for i, q := range qw.set.Items {
			if y >= r.Bottom()-1 {
				break
			}
			line := fmt.Sprintf("%d. %s → %s", i+1, q.Question, vals[i])
			buf.DrawTextTrunc(x, y, w, line, th.TextSecondary, color.None, 0)
			y++
		}
	} else {
		q := qw.set.Items[qw.step]
		a := qw.answers[qw.step]
		if y < r.Bottom() {
			buf.DrawTextTrunc(x, y, w, q.Question, th.TextPrimary, color.None, buffer.AttrBold)
			y++
		}
		for oi, opt := range q.Options {
			if y >= r.Bottom()-1 {
				break
			}
			isCur := a.cursor == oi
			fg := th.TextPrimary
			if isCur {
				buf.FillRect(buffer.Rect{X: x, Y: y, W: w, H: 1}, th.Selected)
				fg = th.Accent
			}
			prefix := "○ "
			if q.MultiSelect {
				if a.selected[oi] {
					prefix = "☑ "
				} else {
					prefix = "☐ "
				}
			} else if a.chosen == oi {
				prefix = "● "
			}
			buf.DrawTextTrunc(x+1, y, max(0, w-1), prefix+opt, fg, color.None, 0)
			y++
		}
		if q.AllowCustom && y < r.Bottom()-1 {
			isCur := qw.onCustomRow(qw.step)
			if isCur {
				buf.FillRect(buffer.Rect{X: x, Y: y, W: w, H: 1}, th.Selected)
			}
			txt := a.custom.Text()
			if txt == "" {
				buf.DrawTextTrunc(x+1, y, max(0, w-1), "✎ "+ctx.T(i18n.KeyCustomOption), th.TextMuted, color.None, 0)
			} else {
				buf.DrawTextTrunc(x+1, y, max(0, w-1), "✎ "+txt, th.TextPrimary, color.None, 0)
			}
			if isCur && ctx.Focused {
				qw.lastCursor = render.CursorSpec{X: min(x+w-1, x+3+len([]rune(txt))), Y: y, Visible: true, Style: render.CursorBar}
			}
		}
	}

	if r.Bottom()-1 > r.Y {
		hint := "↑↓ move · Space toggle · Enter next/confirm · Ctrl+S submit · Esc skip"
		buf.DrawTextTrunc(x, r.Bottom()-1, w, hint, th.TextMuted, color.None, 0)
	}
}

func (qw *QuestionWizard) Cursor(_ *ui.PaintCtx) render.CursorSpec { return qw.lastCursor }

func (qw *QuestionWizard) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	ke, ok := ev.(ui.KeyEvent)
	if !ok || len(qw.set.Items) == 0 {
		return
	}
	if ke.Mod&input.ModCtrl != 0 && ke.Code == input.KeyText && strings.EqualFold(ke.Text, "s") {
		if qw.onSubmit != nil {
			qw.onSubmit(qw.set.ID, qw.Answers())
		}
		ctx.StopPropagation()
		return
	}
	switch ke.Code {
	case input.KeyEscape:
		if qw.onSkip != nil {
			qw.onSkip(qw.set.ID)
		}
		ctx.StopPropagation()
		return
	case input.KeyLeft:
		if qw.isMulti() && (qw.onSummary() || !qw.onCustomRow(qw.step)) && qw.step > 0 {
			qw.step--
			qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			ctx.StopPropagation()
			return
		}
	case input.KeyRight:
		if qw.isMulti() && (qw.onSummary() || !qw.onCustomRow(qw.step)) && qw.step < qw.totalTabs()-1 {
			qw.step++
			qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			ctx.StopPropagation()
			return
		}
	case input.KeyEnter:
		if qw.onSummary() || !qw.isMulti() {
			if !qw.onSummary() && !qw.set.Items[qw.step].MultiSelect && !qw.onCustomRow(qw.step) {
				qw.answers[qw.step].chosen = qw.answers[qw.step].cursor
			}
			if qw.onSubmit != nil {
				qw.onSubmit(qw.set.ID, qw.Answers())
			}
		} else {
			if !qw.set.Items[qw.step].MultiSelect && !qw.onCustomRow(qw.step) {
				qw.answers[qw.step].chosen = qw.answers[qw.step].cursor
			}
			qw.step++
			qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
		}
		ctx.StopPropagation()
		return
	}

	if qw.onSummary() {
		return
	}
	q := qw.set.Items[qw.step]
	a := &qw.answers[qw.step]
	rc := qw.rowCount(qw.step)
	switch ke.Code {
	case input.KeyUp:
		a.cursor = (a.cursor - 1 + rc) % rc
		qw.node.MarkDirty(ui.DirtyPaint)
		ctx.StopPropagation()
	case input.KeyDown:
		a.cursor = (a.cursor + 1) % rc
		qw.node.MarkDirty(ui.DirtyPaint)
		ctx.StopPropagation()
	case input.KeyBackspace:
		if qw.onCustomRow(qw.step) && a.custom.Backspace(ctx.Now) {
			qw.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	case input.KeyText:
		if ke.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) != 0 {
			return
		}
		if ke.Text == " " && q.MultiSelect && !qw.onCustomRow(qw.step) {
			a.selected[a.cursor] = !a.selected[a.cursor]
			qw.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
			return
		}
		if q.AllowCustom {
			if !qw.onCustomRow(qw.step) {
				a.cursor = len(q.Options)
			}
			a.custom.Insert(ke.Text, ctx.Now)
			qw.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	}
}

// SubagentTree renders a live parallel subagent execution tree (├─ / └─).
type SubagentTree struct {
	items   []SubagentInfo
	onClick func(SubagentInfo)
	node    *ui.Node
}

// NewSubagentTree constructs a standalone SubagentTree node.
func NewSubagentTree(onClick func(SubagentInfo)) *SubagentTree {
	st := &SubagentTree{onClick: onClick}
	st.node = ui.NewNode(st).SetDebugName("SubagentTree")
	return st
}

// Node returns the underlying ui.Node.
func (st *SubagentTree) Node() *ui.Node { return st.node }

// SetItems updates the displayed subagent slice.
func (st *SubagentTree) SetItems(items []SubagentInfo) {
	st.items = append(st.items[:0], items...)
	st.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

func (st *SubagentTree) NeedsTick(_ time.Time) bool {
	for _, it := range st.items {
		if it.State == "running" {
			return true
		}
	}
	return false
}

func (st *SubagentTree) Tick(_ time.Time) bool { return st.NeedsTick(time.Time{}) }

func (st *SubagentTree) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return availW, min(len(st.items), 8)
}

func (st *SubagentTree) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	paintSubagentLines(ctx.Buf, r.X, r.Y, r.W, r.H, st.items, ctx.Theme, ctx.Now)
}

func (st *SubagentTree) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft || st.onClick == nil {
		return
	}
	row := me.Y - st.node.ContentRect().Y
	if row >= 0 && row < len(st.items) {
		st.onClick(st.items[row])
		ctx.StopPropagation()
	}
}

func paintSubagentLines(buf *buffer.Buffer, x, y, w, h int, items []SubagentInfo, th theme.Theme, now time.Time) {
	shown := min(min(len(items), 8), h)
	hideModel := w < 68
	for i := range shown {
		it := items[i]
		ry := y + i
		conn := "├─ "
		if i == shown-1 {
			conn = "└─ "
		}
		buf.DrawText(x, ry, 3, conn, th.Rail, color.None, 0)
		glyph, col := "✓", th.Success
		switch it.State {
		case "running":
			glyph, col = "●", widget.PulseColor(now, th.Accent, th.TextMuted)
		case "failed":
			glyph, col = "✕", th.Danger
		case "cancelled":
			glyph, col = "○", th.TextMuted
		}
		buf.DrawText(x+3, ry, 2, glyph+" ", col, color.None, 0)
		var parts []string
		role := it.Role
		if role == "" {
			role = "subagent"
		}
		parts = append(parts, role)
		if !hideModel && it.Model != "" {
			parts = append(parts, it.Model)
		}
		if it.Turn > 0 {
			parts = append(parts, fmt.Sprintf("t%d", it.Turn))
		}
		if d := formatCompactDuration(it.Elapsed); d != "" {
			parts = append(parts, d)
		}
		if it.Summary != "" {
			parts = append(parts, cleanInline(it.Summary))
		}
		buf.DrawTextTrunc(x+5, ry, max(0, w-5), strings.Join(parts, " · "), th.TextSecondary, color.None, 0)
	}
}
