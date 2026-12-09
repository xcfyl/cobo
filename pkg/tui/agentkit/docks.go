package agentkit

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// ApprovalDock renders an inline morphed Chronicle Tape confirmation dock
// supporting both 3-tier (allow once / always / deny) and 4-tier
// (allow once / allow for session / allow rule / deny) approval flows, compact
// inline unified diff preview, keyboard quick-digits, and direct typing to deny
// with an inline guidance note.
type ApprovalDock struct {
	req        ApprovalRequest
	loc        i18n.Bundle
	onDecide   func(id string, d Decision)
	note       *edit.Buffer
	selected   int
	optStartY  int
	lastCursor render.CursorSpec
	node       *ui.Node
}

type approvalChoice struct {
	kind  DecisionKind
	label string
	tone  widget.Tone
}

// NewApprovalDock builds a focusable ApprovalDock for req.
func NewApprovalDock(req ApprovalRequest, loc i18n.Bundle, onDecide func(id string, d Decision)) *ApprovalDock {
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	ad := &ApprovalDock{
		req:      req,
		loc:      loc,
		onDecide: onDecide,
		note:     edit.NewBuffer(),
	}
	ad.node = ui.NewNode(ad).SetDebugName("ApprovalDock").Focusable(true)
	return ad
}

// Node returns the underlying ui.Node.
func (ad *ApprovalDock) Node() *ui.Node { return ad.node }

// Selected returns the currently highlighted 0-based option index.
func (ad *ApprovalDock) Selected() int { return ad.selected }

// Note returns the current inline reject guidance note text.
func (ad *ApprovalDock) Note() string { return ad.note.Text() }

// ClearNote clears the inline reject note if non-empty and reports whether anything was cleared.
func (ad *ApprovalDock) ClearNote() bool {
	if ad.note.Empty() {
		return false
	}
	ad.note.Clear()
	ad.node.MarkDirty(ui.DirtyPaint)
	return true
}

func (ad *ApprovalDock) choices(loc i18n.Bundle) []approvalChoice {
	if loc.ID == "" {
		loc = ad.loc
	}
	tool := ad.req.ToolName
	if tool == "" {
		tool = "tool"
	}
	rule := ad.req.SuggestedRule
	if rule == "" {
		rule = tool
	}
	if ad.req.AllowSession {
		return []approvalChoice{
			{kind: DecisionAllowOnce, label: loc.T(i18n.KeyAllowOnce), tone: widget.ToneSuccess},
			{kind: DecisionAllowSession, label: loc.T(i18n.KeyAllowSession, "tool", tool), tone: widget.ToneAccent},
			{kind: DecisionAllowAlways, label: loc.T(i18n.KeyAllowRule, "rule", rule), tone: widget.ToneNeutral},
			{kind: DecisionDeny, label: loc.T(i18n.KeyDenyWithNote), tone: widget.ToneDanger},
		}
	}
	return []approvalChoice{
		{kind: DecisionAllowOnce, label: loc.T(i18n.KeyAllowOnce), tone: widget.ToneSuccess},
		{kind: DecisionAllowAlways, label: loc.T(i18n.KeyAllowAlways), tone: widget.ToneNeutral},
		{kind: DecisionDeny, label: loc.T(i18n.KeyDenyWithNote), tone: widget.ToneDanger},
	}
}

func (ad *ApprovalDock) denyIndex() int {
	if ad.req.AllowSession {
		return 3
	}
	return 2
}

func (ad *ApprovalDock) decide(kind DecisionKind) {
	if ad.onDecide != nil {
		ad.onDecide(ad.req.ID, Decision{Kind: kind, Note: strings.TrimSpace(ad.note.Text())})
	}
}

func (ad *ApprovalDock) diffRowBudget(availH int) int {
	if ad.req.Diff == nil {
		return 0
	}
	base := 2 + len(ad.choices(ad.loc)) // top rule + header + choices
	if ad.req.Detail != "" {
		base++
	}
	if availH <= base {
		return 0
	}
	rows, _ := ad.req.Diff.UnifiedRows(min(5, availH-base))
	return len(rows)
}

