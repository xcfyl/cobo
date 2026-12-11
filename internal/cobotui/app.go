package cobotui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/daemonctl"
	"github.com/xcfyl/cobo/internal/protocol"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// Options configures launching the live Cobo TUI against cobod.
type Options struct {
	HomeDir       string
	URL           string
	Token         string
	SessionID     string
	Workspace     string
	ThemeID       string
	Language      string
	Transparent   *bool
	ClientVersion string
}

type stagedAttachment struct {
	label string
	input app.AttachmentInput
}

type projectionKey struct {
	sessionID string
	stateVer  uint64
	connState string
	connErr   string
}

// Root is Cobo's Chronicle Tape live TUI controller built on pkg/tui/ui.Runtime
// and pkg/tui/agentkit.Shell with fine-grained state.Signal reactivity.
type Root struct {
	client   *Client
	opts     Options
	prefs    Prefs
	locale   i18n.Bundle
	alloc    *scene.HitAlloc // used by floating scene.Overlay dialogs in overlays.go
	tools    *toolrender.Registry
	rt       *ui.Runtime
	shell    *agentkit.Shell
	composer *agentkit.AgentComposer

	// Reactive Signals feeding agentkit.Shell.
	sigStatus    *state.Signal[agentkit.RunStatus]
	sigWorkbench *state.Signal[agentkit.WorkbenchState]
	sigTodos     *state.Signal[[]agentkit.TodoItem]
	sigQueue     *state.Signal[[]agentkit.QueuedInput]
	sigUntrusted *state.Signal[bool]
	sigApproval  *state.Signal[*agentkit.ApprovalRequest]
	sigQuestion  *state.Signal[*agentkit.QuestionSet]
	sigRecent    *state.Signal[[]agentkit.RecentSession]

	lastProjKey        projectionKey
	lastMetaVer        uint64
	lastToolPreviewVer uint64
	projValid          bool
	blockBySeq         map[int64]string
	streaming          streamingTranscript
	liveBeat           agentkit.WorkBeatSummary
	activeBeatID       string
	liveToolIdx        int
	liveToolCallID     string
	thoughtStart       time.Time
	thoughtRunID       string
	thoughtFrozenMs    int64
	thoughtDurBySeq    map[int64]int64
	cachedTitle        string
	cachedWorkspace    string
	cachedBranch       string
	cachedMode         string
	cachedTodoHeadline string
	cachedActiveID     string
	cachedActiveArgs   map[string]any
	cachedActivePhase  string
	contextUsage     ContextUsage
	contextWindow    int
	changedFiles     int
	runningSubagents int
	activeTool       bool
	lastQuestion     *agentkit.QuestionSet
	lastCtx          *scene.Context

	// Live daemon state.
	state          *SessionState
	profiles       []app.Profile
	defaultProfID  string
	recentSessions []app.Session
	mcpHealth      []app.MCPServerStatus
	mcpPrompts     []app.MCPPrompt
	extensions     []app.ExtensionInfo
	extCmds        []app.ExtensionCommand
	skills         []app.SkillInfo
	filesCache     []string
	wsTrust        app.WorkspaceTrust
	trustDismissed bool
	connState      string // "connecting" | "connected" | "reconnecting" | "error"
	connErr        string

	// UI state.
	sideOpen        bool
	splitDiff       bool
	attachments     []stagedAttachment
	approvalSending bool
	lastEscAt       time.Time
	lastCtrlCAt     time.Time
	activeRunStart  time.Time
	sseCancel       context.CancelFunc
	appCancel       context.CancelFunc
	appCtx          context.Context
	started         bool

	// Set when user triggers Ctrl+X e / /editor or `e` in /config or /memory so Run() suspends raw mode cleanly for $EDITOR.
	wantEditor  bool
	editorDraft string
	editorFile  string
}

