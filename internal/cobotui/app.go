package cobotui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"cobo.local/agent/internal/app"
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
	HomeDir     string
	URL         string
	Token       string
	SessionID   string
	Workspace   string
	ThemeID     string
	Transparent *bool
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
	alloc    *scene.HitAlloc // used by floating scene.Overlay dialogs in overlays.go
	tools    *toolrender.Registry
	rt       *ui.Runtime
	shell    *agentkit.Shell
	composer *agentkit.AgentComposer

	// Reactive Signals feeding agentkit.Shell.
	sigStatus    *state.Signal[agentkit.RunStatus]
	sigBlocks    *state.Signal[[]agentkit.Block]
	sigTodos     *state.Signal[[]agentkit.TodoItem]
	sigQueue     *state.Signal[[]agentkit.QueuedInput]
	sigUntrusted *state.Signal[bool]
	sigApproval  *state.Signal[*agentkit.ApprovalRequest]
	sigQuestion  *state.Signal[*agentkit.QuestionSet]
	sigRecent    *state.Signal[[]agentkit.RecentSession]

	lastProjKey  projectionKey
	projValid    bool
	blockBySeq   map[int64]string
	lastQuestion *agentkit.QuestionSet
	lastCtx      *scene.Context

	// Live daemon state.
	state          *SessionState
	profiles       []app.Profile
	defaultProfID  string
	recentSessions []app.Session
	mcpHealth      []app.MCPServerStatus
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

	// Set when user triggers Ctrl+X e / /edit so Run() suspends raw mode cleanly for $EDITOR.
	wantEditor  bool
	editorDraft string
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
	tools := toolrender.NewLocalizedRegistry(i18n.ZhCN)

	r := &Root{
		client:       client,
		opts:         opts,
		prefs:        prefs,
		alloc:        scene.NewHitAlloc(),
		tools:        tools,
		sigStatus:    state.New(agentkit.RunStatus{}),
		sigBlocks:    state.New([]agentkit.Block(nil)),
		sigTodos:     state.New([]agentkit.TodoItem(nil)),
		sigQueue:     state.New([]agentkit.QueuedInput(nil)),
		sigUntrusted: state.New(false),
		sigApproval:  state.New[*agentkit.ApprovalRequest](nil),
		sigQuestion:  state.New[*agentkit.QuestionSet](nil),
		sigRecent:    state.New([]agentkit.RecentSession(nil)),
		blockBySeq:   make(map[int64]string),
		connState:    "connecting",
		sideOpen:     sideOpen,
		splitDiff:    splitDiff,
		appCtx:       appCtx,
		appCancel:    appCancel,
	}

	slash := &edit.SlashProvider{
		Commands: func() []edit.SlashCommand {
			return MergedSlashCommandsWithSkills(r.extCmds, r.skills)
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
		Subtitle:     "输入指令开始对话 · / 命令 · @ 引用文件 · ! 执行 Shell · Ctrl+P 命令面板 · ? 快捷键",
		Locale:       i18n.ZhCN,
		Status:       r.sigStatus,
		Blocks:       r.sigBlocks,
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
				r.savePrefs(r.lastCtx.Theme)
				r.openInspector(r.lastCtx)
			}
		},
	})
	r.shell.Transcript().SetSplitDiff(splitDiff)

	r.composer = r.shell.Composer()
	r.composer.Prompt = "❯ "
	r.composer.MaxVisibleRows = 5
	r.composer.Placeholder = "输入指令，/ 唤起命令，@ 引用文件，! 执行 Shell…"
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
				r.lastCtx.ShowToast("运行中按 Tab 可切换立即转向（»）", scene.ToastInfo)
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
	r.rt.SetLocale(i18n.ZhCN)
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
			Updated: s.Created,
		})
	}
	r.sigRecent.Set(items)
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