func (ad *ApprovalDock) Measure(_ *ui.MeasureCtx, availW, availH int) (int, int) {
	h := 2 + len(ad.choices(ad.loc)) // top rule + header + options
	if ad.req.Detail != "" {
		h++
	}
	h += ad.diffRowBudget(availH)
	if availH > 0 {
		h = min(h, availH)
	}
	return availW, max(4, h)
}

func (ad *ApprovalDock) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	ad.lastCursor = render.CursorSpec{}
	ad.optStartY = r.Bottom()
	if r.Empty() {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	g := ComputeTapeGrid(r.W)
	x := r.X + g.PadX
	w := max(12, g.FrameW)
	y := r.Y

	buf.FillRect(r, th.Recess)
	accent := noticeColor(ad.req.Risk, th)
	if ad.req.Risk == widget.ToneNeutral {
		accent = th.Warning
	}
	buf.DrawHLine(x, y, w, '─', accent, color.None)
	tag := " ◇ " + ctx.T(i18n.KeyApprovalTitle)
	if ad.req.PendingCount > 1 {
		tag += fmt.Sprintf(" (+%d)", ad.req.PendingCount-1)
	}
	tag += " "
	buf.DrawTextTrunc(x+2, y, max(0, w-4), tag, accent, th.Recess, buffer.AttrBold)
	y++

	// Headline row (tool + path/command).
	if y < r.Bottom() {
		hdr := ad.req.Headline
		if hdr == "" {
			hdr = ad.req.ToolName
		} else if ad.req.ToolName != "" && !strings.Contains(hdr, ad.req.ToolName) {
			hdr = ad.req.ToolName + " · " + hdr
		}
		buf.DrawTextTrunc(x+1, y, max(0, w-2), cleanInline(hdr), th.TextPrimary, color.None, buffer.AttrBold)
		y++
	}

	choices := ad.choices(ctx.Locale)
	needForOpts := len(choices)
	if ad.req.Detail != "" && y+needForOpts < r.Bottom() {
		buf.DrawTextTrunc(x+1, y, max(0, w-2), cleanInline(ad.req.Detail), th.TextMuted, color.None, 0)
		y++
	}

	// Optional inline compact unified diff when vertical space allows.
	if ad.req.Diff != nil {
		diffRoom := min(6, r.Bottom()-y-needForOpts)
		if diffRoom > 0 {
			rows, _ := ad.req.Diff.UnifiedRows(diffRoom)
			for _, dr := range rows {
				if y+needForOpts >= r.Bottom() {
					break
				}
				diffview.PaintUnifiedRow(buf, x+1, y, max(8, w-2), dr, th)
				y++
			}
		}
	}

	ad.optStartY = y
	denyIdx := ad.denyIndex()
	for i, ch := range choices {
		if y >= r.Bottom() {
			break
		}
		isSel := ad.selected == i
		fg := th.TextSecondary
		var attr buffer.Attr
		if isSel {
			buf.FillRect(buffer.Rect{X: x, Y: y, W: w, H: 1}, th.Selected)
			fg = noticeColor(ch.tone, th)
			attr = buffer.AttrBold
		}
		prefix := fmt.Sprintf("  %d. ", i+1)
		if isSel {
			prefix = fmt.Sprintf("❯ %d. ", i+1)
		}
		line := prefix + ch.label
		if i == denyIdx && !ad.note.Empty() {
			line = prefix + ctx.T(i18n.KeyDeny) + ": " + ad.note.Text()
		}
		buf.DrawTextTrunc(x+1, y, max(0, w-2), line, fg, color.None, attr)
		if i == denyIdx && isSel && ctx.Focused && !ad.note.Empty() {
			cx := x + 1 + text.StringWidth(line, mode)
			ad.lastCursor = render.CursorSpec{
				X:       min(x+w-1, cx),
				Y:       y,
				Visible: true,
				Style:   render.CursorBar,
			}
		}
		y++
	}
}