// NewRoot builds a live Root controller backed by ui.Runtime + agentkit.Shell
// (usable interactively via Run or headlessly via pkg/tui/testkit).
func NewRoot(client *Client, opts Options) *Root {
	prefs := LoadPrefs(opts.HomeDir)
	splitDiff := true
	if prefs.SplitDiff != nil {
		splitDiff = *prefs.SplitDiff
	}
	sideOpen := false
	if prefs.SideOpen != nil {
		sideOpen = *prefs.SideOpen
	}
	appCtx, appCancel := context.WithCancel(context.Background())
	if client != nil && strings.TrimSpace(opts.ClientVersion) != "" {
		client.SetClientVersion(opts.ClientVersion)
	}
	loc := ResolveInitialLocale(opts)
	tools := toolrender.NewLocalizedRegistry(loc)

	r := &Root{
		client:       client,
		opts:         opts,
		prefs:        prefs,
		locale:       loc,
		alloc:        scene.NewHitAlloc(),
		tools:        tools,
		sigStatus:    state.New(agentkit.RunStatus{}),
		sigWorkbench: state.New(agentkit.WorkbenchState{}),
		sigTodos:     state.New([]agentkit.TodoItem(nil)),
		sigQueue:     state.New([]agentkit.QueuedInput(nil)),
		sigUntrusted: state.New(false),
		sigApproval:  state.New[*agentkit.ApprovalRequest](nil),
		sigQuestion:  state.New[*agentkit.QuestionSet](nil),
		sigRecent:    state.New([]agentkit.RecentSession(nil)),
		blockBySeq:      make(map[int64]string),
		thoughtDurBySeq: make(map[int64]int64),
		liveToolIdx:     -1,
		connState:       "connecting",
		sideOpen:     sideOpen,
		splitDiff:    splitDiff,
		appCtx:       appCtx,
		appCancel:    appCancel,
	}

	slash := &edit.SlashProvider{
		Commands: func() []edit.SlashCommand {
			return MergedSlashCommandsLocalized(r.locale, r.extCmds, r.skills, r.mcpPrompts)
		},
	}
	atFiles := &edit.AtFileProvider{
		Files: func() []string { return r.filesCache },
		RootDir: func() string {
			if r.state != nil && r.state.Loaded && strings.TrimSpace(r.state.Snap.Session.Workspace) != "" {
				return r.state.Snap.Session.Workspace
			}
			return r.opts.Workspace
		},
		Limit: 60,
	}

	r.shell = agentkit.NewShell(agentkit.ShellConfig{
		Brand:        "cobo",
		Subtitle:     r.welcomeSubtitle(loc),
		Locale:       loc,
		Status:       r.sigStatus,
		Workbench:    r.sigWorkbench,
		Todos:        r.sigTodos,
		Queue:        r.sigQueue,
		Untrusted:    r.sigUntrusted,
		Approval:     r.sigApproval,
		Question:     r.sigQuestion,
		RecentSignal: r.sigRecent,
		Tools:        tools,
		Completions:  []edit.AutocompleteProvider{slash, atFiles},
		OnSubmit: func(ev agentkit.SubmitEvent) {
			if r.lastCtx != nil {
				r.handleSubmit(r.lastCtx, ev.Text)
			}
		},
		OnApprove: func(_ string, d agentkit.Decision) {
			if r.lastCtx == nil || r.state == nil {
				return
			}
			if appr := r.state.PendingApproval(); appr != nil && !isQuestionApproval(appr) {
				r.sendApprovalDecision(r.lastCtx, appr, d)
			}
		},
		OnAnswer: func(_ string, answers []string) {
			if r.lastCtx == nil || r.state == nil {
				return
			}
			if appr := r.state.PendingApproval(); appr != nil && isQuestionApproval(appr) {
				note := formatQuestionAnswers(r.lastQuestion, answers)
				r.submitQuestionAnswer(r.lastCtx, appr, note)
			}
		},
		OnSkipQuestion: func(_ string) {
			if r.lastCtx == nil || r.state == nil {
				return
			}
			if appr := r.state.PendingApproval(); appr != nil && isQuestionApproval(appr) {
				r.sendApprovalCancel(r.lastCtx, appr)
			}
		},
		OnWithdrawQueue: func(q agentkit.QueuedInput) {
			if r.lastCtx == nil || r.state == nil {
				return
			}
			for i, pi := range r.state.Snap.PendingInputs {
				if strconv.FormatInt(pi.ID, 10) == q.ID {
					r.withdrawQueuedInput(r.lastCtx, i)
					return
				}
			}
		},
		OnTrustWorkspace: func() {
			if r.lastCtx != nil {
				r.openTrust(r.lastCtx, "")
			}
		},
		OnDismissTrust: func() {
			r.trustDismissed = true
		},
		OnOpenSession: func(id string) {
			if r.lastCtx != nil && r.client != nil && id != "" {
				r.attachSession(r.lastCtx, id)
			}
		},
		OnLoadToolLog: func(call agentkit.ToolCall) {
			if r.lastCtx != nil && call.ID != "" {
				r.openToolLog(r.lastCtx, call.ID)
			}
		},
		OnInspectSubagent: func(sub agentkit.SubagentInfo) {
			if r.lastCtx != nil {
				r.openSubagents(r.lastCtx, sub.ID)
			}
		},
		OnOpenEditor: func(draft string) {
			if r.lastCtx != nil {
				r.wantEditor = true
				r.editorDraft = draft
				r.lastCtx.Quit()
			}
		},
		OnClickModel: func() {
			if r.lastCtx != nil {
				r.openModels(r.lastCtx)
			}
		},
		OnClickMode: func() {
			if r.lastCtx != nil {
				r.openModes(r.lastCtx)
			}
		},
		OnClickDiff: func() {
			if r.lastCtx != nil {
				r.openDiff(r.lastCtx, "")
			}
		},
		OnClickSubagents: func() {
			if r.lastCtx != nil {
				r.openSubagents(r.lastCtx, "")
			}
		},
		OnClickContext: func() {
			if r.lastCtx != nil {
				r.sideOpen = true
				r.persistTUILocal()
				r.openInspector(r.lastCtx)
			}
		},
		OnClickSession: func() {
			if r.lastCtx == nil {
				return
			}
			if r.client != nil {
				r.openSessions(r.lastCtx)
			} else {
				r.commandRename(r.lastCtx, "")
			}
		},
		OnOpenSetup: func() {
			if r.lastCtx != nil {
				r.openSetup(r.lastCtx, nil)
			}
		},
	})
	r.shell.Transcript().SetSplitDiff(splitDiff)
	// Once any transcript block exists, Cobo manages the persistent in-flow tail
	// heartbeat directly inside TranscriptView; suppressing TodoStrip's fallback
	// pulse prevents any transient 0->2->0 height jump between final prose commit
	// and run.completed while keeping the Welcome-screen fallback pulse intact.
	r.shell.Todos().SetSuppressFallback(func() bool {
		return r.shell.Transcript().Len() > 0 || r.shell.Transcript().HasLiveBlock()
	})

	r.composer = r.shell.Composer()
	r.composer.Prompt = "❯ "
	r.composer.MaxVisibleRows = 5
	r.composer.Placeholder = r.composerPlaceholder(loc)
	r.composer.OnPaste = func(raw string) bool {
		ws := r.opts.Workspace
		if r.state != nil && strings.TrimSpace(r.state.Snap.Session.Workspace) != "" {
			ws = r.state.Snap.Session.Workspace
		}
		if imgPath, ok := DetectDroppedImagePath(ws, raw); ok {
			if r.lastCtx != nil {
				r.attachImage(r.lastCtx, imgPath)
			}
			return true
		}
		return false
	}
	r.composer.OnToggleSteer = func() {
		if r.state == nil || r.state.ActiveRun() == nil {
			if r.lastCtx != nil {
				r.lastCtx.ShowToast(r.tr("Press Tab while running to steer (»)", "运行中按 Tab 可切换立即转向（»）"), scene.ToastInfo)
			}
			return
		}
		r.composer.SteerMode = !r.composer.SteerMode
	}
	if client != nil || strings.TrimSpace(opts.HomeDir) != "" {
		r.composer.SetHistory(LoadPromptHistory(opts.HomeDir))
		home := opts.HomeDir
		r.composer.OnHistoryAdd = func(string) {
			snapshot := r.composer.History()
			go func() { _ = SavePromptHistory(home, snapshot) }()
		}
	}

	r.rt = ui.NewRuntime(r.shell.Node(), theme.Default(false))
	r.rt.SetLocale(loc)
	r.rt.DevTools().Enabled = true
	return r
}

// Shell returns the underlying reusable agentkit.Shell instance.
func (r *Root) Shell() *agentkit.Shell { return r.shell }

// Runtime returns the underlying retained pkg/tui/ui.Runtime.
func (r *Root) Runtime() *ui.Runtime { return r.rt }

// SetSnapshot hydrates the Root with a static/live snapshot (primarily used by
// --demo, --dump, and headless testkit tests).
func (r *Root) SetSnapshot(snap app.Snapshot) {
	r.state = NewSessionState(snap)
	r.connState = "connected"
	r.connErr = ""
	r.projValid = false
	r.approvalSending = false
	r.syncSignals(time.Now())
}

// SetWorkspaceTrust updates the cached trust status for the active workspace.
func (r *Root) SetWorkspaceTrust(st app.WorkspaceTrust) {
	wsChanged := st.Workspace != "" && r.wsTrust.Workspace != "" && st.Workspace != r.wsTrust.Workspace
	r.wsTrust = st
	if wsChanged || st.Trusted || !st.HasProject {
		r.trustDismissed = false
		if wsChanged && st.HasProject && !st.Trusted {
			r.sigUntrusted.Set(true)
			r.shell.ResetTrustDismiss()
			return
		}
	}
	r.sigUntrusted.Set(r.showTrustStrip())
}

func (r *Root) showTrustStrip() bool {
	return r.wsTrust.HasProject && !r.wsTrust.Trusted && !r.trustDismissed
}

func (r *Root) syncComposerAttachments() {
	r.composer.ClearAttachments()
	for _, sa := range r.attachments {
		r.composer.AddAttachment(agentkit.Attachment{Label: sa.label, Kind: "image"})
	}
}

func (r *Root) syncRecentSignal() {
	items := make([]agentkit.RecentSession, 0, len(r.recentSessions))
	for _, s := range r.recentSessions {
		title := CleanText(s.Title)
		if title == "" {
			title = filepath.Base(s.Workspace)
		}
		items = append(items, agentkit.RecentSession{
			ID:      s.ID,
			Title:   title,
			Updated: formatLocalTimestampLoc(r.locale, s.Created),
		})
	}
	r.sigRecent.Set(items)
}

func (r *Root) hasActiveTool() bool {
	if r.state == nil {
		return false
	}
	for i := len(r.state.Snap.Tools) - 1; i >= 0; i-- {
		st := r.state.Snap.Tools[i].State
		if st == "running" || st == "pending" {
			return true
		}
	}
	return false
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
	if d := now.Sub(start); d > 0 {
		return d
	}
	return 0
}

// syncSignals projects durable session changes separately from streaming and animation.
func (r *Root) syncSignals(now time.Time) {
	var key projectionKey
	key.connState = r.connState
	key.connErr = r.connErr
	if r.state != nil {
		key.sessionID = r.state.Snap.Session.ID
		key.stateVer = r.state.Version
	}

	state.Batch(func() {
		rebuild := !r.projValid || key != r.lastProjKey
		if rebuild {
			r.lastProjKey = key
			r.projValid = true
			r.syncSessionDetails()
		}
		r.syncTranscript(rebuild, now)
		window := r.activeContextWindow()
		var metaVer uint64
		if r.state != nil {
			metaVer = r.state.MetaVersion
		}
		if rebuild || metaVer != r.lastMetaVer || window != r.contextWindow {
			r.lastMetaVer = metaVer
			r.contextUsage = r.state.ComputeContextUsage(window)
			r.contextWindow = window
		}
		r.syncRunStatus(now)
		r.syncWorkbench(now)
	})
}

