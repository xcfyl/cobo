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
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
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
	Workbench    state.Readonly[WorkbenchState]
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
	OnClickSession    func()
	OnOpenSetup       func()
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
		trustSlot:  widget.VStack().Align(layout.AlignCenter).SetDebugName("TrustSlot"),
	}
	sh.transcript.OnLoadToolLog = cfg.OnLoadToolLog
	sh.transcript.OnInspectSubagent = cfg.OnInspectSubagent
	sh.todos.SetTools(cfg.Tools)
	sh.todos.SetSuppressFallback(sh.transcript.HasLiveBlock)
	sh.todos.SetOnPinBeat(func(beatID string) {
		sh.transcript.SetExpanded(beatID, true)
	})
	sh.composer.OnSubmit = cfg.OnSubmit
	sh.composer.OnOpenEditor = cfg.OnOpenEditor
	sh.composer.UseStageGrid = true

	topBar := ui.NewNode(&shellTopBarEl{sh: sh}).Height(layout.Px(2)).SetDebugName("TopBar")
	rule := ui.NewNode(&shellRuleEl{sh: sh}).Height(layout.Px(1)).SetDebugName("DockRule")
	sh.composer.onVisualChange = func() {
		rule.MarkDirty(ui.DirtyPaint)
	}
	// Dock the jump-to-bottom control inside the Optical Footer instead of overlaying the
	// last visible transcript line; syncDock re-enables the overlay pill if the
	// prompt dock morphs into ApprovalDock or QuestionWizard.
	sh.transcript.List().SetShowJumpPill(false)
	sh.transcript.List().SetOnScroll(func() {
		topBar.MarkDirty(ui.DirtyPaint)
		rule.MarkDirty(ui.DirtyPaint)
	})

	// Body switches smoothly between WelcomeView and TranscriptView without
	// recreating the TranscriptView subtree on every incremental block append.
	sh.bodySlot = widget.VStack().Flex(1).SetDebugName("BodySlot")
	sh.SetTranscript(nil)
	if cfg.Blocks != nil {
		sh.bodySlot.Effect(func(_ *ui.Node) func() {
			sh.SyncTranscript(cfg.Blocks.Get())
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
		SetDebugName("StatusStrips")

	sh.promptDock = widget.VStack(
		sh.composer.Node(),
		rule,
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
			if !sh.showingTx {
				sh.bodySlot.MarkDirty(ui.DirtyPaint)
			}
			return nil
		})
	}
	if cfg.Todos != nil {
		sh.todos.Node().Effect(func(_ *ui.Node) func() {
			sh.todos.SetItems(cfg.Todos.Get())
			return nil
		})
	}
	if cfg.Workbench != nil {
		sh.todos.Node().Effect(func(_ *ui.Node) func() {
			sh.todos.SetWorkbench(cfg.Workbench.Get())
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
						n.Padding(layout.Insets{}).ClearChildren()
						if cfg.OnDismissTrust != nil {
							cfg.OnDismissTrust()
						}
					}).Width(layout.Pct(100)).MaxSize(MaxEditorialFrameW, 0)
					n.Padding(layout.Insets{Left: 3, Right: 3, Bottom: 1}).SetChildren([]*ui.Node{sh.trustBanner})
				}
			} else if sh.trustBanner != nil {
				sh.trustBanner = nil
				n.Padding(layout.Insets{}).ClearChildren()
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
	sh.todos.SyncFallback()
	sh.syncBody()
}

// SyncTranscript incrementally reconciles the transcript in O(changed log N) without
// rebuilding unchanged prefix blocks, dropping hover state, or jumping scrollback.
func (sh *Shell) SyncTranscript(blocks []Block) {
	sh.transcript.SyncBlocks(blocks)
	sh.todos.SyncFallback()
	sh.syncBody()
}

// ReplaceTranscriptTail applies a suffix change without rebuilding earlier rows.
func (sh *Shell) ReplaceTranscriptTail(start int, blocks ...Block) {
	sh.transcript.ReplaceTail(start, blocks...)
	sh.todos.SyncFallback()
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
	setupFn := sh.cfg.OnOpenSetup
	if setupFn == nil {
		setupFn = sh.cfg.OnClickModel
	}
	sh.bodySlot.SetChildren([]*ui.Node{
		newShellWelcomeNode(sh.cfg.Brand, sh.cfg.Subtitle, sh.cfg.Status, recent, sh.cfg.OnOpenSession, setupFn).Flex(1),
	})
}

// Composer returns the embedded AgentComposer for history, draft, or attachment calls.
func (sh *Shell) Composer() *AgentComposer { return sh.composer }