func (ad *ApprovalDock) Cursor(_ *ui.PaintCtx) render.CursorSpec { return ad.lastCursor }

func (ad *ApprovalDock) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	switch e := ev.(type) {
	case ui.PasteEvent:
		txt := cleanInline(e.Text)
		if txt != "" {
			ad.selected = ad.denyIndex()
			ad.note.Insert(txt, ctx.Now)
			ad.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	case ui.MouseEvent:
		if e.Kind == input.MousePress && e.Button == input.ButtonLeft {
			idx := e.Y - ad.optStartY
			choices := ad.choices(ad.loc)
			if idx >= 0 && idx < len(choices) {
				ad.selected = idx
				ad.node.MarkDirty(ui.DirtyPaint)
				ad.decide(choices[idx].kind)
				ctx.StopPropagation()
			}
		}
	case ui.KeyEvent:
		if ad.handleKey(ctx, e.KeyEvent) {
			ctx.StopPropagation()
			ctx.PreventDefault()
		}
	}
}

func (ad *ApprovalDock) handleKey(ctx *ui.EventCtx, ke input.KeyEvent) bool {
	choices := ad.choices(ad.loc)
	n := len(choices)
	denyIdx := ad.denyIndex()
	switch ke.Code {
	case input.KeyEscape:
		ad.decide(DecisionDeny)
		return true
	case input.KeyUp:
		ad.selected = (ad.selected - 1 + n) % n
		ad.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyDown:
		ad.selected = (ad.selected + 1) % n
		ad.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyEnter:
		if !ad.note.Empty() {
			ad.decide(DecisionDeny)
			return true
		}
		if ad.selected >= 0 && ad.selected < n {
			ad.decide(choices[ad.selected].kind)
		}
		return true
	case input.KeyBackspace:
		if !ad.note.Empty() && ad.note.Backspace(ctx.Now) {
			ad.node.MarkDirty(ui.DirtyPaint)
			return true
		}
		return false
	case input.KeyText:
		if ke.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) != 0 || ke.Text == "" {
			return false
		}
		if ad.note.Empty() && len(ke.Text) == 1 && ke.Text[0] >= '1' && ke.Text[0] <= byte('0'+n) {
			idx := int(ke.Text[0] - '1')
			ad.selected = idx
			ad.decide(choices[idx].kind)
			return true
		}
		// Direct typing selects Deny and appends to the inline guidance note.
		ad.selected = denyIdx
		ad.note.Insert(ke.Text, ctx.Now)
		ad.node.MarkDirty(ui.DirtyPaint)
		return true
	}
	return false
}

type answerState struct {
	cursor   int
	scroll   int
	chosen   int // -1 unset
	selected map[int]bool
	custom   *edit.Buffer
}