// syncSignals pushes SessionState deltas into reactive agentkit.Shell Signals.
// Blocks, todos, queue, and approvals re-project strictly when SessionState.Version
// or connection state changes, keeping pulse-tick frames O(1) with zero rebuilds.
func (r *Root) syncSignals(now time.Time) {
	var key projectionKey
	key.connState = r.connState
	key.connErr = r.connErr
	if r.state != nil {
		key.sessionID = r.state.Snap.Session.ID
		key.stateVer = r.state.Version
	}

	state.Batch(func() {
		if !r.projValid || key != r.lastProjKey {
			r.lastProjKey = key
			r.projValid = true

			blocks := projectBlocks(r.state, r.connState, r.connErr, r.blockBySeq)
			r.sigBlocks.Set(blocks)

			if r.state != nil {
				todos := make([]agentkit.TodoItem, len(r.state.Snap.Todos))
				for i, td := range r.state.Snap.Todos {
					todos[i] = agentkit.TodoItem{ID: td.ID, Content: td.Content, Status: td.Status}
				}
				r.sigTodos.Set(todos)

				queue := make([]agentkit.QueuedInput, len(r.state.Snap.PendingInputs))
				for i, pi := range r.state.Snap.PendingInputs {
					queue[i] = agentkit.QueuedInput{
						ID:    strconv.FormatInt(pi.ID, 10),
						Text:  pi.Text,
						Steer: pi.Kind == "steering",
					}
				}
				r.sigQueue.Set(queue)

				pendingCount := 0
				for _, a := range r.state.Snap.Approvals {
					if a.Approve == nil {
						pendingCount++
					}
				}
				appr := r.state.PendingApproval()
				if isQuestionApproval(appr) {
					qs := parseQuestionSet(appr)
					r.lastQuestion = qs
					r.sigApproval.Set(nil)
					r.sigQuestion.Set(qs)
				} else {
					r.lastQuestion = nil
					r.sigQuestion.Set(nil)
					r.sigApproval.Set(projectApproval(appr, pendingCount))
				}
			} else {
				r.lastQuestion = nil
				r.sigTodos.Set(nil)
				r.sigQueue.Set(nil)
				r.sigApproval.Set(nil)
				r.sigQuestion.Set(nil)
			}
		}

		r.sigUntrusted.Set(r.showTrustStrip())

		var st agentkit.RunStatus
		st.ConnState = r.connState
		st.Model = r.activeModelName()
		if r.state != nil {
			st.SessionTitle = CleanText(r.state.Snap.Session.Title)
			st.Workspace = shortHomePath(r.state.Snap.Session.Workspace)
			st.Branch = CleanText(r.state.Snap.Session.WorktreeBranch)
			st.Mode = ModeShort(r.state.Snap.Session.Mode)
			st.DiffFiles = len(r.state.ChangedFilesFromHistory())
			for _, sa := range r.state.Snap.Subagents {
				if IsSubagentRunning(sa) {
					st.SubagentsRunning++
				}
			}
			ar := r.state.ActiveRun()
			st.Running = ar != nil && ar.State != "waiting"
			st.HasActiveTool = r.hasActiveTool()
			st.Phase = r.state.Snap.Partial.Phase
			st.Attempt = r.state.Snap.Partial.Attempt
			st.Elapsed = r.runElapsed(now)
			cu := r.state.ComputeContextUsage(r.activeContextWindow())
			if cu.HasData {
				st.ContextUsed = cu.LastInput
				st.ContextWindow = cu.ContextWindow
				st.CacheHitRatio = float32(cu.CachePct) / 100
				st.Compacted = cu.Compacted
				st.CostUSD = cu.CostUSD
				st.ShowCost = cu.CostUSD > 0
			}
		}
		if r.sigStatus.Peek() != st {
			r.sigStatus.Set(st)
		}
	})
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
func BuildKeymap() *input.Keymap {
	km := input.NewKeymap("ctrl+x", 1200*time.Millisecond)
	km.Bind("ctrl+p", "palette")
	km.Bind("ctrl+f", "find")
	km.Bind("ctrl+o", "models")
	km.Bind("ctrl+r", "toggle_reasoning")
	km.Bind("ctrl+l", "logs")
	km.Bind("ctrl+t", "themes")
	km.Bind("ctrl+b", "sidebar")
	km.Bind("ctrl+d", "diff")
	km.BindChord("p", "palette")
	km.BindChord("f", "find")
	km.BindChord("r", "toggle_reasoning")
	km.BindChord("o", "toggle_tools")
	km.BindChord("u", "toggle_todos")
	km.BindChord("w", "withdraw_input")
	km.BindChord("y", "copy_last")
	km.BindChord("t", "themes")
	km.BindChord("b", "sidebar")
	km.BindChord("d", "diff")
	km.BindChord("s", "sessions")
	km.BindChord("a", "agents")
	km.BindChord("m", "cycle_mode")
	km.BindChord("l", "logs")
	km.BindChord("k", "cancel")
	km.BindChord("e", "editor")
	km.BindChord("c", "clear_attach")
	km.BindChord("q", "quit")
	return km
}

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

func (r *Root) savePrefs(th theme.Theme) {
	r.prefs.ThemeID = th.ID
	r.prefs.Transparent = th.Transparent
	r.prefs.SideOpen = boolPtr(r.sideOpen)
	r.prefs.SplitDiff = boolPtr(r.splitDiff)
	_ = SavePrefs(r.opts.HomeDir, r.prefs)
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
			ctx.Post(func(*scene.Context) {
				r.connState = "error"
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
					r.connErr = "创建会话失败：" + err.Error()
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
										uiCtx.Notify("cobo · 等待回答", "Agent 提出了需要确认的问题")
									} else {
										uiCtx.Notify("cobo · 等待审批", "工具 "+appr.Tool+" 需要你的确认")
									}
								}
							case "run.completed":
								r.composer.SteerMode = false
								if !uiCtx.Focused && !r.activeRunStart.IsZero() && uiCtx.Now.Sub(r.activeRunStart) >= 5*time.Second {
									uiCtx.Notify("cobo · 任务完成", filepath.Base(r.state.Snap.Session.Workspace))
								}
								r.activeRunStart = time.Time{}
							case "run.failed", "run.interrupted":
								r.composer.SteerMode = false
								if !uiCtx.Focused {
									uiCtx.Notify("cobo · 任务中断/失败", filepath.Base(r.state.Snap.Session.Workspace))
								}
								r.activeRunStart = time.Time{}
							case "run.cancelled":
								r.composer.SteerMode = false
								r.activeRunStart = time.Time{}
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
				c.ShowToast("提交失败："+err.Error(), scene.ToastError)
				return
			}
			c.ShowToast("已跳过提问", scene.ToastWarn)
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
				c.ShowToast("提交回答失败："+err.Error(), scene.ToastError)
				return
			}
			c.ShowToast("已提交回答", scene.ToastOK)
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
				c.ShowToast("提交审批失败："+err.Error(), scene.ToastError)
				return
			}
			if ad := r.shell.ApprovalDock(); ad != nil {
				ad.ClearNote()
			}
			if ans.Approve {
				c.ShowToast("已批准（"+ans.Scope+"）", scene.ToastOK)
			} else if note != "" {
				c.ShowToast("已拒绝并发送指导意见", scene.ToastWarn)
			} else {
				c.ShowToast("已拒绝该操作", scene.ToastWarn)
			}
		})
	}()
}

