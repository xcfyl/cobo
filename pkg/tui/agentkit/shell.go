package agentkit

import (
	"fmt"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// ShellConfig wires reactive Signals and callbacks into a batteries-included
// Chronicle Tape agent workspace. Any omitted Signal defaults cleanly to idle/empty.
type ShellConfig struct {
	Brand        string
	Subtitle     string
	Locale       i18n.Bundle
	Status       state.Readonly[RunStatus]
	Blocks       state.Readonly[[]Block]
	Todos        state.Readonly[[]TodoItem]
	Queue        state.Readonly[[]QueuedInput]
	Untrusted    state.Readonly[bool]
	Approval     state.Readonly[*ApprovalRequest]
	Question     state.Readonly[*QuestionSet]
	Recent       []RecentSession
	RecentSignal state.Readonly[[]RecentSession]
	Tools        *toolrender.Registry
	Completions  []edit.AutocompleteProvider

	OnSubmit          func(SubmitEvent)
	OnApprove         func(id string, d Decision)
	OnAnswer          func(id string, answers []string)
	OnSkipQuestion    func(id string)
	OnWithdrawQueue   func(QueuedInput)
	OnTrustWorkspace  func()
	OnDismissTrust    func()
	OnOpenSession     func(id string)
	OnLoadToolLog     func(ToolCall)
	OnInspectSubagent func(SubagentInfo)
	OnOpenEditor      func(draft string)
	OnClickModel      func()
	OnClickMode       func()
	OnClickDiff       func()
	OnClickSubagents  func()
	OnClickContext    func()
}

// Shell assembles TopBar, TranscriptView / WelcomeView, StatusStrips, and the
// morphed ApprovalDock / QuestionWizard / AgentComposer dock into one reusable Node.
type Shell struct {
	cfg           ShellConfig
	root          *ui.Node
	transcript    *TranscriptView
	composer      *AgentComposer
	todos         *TodoStrip
	queue         *QueueStrip
	meter         *ContextMeter
	bodySlot      *ui.Node
	dockSlot      *ui.Node
	promptDock    *ui.Node
	trustSlot     *ui.Node
	trustBanner   *ui.Node
	trustHide     bool
	showingTx     bool
	activeApprID  string
	activeAppr    *ApprovalDock
	activeQuestID string
	activeQuest   *QuestionWizard
}

// NewShell constructs a ready-to-run Chronicle Tape agent Shell.
func NewShell(cfg ShellConfig) *Shell {
	if cfg.Brand == "" {
		cfg.Brand = "Agent"
	}
	loc := cfg.Locale
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	if cfg.Tools == nil {
		cfg.Tools = DefaultToolRegistry(loc)
	}

	sh := &Shell{
		cfg:        cfg,
		transcript: NewTranscriptView(cfg.Tools),
		composer:   NewAgentComposer(cfg.Completions...),
		todos:      NewTodoStrip(),
		queue:      NewQueueStrip(cfg.OnWithdrawQueue),
		meter:      NewContextMeter(),
		dockSlot:   widget.VStack().SetDebugName("DockSlot"),
		trustSlot:  widget.Box().SetDebugName("TrustSlot"),
	}
	sh.transcript.OnLoadToolLog = cfg.OnLoadToolLog
	sh.transcript.OnInspectSubagent = cfg.OnInspectSubagent
	sh.composer.OnSubmit = cfg.OnSubmit
	sh.composer.OnOpenEditor = cfg.OnOpenEditor

	topBar := ui.NewNode(&shellTopBarEl{sh: sh}).Height(layout.Px(2)).SetDebugName("TopBar")
	rule := ui.NewNode(&shellRuleEl{sh: sh}).Height(layout.Px(1)).SetDebugName("DockRule")
	// Dock the jump-to-bottom control inside DockRule instead of overlaying the
	// last visible transcript line; syncDock re-enables the overlay pill if the
	// prompt dock morphs into ApprovalDock or QuestionWizard.
	sh.transcript.List().SetShowJumpPill(false)
	sh.transcript.List().SetOnScroll(func() {
		rule.MarkDirty(ui.DirtyPaint)
	})

	// Body switches smoothly between WelcomeView and TranscriptView without
	// recreating the TranscriptView subtree on every incremental block append.
	sh.bodySlot = widget.VStack().Flex(1).SetDebugName("BodySlot")
	sh.SetTranscript(nil)
	if cfg.Blocks != nil {
		sh.bodySlot.Effect(func(_ *ui.Node) func() {
			sh.SetTranscript(cfg.Blocks.Get())
			return nil
		})
	}
	if cfg.RecentSignal != nil {
		sh.bodySlot.Effect(func(_ *ui.Node) func() {
			recent := cfg.RecentSignal.Get()
			if !sh.showingTx {
				sh.showWelcome(recent)
			}
			return nil
		})
	}

	strips := widget.VStack(sh.trustSlot, sh.todos.Node(), sh.queue.Node()).
		Padding(layout.PadXY(3, 0)).SetDebugName("StatusStrips")

	sh.promptDock = widget.VStack(
		rule,
		widget.Box(sh.composer.Node()).Padding(layout.PadXY(3, 0)),
	).SetDebugName("PromptDock")

	sh.dockSlot.SetChildren([]*ui.Node{sh.promptDock})

	if cfg.Status != nil {
		topBar.Effect(func(n *ui.Node) func() {
			st := cfg.Status.Get()
			sh.meter.SetStatus(st)
			sh.todos.SetStatus(st)
			if !st.Running && sh.composer.SteerMode {
				sh.composer.SteerMode = false
				sh.composer.Node().MarkDirty(ui.DirtyPaint)
			}
			n.MarkDirty(ui.DirtyPaint)
			rule.MarkDirty(ui.DirtyPaint)
			return nil
		})
	}
	if cfg.Todos != nil {
		sh.todos.Node().Effect(func(_ *ui.Node) func() {
			sh.todos.SetItems(cfg.Todos.Get())
			return nil
		})
	}
	if cfg.Queue != nil {
		sh.queue.Node().Effect(func(_ *ui.Node) func() {
			sh.queue.SetItems(cfg.Queue.Get())
			return nil
		})
	}
	if cfg.Untrusted != nil {
		sh.trustSlot.Effect(func(n *ui.Node) func() {
			if cfg.Untrusted.Get() && !sh.trustHide {
				if sh.trustBanner == nil {
					sh.trustBanner = TrustBanner(loc, cfg.OnTrustWorkspace, func() {
						sh.trustHide = true
						sh.trustBanner = nil
						n.ClearChildren()
						if cfg.OnDismissTrust != nil {
							cfg.OnDismissTrust()
						}
					})
					n.SetChildren([]*ui.Node{sh.trustBanner})
				}
			} else if sh.trustBanner != nil {
				sh.trustBanner = nil
				n.ClearChildren()
			}
			return nil
		})
	}

	syncDock := func() {
		var appr *ApprovalRequest
		var qs *QuestionSet
		if cfg.Approval != nil {
			appr = cfg.Approval.Get()
		}
		if cfg.Question != nil {
			qs = cfg.Question.Get()
		}
		switch {
		case qs != nil:
			sh.transcript.List().SetShowJumpPill(true)
			if sh.activeQuest != nil && sh.activeQuestID == qs.ID {
				return
			}
			sh.activeAppr, sh.activeApprID = nil, ""
			qw := NewQuestionWizard(*qs, cfg.OnAnswer, cfg.OnSkipQuestion)
			sh.activeQuest, sh.activeQuestID = qw, qs.ID
			sh.dockSlot.SetChildren([]*ui.Node{qw.Node()})
			if sh.root != nil {
				if rt := sh.root.Runtime(); rt != nil {
					rt.Focus().Focus(qw.Node(), time.Time{})
				}
			}
		case appr != nil:
			sh.transcript.List().SetShowJumpPill(true)
			if sh.activeAppr != nil && sh.activeApprID == appr.ID {
				return
			}
			sh.activeQuest, sh.activeQuestID = nil, ""
			ad := NewApprovalDock(*appr, loc, cfg.OnApprove)
			sh.activeAppr, sh.activeApprID = ad, appr.ID
			sh.dockSlot.SetChildren([]*ui.Node{ad.Node()})
			if sh.root != nil {
				if rt := sh.root.Runtime(); rt != nil {
					rt.Focus().Focus(ad.Node(), time.Time{})
				}
			}
		default:
			sh.transcript.List().SetShowJumpPill(false)
			wasMorphed := sh.activeAppr != nil || sh.activeQuest != nil
			sh.activeAppr, sh.activeApprID = nil, ""
			sh.activeQuest, sh.activeQuestID = nil, ""
			if wasMorphed {
				sh.dockSlot.SetChildren([]*ui.Node{sh.promptDock})
			}
			if sh.root != nil {
				if rt := sh.root.Runtime(); rt != nil && (wasMorphed || rt.Focus().Focused() == nil) {
					rt.Focus().Focus(sh.composer.Node(), time.Time{})
				}
			}
		}
	}
	if cfg.Approval != nil || cfg.Question != nil {
		sh.dockSlot.Effect(func(_ *ui.Node) func() {
			syncDock()
			return nil
		})
	}

	sh.root = widget.VStack(topBar, sh.bodySlot, strips, sh.dockSlot).SetDebugName("AgentShell")
	sh.root.Effect(func(n *ui.Node) func() {
		rt := n.Runtime()
		if rt == nil || rt.Focus().Focused() != nil {
			return nil
		}
		switch {
		case sh.activeQuest != nil:
			rt.Focus().Focus(sh.activeQuest.Node(), time.Time{})
		case sh.activeAppr != nil:
			rt.Focus().Focus(sh.activeAppr.Node(), time.Time{})
		default:
			rt.Focus().Focus(sh.composer.Node(), time.Time{})
		}
		return nil
	})
	return sh
}

// Node returns the root retained ui.Node suitable for ui.NewRuntime / ui.Run.
func (sh *Shell) Node() *ui.Node { return sh.root }

// Transcript returns the embedded TranscriptView for incremental UpdateTail streaming.
func (sh *Shell) Transcript() *TranscriptView { return sh.transcript }

// SetTranscript replaces the full transcript and shows the welcome view when empty.
func (sh *Shell) SetTranscript(blocks []Block) {
	sh.transcript.SetBlocks(blocks)
	sh.syncBody()
}

// ReplaceTranscriptTail applies a suffix change without rebuilding earlier rows.
func (sh *Shell) ReplaceTranscriptTail(start int, blocks ...Block) {
	sh.transcript.ReplaceTail(start, blocks...)
	sh.syncBody()
}

func (sh *Shell) syncBody() {
	if sh.transcript.Len() > 0 {
		if !sh.showingTx {
			sh.showingTx = true
			sh.bodySlot.SetChildren([]*ui.Node{sh.transcript.Node().Flex(1)})
		}
		return
	}
	recent := sh.cfg.Recent
	if sh.cfg.RecentSignal != nil {
		recent = sh.cfg.RecentSignal.Peek()
	}
	sh.showWelcome(recent)
}

func (sh *Shell) showWelcome(recent []RecentSession) {
	sh.showingTx = false
	sh.bodySlot.SetChildren([]*ui.Node{WelcomeView(sh.cfg.Brand, sh.cfg.Subtitle, recent, sh.cfg.OnOpenSession).Flex(1)})
}

// Composer returns the embedded AgentComposer for history, draft, or attachment calls.
func (sh *Shell) Composer() *AgentComposer { return sh.composer }

// Todos returns the embedded collapsible TodoStrip.
func (sh *Shell) Todos() *TodoStrip { return sh.todos }

// Queue returns the embedded QueueStrip.
func (sh *Shell) Queue() *QueueStrip { return sh.queue }

// ApprovalDock returns the active morphed ApprovalDock, or nil when showing prompt/question.
func (sh *Shell) ApprovalDock() *ApprovalDock { return sh.activeAppr }

// QuestionWizard returns the active morphed QuestionWizard, or nil when showing prompt/approval.
func (sh *Shell) QuestionWizard() *QuestionWizard { return sh.activeQuest }

// TrustBannerNode returns the currently mounted TrustBanner Node, or nil when hidden.
func (sh *Shell) TrustBannerNode() *ui.Node { return sh.trustBanner }

// ResetTrustDismiss clears local trust-banner dismissal (e.g. after switching workspaces).
func (sh *Shell) ResetTrustDismiss() {
	sh.trustHide = false
	if sh.cfg.Untrusted != nil && sh.cfg.Untrusted.Peek() && sh.trustBanner == nil {
		loc := sh.cfg.Locale
		if loc.ID == "" {
			loc = i18n.EnUS
		}
		sh.trustBanner = TrustBanner(loc, sh.cfg.OnTrustWorkspace, func() {
			sh.trustHide = true
			sh.trustBanner = nil
			sh.trustSlot.ClearChildren()
			if sh.cfg.OnDismissTrust != nil {
				sh.cfg.OnDismissTrust()
			}
		})
		sh.trustSlot.SetChildren([]*ui.Node{sh.trustBanner})
	}
}

type shellTopBarEl struct {
	sh      *Shell
	modelX0 int
	modelX1 int
	modeX0  int
	modeX1  int
	diffX0  int
	diffX1  int
	subX0   int
	subX1   int
}

func (t *shellTopBarEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) { return availW, 2 }

func (t *shellTopBarEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	t.modelX0, t.modelX1 = 0, 0
	t.modeX0, t.modeX1 = 0, 0
	t.diffX0, t.diffX1 = 0, 0
	t.subX0, t.subX1 = 0, 0
	if r.Empty() {
		return
	}
	th := ctx.Theme
	mode := ctx.Buf.WidthMode()
	g := ComputeTapeGrid(r.W)
	var st RunStatus
	if t.sh.cfg.Status != nil {
		st = t.sh.cfg.Status.Peek()
	}
	left := t.sh.cfg.Brand
	if st.Workspace != "" {
		left += " · " + st.Workspace
	}
	if st.Branch != "" {
		left += " (" + st.Branch + ")"
	}

	type chip struct {
		text string
		col  color.RGBA
		kind string
	}
	var chips []chip
	if st.SubagentsRunning > 0 {
		chips = append(chips, chip{text: fmt.Sprintf("⊕%d", st.SubagentsRunning), col: th.Accent, kind: "sub"})
	}
	if st.DiffFiles > 0 {
		chips = append(chips, chip{text: fmt.Sprintf("Δ%d", st.DiffFiles), col: th.TextSecondary, kind: "diff"})
	}
	if st.Model != "" {
		chips = append(chips, chip{text: st.Model, col: th.TextMuted, kind: "model"})
	}
	if st.Mode != "" {
		chips = append(chips, chip{text: st.Mode, col: th.TextMuted, kind: "mode"})
	}

	rightEdge := r.X + g.PadX + g.FrameW
	rx := rightEdge
	minLeft := r.X + g.PadX + min(text.StringWidth(t.sh.cfg.Brand, mode)+4, g.FrameW/2)
	for i := len(chips) - 1; i >= 0; i-- {
		ch := chips[i]
		cw := text.StringWidth(ch.text, mode)
		sepW := 0
		if rx < rightEdge {
			sepW = 3 // " · "
		}
		if rx-sepW-cw <= minLeft {
			break
		}
		if sepW > 0 {
			rx -= sepW
			ctx.Buf.DrawText(rx, r.Y, sepW, " · ", th.Hairline, color.None, 0)
		}
		rx -= cw
		ctx.Buf.DrawText(rx, r.Y, cw, ch.text, ch.col, color.None, 0)
		switch ch.kind {
		case "model":
			t.modelX0, t.modelX1 = rx, rx+cw
		case "mode":
			t.modeX0, t.modeX1 = rx, rx+cw
		case "diff":
			t.diffX0, t.diffX1 = rx, rx+cw
		case "sub":
			t.subX0, t.subX1 = rx, rx+cw
		}
	}
	leftMax := max(4, rx-(r.X+g.PadX)-2)
	ctx.Buf.DrawTextTrunc(r.X+g.PadX, r.Y, leftMax, left, th.TextPrimary, color.None, buffer.AttrBold)

	if r.H > 1 {
		ctx.Buf.DrawHLine(r.X+g.PadX, r.Y+1, g.FrameW, '─', th.Hairline, color.None)
	}
}

func (t *shellTopBarEl) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft {
		return
	}
	switch {
	case me.X >= t.modelX0 && me.X < t.modelX1 && t.sh.cfg.OnClickModel != nil:
		t.sh.cfg.OnClickModel()
		ctx.StopPropagation()
	case me.X >= t.modeX0 && me.X < t.modeX1 && t.sh.cfg.OnClickMode != nil:
		t.sh.cfg.OnClickMode()
		ctx.StopPropagation()
	case me.X >= t.diffX0 && me.X < t.diffX1 && t.sh.cfg.OnClickDiff != nil:
		t.sh.cfg.OnClickDiff()
		ctx.StopPropagation()
	case me.X >= t.subX0 && me.X < t.subX1 && t.sh.cfg.OnClickSubagents != nil:
		t.sh.cfg.OnClickSubagents()
		ctx.StopPropagation()
	}
}