// QuestionWizard renders a 1..N multi-question tabbed pause card supporting single
// select, multi-select ("; " joined), automatic recommended-option focus,
// scrollable compact viewports with ↑/↓ edge cues, quick digits 1-9, Tab/Shift+Tab
// navigation, direct custom text typing, mouse clicks, and a confirmation summary tab.
type QuestionWizard struct {
	set        QuestionSet
	answers    []answerState
	step       int // 0..len(Items)-1, or len(Items) for summary tab
	lastVis    int
	tabY       int
	tabSpans   [][2]int // [startX, endX) per tab
	optStartY  int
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
		lastVis:  4,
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

// OnSummary reports whether the confirmation summary tab is currently active.
func (qw *QuestionWizard) OnSummary() bool { return qw.onSummary() }

// OptionCursor returns the highlighted option index for question step qi (or -1 if out of range).
func (qw *QuestionWizard) OptionCursor(qi int) int {
	if qi < 0 || qi >= len(qw.answers) {
		return -1
	}
	return qw.answers[qi].cursor
}

// CustomText returns the custom answer draft text for question step qi.
func (qw *QuestionWizard) CustomText(qi int) string {
	if qi < 0 || qi >= len(qw.answers) {
		return ""
	}
	return qw.answers[qi].custom.Text()
}

// ClearCustom clears the active question's custom text buffer if non-empty.
func (qw *QuestionWizard) ClearCustom() bool {
	if qw.onSummary() || qw.step < 0 || qw.step >= len(qw.answers) {
		return false
	}
	buf := qw.answers[qw.step].custom
	if buf.Empty() {
		return false
	}
	buf.Clear()
	qw.node.MarkDirty(ui.DirtyPaint)
	return true
}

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

func (qw *QuestionWizard) ensureVisible(qi, vis int) {
	if qi < 0 || qi >= len(qw.answers) || vis <= 0 {
		return
	}
	a := &qw.answers[qi]
	rc := qw.rowCount(qi)
	if a.cursor < a.scroll {
		a.scroll = a.cursor
	} else if a.cursor >= a.scroll+vis {
		a.scroll = a.cursor - vis + 1
	}
	if maxOff := max(0, rc-vis); a.scroll > maxOff {
		a.scroll = maxOff
	}
	if a.scroll < 0 {
		a.scroll = 0
	}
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
			if a.chosen >= 0 && a.chosen < len(q.Options) {
				if custom != "" {
					out[i] = q.Options[a.chosen] + " (" + custom + ")"
				} else {
					out[i] = q.Options[a.chosen]
				}
			} else if custom != "" {
				out[i] = custom
			} else if a.cursor >= 0 && a.cursor < len(q.Options) {
				out[i] = q.Options[a.cursor]
			}
		}
	}
	return out
}

func (qw *QuestionWizard) Measure(_ *ui.MeasureCtx, availW, availH int) (int, int) {
	if len(qw.set.Items) == 0 {
		return availW, 3
	}
	bodyRows := len(qw.set.Items) + 1
	if !qw.onSummary() {
		bodyRows = min(5, qw.rowCount(qw.step))
	}
	tabsRow := 0
	if qw.isMulti() {
		tabsRow = 1
	}
	want := 1 + tabsRow + 1 + bodyRows + 1 // rule + tabs + question + body + hint
	if availH > 0 {
		want = min(want, availH)
	}
	return availW, max(4, want)
}

