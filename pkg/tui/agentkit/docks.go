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
// defaultApprovalGraceWindow guards newly mounted confirmation docks against
// premature buffered keypresses (e.g. Enter/digit typed while the composer was focused).
const defaultApprovalGraceWindow = 250 * time.Millisecond

type ApprovalDock struct {
	req         ApprovalRequest
	loc         i18n.Bundle
	onDecide    func(id string, d Decision)
	note        *edit.Buffer
	selected    int
	optStartY   int
	diffCache   *widget.DiffCache
	diffScrollX int
	diffMaxX    int
	mountedAt   time.Time
	gracePeriod time.Duration
	lastCursor  render.CursorSpec
	node        *ui.Node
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
		req:         req,
		loc:         loc,
		onDecide:    onDecide,
		note:        edit.NewBuffer(),
		gracePeriod: defaultApprovalGraceWindow,
	}
	ad.node = ui.NewNode(ad).SetDebugName("ApprovalDock").Focusable(true)
	return ad
}

// SetGracePeriod overrides the anti-misfire confirmation grace window (default 250ms).
func (ad *ApprovalDock) SetGracePeriod(d time.Duration) {
	if d < 0 {
		d = 0
	}
	ad.gracePeriod = d
}

func (ad *ApprovalDock) withinGrace(now time.Time) bool {
	if ad.gracePeriod <= 0 {
		return false
	}
	if ad.mountedAt.IsZero() {
		return true
	}
	if now.IsZero() || !now.After(ad.mountedAt) {
		return false
	}
	return now.Sub(ad.mountedAt) < ad.gracePeriod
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

func dockInnerTextWidth(availW int) int {
	if availW <= 0 {
		availW = 80
	}
	g := ComputeTapeGrid(availW)
	w := max(12, g.FrameW)
	spineX := max(2, g.SpineOff)
	textX := max(spineX+2, g.TextOff)
	insetRight := w - 2
	if insetRight <= textX+4 {
		textX = 4
		insetRight = w - 1
	}
	return max(8, insetRight-textX)
}

func wrapCapped(s string, width, maxLines int, mode text.WidthMode) []string {
	clean := cleanInline(s)
	if clean == "" || width <= 0 || maxLines <= 0 {
		return nil
	}
	wl := text.Wrap(clean, width, mode)
	if len(wl) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(wl), maxLines))
	for i := 0; i < len(wl) && i < maxLines; i++ {
		line := wl[i].Text
		if i == maxLines-1 && len(wl) > maxLines {
			line = text.Truncate(line, width, "…", mode)
		}
		out = append(out, line)
	}
	return out
}

func (ad *ApprovalDock) headlineText() string {
	if ad.req.Headline != "" {
		return ad.req.Headline
	}
	return ad.req.ToolName
}

func (ad *ApprovalDock) diffRowBudget(availW, availH int, mode text.WidthMode) int {
	if ad.req.Diff == nil {
		return 0
	}
	textW := dockInnerTextWidth(availW)
	hdrRows := max(1, len(wrapCapped(ad.headlineText(), textW, 3, mode)))
	detailRows := len(wrapCapped(ad.req.Detail, textW, 4, mode))
	base := 4 + hdrRows + detailRows + len(ad.choices(ad.loc)) // topPad + hdr + detail + hairline + choices + botPad + footer
	if availH <= base {
		return 0
	}
	rows, _ := ad.req.Diff.UnifiedRows(min(5, availH-base))
	return len(rows)
}

func (ad *ApprovalDock) Measure(ctx *ui.MeasureCtx, availW, availH int) (int, int) {
	mode := text.WidthUnicode2027
	if ctx != nil {
		mode = ctx.WidthMode
	}
	textW := dockInnerTextWidth(availW)
	hdrRows := max(1, len(wrapCapped(ad.headlineText(), textW, 3, mode)))
	detailRows := len(wrapCapped(ad.req.Detail, textW, 4, mode))
	h := 4 + hdrRows + detailRows + len(ad.choices(ad.loc)) // topPad + hdr + detail + hairline + choices + botPad + footer
	h += ad.diffRowBudget(availW, availH, mode)
	if availH > 0 {
		h = min(h, availH)
	}
	return availW, max(5, h)
}