func (r *Root) syncWorkbench(now time.Time) {
	if r.state == nil || !r.state.Loaded {
		if prev := r.sigWorkbench.Peek(); prev.Active {
			r.sigWorkbench.Set(agentkit.WorkbenchState{})
		}
		return
	}
	ar := r.state.ActiveRun()
	if ar == nil || ar.State == "waiting" {
		if prev := r.sigWorkbench.Peek(); prev.Active {
			r.sigWorkbench.Set(agentkit.WorkbenchState{})
		}
		return
	}

	partial := r.state.Snap.Partial
	var activeTool *agentkit.ToolCall
	// Locate the latest running or pending tool call and hydrate args from the matching assistant message.
	var activeRec *app.ToolRecord
	for i := len(r.state.Snap.Tools) - 1; i >= 0; i-- {
		rec := &r.state.Snap.Tools[i]
		if rec.State == "running" || rec.State == "pending" {
			if rec.Name == "todo" || rec.Name == "ask_user" || rec.Name == "run_subagent" {
				continue
			}
			activeRec = rec
			break
		}
	}
	if activeRec != nil {
		var args map[string]any
		var activePhase string
		if activeRec.ID == r.cachedActiveID && r.cachedActiveArgs != nil {
			args = r.cachedActiveArgs
			activePhase = r.cachedActivePhase
		} else {
			rawArgs := activeRec.EffectiveArgs
			if len(rawArgs) == 0 {
				for i := len(r.state.Snap.Messages) - 1; i >= 0; i-- {
					m := r.state.Snap.Messages[i]
					if m.Role != "assistant" {
						continue
					}
					for _, c := range m.Calls {
						if c.ID == activeRec.ID {
							rawArgs = c.Args
							break
						}
					}
					if len(rawArgs) > 0 {
						break
					}
				}
			}
			args = decodeArgs(rawArgs)
			info := toolrender.CallInfo{Name: activeRec.Name, Args: args}
			if r.tools.IsTypedReadOnly(info) {
				activePhase = "exploring"
			} else {
				activePhase = "working"
			}
			r.cachedActiveID = activeRec.ID
			r.cachedActiveArgs = args
			r.cachedActivePhase = activePhase
		}
		tc := agentkit.ToolCall{
			ID:      activeRec.ID,
			Name:    activeRec.Name,
			Args:    args,
			Preview: previewTailLines(activeRec.Preview, 2),
			State:   activeRec.State,
		}
		activeTool = &tc
	} else {
		r.cachedActiveID = ""
		r.cachedActiveArgs = nil
		r.cachedActivePhase = ""
	}

	headline := r.cachedTodoHeadline

	// Merge requesting + thinking into one calm state; never leak raw CoT fragments into Workbench.
	phase := partial.Phase
	switch {
	case partial.Phase == "compacting":
		phase = "compacting"
	case partial.Phase == "retrying":
		phase = "retrying"
	case activeTool != nil:
		phase = r.cachedActivePhase
	default:
		phase = "thinking"
	}

	wb := agentkit.WorkbenchState{
		Active:          activeTool != nil || phase == "compacting" || phase == "retrying" || strings.TrimSpace(partial.Reasoning) != "",
		ActiveBeatID:    r.activeBeatID,
		Phase:           phase,
		Attempt:         partial.Attempt,
		Headline:        headline,
		ActiveTool:      activeTool,
		Reads:           r.liveBeat.Reads,
		Searches:        r.liveBeat.Searches,
		Lists:           r.liveBeat.Lists,
		Commands:        r.liveBeat.Commands,
		Edits:           r.liveBeat.Edits,
		RecoveredErrors: r.liveBeat.RecoveredErrors,
		Elapsed:         r.runElapsed(now).Truncate(time.Second),
	}
	if !workbenchEqual(r.sigWorkbench.Peek(), wb) {
		r.sigWorkbench.Set(wb)
	}
}

func workbenchEqual(a, b agentkit.WorkbenchState) bool {
	if a.Active != b.Active || a.ActiveBeatID != b.ActiveBeatID || a.Phase != b.Phase ||
		a.Attempt != b.Attempt || a.Headline != b.Headline || a.ThoughtLine != b.ThoughtLine ||
		a.Reads != b.Reads || a.Searches != b.Searches || a.Lists != b.Lists ||
		a.Commands != b.Commands || a.Edits != b.Edits || a.RecoveredErrors != b.RecoveredErrors ||
		a.Elapsed != b.Elapsed {
		return false
	}
	if (a.ActiveTool == nil) != (b.ActiveTool == nil) {
		return false
	}
	if a.ActiveTool != nil {
		if a.ActiveTool.ID != b.ActiveTool.ID || a.ActiveTool.State != b.ActiveTool.State ||
			len(a.ActiveTool.Preview) != len(b.ActiveTool.Preview) {
			return false
		}
		for i := range a.ActiveTool.Preview {
			if a.ActiveTool.Preview[i] != b.ActiveTool.Preview[i] {
				return false
			}
		}
	}
	return true
}

func (r *Root) syncSessionDetails() {
	r.changedFiles = len(r.state.ChangedFilesFromHistory())
	r.activeTool = r.hasActiveTool()
	r.runningSubagents = 0
	if r.state == nil {
		r.cachedTitle, r.cachedWorkspace, r.cachedBranch, r.cachedMode, r.cachedTodoHeadline = "", "", "", "", ""
		r.lastQuestion = nil
		r.sigTodos.Set(nil)
		r.sigQueue.Set(nil)
		r.sigApproval.Set(nil)
		r.sigQuestion.Set(nil)
		return
	}
	r.cachedTitle = CleanText(r.state.Snap.Session.Title)
	r.cachedWorkspace = shortHomePath(r.state.Snap.Session.Workspace)
	r.cachedBranch = CleanText(r.state.Snap.Session.WorktreeBranch)
	r.cachedMode = ModeShort(r.state.Snap.Session.Mode)
	for _, subagent := range r.state.Snap.Agents {
		if IsSubagentRunning(subagent) {
			r.runningSubagents++
		}
	}

	r.cachedTodoHeadline = ""
	todos := make([]agentkit.TodoItem, len(r.state.Snap.Todos))
	for i, todo := range r.state.Snap.Todos {
		if r.cachedTodoHeadline == "" && todo.Status == "in_progress" && strings.TrimSpace(todo.Content) != "" {
			r.cachedTodoHeadline = CleanText(todo.Content)
		}
		todos[i] = agentkit.TodoItem{ID: todo.ID, Content: todo.Content, Status: todo.Status}
	}
	r.sigTodos.Set(todos)

	queue := make([]agentkit.QueuedInput, len(r.state.Snap.PendingInputs))
	for i, input := range r.state.Snap.PendingInputs {
		queue[i] = agentkit.QueuedInput{
			ID: strconv.FormatInt(input.ID, 10), Text: input.Text, Steer: input.Kind == "steering",
		}
	}
	r.sigQueue.Set(queue)

	approval := r.state.PendingApproval()
	if isQuestionApproval(approval) {
		r.lastQuestion = parseQuestionSetLoc(r.locale, approval)
		r.sigApproval.Set(nil)
		r.sigQuestion.Set(r.lastQuestion)
		return
	}
	pending := 0
	for _, candidate := range r.state.Snap.Approvals {
		if candidate.Approve == nil {
			pending++
		}
	}
	r.lastQuestion = nil
	r.sigQuestion.Set(nil)
	r.sigApproval.Set(projectApprovalLoc(r.locale, r.tools, approval, pending))
}

