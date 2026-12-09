package agentkit

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// ShellConfig wires reactive Signals and callbacks into a batteries-included
// Chronicle Tape agent workspace. Any omitted Signal defaults cleanly to idle/empty.
type ShellConfig struct {
	Brand       string
	Subtitle    string
	Locale      i18n.Bundle
	Status      state.Readonly[RunStatus]
	Blocks      state.Readonly[[]Block]
	Todos       state.Readonly[[]TodoItem]
	Queue       state.Readonly[[]QueuedInput]
	Untrusted   state.Readonly[bool]
	Approval    state.Readonly[*ApprovalRequest]
	Question    state.Readonly[*QuestionSet]
	Recent      []RecentSession
	Tools       *toolrender.Registry
	Completions []edit.AutocompleteProvider

	OnSubmit          func(SubmitEvent)
	OnApprove         func(id string, d Decision)
	OnAnswer          func(id string, answers []string)
	OnSkipQuestion    func(id string)
	OnWithdrawQueue   func(QueuedInput)
	OnTrustWorkspace  func()
	OnOpenSession     func(id string)
	OnLoadToolLog     func(ToolCall)
	OnInspectSubagent func(SubagentInfo)
	OnOpenEditor      func(draft string)
}

// Shell assembles TopBar, TranscriptView / WelcomeView, StatusStrips, and the
// morphed ApprovalDock / QuestionWizard / AgentComposer dock into one reusable Node.
type Shell struct {
	cfg        ShellConfig
	root       *ui.Node
	transcript *TranscriptView
	composer   *AgentComposer
	todos      *TodoStrip
	queue      *QueueStrip
	meter      *ContextMeter
	dockSlot   *ui.Node
	trustSlot  *ui.Node
	trustHide  bool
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

	// Body switches smoothly between WelcomeView and TranscriptView.
	bodySlot := widget.VStack().Flex(1).SetDebugName("BodySlot")
	syncBody := func(blocks []Block) {
		sh.transcript.SetBlocks(blocks)
		if len(blocks) == 0 {
			bodySlot.SetChildren([]*ui.Node{WelcomeView(cfg.Brand, cfg.Subtitle, cfg.Recent, cfg.OnOpenSession).Flex(1)})
		} else {
			bodySlot.SetChildren([]*ui.Node{sh.transcript.Node().Flex(1)})
		}
	}
	if cfg.Blocks != nil {
		bodySlot.Effect(func(_ *ui.Node) func() {
			syncBody(cfg.Blocks.Get())
			return nil
		})
	} else {
		syncBody(nil)
	}

	strips := widget.VStack(sh.trustSlot, sh.todos.Node(), sh.queue.Node()).
		Padding(layout.PadXY(3, 0)).SetDebugName("StatusStrips")

	promptDock := widget.VStack(
		rule,
		widget.Box(sh.composer.Node()).Padding(layout.PadXY(3, 0)),
	).SetDebugName("PromptDock")

	sh.dockSlot.SetChildren([]*ui.Node{promptDock})

	if cfg.Status != nil {
		topBar.Effect(func(n *ui.Node) func() {
			st := cfg.Status.Get()
			sh.meter.SetStatus(st)
			sh.composer.SteerMode = st.Running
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
				n.SetChildren([]*ui.Node{TrustBanner(loc, cfg.OnTrustWorkspace, func() {
					sh.trustHide = true
					n.ClearChildren()
				})})
			} else {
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
			qw := NewQuestionWizard(*qs, cfg.OnAnswer, cfg.OnSkipQuestion)
			sh.dockSlot.SetChildren([]*ui.Node{qw.Node()})
			if sh.root != nil {
				if rt := sh.root.Runtime(); rt != nil {
					rt.Focus().Focus(qw.Node(), time.Time{})
				}
			}
		case appr != nil:
			ad := NewApprovalDock(*appr, loc, cfg.OnApprove)
			sh.dockSlot.SetChildren([]*ui.Node{ad.Node()})
			if sh.root != nil {
				if rt := sh.root.Runtime(); rt != nil {
					rt.Focus().FocusFirst(ad.Node(), time.Time{})
				}
			}
		default:
			sh.dockSlot.SetChildren([]*ui.Node{promptDock})
			if sh.root != nil {
				if rt := sh.root.Runtime(); rt != nil {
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

	sh.root = widget.VStack(topBar, bodySlot, strips, sh.dockSlot).SetDebugName("AgentShell")
	return sh
}

// Node returns the root retained ui.Node suitable for ui.NewRuntime / ui.Run.
func (sh *Shell) Node() *ui.Node { return sh.root }

// Transcript returns the embedded TranscriptView for incremental UpdateTail streaming.
func (sh *Shell) Transcript() *TranscriptView { return sh.transcript }

// Composer returns the embedded AgentComposer for history, draft, or attachment calls.
func (sh *Shell) Composer() *AgentComposer { return sh.composer }

type shellTopBarEl struct{ sh *Shell }

func (t *shellTopBarEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) { return availW, 2 }

func (t *shellTopBarEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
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
	ctx.Buf.DrawTextTrunc(r.X+g.PadX, r.Y, g.FrameW/2+10, left, th.TextPrimary, color.None, buffer.AttrBold)
	var rightParts []string
	if st.Model != "" {
		rightParts = append(rightParts, st.Model)
	}
	if st.Mode != "" {
		rightParts = append(rightParts, st.Mode)
	}
	if len(rightParts) > 0 {
		rs := strings.Join(rightParts, " · ")
		if len(rs) < g.FrameW {
			ctx.Buf.DrawText(r.X+g.PadX+g.FrameW-len(rs), r.Y, len(rs), rs, th.TextMuted, color.None, 0)
		}
	}
	if r.H > 1 {
		ctx.Buf.DrawHLine(r.X+g.PadX, r.Y+1, g.FrameW, '─', th.Hairline, color.None)
	}
}

type shellRuleEl struct{ sh *Shell }

func (sr *shellRuleEl) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) { return availW, 1 }

func (sr *shellRuleEl) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	th := ctx.Theme
	g := ComputeTapeGrid(r.W)
	var st RunStatus
	if sr.sh.cfg.Status != nil {
		st = sr.sh.cfg.Status.Peek()
	}
	ctx.Buf.DrawHLine(r.X+g.PadX, r.Y, g.FrameW, '─', th.Hairline, color.None)
	dotCol := th.Success
	if st.Running {
		dotCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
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
	ctx.Buf.DrawTextTrunc(r.X+g.PadX+2, r.Y, g.FrameW-4, label, dotCol, th.Canvas, 0)
	if st.ContextWindow > 0 {
		pct := fmt.Sprintf(" %s/%s ", formatCompactTokens(st.ContextUsed), formatCompactTokens(st.ContextWindow))
		if len(pct)+len(label)+6 < g.FrameW {
			ctx.Buf.DrawText(r.X+g.PadX+g.FrameW-len(pct)-2, r.Y, len(pct), pct, th.TextMuted, th.Canvas, 0)
		}
	}
}