type shellRuleEl struct {
	sh     *Shell
	ctxX0  int
	ctxX1  int
	jumpX0 int
	jumpX1 int
}

func (sr *shellRuleEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) { return availW, 1 }

func (sr *shellRuleEl) NeedsTick(_ time.Time) bool {
	return sr.sh.cfg.Status != nil && sr.sh.cfg.Status.Peek().Running
}

func (sr *shellRuleEl) Tick(_ time.Time) bool { return sr.NeedsTick(time.Time{}) }

func (sr *shellRuleEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	sr.ctxX0, sr.ctxX1 = 0, 0
	sr.jumpX0, sr.jumpX1 = 0, 0
	if r.Empty() {
		return
	}
	th := ctx.Theme
	mode := ctx.Buf.WidthMode()
	g := ComputeTapeGrid(r.W)
	var st RunStatus
	if sr.sh.cfg.Status != nil {
		st = sr.sh.cfg.Status.Peek()
	}
	frameLeft := r.X + g.PadX
	frameRight := frameLeft + g.FrameW
	ctx.Buf.DrawHLine(frameLeft, r.Y, g.FrameW, '─', th.Hairline, color.None)
	dotCol := th.Success
	if st.Running {
		dotCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
	} else if st.ConnState == "error" {
		dotCol = th.Danger
	} else if st.ConnState == "reconnecting" {
		dotCol = th.Warning
	}
	label := " ● "
	if st.Model != "" {
		label += st.Model + " "
	}
	if st.Running {
		if d := formatCompactDuration(st.Elapsed); d != "" {
			label += "· " + d + " "
		}
	}
	leftX := frameLeft + 2
	leftMax := max(0, g.FrameW-4)
	lw := min(leftMax, text.StringWidth(label, mode))
	ctx.Buf.DrawTextTrunc(leftX, r.Y, leftMax, label, dotCol, th.Canvas, 0)
	leftEnd := leftX + lw

	// Prepare optional context meter (full and compact forms).
	pctFull, pctCompact := "", ""
	if st.ContextWindow > 0 && st.ContextUsed > 0 {
		pctVal := int(float64(st.ContextUsed)*100/float64(st.ContextWindow) + 0.5)
		pctCompact = fmt.Sprintf(" %d%% ctx ", pctVal)
		pctFull = pctCompact
		if st.CacheHitRatio >= 0.05 && g.FrameW >= 72 {
			pctFull = fmt.Sprintf(" %d%% ctx · cache %.0f%% ", pctVal, st.CacheHitRatio*100)
		}
	}

	// Prepare optional jump-to-bottom control when scrolled above the transcript tail.
	jumpLabel := ""
	jumpFG := th.TextSecondary
	if sr.sh.showingTx && !sr.sh.transcript.AtBottom() {
		if unread := sr.sh.transcript.List().Unread(); unread > 0 {
			jumpLabel = ctx.T(i18n.KeyNewOutput, "count", unread)
			jumpFG = th.AccentSoft
		} else {
			jumpLabel = ctx.T(i18n.KeyScrollBottom)
		}
	}

	pct := pctFull
	rightLimit := frameRight - 2
	if jumpLabel != "" {
		jw := text.StringWidth(jumpLabel, mode)
		fitWith := func(p string) bool {
			pw := text.StringWidth(p, mode)
			gapRight := rightLimit
			if pw > 0 {
				gapRight -= pw + 2
			}
			return gapRight-(leftEnd+2) >= jw
		}
		if pct != "" && !fitWith(pct) {
			if pctCompact != pct && fitWith(pctCompact) {
				pct = pctCompact
			} else {
				pct = ""
			}
		}
		gapLeft := leftEnd + 2
		gapRight := rightLimit
		if pct != "" {
			gapRight -= text.StringWidth(pct, mode) + 2
		}
		if gapRight-gapLeft >= jw {
			jx := gapLeft + (gapRight-gapLeft-jw)/2
			ctx.Buf.FillRect(buffer.Rect{X: jx, Y: r.Y, W: jw, H: 1}, th.Float)
			ctx.Buf.DrawTextTrunc(jx, r.Y, jw, jumpLabel, jumpFG, color.None, buffer.AttrBold)
			sr.jumpX0, sr.jumpX1 = jx, jx+jw
		}
	}

	if pct != "" {
		pw := text.StringWidth(pct, mode)
		if pw+lw+6 < g.FrameW {
			px := rightLimit - pw
			ctx.Buf.DrawText(px, r.Y, pw, pct, th.TextMuted, th.Canvas, 0)
			sr.ctxX0, sr.ctxX1 = px, px+pw
		}
	}
}

func (sr *shellRuleEl) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft {
		return
	}
	if me.X >= sr.jumpX0 && me.X < sr.jumpX1 {
		sr.sh.transcript.ScrollToBottom()
		ctx.StopPropagation()
		return
	}
	if me.X >= sr.ctxX0 && me.X < sr.ctxX1 && sr.sh.cfg.OnClickContext != nil {
		sr.sh.cfg.OnClickContext()
		ctx.StopPropagation()
	}
}