func (r *Root) syncRunStatus(now time.Time) {
	if untrusted := r.showTrustStrip(); untrusted != r.sigUntrusted.Peek() {
		r.sigUntrusted.Set(untrusted)
	}
	st := agentkit.RunStatus{ConnState: r.connState, Model: r.activeModelName()}
	if r.state != nil {
		st.SessionTitle = r.cachedTitle
		st.Workspace = r.cachedWorkspace
		st.Branch = r.cachedBranch
		st.Mode = r.cachedMode
		st.DiffFiles = r.changedFiles
		st.SubagentsRunning = r.runningSubagents
		ar := r.state.ActiveRun()
		st.Running = ar != nil && ar.State != "waiting"
		st.HasActiveTool = r.activeTool
		st.Phase = r.state.Snap.Partial.Phase
		st.Attempt = r.state.Snap.Partial.Attempt
		// Quantize elapsed display clock to whole seconds so sub-second ticks
		// never spuriously fire RunStatus signals or dirty TopBar/Rule/Workbench.
		st.Elapsed = r.runElapsed(now).Truncate(time.Second)
		if usage := r.contextUsage; usage.HasData {
			st.ContextUsed = usage.LastInput
			st.ContextWindow = usage.ContextWindow
			st.CacheHitRatio = float32(usage.CachePct) / 100
			st.Compacted = usage.Compacted
			st.CostUSD = usage.CostUSD
			st.ShowCost = usage.CostUSD > 0
		}
	}
	if r.sigStatus.Peek() != st {
		r.sigStatus.Set(st)
	}
}

// Close stops background SSE/HTTP tasks and disposes all reactive UI scopes.
func (r *Root) Close() {
	if r.sseCancel != nil {
		r.sseCancel()
		r.sseCancel = nil
	}
	if r.appCancel != nil {
		r.appCancel()
		r.appCancel = nil
	}
	if r.rt != nil {
		r.rt.Close()
	}
}

// BuildKeymap returns Cobo's canonical direct + <leader> (Ctrl+X) bindings.
// Ctrl+C is handled by Root.HandleInterrupt (layered copy / clear draft / double-press quit).
func detectHostLightTheme() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("COBO_THEME"))) {
	case "light":
		return true
	case "dark":
		return false
	}
	return term.DetectLightTheme(os.Getenv)
}

// ResolveInitialTheme applies CLI override > saved tui_prefs.json > terminal light/dark polarity.
func ResolveInitialTheme(opts Options) theme.Theme {
	prefs := LoadPrefs(opts.HomeDir)
	id := strings.TrimSpace(opts.ThemeID)
	if id == "" {
		id = prefs.ThemeID
	}
	transparent := prefs.Transparent
	if opts.Transparent != nil {
		transparent = *opts.Transparent
	}
	if id != "" {
		if th, ok := theme.ByID(id); ok {
			return th.WithTransparent(transparent)
		}
	}
	return theme.Default(detectHostLightTheme()).WithTransparent(transparent)
}

// persistTUILocal saves terminal-only state (~/.cobo/tui.json).
// Pure no-op in --demo preview mode (r.client == nil) so previews never touch disk.
func (r *Root) persistTUILocal() {
	r.prefs.SideOpen = boolPtr(r.sideOpen)
	if r.client == nil {
		return
	}
	_ = SaveTUILocalState(r.opts.HomeDir, TUILocalState{
		Transparent: boolPtr(r.prefs.Transparent),
		SideOpen:    boolPtr(r.sideOpen),
	})
}

// persistDaemonPrefs routes cross-client user preferences (ui.language, ui.themeId,
// ui.splitDiff) exclusively through cobod's PATCH /v1/config (Single Write Authority).
// Pure no-op in --demo preview mode (r.client == nil).
func (r *Root) persistDaemonPrefs(ctx *scene.Context, patch map[string]any) {
	if r.client == nil || len(patch) == 0 {
		return
	}
	go func() {
		_, err := r.client.PatchConfig(r.appCtx, "global", "", patch)
		if err != nil && ctx != nil {
			ctx.Post(func(c *scene.Context) {
				msg := CleanText(err.Error())
				if strings.Contains(msg, "unknown field") {
					msg += r.tr(" (running cobod is outdated — run /daemon or `cobo daemon restart`)", "（后台 cobod 版本较旧，请运行 /daemon 或 cobo daemon restart）")
				}
				c.ShowToast(r.tr("Preference sync failed: ", "配置同步失败：")+msg, scene.ToastError)
			})
		}
	}()
}

func (r *Root) bootstrap(ctx *scene.Context) {
	if r.started || r.client == nil {
		return
	}
	r.started = true
	ws := strings.TrimSpace(r.opts.Workspace)
	if ws == "" {
		if cwd, err := os.Getwd(); err == nil {
			ws = cwd
		}
	}
	targetSID := strings.TrimSpace(r.opts.SessionID)

	go func() {
		if err := r.client.Health(r.appCtx); err != nil {
			if r.appCtx.Err() != nil {
				return
			}
			ctx.Post(func(c *scene.Context) {
				r.connState = "error"
				var mm *protocol.MismatchError
				if errors.As(err, &mm) {
					r.connErr = mm.SummaryLoc(isZH(r.locale))
					c.ShowToast(r.connErr, scene.ToastError)
					return
				}
				r.connErr = err.Error()
			})
			return
		}
		if profs, err := r.client.Profiles(r.appCtx); err == nil {
			ctx.Post(func(*scene.Context) {
				r.profiles = profs.Profiles
				r.defaultProfID = profs.DefaultID
			})
		}

		var allSessions []app.Session
		if list, err := r.client.Sessions(r.appCtx, "", "false"); err == nil {
			allSessions = list
		}
		sid := targetSID
		if sid == "" && len(allSessions) > 0 {
			absWS, _ := filepath.Abs(ws)
			if realWS, rerr := filepath.EvalSymlinks(absWS); rerr == nil {
				absWS = realWS
			}
			for _, s := range allSessions {
				if s.Workspace == absWS || s.Workspace == ws {
					sid = s.ID
					break
				}
			}
		}
		if sid == "" {
			created, err := r.client.CreateSession(r.appCtx, ws, "", "", "workspace-write", false)
			if err != nil {
				ctx.Post(func(*scene.Context) {
					r.connState = "error"
					r.connErr = r.tr("Failed to create session: ", "创建会话失败：") + err.Error()
				})
				return
			}
			sid = created.ID
		}
		var others []app.Session
		for _, s := range allSessions {
			if s.ID != sid {
				others = append(others, s)
			}
		}
		ctx.Post(func(c *scene.Context) {
			r.recentSessions = others
			r.syncRecentSignal()
			r.attachSession(c, sid)
		})
	}()
}