func (qw *QuestionWizard) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	qw.lastCursor = render.CursorSpec{}
	qw.tabSpans = qw.tabSpans[:0]
	qw.tabY = -1
	qw.optStartY = r.Bottom()
	if r.Empty() || len(qw.set.Items) == 0 {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	g := ComputeTapeGrid(r.W)
	x := r.X + g.PadX
	w := max(12, g.FrameW)
	y := r.Y

	buf.FillRect(r, th.Recess)
	buf.DrawBorder(r, buffer.BorderLeftRail, th.Accent, color.None)
	buf.DrawHLine(x, y, w, '─', th.Accent, color.None)
	y++

	if qw.isMulti() && y < r.Bottom() {
		qw.tabY = y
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
			qw.tabSpans = append(qw.tabSpans, [2]int{cx, cx + n})
			cx += n + 1
		}
		y++
	}

	footerY := r.Bottom() - 1
	if qw.onSummary() {
		if y < footerY {
			buf.DrawTextTrunc(x, y, w, ctx.T(i18n.KeySummaryTab), th.TextPrimary, color.None, buffer.AttrBold)
			y++
		}
		vals := qw.Answers()
		for i, q := range qw.set.Items {
			if y >= footerY {
				break
			}
			line := fmt.Sprintf("%d. %s → %s", i+1, cleanInline(q.Question), vals[i])
			buf.DrawTextTrunc(x, y, w, line, th.TextSecondary, color.None, 0)
			y++
		}
	} else {
		q := qw.set.Items[qw.step]
		if y < footerY {
			buf.DrawTextTrunc(x, y, w, cleanInline(q.Question), th.TextPrimary, color.None, buffer.AttrBold)
			y++
		}
		vis := max(1, footerY-y)
		qw.lastVis = vis
		qw.ensureVisible(qw.step, vis)
		a := qw.answers[qw.step]
		rc := qw.rowCount(qw.step)
		qw.optStartY = y

		for slot := 0; slot < vis && a.scroll+slot < rc && y < footerY; slot++ {
			idx := a.scroll + slot
			isCur := a.cursor == idx
			if isCur {
				buf.FillRect(buffer.Rect{X: x, Y: y, W: w, H: 1}, th.Selected)
			}
			cue := ""
			if slot == 0 && a.scroll > 0 {
				cue = "↑"
			} else if slot == vis-1 && a.scroll+vis < rc {
				cue = "↓"
			}
			rowW := max(0, w-1)
			if cue != "" {
				rowW = max(0, rowW-2)
				buf.DrawText(x+w-1, y, 1, cue, th.TextMuted, color.None, 0)
			}
			if idx < len(q.Options) {
				opt := q.Options[idx]
				fg := th.TextPrimary
				if isCur {
					fg = th.Accent
				}
				prefix := fmt.Sprintf("%d. ", idx+1)
				if q.MultiSelect {
					if a.selected[idx] {
						prefix = "[x] "
					} else {
						prefix = "[ ] "
					}
				} else if a.chosen == idx {
					prefix = "● "
				}
				buf.DrawTextTrunc(x+1, y, rowW, prefix+opt, fg, color.None, 0)
			} else {
				txt := a.custom.Text()
				if txt == "" {
					buf.DrawTextTrunc(x+1, y, rowW, "✎ "+ctx.T(i18n.KeyCustomOption), th.TextMuted, color.None, 0)
				} else {
					line := "✎ " + txt
					buf.DrawTextTrunc(x+1, y, rowW, line, th.TextPrimary, color.None, 0)
				}
				if isCur && ctx.Focused {
					cx := x + 1 + text.StringWidth("✎ "+txt, mode)
					qw.lastCursor = render.CursorSpec{X: min(x+w-1, cx), Y: y, Visible: true, Style: render.CursorBar}
				}
			}
			y++
		}
	}

	if footerY > r.Y {
		buf.DrawTextTrunc(x, footerY, w, ctx.T(i18n.KeyQuestionHint), th.TextMuted, color.None, 0)
	}
}

func (qw *QuestionWizard) Cursor(_ *ui.PaintCtx) render.CursorSpec { return qw.lastCursor }

func (qw *QuestionWizard) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	if len(qw.set.Items) == 0 {
		return
	}
	switch e := ev.(type) {
	case ui.PasteEvent:
		if qw.onSummary() {
			return
		}
		q := qw.set.Items[qw.step]
		txt := cleanInline(e.Text)
		if q.AllowCustom && txt != "" {
			a := &qw.answers[qw.step]
			a.cursor = len(q.Options)
			a.custom.Insert(txt, ctx.Now)
			qw.ensureVisible(qw.step, qw.lastVis)
			qw.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	case ui.MouseEvent:
		if e.Kind != input.MousePress || e.Button != input.ButtonLeft {
			return
		}
		if e.Y == qw.tabY {
			for ti, sp := range qw.tabSpans {
				if e.X >= sp[0] && e.X < sp[1] {
					qw.step = ti
					qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
					ctx.StopPropagation()
					return
				}
			}
		}
		if !qw.onSummary() {
			slot := e.Y - qw.optStartY
			if slot >= 0 && slot < qw.lastVis {
				a := &qw.answers[qw.step]
				idx := a.scroll + slot
				if idx >= 0 && idx < qw.rowCount(qw.step) {
					a.cursor = idx
					q := qw.set.Items[qw.step]
					if q.MultiSelect && idx < len(q.Options) {
						a.selected[idx] = !a.selected[idx]
					} else if !q.MultiSelect && idx < len(q.Options) {
						a.chosen = idx
					}
					qw.node.MarkDirty(ui.DirtyPaint)
					ctx.StopPropagation()
				}
			}
		}
	case ui.KeyEvent:
		if qw.handleKey(ctx, e.KeyEvent) {
			ctx.StopPropagation()
			ctx.PreventDefault()
		}
	}
}