// NeedsTick satisfies scene.Root / scene.Ticker.
func (r *Root) NeedsTick(now time.Time) bool {
	if r.connState == "connecting" || r.connState == "reconnecting" {
		return true
	}
	if r.state != nil && r.state.ActiveRun() != nil {
		return true
	}
	return r.rt.NeedsTick(now)
}

// Tick advances animations and reactive dirty state.
func (r *Root) Tick(ctx *scene.Context) bool {
	r.lastCtx = ctx
	r.syncSignals(ctx.Now)
	return r.rt.Tick(ctx) || r.NeedsTick(ctx.Now)
}

// HandleAction handles global direct & Ctrl+X leader chord shortcuts.
func (r *Root) HandleAction(ctx *scene.Context, action string) {
	r.lastCtx = ctx
	switch action {
	case "palette":
		r.openPalette(ctx)
	case "find":
		r.openFind(ctx, "")
	case "models":
		r.openModels(ctx)
	case "toggle_reasoning":
		r.toggleReasoning(ctx)
	case "toggle_tools":
		r.toggleAllTools(ctx)
	case "toggle_todos":
		r.toggleTodosInline(ctx)
	case "withdraw_input":
		r.withdrawLatestQueuedInput(ctx)
	case "copy_last":
		r.execCopy(ctx, "")
	case "themes":
		r.openThemes(ctx)
	case "sidebar":
		r.sideOpen = !r.sideOpen
		r.savePrefs(ctx.Theme)
		if r.sideOpen {
			r.openInspector(ctx)
		}
	case "diff":
		r.openDiff(ctx, "")
	case "sessions":
		r.openSessions(ctx)
	case "agents":
		r.openSubagents(ctx, "")
	case "cycle_mode":
		r.cycleMode(ctx)
	case "logs":
		r.openLogs(ctx)
	case "cancel":
		r.cancelActiveRun(ctx)
	case "editor":
		r.wantEditor = true
		r.editorDraft = r.composer.Buf.Expand()
		ctx.Quit()
	case "clear_attach":
		if len(r.attachments) > 0 {
			r.attachments = nil
			r.syncComposerAttachments()
			ctx.ShowToast("已清空待发送图片附件", scene.ToastInfo)
		}
	case "quit":
		ctx.Quit()
	}
}