func (r *Root) attachSession(ctx *scene.Context, sessionID string) {
	if r.sseCancel != nil {
		r.sseCancel()
		r.sseCancel = nil
	}
	sctx, cancel := context.WithCancel(r.appCtx)
	r.sseCancel = cancel
	r.connState = "connecting"
	r.connErr = ""
	r.approvalSending = false

	go func() {
		backoff := 500 * time.Millisecond
		for sctx.Err() == nil {
			snap, err := r.client.Snapshot(sctx, sessionID)
			if err != nil {
				if sctx.Err() != nil {
					return
				}
				ctx.Post(func(*scene.Context) {
					r.connState = "reconnecting"
					r.connErr = err.Error()
				})
				select {
				case <-sctx.Done():
					return
				case <-time.After(backoff):
					backoff = min(4*time.Second, backoff*2)
					continue
				}
			}
			backoff = 500 * time.Millisecond
			after := snap.After
			ws := snap.Session.Workspace
			ctx.Post(func(c *scene.Context) {
				r.state = NewSessionState(snap)
				r.projValid = false
				r.connState = "connected"
				r.connErr = ""
				r.syncSignals(c.Now)
				r.shell.Transcript().ScrollToBottom()
			})

			go r.refreshSessionMeta(sctx, ctx, sessionID, ws)

			streamErr := r.client.StreamSessionEvents(sctx, sessionID, after,
				func(ev app.Event) {
					after = max(after, ev.ID)
					ctx.Post(func(uiCtx *scene.Context) {
						if r.state == nil || r.state.Snap.Session.ID != sessionID {
							return
						}
						if r.state.ApplyEvent(ev) {
							switch ev.Type {
							case "run.queued", "run.started":
								r.activeRunStart = uiCtx.Now
							case "approval.requested":
								if !uiCtx.Focused {
									var appr app.Approval
									_ = json.Unmarshal(ev.Data, &appr)
									if appr.Kind == "question" || appr.Tool == "ask_user" {
										uiCtx.Notify(r.tr("cobo · Question", "cobo · 等待回答"), r.tr("Agent needs your input", "Agent 提出了需要确认的问题"))
									} else {
										uiCtx.Notify(r.tr("cobo · Approval needed", "cobo · 等待审批"), r.tr("Tool "+appr.Tool+" requires approval", "工具 "+appr.Tool+" 需要你的确认"))
									}
								}
							case "run.completed":
								r.composer.SteerMode = false
								if !uiCtx.Focused && !r.activeRunStart.IsZero() && uiCtx.Now.Sub(r.activeRunStart) >= 5*time.Second {
									uiCtx.Notify(r.tr("cobo · Completed", "cobo · 任务完成"), filepath.Base(r.state.Snap.Session.Workspace))
								}
								r.activeRunStart = time.Time{}
							case "run.failed", "run.interrupted":
								r.composer.SteerMode = false
								if !uiCtx.Focused {
									uiCtx.Notify(r.tr("cobo · Interrupted / Failed", "cobo · 任务中断/失败"), filepath.Base(r.state.Snap.Session.Workspace))
								}
								r.activeRunStart = time.Time{}
							case "run.cancelled":
								r.composer.SteerMode = false
								r.activeRunStart = time.Time{}
							case "context.cleared":
								r.shell.Transcript().ScrollToBottom()
							case "session.rewound":
								r.shell.Transcript().ScrollToBottom()
							}
						}
					})
				},
				func(p app.Partial) {
					ctx.Post(func(*scene.Context) {
						if r.state != nil && r.state.Snap.Session.ID == sessionID {
							r.state.ApplyPartial(p)
						}
					})
				},
			)
			if sctx.Err() != nil {
				return
			}
			if streamErr != nil {
				ctx.Post(func(*scene.Context) {
					r.connState = "reconnecting"
					r.connErr = streamErr.Error()
				})
			}
			select {
			case <-sctx.Done():
				return
			case <-time.After(backoff):
				backoff = min(4*time.Second, backoff*2)
			}
		}
	}()
}

func (r *Root) refreshSessionMeta(sctx context.Context, uiCtx *scene.Context, sessionID, workspace string) {
	if files, err := r.client.SessionFiles(sctx, sessionID, "", 1000); err == nil {
		uiCtx.Post(func(*scene.Context) { r.filesCache = files })
	}
	if exts, err := r.client.Extensions(sctx, workspace, sessionID); err == nil {
		uiCtx.Post(func(*scene.Context) {
			r.extensions = exts
			r.extCmds = CollectExtensionCommands(exts)
		})
	}
	if skills, err := r.client.Skills(sctx, workspace, sessionID); err == nil {
		uiCtx.Post(func(*scene.Context) { r.skills = skills })
	}
	if workspace != "" {
		if st, err := r.client.WorkspaceTrust(sctx, workspace); err == nil {
			uiCtx.Post(func(*scene.Context) { r.SetWorkspaceTrust(st) })
		}
	}
	hctx, cancel := context.WithTimeout(sctx, 8*time.Second)
	defer cancel()
	if statuses, err := r.client.MCPHealth(hctx, workspace, sessionID); err == nil {
		uiCtx.Post(func(*scene.Context) { r.mcpHealth = statuses })
	}
	if plist, err := r.client.MCPPrompts(hctx, workspace, sessionID); err == nil {
		uiCtx.Post(func(*scene.Context) { r.mcpPrompts = plist.Prompts })
	}
}

func (r *Root) activeProfile() *app.Profile {
	if r.state == nil {
		return nil
	}
	pid := r.state.Snap.Session.ProfileID
	if pid == "" {
		pid = r.defaultProfID
	}
	for i := range r.profiles {
		if r.profiles[i].ID == pid {
			return &r.profiles[i]
		}
	}
	return nil
}

func (r *Root) activeModelName() string {
	if p := r.activeProfile(); p != nil {
		if p.Model != "" {
			return p.Model
		}
		return p.Name
	}
	if r.state != nil && len(r.state.Snap.Runs) > 0 {
		return r.state.Snap.Runs[len(r.state.Snap.Runs)-1].Model
	}
	return ""
}

func (r *Root) activeContextWindow() int {
	if p := r.activeProfile(); p != nil {
		return p.Context
	}
	return 0
}

func isQuestionApproval(appr *app.Approval) bool {
	return appr != nil && (appr.Kind == "question" || appr.Tool == "ask_user")
}

func (r *Root) sendApprovalCancel(ctx *scene.Context, appr *app.Approval) {
	if r.approvalSending || r.client == nil {
		return
	}
	r.approvalSending = true
	id := appr.ID
	go func() {
		_, err := r.client.AnswerApproval(r.appCtx, id, app.ApprovalAnswer{
			Approve: false, Scope: "deny",
		})
		ctx.Post(func(c *scene.Context) {
			r.approvalSending = false
			if err != nil {
				c.ShowToast(r.tr("Failed to submit: ", "提交失败：")+err.Error(), scene.ToastError)
				return
			}
			c.ShowToast(r.tr("Question skipped", "已跳过提问"), scene.ToastWarn)
		})
	}()
}

func (r *Root) submitQuestionAnswer(ctx *scene.Context, appr *app.Approval, note string) {
	if r.approvalSending || r.client == nil {
		return
	}
	r.approvalSending = true
	id := appr.ID
	go func() {
		_, err := r.client.AnswerApproval(r.appCtx, id, app.ApprovalAnswer{
			Approve: true, Scope: "allow_once", Note: note,
		})
		ctx.Post(func(c *scene.Context) {
			r.approvalSending = false
			if err != nil {
				c.ShowToast(r.tr("Failed to submit answer: ", "提交回答失败：")+err.Error(), scene.ToastError)
				return
			}
			c.ShowToast(r.tr("Answer submitted", "已提交回答"), scene.ToastOK)
		})
	}()
}