func (ad *ApprovalDock) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	ad.lastCursor = render.CursorSpec{}
	ad.optStartY = r.Bottom()
	if ad.mountedAt.IsZero() {
		if !ctx.Now.IsZero() {
			ad.mountedAt = ctx.Now
		} else {
			ad.mountedAt = time.Now()
		}
	}
	if r.Empty() {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	g := ComputeTapeGrid(r.W)
	x := r.X + g.PadX
	w := max(12, g.FrameW)

	accent := noticeColor(ad.req.Risk, th)
	if ad.req.Risk == widget.ToneNeutral {
		accent = th.Warning
	}
	// Unified Morphing Dock grammar (DESIGN.md §4): elevated Plane + left semantic rail + Canvas footer.
	footerY := r.Bottom() - 1
	dockH := max(1, r.H-1)
	if r.H <= 3 {
		dockH = r.H
		footerY = -1
	}
	dockBox := buffer.Rect{X: x, Y: r.Y, W: w, H: dockH}
	widget.DrawRailSurface(buf, dockBox, th.Plane, accent)

	spineX := max(x+2, x+g.SpineOff)
	textX := max(spineX+2, x+g.TextOff)
	insetRight := x + w - 2
	if insetRight <= textX+4 {
		spineX = x + 2
		textX = x + 4
		insetRight = x + w - 1
	}
	textW := max(8, insetRight-textX)

	choices := ad.choices(ctx.Locale)
	needForOpts := len(choices)
	padY := 0
	if dockH >= needForOpts+5 {
		padY = 1
	}
	y := r.Y + padY
	contentBot := dockBox.Bottom() - padY

	// Header rows: ◇ + bold localized headline wrapped up to 3 lines so long shell commands
	// are never hidden before approval, with quiet approval badge right-aligned on row 0.
	if y < contentBot {
		buf.SetRune(spineX, y, '◇', accent, color.None, buffer.AttrBold)
		badge := " ◇ " + ctx.T(i18n.KeyApprovalTitle)
		if ad.req.PendingCount > 1 {
			badge += fmt.Sprintf(" +%d", ad.req.PendingCount-1)
		}
		badge += " "
		bw := text.StringWidth(badge, mode)
		hdrMax := textW
		if textW > bw+10 {
			hdrMax = textW - bw - 2
			buf.DrawText(insetRight-bw, y, bw, badge, accent, th.Recess, buffer.AttrBold)
		}
		hdrRaw := cleanInline(ad.headlineText())
		hdrLines := wrapCapped(hdrRaw, hdrMax, 1, mode)
		if text.StringWidth(hdrRaw, mode) > hdrMax && y+1+needForOpts < contentBot {
			// Multi-line headline: paint badge on top row if it collides, wrap full text across up to 3 lines.
			firstRow := text.Wrap(hdrRaw, hdrMax, mode)
			if len(firstRow) > 0 {
				buf.DrawTextTrunc(textX, y, hdrMax, firstRow[0].Text, th.TextPrimary, color.None, buffer.AttrBold)
				y++
				rest := strings.TrimSpace(strings.TrimPrefix(hdrRaw, firstRow[0].Text))
				for _, cl := range wrapCapped(rest, textW, 2, mode) {
					if y+needForOpts >= contentBot {
						break
					}
					buf.DrawTextTrunc(textX, y, textW, cl, th.TextPrimary, color.None, buffer.AttrBold)
					y++
				}
			} else {
				y++
			}
		} else {
			if len(hdrLines) > 0 {
				buf.DrawTextTrunc(textX, y, hdrMax, hdrLines[0], th.TextPrimary, color.None, buffer.AttrBold)
			}
			y++
		}
	}

	if ad.req.Detail != "" {
		for _, dl := range wrapCapped(ad.req.Detail, textW, 4, mode) {
			if y+needForOpts >= contentBot {
				break
			}
			buf.DrawTextTrunc(textX, y, textW, dl, th.TextMuted, color.None, 0)
			y++
		}
	}

	// Quiet inset hairline separating header/detail from preview & options.
	if y+needForOpts < contentBot {
		buf.DrawHLine(spineX, y, max(0, insetRight-spineX), '─', th.Hairline, color.None)
		y++
	}

	// Optional inline compact unified diff with sticky-gutter horizontal panning.
	if ad.req.Diff != nil {
		diffRoom := min(6, contentBot-y-needForOpts)
		if diffRoom > 0 {
			if ad.diffCache == nil {
				ad.diffCache = widget.NewDiffCache(*ad.req.Diff, mode)
			}
			ad.diffScrollX, ad.diffMaxX = widget.ClampDiffScrollX(*ad.req.Diff, ad.diffCache, false, textW, ad.diffScrollX, mode)
			rows, _ := ad.req.Diff.UnifiedRows(diffRoom)
			for _, dr := range rows {
				if y+needForOpts >= contentBot {
					break
				}
				diffview.PaintUnifiedRowAt(buf, textX, y, textW, dr, th, ad.diffScrollX)
				y++
			}
		}
	}

	ad.optStartY = y
	denyIdx := ad.denyIndex()
	hlX := x + 2
	hlW := max(0, insetRight-hlX)
	for i, ch := range choices {
		if y >= contentBot {
			break
		}
		isSel := ad.selected == i
		toneCol := noticeColor(ch.tone, th)
		if isSel {
			buf.FillRect(buffer.Rect{X: hlX, Y: y, W: hlW, H: 1}, th.Selected)
			buf.SetRune(spineX, y, '❯', toneCol, color.None, buffer.AttrBold)
		}
		numCol := th.TextMuted
		var numAttr buffer.Attr
		lblCol := th.TextSecondary
		var lblAttr buffer.Attr
		if isSel {
			numCol = toneCol
			numAttr = buffer.AttrBold
			lblCol = th.TextPrimary
			lblAttr = buffer.AttrBold
		}
		numStr := fmt.Sprintf("%d", i+1)
		buf.DrawText(textX, y, 2, numStr, numCol, color.None, numAttr)
		lblX := textX + 3
		lblW := max(4, insetRight-lblX)
		if i == denyIdx && !ad.note.Empty() {
			prefix := ctx.T(i18n.KeyDeny) + ": "
			pw := text.StringWidth(prefix, mode)
			buf.DrawTextTrunc(lblX, y, lblW, prefix, lblCol, color.None, lblAttr)
			noteW := max(0, lblW-pw)
			if noteW > 0 {
				rawNote := ad.note.Text()
				curCol := text.StringWidth(ad.note.Slice(0, ad.note.Cursor()), mode)
				win := text.VisibleWindow(rawNote, curCol, noteW, mode)
				buf.DrawText(lblX+pw, y, noteW, win.Text, lblCol, color.None, lblAttr)
				if isSel && ctx.Focused {
					ad.lastCursor = render.CursorSpec{
						X:       lblX + pw + win.CursorX,
						Y:       y,
						Visible: true,
						Style:   render.CursorBar,
					}
				}
			}
		} else {
			buf.DrawTextTrunc(lblX, y, lblW, ch.label, lblCol, color.None, lblAttr)
		}
		y++
	}

	if footerY >= 0 {
		buf.DrawTextTrunc(x+1, footerY, max(0, w-2), ctx.T(i18n.KeyApprovalHint), th.TextMuted, color.None, 0)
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
		switch e.Kind {
		case input.MouseWheelLeft:
			if ad.panDiff(-6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelRight:
			if ad.panDiff(6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelUp:
			if e.Mod&input.ModShift != 0 && ad.panDiff(-6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelDown:
			if e.Mod&input.ModShift != 0 && ad.panDiff(6) {
				ctx.StopPropagation()
			}
		case input.MousePress:
			if e.Button == input.ButtonLeft {
				idx := e.Y - ad.optStartY
				choices := ad.choices(ad.loc)
				if idx >= 0 && idx < len(choices) {
					ad.selected = idx
					ad.node.MarkDirty(ui.DirtyPaint)
					ad.decide(choices[idx].kind)
					ctx.StopPropagation()
				}
			}
		}
	case ui.KeyEvent:
		if ad.handleKey(ctx, e.KeyEvent) {
			ctx.StopPropagation()
			ctx.PreventDefault()
		}
	}
}

func (ad *ApprovalDock) panDiff(delta int) bool {
	if ad.req.Diff == nil || ad.diffMaxX <= 0 {
		return false
	}
	next := max(0, min(ad.diffMaxX, ad.diffScrollX+delta))
	if next == ad.diffScrollX {
		return false
	}
	ad.diffScrollX = next
	ad.node.MarkDirty(ui.DirtyPaint)
	return true
}

func (ad *ApprovalDock) handleKey(ctx *ui.EventCtx, ke input.KeyEvent) bool {
	choices := ad.choices(ad.loc)
	n := len(choices)
	denyIdx := ad.denyIndex()
	switch ke.Code {
	case input.KeyLeft:
		if ad.note.Empty() && ad.panDiff(-4) {
			return true
		}
	case input.KeyRight:
		if ad.note.Empty() && ad.panDiff(4) {
			return true
		}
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
	case input.KeyTab:
		if ke.Mod&input.ModShift != 0 {
			ad.selected = (ad.selected - 1 + n) % n
		} else {
			ad.selected = (ad.selected + 1) % n
		}
		ad.node.MarkDirty(ui.DirtyPaint)
		return true
	case input.KeyEnter:
		if ad.withinGrace(ctx.Now) {
			return true
		}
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
			if ad.withinGrace(ctx.Now) {
				return true
			}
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
type optRowSpan struct {
	idx    int
	startY int
	endY   int
}

type QuestionWizard struct {
	set         QuestionSet
	answers     []answerState
	step        int // 0..len(Items)-1, or len(Items) for summary tab
	lastVis     int
	tabY        int
	tabSpans    [][2]int // [startX, endX) per tab
	optStartY   int
	optRows     []optRowSpan
	customY     int
	mountedAt   time.Time
	gracePeriod time.Duration
	onSubmit    func(id string, answers []string)
	onSkip      func(id string)
	lastCursor  render.CursorSpec
	node        *ui.Node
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
		set:         qs,
		answers:     ans,
		lastVis:     4,
		gracePeriod: defaultApprovalGraceWindow,
		onSubmit:    onSubmit,
		onSkip:      onSkip,
	}
	qw.node = ui.NewNode(qw).SetDebugName("QuestionWizard").Focusable(true)
	return qw
}

// SetGracePeriod overrides the anti-misfire confirmation grace window (default 250ms).
func (qw *QuestionWizard) SetGracePeriod(d time.Duration) {
	if d < 0 {
		d = 0
	}
	qw.gracePeriod = d
}

func (qw *QuestionWizard) withinGrace(now time.Time) bool {
	if qw.gracePeriod <= 0 {
		return false
	}
	if qw.mountedAt.IsZero() {
		return true
	}
	if now.IsZero() || !now.After(qw.mountedAt) {
		return false
	}
	return now.Sub(qw.mountedAt) < qw.gracePeriod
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
	optN := len(qw.set.Items[qi].Options)
	if optN <= 0 {
		a.scroll = 0
		return
	}
	cur := a.cursor
	if cur >= optN {
		cur = optN - 1
	}
	if cur < a.scroll {
		a.scroll = cur
	} else if cur >= a.scroll+vis {
		a.scroll = cur - vis + 1
	}
	if maxOff := max(0, optN-vis); a.scroll > maxOff {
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

func questionOptionLines(raw string, width, maxLines int, mode text.WidthMode) ([]string, string) {
	mainLbl, recBadge := i18n.SplitRecommendedOption(raw)
	tag := ""
	if recBadge != "" {
		tag = " (" + recBadge + ")"
	}
	full := cleanInline(mainLbl)
	if tag != "" {
		full += tag
	}
	lines := wrapCapped(full, max(4, width), maxLines, mode)
	if len(lines) == 0 {
		lines = []string{""}
	}
	return lines, tag
}

func (qw *QuestionWizard) Measure(ctx *ui.MeasureCtx, availW, availH int) (int, int) {
	if len(qw.set.Items) == 0 {
		return availW, 4
	}
	mode := text.WidthUnicode2027
	if ctx != nil {
		mode = ctx.WidthMode
	}
	textW := dockInnerTextWidth(availW)
	hdrRows := 1
	var bodyRows int
	if qw.onSummary() {
		bodyRows = max(1, len(qw.set.Items))
	} else {
		q := qw.set.Items[qw.step]
		hdrLines := wrapCapped(q.Question, textW, 3, mode)
		hdrRows = max(1, len(hdrLines))
		if qw.isMulti() && (len(hdrLines) > 1 || text.StringWidth(cleanInline(q.Question), mode)+qw.totalTabs()*6 > textW) {
			hdrRows++ // dedicated quiet stepper row above wrapped question
		}
		a := qw.answers[qw.step]
		optW := max(8, textW-5)
		shown := min(5, len(q.Options))
		for i := 0; i < shown; i++ {
			idx := a.scroll + i
			if idx >= len(q.Options) {
				idx = i
			}
			maxL := 2
			if idx == a.cursor {
				maxL = 3
			}
			ol, _ := questionOptionLines(q.Options[idx], optW, maxL, mode)
			bodyRows += len(ol)
		}
		if q.AllowCustom {
			if bodyRows > 0 {
				bodyRows += 2 // 1 breathing gap + 1 recessed custom input well
			} else {
				bodyRows = 1
			}
		}
		if bodyRows == 0 {
			bodyRows = 1
		}
	}
	want := 1 + hdrRows + 1 + bodyRows + 1 + 1 // topPad + header + hairline + body + botPad + footer
	if availH > 0 {
		want = min(want, availH)
	}
	return availW, max(5, want)
}

func (qw *QuestionWizard) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	qw.lastCursor = render.CursorSpec{}
	qw.tabSpans = qw.tabSpans[:0]
	qw.tabY = -1
	qw.optStartY = r.Bottom()
	qw.optRows = qw.optRows[:0]
	qw.customY = -1
	if qw.mountedAt.IsZero() {
		if !ctx.Now.IsZero() {
			qw.mountedAt = ctx.Now
		} else {
			qw.mountedAt = time.Now()
		}
	}
	if r.Empty() || len(qw.set.Items) == 0 {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	g := ComputeTapeGrid(r.W)
	x := r.X + g.PadX
	w := max(12, g.FrameW)

	footerY := r.Bottom() - 1
	dockH := max(1, r.H-1)
	if r.H <= 3 {
		dockH = r.H
		footerY = -1
	}
	dockBox := buffer.Rect{X: x, Y: r.Y, W: w, H: dockH}
	widget.DrawRailSurface(buf, dockBox, th.Plane, th.Accent)

	spineX := max(x+2, x+g.SpineOff)
	textX := max(spineX+2, x+g.TextOff)
	insetRight := x + w - 2
	if insetRight <= textX+4 {
		spineX = x + 2
		textX = x + 4
		insetRight = x + w - 1
	}
	textW := max(8, insetRight-textX)
	hlX := x + 2
	hlW := max(0, insetRight-hlX)

	padY := 0
	if dockH >= 6 {
		padY = 1
	}
	y := r.Y + padY
	contentBot := dockBox.Bottom() - padY

	// Prepare minimal Swiss step indicators (Q1 / Q2 / summary) when multi-question.
	type stepToken struct {
		lbl      string
		fg       color.RGBA
		bg       color.RGBA
		attr     buffer.Attr
		width    int
		answered bool
	}
	var steps []stepToken
	stepperW := 0
	if qw.isMulti() {
		steps = make([]stepToken, 0, qw.totalTabs())
		for i := range qw.totalTabs() {
			var lbl string
			answered := false
			if i == len(qw.set.Items) {
				lbl = ctx.T(i18n.KeySummaryTab)
			} else {
				a := qw.answers[i]
				if qw.set.Items[i].MultiSelect {
					answered = len(a.selected) > 0 || strings.TrimSpace(a.custom.Text()) != ""
				} else {
					answered = a.chosen >= 0 || strings.TrimSpace(a.custom.Text()) != ""
				}
				if answered && i != qw.step {
					lbl = fmt.Sprintf("Q%d ✓", i+1)
				} else {
					lbl = fmt.Sprintf("Q%d", i+1)
				}
			}
			fg, bg := th.TextMuted, color.None
			var attr buffer.Attr
			if i == qw.step {
				lbl = " " + lbl + " "
				fg, bg, attr = th.AccentSoft, th.Selected, buffer.AttrBold
			} else if answered {
				fg = th.Success
			}
			tw := text.StringWidth(lbl, mode)
			if i > 0 {
				stepperW += 3 // " · "
			}
			stepperW += tw
			steps = append(steps, stepToken{lbl: lbl, fg: fg, bg: bg, attr: attr, width: tw, answered: answered})
		}
	}

	paintStepper := func(sy, sx int) {
		qw.tabY = sy
		cx := sx
		for i, st := range steps {
			if i > 0 {
				cx += buf.DrawText(cx, sy, max(0, insetRight-cx), " · ", th.Rail, color.None, 0)
			}
			n := buf.DrawText(cx, sy, max(0, insetRight-cx), st.lbl, st.fg, st.bg, st.attr)
			qw.tabSpans = append(qw.tabSpans, [2]int{cx, cx + n})
			cx += n
		}
	}

	// Header rows: ◆ + bold wrapped question/summary title (up to 3 lines) on Chronicle axes.
	headerTitle := ctx.T(i18n.KeySummaryTab)
	if !qw.onSummary() {
		headerTitle = cleanInline(qw.set.Items[qw.step].Question)
	}
	titleW := text.StringWidth(headerTitle, mode)
	if y < contentBot {
		if len(steps) > 0 && stepperW < textW && titleW+stepperW+4 > textW && y+2 < contentBot {
			// Long question: give the stepper its own quiet row right-aligned above the wrapped title.
			paintStepper(y, insetRight-stepperW)
			y++
		}
		buf.SetRune(spineX, y, '◆', th.Accent, color.None, 0)
		hdrMax := textW
		if len(steps) > 0 && qw.tabY < 0 && stepperW+8 < textW {
			hdrMax = textW - stepperW - 3
			paintStepper(y, insetRight-stepperW)
		}
		hdrLines := wrapCapped(headerTitle, hdrMax, 3, mode)
		if len(hdrLines) == 0 {
			y++
		} else {
			for i, hl := range hdrLines {
				if y >= contentBot {
					break
				}
				wCap := textW
				if i == 0 {
					wCap = hdrMax
				}
				buf.DrawTextTrunc(textX, y, wCap, hl, th.TextPrimary, color.None, buffer.AttrBold)
				y++
			}
		}
	}

	// Subtle inset hairline separating header from body.
	if y+1 < contentBot {
		buf.DrawHLine(spineX, y, max(0, insetRight-spineX), '─', th.Hairline, color.None)
		y++
	}

	if qw.onSummary() {
		vals := qw.Answers()
		for i, q := range qw.set.Items {
			if y >= contentBot {
				break
			}
			numStr := fmt.Sprintf("%02d", i+1)
			buf.DrawText(textX, y, 2, numStr, th.TextMuted, color.None, 0)
			cx := textX + 4
			rem := max(0, insetRight-cx)
			qStr := cleanInline(q.Question)
			ansStr := vals[i]
			ansW := text.StringWidth(ansStr, mode)
			qMax := max(10, rem-min(ansW, rem/2)-5)
			qwDrawn := buf.DrawTextTrunc(cx, y, qMax, qStr, th.TextSecondary, color.None, 0)
			cx += qwDrawn
			if cx+5 < insetRight {
				cx += buf.DrawText(cx, y, 5, "  →  ", th.Rail, color.None, 0)
				buf.DrawTextTrunc(cx, y, max(0, insetRight-cx), ansStr, th.TextPrimary, color.None, buffer.AttrBold)
			}
			y++
		}
	} else {
		q := qw.set.Items[qw.step]
		a := qw.answers[qw.step]
		availBody := max(1, contentBot-y)
		customReserve := 0
		customGap := 0
		if q.AllowCustom {
			customReserve = 1
			if len(q.Options) > 0 && availBody >= len(q.Options)+2 {
				customGap = 1
			}
		}
		optN := len(q.Options)
		optRowsBudget := max(1, availBody-customReserve-customGap)
		lblX := textX + 3
		// Estimate how many options fit inside optRowsBudget so scroll tracks wrapped heights cleanly.
		fitCount := 0
		usedRows := 0
		for idx := a.scroll; idx < optN; idx++ {
			maxL := 2
			if a.cursor == idx {
				maxL = 3
			}
			ol, _ := questionOptionLines(q.Options[idx], max(4, insetRight-lblX-2), maxL, mode)
			need := len(ol)
			if fitCount > 0 && usedRows+need > optRowsBudget {
				break
			}
			usedRows += need
			fitCount++
		}
		if optN > 0 && fitCount == 0 {
			fitCount = 1
		}
		qw.lastVis = max(1, fitCount)
		qw.ensureVisible(qw.step, qw.lastVis)
		qw.optStartY = y

		paintedOpts := 0
		for idx := a.scroll; idx < optN && y < contentBot-customReserve; idx++ {
			isCur := a.cursor == idx
			rowRight := insetRight
			hasUp := paintedOpts == 0 && a.scroll > 0
			hasDown := idx < optN-1 && y+1 >= contentBot-customReserve
			if hasUp || hasDown {
				rowRight -= 2
			}
			lblMax := max(4, rowRight-lblX)
			maxL := 2
			if isCur {
				maxL = 3
			}
			remRows := max(1, (contentBot-customReserve)-y)
			optLines, recTag := questionOptionLines(q.Options[idx], lblMax, min(maxL, remRows), mode)
			if paintedOpts > 0 && y+len(optLines) > contentBot-customReserve {
				// Signal more options below on the previous row's right margin.
				buf.DrawText(insetRight-1, y-1, 1, "↓", th.TextMuted, color.None, 0)
				break
			}

			startY := y
			if isCur {
				buf.FillRect(buffer.Rect{X: hlX, Y: y, W: hlW, H: len(optLines)}, th.Selected)
				buf.SetRune(spineX, y, '❯', th.Accent, color.None, buffer.AttrBold)
			} else if !q.MultiSelect && a.chosen == idx {
				buf.SetRune(spineX, y, '●', th.Success, color.None, 0)
			}
			if hasUp {
				buf.DrawText(insetRight-1, y, 1, "↑", th.TextMuted, color.None, 0)
			}

			// Index / checkbox prefix at textX, label cleanly wrapped at lblX.
			if q.MultiSelect {
				if a.selected[idx] {
					buf.DrawText(textX, y, 2, "✓ ", th.Success, color.None, buffer.AttrBold)
				} else {
					buf.DrawText(textX, y, 2, "○ ", th.TextMuted, color.None, 0)
				}
			} else {
				numCol := th.TextMuted
				var numAttr buffer.Attr
				if isCur {
					numCol = th.Accent
					numAttr = buffer.AttrBold
				}
				buf.DrawText(textX, y, 2, fmt.Sprintf("%d", idx+1), numCol, color.None, numAttr)
			}

			lblCol := th.TextSecondary
			var lblAttr buffer.Attr
			if isCur {
				lblCol = th.TextPrimary
				lblAttr = buffer.AttrBold
			}
			for li, ol := range optLines {
				if recTag != "" && li == len(optLines)-1 && strings.HasSuffix(ol, recTag) {
					mainPart := strings.TrimSuffix(ol, recTag)
					mw := text.StringWidth(mainPart, mode)
					tw := text.StringWidth(recTag, mode)
					buf.DrawTextTrunc(lblX, y, max(0, lblMax-tw), mainPart, lblCol, color.None, lblAttr)
					if lblX+mw+tw <= rowRight {
						buf.DrawText(lblX+mw, y, tw, recTag, th.AccentSoft, color.None, 0)
					}
				} else {
					buf.DrawTextTrunc(lblX, y, lblMax, ol, lblCol, color.None, lblAttr)
				}
				y++
			}
			qw.optRows = append(qw.optRows, optRowSpan{idx: idx, startY: startY, endY: y})
			paintedOpts++
			if idx < optN-1 && y >= contentBot-customReserve {
				buf.DrawText(insetRight-1, y-1, 1, "↓", th.TextMuted, color.None, 0)
			}
		}

		// Dedicated recessed inline input well for custom answers with cursor-following scroll.
		if q.AllowCustom && y < contentBot {
			if customGap > 0 && y+1 < contentBot {
				y++
			}
			qw.customY = y
			isCur := a.cursor == optN
			wellBG := th.Recess
			if isCur {
				wellBG = th.Selected
			}
			buf.FillRect(buffer.Rect{X: hlX, Y: y, W: hlW, H: 1}, wellBG)
			txt := a.custom.Text()
			iconCol := th.TextMuted
			if isCur || txt != "" {
				iconCol = th.Accent
			}
			buf.DrawText(spineX, y, 2, "✎ ", iconCol, color.None, 0)
			curOffset := 0
			if txt == "" {
				buf.DrawTextTrunc(textX, y, textW, ctx.T(i18n.KeyCustomOption), th.TextMuted, color.None, 0)
			} else {
				curCol := text.StringWidth(a.custom.Slice(0, a.custom.Cursor()), mode)
				win := text.VisibleWindow(txt, curCol, textW, mode)
				buf.DrawText(textX, y, textW, win.Text, th.TextPrimary, color.None, 0)
				curOffset = win.CursorX
			}
			if isCur && ctx.Focused {
				qw.lastCursor = render.CursorSpec{X: textX + curOffset, Y: y, Visible: true, Style: render.CursorBar}
			}
		}
	}

	if footerY >= 0 {
		hintKey := i18n.KeyQuestionHintSingle
		if qw.onSummary() {
			hintKey = i18n.KeyQuestionHintSummary
		} else if qw.set.Items[qw.step].MultiSelect {
			hintKey = i18n.KeyQuestionHint
		}
		buf.DrawTextTrunc(x+1, footerY, max(0, w-2), ctx.T(hintKey), th.TextMuted, color.None, 0)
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
			q := qw.set.Items[qw.step]
			if q.AllowCustom && e.Y == qw.customY {
				qw.answers[qw.step].cursor = len(q.Options)
				qw.node.MarkDirty(ui.DirtyPaint)
				ctx.StopPropagation()
				return
			}
			for _, sp := range qw.optRows {
				if e.Y >= sp.startY && e.Y < sp.endY && sp.idx >= 0 && sp.idx < len(q.Options) {
					a := &qw.answers[qw.step]
					a.cursor = sp.idx
					if q.MultiSelect {
						a.selected[sp.idx] = !a.selected[sp.idx]
					} else {
						a.chosen = sp.idx
					}
					qw.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
					ctx.StopPropagation()
					break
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
		if qw.withinGrace(ctx.Now) {
			return true
		}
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
			if qw.withinGrace(ctx.Now) {
				return true
			}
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

func (st *SubagentTree) NeedsTick(_ time.Time) bool { return false }

func (st *SubagentTree) Tick(_ time.Time) bool { return false }

func (st *SubagentTree) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return availW, min(len(st.items), 8)
}

func (st *SubagentTree) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() || len(st.items) == 0 {
		return
	}
	paintSubagentPlate(ctx.Buf, r.X, r.Y, r.W, r.H, 2, 4, st.items, ctx.Theme, ctx.Now, ctx.Locale)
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

// paintSubagentPlate renders 1..8 parallel subagents inside Cobo's unified Two-Tone
// Swiss Plate (Plane row 0 + ┃ rail, Recess rows 1..N + │ hairline, Swiss role verb
// column, clean summary center, and right-aligned tabular telemetry — zero ├─/└─ chrome).
func paintSubagentPlate(buf *buffer.Buffer, stageX, y, stageW, h, spineOff, textOff int, items []SubagentInfo, th theme.Theme, now time.Time, loc i18n.Bundle) {
	shown := min(min(len(items), 8), h)
	if shown <= 0 || stageW < 12 {
		return
	}
	stageRight := stageX + stageW
	spineX := stageX + spineOff
	textX := stageX + textOff
	if textOff <= spineOff+1 {
		spineX = stageX + 2
		textX = stageX + 4
	}
	hideModel := stageW < 68

	hdrRail := th.Success.WithAlpha(190)
	for i := range shown {
		if items[i].State == "failed" {
			hdrRail = th.Danger
			break
		}
		if items[i].State == "running" {
			hdrRail = th.Accent
		}
	}

	bodyBG := th.Recess
	if bodyBG.IsNone() {
		bodyBG = th.Plane
	}
	proseW := max(10, stageRight-1-textX)

	for i := range shown {
		it := items[i]
		ry := y + i
		if i == 0 {
			widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: ry, W: stageW, H: 1}, th.Plane, hdrRail)
		} else {
			buf.FillRect(buffer.Rect{X: stageX, Y: ry, W: stageW, H: 1}, bodyBG)
			buf.SetRune(stageX, ry, '│', th.Hairline, color.None, 0)
		}

		glyph, col := "✓ ", th.Success
		switch it.State {
		case "running":
			glyph, col = "● ", th.Accent
		case "failed":
			glyph, col = "✕ ", th.Danger
		case "cancelled":
			glyph, col = "○ ", th.TextMuted
		}
		buf.DrawText(spineX, ry, 2, glyph, col, color.None, 0)

		role := strings.TrimSpace(it.Role)
		if role == "" {
			role = "subagent"
		}
		var segs []telemetrySeg
		if it.Turn > 0 {
			segs = append(segs, telemetrySeg{text: fmt.Sprintf("t%d", it.Turn), fg: th.TextMuted})
		}
		if !hideModel && strings.TrimSpace(it.Model) != "" {
			segs = append(segs, telemetrySeg{text: strings.TrimSpace(it.Model), fg: th.TextMuted})
		}
		if d := formatCompactDuration(it.Elapsed); d != "" {
			segs = append(segs, telemetrySeg{text: d, fg: th.TextMuted})
		}

		rightUsed := paintRightTelemetry(buf, textX+12, stageRight-1, ry, segs, th)
		availW := max(4, stageRight-1-textX)
		if rightUsed > 0 {
			availW = max(4, availW-rightUsed-3)
		}
		summary := stripMarkdownInline(it.Summary)
		roleCol := th.TextSecondary
		var roleAttr buffer.Attr
		sumCol := th.TextSecondary
		if i == 0 || it.State == "running" {
			roleCol = col
			roleAttr = buffer.AttrBold
			sumCol = th.TextPrimary
		} else if it.State == "failed" {
			roleCol = th.Danger
			roleAttr = buffer.AttrBold
			sumCol = th.TextPrimary
		}
		paintSwissVerbTarget(buf, textX, ry, availW, role, summary, roleCol, sumCol, roleAttr, 0, i18n.EnUS, proseW)
	}
}

func stripMarkdownInline(s string) string {
	s = cleanInline(s)
	s = strings.TrimLeft(s, "#> ")
	repl := strings.NewReplacer("**", "", "__", "", "`", "", " ## ", " · ", " ### ", " · ", " # ", " · ")
	return strings.TrimSpace(strings.Join(strings.Fields(repl.Replace(s)), " "))
}