// SetLocale switches the shell's active localization bundle and welcome subtitle live.
func (sh *Shell) SetLocale(loc i18n.Bundle, subtitle string) {
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	sh.cfg.Locale = loc
	if subtitle != "" {
		sh.cfg.Subtitle = subtitle
	}
	if sh.transcript != nil && sh.transcript.Tools() != nil {
		sh.transcript.Tools().SetLocale(loc)
	}
	if !sh.showingTx {
		recent := sh.cfg.Recent
		if sh.cfg.RecentSignal != nil {
			recent = sh.cfg.RecentSignal.Peek()
		}
		sh.showWelcome(recent)
	}
	if sh.trustBanner != nil {
		sh.trustBanner = nil
		sh.trustSlot.Padding(layout.Insets{}).ClearChildren()
		sh.ResetTrustDismiss()
	}
	sh.root.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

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
			sh.trustSlot.Padding(layout.Insets{}).ClearChildren()
			if sh.cfg.OnDismissTrust != nil {
				sh.cfg.OnDismissTrust()
			}
		}).Width(layout.Pct(100)).MaxSize(MaxEditorialFrameW, 0)
		sh.trustSlot.Padding(layout.Insets{Left: 3, Right: 3, Bottom: 1}).SetChildren([]*ui.Node{sh.trustBanner})
	}
}

type shellTopBarEl struct {
	sh        *Shell
	barY      int
	sessionX0 int
	sessionX1 int
	modelX0   int
	modelX1   int
	modeX0    int
	modeX1    int
	diffX0    int
	diffX1    int
	subX0     int
	subX1     int
}

func (t *shellTopBarEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) { return availW, 2 }