func (r *Root) sendApprovalDecision(ctx *scene.Context, appr *app.Approval, d agentkit.Decision) {
	if r.approvalSending || r.client == nil {
		return
	}
	r.approvalSending = true
	rule := strings.TrimSpace(appr.SuggestedRule)
	note := strings.TrimSpace(d.Note)
	var ans app.ApprovalAnswer
	switch d.Kind {
	case agentkit.DecisionAllowOnce:
		ans = app.ApprovalAnswer{Approve: true, Scope: "allow_once"}
	case agentkit.DecisionAllowSession:
		ans = app.ApprovalAnswer{Approve: true, Scope: "allow_session", Rule: rule}
	case agentkit.DecisionAllowAlways:
		ans = app.ApprovalAnswer{Approve: true, Scope: "allow_always", Rule: rule}
	default:
		ans = app.ApprovalAnswer{Approve: false, Scope: "deny", Note: note}
	}
	id := appr.ID
	go func() {
		_, err := r.client.AnswerApproval(r.appCtx, id, ans)
		ctx.Post(func(c *scene.Context) {
			r.approvalSending = false
			if err != nil {
				c.ShowToast(r.tr("Failed to submit approval: ", "提交审批失败：")+err.Error(), scene.ToastError)
				return
			}
			if ad := r.shell.ApprovalDock(); ad != nil {
				ad.ClearNote()
			}
			if ans.Approve {
				c.ShowToast(r.tr("Approved (", "已批准（")+formatApprovalScopeLoc(r.locale, ans.Scope)+r.tr(")", "）"), scene.ToastOK)
			} else if note != "" {
				c.ShowToast(r.tr("Denied with guidance note", "已拒绝并发送指导意见"), scene.ToastWarn)
			} else {
				c.ShowToast(r.tr("Action denied", "已拒绝该操作"), scene.ToastWarn)
			}
		})
	}()
}

// NeedsTick satisfies scene.Root / scene.Ticker.
// Waiting-for-approval runs are completely idle (0% CPU, 0 ticks).
func (r *Root) NeedsTick(now time.Time) bool {
	if r.connState == "connecting" || r.connState == "reconnecting" {
		return true
	}
	if r.state != nil {
		if ar := r.state.ActiveRun(); ar != nil && ar.State != "waiting" {
			return true
		}
	}
	return r.rt.NeedsTick(now)
}

// Tick advances animations and reactive dirty state, returning true only when
// visible UI state or a quantized animation phase actually changed.
func (r *Root) Tick(ctx *scene.Context) bool {
	r.lastCtx = ctx
	r.syncSignals(ctx.Now)
	return r.rt.Tick(ctx)
}

// HandleAction handles global direct & Ctrl+X leader chord shortcuts.
func (r *Root) HandleAction(ctx *scene.Context, action string) {
	r.lastCtx = ctx
	if action == "palette" {
		r.openPalette(ctx)
		return
	}
	for _, command := range tuiCommands {
		if command.action == action && action != "" {
			command.run(r, ctx, "")
			return
		}
	}
}

// HandleInterrupt implements layered Ctrl+C protection so accidental Ctrl+C
// never destroys an unsent draft or closes the TUI unexpectedly.
func (r *Root) HandleInterrupt(ctx *scene.Context) bool {
	r.lastCtx = ctx
	if qw := r.shell.QuestionWizard(); qw != nil && qw.ClearCustom() {
		r.lastCtrlCAt = time.Time{}
		ctx.ShowToast(r.tr("Cleared answer input (press Ctrl+C again to quit)", "已清空回答输入（再按 Ctrl+C 退出）"), scene.ToastInfo)
		return true
	}
	if ad := r.shell.ApprovalDock(); ad != nil && ad.ClearNote() {
		r.lastCtrlCAt = time.Time{}
		ctx.ShowToast(r.tr("Cleared input (press Ctrl+C again to quit)", "已清空输入（再按 Ctrl+C 退出）"), scene.ToastInfo)
		return true
	}
	if r.composer.DismissCompletion() {
		r.lastCtrlCAt = time.Time{}
		return true
	}
	if !r.composer.Buf.Empty() {
		r.composer.Clear()
		r.attachments = nil
		r.lastCtrlCAt = time.Time{}
		ctx.ShowToast(r.tr("Draft cleared · press Ctrl+C again to quit", "已清空草稿 · 再按一次 Ctrl+C 退出"), scene.ToastInfo)
		return true
	}
	now := ctx.Now
	if now.IsZero() {
		now = time.Now()
	}
	if !r.lastCtrlCAt.IsZero() && now.Sub(r.lastCtrlCAt) <= 1200*time.Millisecond {
		r.lastCtrlCAt = time.Time{}
		ctx.Quit()
		return true
	}
	r.lastCtrlCAt = now
	if r.state != nil && r.state.ActiveRun() != nil {
		ctx.ShowToast(r.tr("Press Ctrl+C again to quit (daemon keeps running) · Esc×2 to cancel", "再按一次 Ctrl+C 退出（后台继续运行）· Esc×2 取消任务"), scene.ToastWarn)
	} else {
		ctx.ShowToast(r.tr("Press Ctrl+C again to quit", "再按一次 Ctrl+C 退出 TUI"), scene.ToastInfo)
	}
	return true
}

// HandleKey routes keyboard input through ui.Runtime (ApprovalDock / QuestionWizard /
// AgentComposer / F12 DevTools) plus transcript scrolling and Shift+Tab mode cycling.
func (r *Root) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	r.lastCtx = ctx
	r.syncSignals(ctx.Now)

	morphed := r.shell.ApprovalDock() != nil || r.shell.QuestionWizard() != nil
	if morphed {
		if qw := r.shell.QuestionWizard(); qw != nil && r.rt.Focus().Focused() != qw.Node() {
			r.rt.Focus().Focus(qw.Node(), ctx.Now)
		} else if ad := r.shell.ApprovalDock(); ad != nil && r.rt.Focus().Focused() != ad.Node() {
			r.rt.Focus().Focus(ad.Node(), ctx.Now)
		}
	}
	if !morphed {
		if ev.Code == input.KeyTab && ev.Mod&input.ModShift != 0 {
			r.cycleMode(ctx)
			return true
		}
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "?" && r.composer.Buf.Empty() && !r.composer.CompletionOpen() {
			r.openHelp(ctx)
			return true
		}
		switch ev.Code {
		case input.KeyPageUp:
			r.shell.Transcript().PageUp()
			return true
		case input.KeyPageDown:
			r.shell.Transcript().PageDown()
			return true
		case input.KeyHome:
			if r.composer.Buf.Empty() {
				r.shell.Transcript().ScrollToTop()
				return true
			}
		case input.KeyEnd:
			if r.composer.Buf.Empty() {
				r.shell.Transcript().ScrollToBottom()
				return true
			}
		case input.KeyUp:
			if ev.Mod&input.ModCtrl != 0 {
				r.shell.Transcript().JumpPrevTurn()
				return true
			}
			if ev.Mod&input.ModAlt != 0 {
				r.shell.Transcript().ScrollBy(-3)
				return true
			}
		case input.KeyDown:
			if ev.Mod&input.ModCtrl != 0 {
				r.shell.Transcript().JumpNextTurn()
				return true
			}
			if ev.Mod&input.ModAlt != 0 {
				r.shell.Transcript().ScrollBy(3)
				return true
			}
		case input.KeyEscape:
			if !r.composer.CompletionOpen() && r.state != nil && r.state.ActiveRun() != nil {
				now := ctx.Now
				if now.IsZero() {
					now = time.Now()
				}
				if !r.lastEscAt.IsZero() && now.Sub(r.lastEscAt) <= 1200*time.Millisecond {
					r.lastEscAt = time.Time{}
					r.cancelActiveRun(ctx)
				} else {
					r.lastEscAt = now
					ctx.ShowToast(r.tr("Press Esc again to cancel active run", "再按一次 Esc 取消当前任务"), scene.ToastWarn)
				}
				return true
			}
		}
		if r.rt.Focus().Focused() == nil {
			r.rt.Focus().Focus(r.composer.Node(), ctx.Now)
		}
	}
	return r.rt.HandleKey(ctx, ev)
}

// HandlePaste delegates bracketed paste to ui.Runtime's focused element.
func (r *Root) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	r.lastCtx = ctx
	r.syncSignals(ctx.Now)
	return r.rt.HandlePaste(ctx, ev)
}