func (qw *QuestionWizard) handleKey(ctx *ui.EventCtx, ke input.KeyEvent) bool {
	if ke.Mod&input.ModCtrl != 0 && ke.Code == input.KeyText && strings.EqualFold(ke.Text, "s") {
		if qw.onSubmit != nil {
			qw.onSubmit(qw.set.ID, qw.Answers())
		}
		return true
	}
	switch ke.Code {
	case input.KeyEscape:
		if qw.onSkip != nil {
			qw.onSkip(qw.set.ID)
		}
		return true
	case input.KeyTab:
		if qw.isMulti() && ke.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 {
			tot := qw.totalTabs()
			if ke.Mod&input.ModShift != 0 {
				qw.step = (qw.step - 1 + tot) % tot
			} else {
				qw.step = (qw.step + 1) % tot
			}
			qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			return true
		}
	case input.KeyLeft:
		if qw.isMulti() && (qw.onSummary() || !qw.onCustomRow(qw.step)) && qw.step > 0 {
			qw.step--
			qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			return true
		}
	case input.KeyRight:
		if qw.isMulti() && (qw.onSummary() || !qw.onCustomRow(qw.step)) && qw.step < qw.totalTabs()-1 {
			qw.step++
			qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
			return true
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
		return true
	}

	if qw.onSummary() {
		return false
	}
	q := qw.set.Items[qw.step]
	a := &qw.answers[qw.step]
	rc := qw.rowCount(qw.step)
	switch ke.Code {
	case input.KeyUp:
		a.cursor = (a.cursor - 1 + rc) % rc
		qw.ensureVisible(qw.step, qw.lastVis)
		qw.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyDown:
		a.cursor = (a.cursor + 1) % rc
		qw.ensureVisible(qw.step, qw.lastVis)
		qw.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyBackspace:
		if qw.onCustomRow(qw.step) && a.custom.Backspace(ctx.Now) {
			qw.node.MarkDirty(ui.DirtyPaint)
			return true
		}
	case input.KeyText:
		if ke.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) != 0 || ke.Text == "" {
			return false
		}
		if ke.Text == " " && q.MultiSelect && !qw.onCustomRow(qw.step) {
			a.selected[a.cursor] = !a.selected[a.cursor]
			qw.node.MarkDirty(ui.DirtyPaint)
			return true
		}
		// Quick digit selection 1..9 when not editing the custom text row.
		if !qw.onCustomRow(qw.step) && len(ke.Text) == 1 && ke.Text[0] >= '1' && ke.Text[0] <= '9' {
			idx := int(ke.Text[0] - '1')
			if idx < len(q.Options) {
				a.cursor = idx
				if q.MultiSelect {
					a.selected[idx] = !a.selected[idx]
					qw.node.MarkDirty(ui.DirtyPaint)
				} else {
					a.chosen = idx
					if qw.isMulti() {
						qw.step++
						qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
					} else if qw.onSubmit != nil {
						qw.onSubmit(qw.set.ID, qw.Answers())
					}
				}
				return true
			}
		}
		if q.AllowCustom {
			if !qw.onCustomRow(qw.step) {
				a.cursor = len(q.Options)
			}
			a.custom.Insert(ke.Text, ctx.Now)
			qw.ensureVisible(qw.step, qw.lastVis)
			qw.node.MarkDirty(ui.DirtyPaint)
			return true
		}
	}
	return false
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
		if it.Turn > 0 {
			parts = append(parts, fmt.Sprintf("t%d", it.Turn))
		}
		if !hideModel && it.Model != "" {
			parts = append(parts, it.Model)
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