func (t *shellTopBarEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	t.barY = r.Y
	t.sessionX0, t.sessionX1 = 0, 0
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
			ctx.Buf.DrawText(rx, r.Y, sepW, " · ", th.Rail, color.None, 0)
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
	leftLimit := r.X + g.PadX + leftMax
	brandCol := th.BrandMid
	if brandCol.IsNone() {
		brandCol = th.Accent
	}
	cx := r.X + g.PadX
	bw := ctx.Buf.DrawTextTrunc(cx, r.Y, leftMax, t.sh.cfg.Brand, brandCol, color.None, buffer.AttrBold)
	cx += bw
	rem := leftMax - bw

	const sep = " · "
	const sepW = 3
	wsRaw := strings.TrimSpace(st.Workspace)
	wsText := wsRaw
	if wsText != "" && st.Branch != "" {
		wsText += " (" + st.Branch + ")"
	}
	title := cleanInline(st.SessionTitle)
	showTitle := title != "" && (wsRaw == "" || title != workspaceBaseName(wsRaw))

	switch {
	case wsText != "" && showTitle:
		wsW := text.StringWidth(wsText, mode)
		titleW := text.StringWidth(title, mode)
		compactWs := compactWorkspaceLabel(wsRaw, st.Branch)
		compactWsW := text.StringWidth(compactWs, mode)
		switch {
		case rem <= sepW:
		case sepW+wsW+sepW+titleW <= rem:
			cx += ctx.Buf.DrawText(cx, r.Y, sepW, sep, th.Rail, color.None, 0)
			cx += ctx.Buf.DrawTextTrunc(cx, r.Y, wsW, wsText, th.TextSecondary, color.None, 0)
			cx += ctx.Buf.DrawText(cx, r.Y, sepW, sep, th.Rail, color.None, 0)
			tw := ctx.Buf.DrawTextTrunc(cx, r.Y, max(0, leftLimit-cx), title, th.TextPrimary, color.None, 0)
			t.sessionX0, t.sessionX1 = cx, cx+tw
		case compactWsW < wsW && sepW+compactWsW+sepW+titleW <= rem:
			cx += ctx.Buf.DrawText(cx, r.Y, sepW, sep, th.Rail, color.None, 0)
			cx += ctx.Buf.DrawTextTrunc(cx, r.Y, compactWsW, compactWs, th.TextSecondary, color.None, 0)
			cx += ctx.Buf.DrawText(cx, r.Y, sepW, sep, th.Rail, color.None, 0)
			tw := ctx.Buf.DrawTextTrunc(cx, r.Y, max(0, leftLimit-cx), title, th.TextPrimary, color.None, 0)
			t.sessionX0, t.sessionX1 = cx, cx+tw
		case rem <= 18:
			cx += ctx.Buf.DrawText(cx, r.Y, sepW, sep, th.Rail, color.None, 0)
			tw := ctx.Buf.DrawTextTrunc(cx, r.Y, max(0, leftLimit-cx), title, th.TextPrimary, color.None, 0)
			t.sessionX0, t.sessionX1 = cx, cx+tw
		default:
			usable := rem - sepW*2
			maxWs := max(8, usable*35/100)
			wsShow, wsShowW := wsText, wsW
			if wsShowW > maxWs && compactWsW < wsW {
				wsShow, wsShowW = compactWs, compactWsW
			}
			wsBudget := min(wsShowW, maxWs)
			if titleW < usable-wsBudget {
				wsBudget = min(wsShowW, usable-titleW)
			}
			cx += ctx.Buf.DrawText(cx, r.Y, sepW, sep, th.Rail, color.None, 0)
			cx += ctx.Buf.DrawTextTrunc(cx, r.Y, wsBudget, wsShow, th.TextSecondary, color.None, 0)
			cx += ctx.Buf.DrawText(cx, r.Y, min(sepW, max(0, leftLimit-cx)), sep, th.Rail, color.None, 0)
			tw := ctx.Buf.DrawTextTrunc(cx, r.Y, max(0, leftLimit-cx), title, th.TextPrimary, color.None, 0)
			t.sessionX0, t.sessionX1 = cx, cx+tw
		}
	case wsText != "" && rem > 4:
		sw := ctx.Buf.DrawText(cx, r.Y, min(sepW, rem), sep, th.Rail, color.None, 0)
		cx += sw
		rem -= sw
		ww := ctx.Buf.DrawTextTrunc(cx, r.Y, rem, wsText, th.TextSecondary, color.None, 0)
		t.sessionX0, t.sessionX1 = cx, cx+ww
	case showTitle && rem > 4:
		sw := ctx.Buf.DrawText(cx, r.Y, min(sepW, rem), sep, th.Rail, color.None, 0)
		cx += sw
		rem -= sw
		branchSuffix := ""
		branchW := 0
		if st.Branch != "" {
			branchSuffix = " (" + st.Branch + ")"
			branchW = text.StringWidth(branchSuffix, mode)
		}
		titleBudget := rem
		if branchW > 0 && rem > branchW+6 {
			titleBudget = rem - branchW
		}
		tw := ctx.Buf.DrawTextTrunc(cx, r.Y, titleBudget, title, th.TextPrimary, color.None, 0)
		t.sessionX0, t.sessionX1 = cx, cx+tw
		cx += tw
		if branchW > 0 && leftLimit-cx >= branchW {
			ctx.Buf.DrawTextTrunc(cx, r.Y, leftLimit-cx, branchSuffix, th.TextMuted, color.None, 0)
		}
	case st.Branch != "" && rem > 4:
		ctx.Buf.DrawTextTrunc(cx, r.Y, rem, " ("+st.Branch+")", th.TextMuted, color.None, 0)
	}

	// Sticky whisper-quiet hairline appears only when scrolled past top;
	// otherwise row 1 remains pure Canvas breathing space (DESIGN.md §4).
	if r.H > 1 && t.sh.showingTx && t.sh.transcript.List().ScrollOffset() > 0 {
		ctx.Buf.DrawHLine(r.X+g.PadX, r.Y+1, g.FrameW, '─', th.Hairline, color.None)
	}
}

func workspaceBaseName(ws string) string {
	ws = strings.TrimRight(strings.TrimSpace(ws), "/\\")
	if ws == "" {
		return ""
	}
	if i := strings.LastIndexAny(ws, "/\\"); i >= 0 {
		return ws[i+1:]
	}
	return ws
}

func compactWorkspaceLabel(ws, branch string) string {
	ws = strings.TrimRight(strings.TrimSpace(ws), "/\\")
	if ws == "" {
		return ""
	}
	out := ws
	if i := strings.LastIndexAny(ws, "/\\"); i >= 0 {
		base := ws[i+1:]
		if base != "" && ws[:i] != "" {
			out = "…/" + base
		}
	}
	if branch != "" {
		out += " (" + branch + ")"
	}
	return out
}

func (t *shellTopBarEl) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft {
		return
	}
	if me.Y != t.barY {
		return
	}
	switch {
	case me.X >= t.sessionX0 && me.X < t.sessionX1 && t.sh.cfg.OnClickSession != nil:
		t.sh.cfg.OnClickSession()
		ctx.StopPropagation()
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
	sh             *Shell
	modelX0        int
	modelX1        int
	modeX0         int
	modeX1         int
	ctxX0          int
	ctxX1          int
	jumpX0         int
	jumpX1         int
	lastPulseStep  int64
	lastElapsedSec int
}

func (sr *shellRuleEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) { return availW, 1 }