// HandleMouse delegates pointer routing & hover tracking to ui.Runtime.
func (r *Root) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	r.lastCtx = ctx
	r.syncSignals(ctx.Now)
	return r.rt.HandleMouse(ctx, ev, hitID)
}

func (r *Root) prepareFrame(ctx *scene.Context) {
	r.lastCtx = ctx
	if r.client != nil && !r.started && (r.state == nil || !r.state.Loaded) {
		r.bootstrap(ctx)
	}
	r.syncSignals(ctx.Now)
	ws := r.opts.Workspace
	var appr *app.Approval
	if r.state != nil {
		if strings.TrimSpace(r.state.Snap.Session.Workspace) != "" {
			ws = r.state.Snap.Session.Workspace
		}
		appr = r.state.PendingApproval()
	}
	r.syncTerminalTitle(ctx, ws, appr)
}

// Paint bootstraps the daemon connection if needed, syncs reactive signals, updates
// the OSC 2 window title, and delegates rendering to ui.Runtime + agentkit.Shell.
func (r *Root) Paint(ctx *scene.Context, screen buffer.Rect) {
	r.prepareFrame(ctx)
	r.rt.Paint(ctx, screen)
}

// PaintDamagedFrame satisfies scene.DamagedPainter for O(changed) double-buffered
// partial repainting with DiffRenderer.RenderSwap.
func (r *Root) PaintDamagedFrame(ctx *scene.Context, prevDamage *buffer.Damage) render.CursorSpec {
	r.prepareFrame(ctx)
	return r.rt.PaintDamagedFrame(ctx, prevDamage)
}

// MarkAllDamage satisfies scene.DamagedPainter.
func (r *Root) MarkAllDamage() {
	r.rt.MarkAllDamage()
}

// Cursor returns the clipped hardware IME cursor from ui.Runtime's FocusManager.
func (r *Root) Cursor(ctx *scene.Context) render.CursorSpec {
	return r.rt.Cursor(ctx)
}

// openInspector opens a crisp on-demand floating session overview (/status / Ctrl+B / click ctx meter).
func (r *Root) openInspector(ctx *scene.Context) {
	d := newListDialog(r.alloc, r.locale, r.tr("Session Status (/status)", "会话总览 (/status)"), r.tr("↑↓ select · Enter open · Esc close", "↑↓ 选择 · Enter 跳转 · Esc 关闭"), 40)
	d.onClose = func(_ *scene.Context, _ bool) {
		r.sideOpen = false
		r.persistTUILocal()
	}
	var items []widget.ListItem

	// Session title, Model, Permission, Effort & Goal at top for instant visibility.
	sessionDesc := strings.TrimSpace(r.cachedTitle)
	if sessionDesc == "" && r.state != nil {
		sessionDesc = CleanText(r.state.Snap.Session.Title)
	}
	if sessionDesc == "" {
		sessionDesc = r.tr("Untitled", "未命名")
	}
	items = append(items, widget.ListItem{ID: "session", Label: r.tr("Session", "会话名称"), Description: sessionDesc, Tag: "/rename"})

	modelDesc := r.activeModelName()
	if modelDesc == "" {
		modelDesc = r.tr("Not configured (press Enter to set up)", "未配置（按 Enter 设置）")
	}
	items = append(items, widget.ListItem{ID: "model", Label: r.tr("Model", "模型"), Description: modelDesc, Tag: "/model"})

	permDesc := r.tr("workspace-write", "工作区写入")
	if r.state != nil && r.state.Snap.Session.Mode != "" {
		permDesc = ModeLabelLoc(r.locale, r.state.Snap.Session.Mode)
	}
	items = append(items, widget.ListItem{ID: "permission", Label: r.tr("Permission", "权限模式"), Description: permDesc, Tag: "/permission"})

	effortDesc := r.tr("inherit (config default)", "继承全局配置")
	if r.state != nil && strings.TrimSpace(r.state.Snap.Session.Effort) != "" {
		effortDesc = r.state.Snap.Session.Effort
	}
	items = append(items, widget.ListItem{ID: "effort", Label: r.tr("Reasoning effort", "推理深度"), Description: effortDesc, Tag: "/effort"})

	goalDesc := r.tr("None (set a persistent goal with /goal)", "未设置（可用 /goal 锚定持久目标）")
	goalTag := "/goal"
	if r.state != nil && strings.TrimSpace(r.state.Snap.Session.Goal) != "" {
		goalDesc = singleLineSnippet(CleanText(r.state.Snap.Session.Goal), 160)
		goalTag = r.tr("● active", "● 生效中")
	}
	items = append(items, widget.ListItem{ID: "goal", Label: r.tr("Session goal", "持久化目标"), Description: goalDesc, Tag: goalTag})

	cu := r.state.ComputeContextUsage(r.activeContextWindow())
	ctxDesc := r.tr("No token telemetry yet", "尚无 token 记录")
	if cu.HasData {
		ctxDesc = cu.Label
		if cu.CachePct > 0 {
			ctxDesc += fmt.Sprintf(" · %d%% cache hit", cu.CachePct)
		}
	}
	items = append(items, widget.ListItem{ID: "ctx", Label: r.tr("Context window", "上下文窗口"), Description: ctxDesc, Tag: "/context"})

	costDesc := r.tr("View session tokens, cache savings & daily budget", "查看会话 Token、缓存节省与今日预算")
	if cu.HasData && cu.CostUSD > 0 {
		costDesc = fmt.Sprintf("$%.4f", cu.CostUSD)
		if cu.CacheSavedUSD > 0 {
			costDesc += fmt.Sprintf(" (saved $%.4f)", cu.CacheSavedUSD)
		}
	}
	items = append(items, widget.ListItem{ID: "cost", Label: r.tr("Cost & budget", "费用与预算"), Description: costDesc, Tag: "/cost"})

	if r.state != nil && len(r.state.Snap.Todos) > 0 {
		for _, td := range r.state.Snap.Todos {
			mark := "○"
			switch td.Status {
			case "in_progress":
				mark = "●"
			case "completed":
				mark = "✓"
			case "cancelled":
				mark = "✕"
			}
			items = append(items, widget.ListItem{
				ID:          "todo:" + td.ID,
				Label:       mark + " " + CleanText(td.Content),
				Description: r.tr("Task · ", "任务清单 · ") + td.Status,
				Tag:         td.Status,
			})
		}
	}

	if files := r.state.ChangedFilesFromHistory(); len(files) > 0 {
		for _, f := range files {
			stat := ""
			if f.Added > 0 || f.Removed > 0 {
				stat = fmt.Sprintf("+%d -%d", f.Added, f.Removed)
			}
			items = append(items, widget.ListItem{ID: "file:" + f.Path, Label: r.tr("Modified · ", "改动 · ") + filepath.Base(f.Path), Description: f.Path, Tag: stat, Data: f.Path})
		}
	} else {
		items = append(items, widget.ListItem{ID: "diff", Label: r.tr("Workspace diff", "工作区 Diff"), Description: r.tr("Inspect uncommitted Git changes", "查看未提交 Git 变更"), Tag: "/diff"})
	}

	if r.state != nil && len(r.state.Snap.Checkpoints) > 0 {
		items = append(items, widget.ListItem{
			ID:          "rewind",
			Label:       r.tr("Checkpoints", "回滚检查点"),
			Description: r.tr(fmt.Sprintf("%d restorable checkpoints", len(r.state.Snap.Checkpoints)), fmt.Sprintf("共 %d 个可恢复检查点", len(r.state.Snap.Checkpoints))),
			Tag:         "/rewind",
		})
	}
	if r.state != nil && len(r.state.Snap.Agents) > 0 {
		items = append(items, widget.ListItem{
			ID:          "agents",
			Label:       r.tr("Agents", "子 Agent"),
			Description: r.tr(fmt.Sprintf("%d delegated runs", len(r.state.Snap.Agents)), fmt.Sprintf("共 %d 个委派任务", len(r.state.Snap.Agents))),
			Tag:         "/agents",
		})
	}
	for _, st := range r.mcpHealth {
		tag := "○ disabled"
		if st.Enabled {
			if st.Healthy {
				tag = fmt.Sprintf("● %d tools", len(st.Tools))
			} else {
				tag = "✕ error"
			}
		}
		items = append(items, widget.ListItem{ID: "mcp", Label: "MCP · " + CleanText(st.Name), Description: st.Transport, Tag: tag})
	}
	daemonDesc := "cobod (" + r.connState + ")"
	daemonTag := "/daemon"
	if r.client == nil {
		daemonDesc = r.tr("Preview mode (demo)", "预览模式（demo）")
		daemonTag = ctx.Theme.Name
	} else {
		st := daemonctl.Inspect(r.appCtx, r.opts.HomeDir, r.opts.ClientVersion)
		if st.Healthy {
			ver := st.Endpoint.Version
			if ver == "" {
				ver = "legacy"
			}
			if st.Endpoint.PID > 0 {
				daemonDesc = fmt.Sprintf("cobod %s · PID %d", ver, st.Endpoint.PID)
			} else {
				daemonDesc = fmt.Sprintf("cobod %s", ver)
			}
			if st.Stale {
				daemonTag = r.tr("▲ outdated", "▲ 版本较旧")
			} else {
				daemonTag = r.tr("● running", "● 运行中")
			}
		}
	}
	items = append(items, widget.ListItem{
		ID:          "daemon",
		Label:       r.tr("Daemon", "后台守护进程"),
		Description: daemonDesc,
		Tag:         daemonTag,
	})
	items = append(items, widget.ListItem{
		ID:          "doctor",
		Label:       r.tr("Diagnostics", "环境体检"),
		Description: r.tr("Check sandbox, provider, MCP, rg, LSP & trust", "检测沙箱、模型、MCP、rg、LSP 与信任状态"),
		Tag:         "/doctor",
	})

	d.list.SetItems(items)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		switch {
		case it.ID == "session":
			r.commandRename(c, "")
		case it.ID == "model":
			r.openModels(c)
		case it.ID == "permission":
			r.openModes(c)
		case it.ID == "effort":
			r.commandEffort(c, "")
		case it.ID == "goal":
			r.commandGoal(c, "")
		case it.ID == "ctx":
			r.openContext(c)
		case it.ID == "cost":
			r.openCost(c)
		case strings.HasPrefix(it.ID, "file:"):
			r.openDiff(c, it.Data.(string))
		case it.ID == "diff":
			r.openDiff(c, "")
		case it.ID == "rewind":
			r.openRewind(c)
		case it.ID == "agents":
			r.openSubagents(c, "")
		case it.ID == "mcp":
			r.openMCP(c)
		case it.ID == "daemon":
			r.openDaemon(c)
		case it.ID == "doctor":
			r.openDoctor(c)
		}
	}
	ctx.PushOverlay(d)
}