// HandleInterrupt implements layered Ctrl+C protection so accidental Ctrl+C
// never destroys an unsent draft or closes the TUI unexpectedly.
func (r *Root) HandleInterrupt(ctx *scene.Context) bool {
	r.lastCtx = ctx
	if qw := r.shell.QuestionWizard(); qw != nil && qw.ClearCustom() {
		r.lastCtrlCAt = time.Time{}
		ctx.ShowToast("已清空回答输入（再按 Ctrl+C 退出）", scene.ToastInfo)
		return true
	}
	if ad := r.shell.ApprovalDock(); ad != nil && ad.ClearNote() {
		r.lastCtrlCAt = time.Time{}
		ctx.ShowToast("已清空输入（再按 Ctrl+C 退出）", scene.ToastInfo)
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
		ctx.ShowToast("已清空草稿 · 再按一次 Ctrl+C 退出", scene.ToastInfo)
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
		ctx.ShowToast("再按一次 Ctrl+C 退出（后台继续运行）· Esc×2 取消任务", scene.ToastWarn)
	} else {
		ctx.ShowToast("再按一次 Ctrl+C 退出 TUI", scene.ToastInfo)
	}
	return true
}

// HandleKey routes keyboard input through ui.Runtime (ApprovalDock / QuestionWizard /
// AgentComposer / F12 DevTools) plus transcript scrolling and Shift+Tab mode cycling.
func (r *Root) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	r.lastCtx = ctx
	r.syncSignals(ctx.Now)

	morphed := r.shell.ApprovalDock() != nil || r.shell.QuestionWizard() != nil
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
			if ev.Mod&input.ModAlt != 0 {
				r.shell.Transcript().ScrollBy(-3)
				return true
			}
		case input.KeyDown:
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
					ctx.ShowToast("再按一次 Esc 取消当前任务", scene.ToastWarn)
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

// Paint bootstraps the daemon connection if needed, syncs reactive signals, updates
// the OSC 2 window title, and delegates rendering to ui.Runtime + agentkit.Shell.
func (r *Root) Paint(ctx *scene.Context, screen buffer.Rect) {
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
	r.rt.Paint(ctx, screen)
}

// Cursor returns the clipped hardware IME cursor from ui.Runtime's FocusManager.
func (r *Root) Cursor(ctx *scene.Context) render.CursorSpec {
	return r.rt.Cursor(ctx)
}