func (sr *shellRuleEl) NeedsTick(_ time.Time) bool {
	return sr.sh.cfg.Status != nil && sr.sh.cfg.Status.Peek().Running
}

func (sr *shellRuleEl) Tick(now time.Time) bool {
	if !sr.NeedsTick(now) {
		sr.lastPulseStep = -1
		sr.lastElapsedSec = -1
		return false
	}
	quiet := sr.sh != nil && sr.sh.Node() != nil && sr.sh.Node().Runtime() != nil && sr.sh.Node().Runtime().ReducedMotion()
	elSec := int(sr.sh.cfg.Status.Peek().Elapsed.Seconds())
	if quiet {
		if elSec == sr.lastElapsedSec {
			return false
		}
		sr.lastElapsedSec = elSec
		return true
	}
	step := widget.PulseStep(now)
	if step == sr.lastPulseStep && elSec == sr.lastElapsedSec {
		return false
	}
	sr.lastPulseStep = step
	sr.lastElapsedSec = elSec
	return true
}

func (sr *shellRuleEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	sr.modelX0, sr.modelX1 = 0, 0
	sr.modeX0, sr.modeX1 = 0, 0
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
	cx := frameLeft + 1

	// Left telemetry cluster: single focal LED (only the dot pulses while running) + steady model/mode/elapsed.
	if st.Model == "" && !st.Running && st.ConnState != "error" && st.ConnState != "reconnecting" {
		cx += ctx.Buf.DrawText(cx, r.Y, 2, "○ ", th.Warning, color.None, 0)
		noMod := ctx.T(i18n.KeyFooterNoModel)
		nw := ctx.Buf.DrawTextTrunc(cx, r.Y, max(0, frameRight-cx-1), noMod, th.Warning, color.None, 0)
		sr.modelX0, sr.modelX1 = cx, cx+nw
		cx += nw
	} else {
		dotCol := th.Success
		if st.Running {
			if ctx.ReducedMotion() {
				dotCol = th.Accent
			} else {
				dotCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
			}
		} else if st.ConnState == "error" {
			dotCol = th.Danger
		} else if st.ConnState == "reconnecting" {
			dotCol = th.Warning
		}
		cx += ctx.Buf.DrawText(cx, r.Y, 2, "● ", dotCol, color.None, 0)
		if st.Model != "" && cx < frameRight-4 {
			mw := ctx.Buf.DrawTextTrunc(cx, r.Y, max(0, min(32, frameRight-cx-2)), st.Model, th.TextSecondary, color.None, 0)
			sr.modelX0, sr.modelX1 = cx, cx+mw
			cx += mw
		}
		if st.Mode != "" && cx+text.StringWidth(st.Mode, mode)+5 < frameRight {
			cx += ctx.Buf.DrawText(cx, r.Y, 3, " · ", th.Rail, color.None, 0)
			mdw := ctx.Buf.DrawText(cx, r.Y, frameRight-cx, st.Mode, th.TextMuted, color.None, 0)
			sr.modeX0, sr.modeX1 = cx, cx+mdw
			cx += mdw
		}
		if st.Running {
			if d := formatCompactDuration(st.Elapsed); d != "" && cx+len(d)+4 < frameRight {
				cx += ctx.Buf.DrawText(cx, r.Y, 3, " · ", th.Rail, color.None, 0)
				cx += ctx.Buf.DrawText(cx, r.Y, frameRight-cx, d, th.AccentSoft, color.None, 0)
			}
		}
	}
	leftEnd := cx

	// Right context-aware micro-hints (quiet TextMuted, shed gracefully on narrow terminals).
	var rightHint string
	switch {
	case st.Running:
		rightHint = ctx.T(i18n.KeyFooterRunning)
	case !sr.sh.composer.Buf.Empty():
		rightHint = ctx.T(i18n.KeyFooterTyping)
	default:
		rightHint = ctx.T(i18n.KeyFooterIdle)
	}
	rightEdge := frameRight - 1
	rightUsed := 0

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

	// Prepare optical context meter (fine hairline bar + percentage + optional cache).
	hasCtx := st.ContextWindow > 0 && st.ContextUsed > 0
	var ctxRatio float32
	ctxPct := 0
	ctxFull, ctxCompact := "", ""
	if hasCtx {
		ctxRatio = float32(st.ContextUsed) / float32(st.ContextWindow)
		ctxPct = int(float64(st.ContextUsed)*100/float64(st.ContextWindow) + 0.5)
		ctxCompact = fmt.Sprintf("%d%% ctx", ctxPct)
		ctxFull = ctxCompact
		if st.CacheHitRatio >= 0.05 {
			ctxFull = fmt.Sprintf("%d%% ctx · cache %.0f%%", ctxPct, st.CacheHitRatio*100)
		}
	}

	// Draw right micro-hint only when enough horizontal space remains after left + center cluster.
	hintW := text.StringWidth(rightHint, mode)
	centerReserve := 0
	if jumpLabel != "" {
		centerReserve = text.StringWidth(jumpLabel, mode) + 4
	} else if hasCtx {
		centerReserve = 8 + 1 + text.StringWidth(ctxCompact, mode) + 4
	}
	if hintW > 0 && rightEdge-hintW > leftEnd+centerReserve+2 {
		hx := rightEdge - hintW
		paintFooterHints(ctx.Buf, hx, r.Y, hintW, rightHint, th)
		rightUsed = hintW + 3
	}

	gapLeft := leftEnd + 2
	gapRight := rightEdge - rightUsed
	availGap := gapRight - gapLeft

	if jumpLabel != "" {
		jw := text.StringWidth(jumpLabel, mode)
		if availGap >= jw {
			jx := gapLeft + (availGap-jw)/2
			ctx.Buf.FillRect(buffer.Rect{X: jx, Y: r.Y, W: jw, H: 1}, th.Float)
			ctx.Buf.DrawTextTrunc(jx, r.Y, jw, jumpLabel, jumpFG, color.None, buffer.AttrBold)
			sr.jumpX0, sr.jumpX1 = jx, jx+jw
		}
		return
	}

	if hasCtx && availGap >= 8 {
		barW := 8
		lbl := ctxFull
		need := barW + 1 + text.StringWidth(lbl, mode)
		if need > availGap {
			lbl = ctxCompact
			need = barW + 1 + text.StringWidth(lbl, mode)
		}
		if need > availGap {
			barW = 0
			need = text.StringWidth(lbl, mode)
		}
		if need <= availGap {
			mx := gapLeft + 1
			if rightUsed == 0 {
				mx = rightEdge - need
			}
			meterCol := th.Accent
			if ctxRatio >= 0.90 {
				meterCol = th.Danger
			} else if ctxRatio >= 0.75 {
				meterCol = th.Warning
			}
			sr.ctxX0 = mx
			if barW > 0 {
				widget.DrawFineMeter(ctx.Buf, mx, r.Y, barW, ctxRatio, meterCol, th.Rail)
				mx += barW + 1
			}
			lw := ctx.Buf.DrawText(mx, r.Y, rightEdge-mx, lbl, th.TextMuted, color.None, 0)
			sr.ctxX1 = mx + lw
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
	if me.X >= sr.modelX0 && me.X < sr.modelX1 {
		if sr.sh.cfg.Status != nil && sr.sh.cfg.Status.Peek().Model == "" && sr.sh.cfg.OnOpenSetup != nil {
			sr.sh.cfg.OnOpenSetup()
		} else if sr.sh.cfg.OnClickModel != nil {
			sr.sh.cfg.OnClickModel()
		}
		ctx.StopPropagation()
		return
	}
	if me.X >= sr.modeX0 && me.X < sr.modeX1 && sr.sh.cfg.OnClickMode != nil {
		sr.sh.cfg.OnClickMode()
		ctx.StopPropagation()
		return
	}
	if me.X >= sr.ctxX0 && me.X < sr.ctxX1 && sr.sh.cfg.OnClickContext != nil {
		sr.sh.cfg.OnClickContext()
		ctx.StopPropagation()
	}
}

// paintFooterHints renders "key label · key label" with two-tone keycap typography
// (keys in crisp TextSecondary, descriptions in quiet TextMuted, dots in subtle Rail).
func paintFooterHints(buf *buffer.Buffer, x, y, maxW int, hints string, th theme.Theme) {
	cx := x
	limit := x + maxW
	parts := strings.Split(hints, " · ")
	for i, part := range parts {
		if cx >= limit {
			break
		}
		if i > 0 {
			cx += buf.DrawText(cx, y, limit-cx, " · ", th.Rail, color.None, 0)
			if cx >= limit {
				break
			}
		}
		if sp := strings.IndexByte(part, ' '); sp > 0 && sp < len(part)-1 {
			cx += buf.DrawText(cx, y, limit-cx, part[:sp], th.TextSecondary, color.None, 0)
			if cx < limit {
				cx += buf.DrawText(cx, y, limit-cx, part[sp:], th.TextMuted, color.None, 0)
			}
		} else {
			cx += buf.DrawText(cx, y, limit-cx, part, th.TextMuted, color.None, 0)
		}
	}
}