func (r *Root) syncTerminalTitle(ctx *scene.Context, ws string, appr *app.Approval) {
	name := strings.TrimSpace(r.cachedTitle)
	if name == "" {
		base := filepath.Base(strings.TrimSpace(ws))
		if base != "" && base != "." && base != "/" {
			name = base
		}
	}
	label := "cobo"
	if name != "" {
		label = "cobo · " + name
	}
	switch {
	case appr != nil && isQuestionApproval(appr):
		ctx.SetTitle(r.tr("🔔 Question · ", "🔔 等待回答 · ") + label)
	case appr != nil:
		ctx.SetTitle(r.tr("🔔 Approval · ", "🔔 等待审批 · ") + label)
	case r.state != nil && r.state.ActiveRun() != nil:
		ctx.SetTitle("⏳ " + label)
	case r.state != nil && len(r.state.Snap.Runs) > 0 && r.state.Snap.Runs[len(r.state.Snap.Runs)-1].State == "failed":
		ctx.SetTitle("✕ " + label)
	default:
		ctx.SetTitle(label)
	}
}

// Run launches the interactive Cobo TUI bound to stdio, supporting DEC 2031 live
// dark/light theme sync and clean external $EDITOR handoff.
func Run(opts Options) error {
	cli := NewClient(opts.HomeDir, opts.URL, opts.Token)
	root := NewRoot(cli, opts)
	defer root.Close()
	km := BuildKeymap()
	th := ResolveInitialTheme(opts)
	autoTheme := strings.TrimSpace(opts.ThemeID) == "" && strings.TrimSpace(os.Getenv("COBO_THEME")) == "" && LoadPrefs(opts.HomeDir).ThemeID == ""

	for {
		tty, err := term.Open(os.Stdin, os.Stdout)
		if err != nil {
			return fmt.Errorf("cobo-tui requires an interactive terminal: %w", err)
		}
		termOpts := term.DefaultOptions()
		if v := strings.TrimSpace(os.Getenv("COBO_KITTY_KEYS")); v == "1" || strings.EqualFold(v, "true") {
			termOpts.KittyKeyboard = true
		} else if v == "0" || strings.EqualFold(v, "false") {
			termOpts.KittyKeyboard = false
		}
		if _, err := tty.Enter(termOpts); err != nil {
			return fmt.Errorf("failed to initialize terminal: %w", err)
		}
		var runErr error
		func() {
			defer func() {
				_ = tty.Restore()
				if rec := recover(); rec != nil {
					runErr = fmt.Errorf("cobo-tui panic (terminal restored): %v", rec)
				}
			}()
			appInst, err := scene.NewApp(tty, root, th, km)
			if err != nil {
				runErr = err
				return
			}
			root.rt.AttachApp(appInst)
			appInst.OnAction(root.HandleAction)
			if autoTheme {
				appInst.OnThemeChange(func(c *scene.Context, light bool) {
					c.SetTheme(theme.Default(light).WithTransparent(c.Theme.Transparent))
				})
			}
			runErr = appInst.Run()
			th = appInst.Theme()
		}()
		if runErr != nil {
			return runErr
		}
		if !root.wantEditor {
			return nil
		}
		root.wantEditor = false
		if targetFile := strings.TrimSpace(root.editorFile); targetFile != "" {
			root.editorFile = ""
			_ = openFileInExternalEditor(targetFile)
			// Reload UI preferences in case the user edited ~/.cobo/config.json.
			root.prefs = LoadPrefs(opts.HomeDir)
			if loc, ok := i18n.Lookup(root.prefs.Language); ok {
				root.SetLocale(loc)
			}
			th = ResolveInitialTheme(opts)
			continue
		}
		edited, err := editInExternalEditor(root.editorDraft)
		if err == nil {
			root.composer.SetDraft(edited)
		}
	}
}

func openFileInExternalEditor(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			return err
		}
	}
	editor := strings.TrimSpace(os.Getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
	}
	parts := strings.Fields(editor)
	cmd := exec.Command(parts[0], append(parts[1:], path)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func editInExternalEditor(initial string) (string, error) {
	editor := strings.TrimSpace(os.Getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
	}
	tmp, err := os.CreateTemp("", "cobo-draft-*.md")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.WriteString(initial); err != nil {
		_ = tmp.Close()
		return "", err
	}
	_ = tmp.Close()

	parts := strings.Fields(editor)
	cmd := exec.Command(parts[0], append(parts[1:], tmpPath)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return "", err
	}
	raw, err := os.ReadFile(tmpPath)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(raw), "\r\n"), nil
}