// openInspector opens a crisp on-demand floating session overview (Ctrl+B / click ctx meter).
func (r *Root) openInspector(ctx *scene.Context) {
	d := newListDialog(r.alloc, "会话概览 · Inspector", "↑↓ 选择 · Enter 跳转", 32)
	d.onClose = func(c *scene.Context, _ bool) {
		r.sideOpen = false
		r.savePrefs(c.Theme)
	}
	var items []widget.ListItem

	cu := r.state.ComputeContextUsage(r.activeContextWindow())
	ctxDesc := "尚无 token 记录"
	if cu.HasData {
		ctxDesc = cu.Label
		if cu.CachePct > 0 {
			ctxDesc += fmt.Sprintf(" · %d%% cache hit", cu.CachePct)
		}
		if cu.CostUSD > 0 {
			ctxDesc += fmt.Sprintf(" · $%.4f", cu.CostUSD)
			if cu.CacheSavedUSD > 0 {
				ctxDesc += fmt.Sprintf(" (saved $%.4f)", cu.CacheSavedUSD)
			}
		}
	}
	items = append(items, widget.ListItem{ID: "ctx", Label: "上下文窗口", Description: ctxDesc, Tag: cu.FooterText})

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
				Description: "任务清单 · " + td.Status,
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
			items = append(items, widget.ListItem{ID: "file:" + f.Path, Label: "改动 · " + filepath.Base(f.Path), Description: f.Path, Tag: stat, Data: f.Path})
		}
	} else {
		items = append(items, widget.ListItem{ID: "diff", Label: "工作区 Diff", Description: "查看未提交 Git 变更", Tag: "Ctrl+D"})
	}

	if r.state != nil && len(r.state.Snap.Undo) > 0 {
		items = append(items, widget.ListItem{
			ID:          "undo",
			Label:       "回滚检查点",
			Description: fmt.Sprintf("共 %d 个可恢复检查点", len(r.state.Snap.Undo)),
			Tag:         "/undo",
		})
	}
	if r.state != nil && len(r.state.Snap.Subagents) > 0 {
		items = append(items, widget.ListItem{
			ID:          "agents",
			Label:       "子 Agent",
			Description: fmt.Sprintf("共 %d 个委派任务", len(r.state.Snap.Subagents)),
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
	items = append(items, widget.ListItem{
		ID:          "daemon",
		Label:       "后台守护进程",
		Description: "cobod (" + r.connState + ")",
		Tag:         ctx.Theme.Name,
	})

	d.list.SetItems(items)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		switch {
		case strings.HasPrefix(it.ID, "file:"):
			r.openDiff(c, it.Data.(string))
		case it.ID == "diff":
			r.openDiff(c, "")
		case it.ID == "undo":
			r.openUndo(c)
		case it.ID == "agents":
			r.openSubagents(c, "")
		case it.ID == "mcp":
			r.openMCP(c)
		case it.ID == "ctx":
			r.execCompact(c)
		}
	}
	ctx.PushOverlay(d)
}

func (r *Root) syncTerminalTitle(ctx *scene.Context, ws string, appr *app.Approval) {
	label := filepath.Base(strings.TrimSpace(ws))
	if label == "" || label == "." || label == "/" {
		label = "cobo"
	} else {
		label = "cobo · " + label
	}
	switch {
	case appr != nil && isQuestionApproval(appr):
		ctx.SetTitle("🔔 等待回答 · " + label)
	case appr != nil:
		ctx.SetTitle("🔔 等待审批 · " + label)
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
			return fmt.Errorf("cobo-tui 需要交互式终端：%w", err)
		}
		termOpts := term.DefaultOptions()
		if v := strings.TrimSpace(os.Getenv("COBO_KITTY_KEYS")); v == "1" || strings.EqualFold(v, "true") {
			termOpts.KittyKeyboard = true
		} else if v == "0" || strings.EqualFold(v, "false") {
			termOpts.KittyKeyboard = false
		}
		if _, err := tty.Enter(termOpts); err != nil {
			return fmt.Errorf("初始化终端失败：%w", err)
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
		edited, err := editInExternalEditor(root.editorDraft)
		if err == nil {
			root.composer.SetDraft(edited)
		}
	}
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
