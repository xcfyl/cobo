package cobotui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/markdown"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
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

type transcriptCacheKey struct {
	sessionID     string
	stateVer      uint64
	screenW       int
	viewportH     int
	splitDiff     bool
	showReasoning bool
	expandedVer   uint64
	connState     string
	modelName     string
	contextWindow int
	modeID        string
	workspace     string
	wtBranch      string
	recentCount   int
	recentHead    string
	themeID       string
	transparent   bool
}

// Root is Cobo's Chronicle Tape live TUI controller backed by pkg/tui/*.
// Full-width single-axis timeline, zero idle sidebars, borderless prompt dock
// with graduated viewfinder rule badges, and strict single-pulse status.
type Root struct {
	client   *Client
	opts     Options
	prefs    Prefs
	alloc    *scene.HitAlloc
	scroll   *widget.ScrollBox
	composer *widget.TextArea
	mdCache  *markdown.BlockCache
	tools    *toolrender.Registry

	txHits            *TranscriptHits
	apprBase          uint32
	qTabBase          uint32
	qOptBase          uint32
	hitModel          uint32
	hitMode           uint32
	hitDiff           uint32
	hitSubagent       uint32
	hitCtx            uint32
	hitTodoStrip      uint32
	hitTrustOpen      uint32
	hitTrustDismiss   uint32
	queueWithdrawBase uint32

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
	expanded       map[string]bool
	expandedVer    uint64
	showReasoning  bool
	todosExpanded  bool
	sideOpen       bool // persisted preference for optional on-demand inspector drawer
	splitDiff      bool
	attachments    []stagedAttachment
	lastCursor     render.CursorSpec
	lastEscAt      time.Time
	lastCtrlCAt    time.Time
	activeRunStart time.Time
	sseCancel      context.CancelFunc
	appCancel      context.CancelFunc
	appCtx         context.Context
	started        bool

	// Cached virtualized transcript rows (avoids 60fps full rebuilds during pulse ticks).
	cachedKey      transcriptCacheKey
	cachedValid    bool
	cachedRows     []widget.ScrollRow
	cachedRowBySeq map[int64]int

	// Active approval / multi-question ask_user card state (bound to approvalID).
	approvalID      string
	approvalSel     int
	approvalSending bool
	rejectNote      *edit.Buffer
	qCard           *questionCard

	// Set when user triggers Ctrl+X e / /edit so Run() suspends raw mode cleanly for $EDITOR.
	wantEditor  bool
	editorDraft string
}

// NewRoot builds a live Root controller (also usable headlessly with pkg/tui/testkit).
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
	alloc := scene.NewHitAlloc()
	appCtx, appCancel := context.WithCancel(context.Background())

	ta := widget.NewTextArea(alloc)
	ta.Locale = i18n.ZhCN
	ta.Borderless = true
	ta.Prompt = "❯ "
	ta.MaxVisibleRows = 5
	ta.Placeholder = "输入指令，/ 唤起命令，@ 引用文件，! 执行 Shell…"

	sb := widget.NewScrollBox(alloc, true)
	sb.Locale = i18n.ZhCN

	r := &Root{
		client:      client,
		opts:        opts,
		prefs:       prefs,
		alloc:       alloc,
		scroll:      sb,
		composer:    ta,
		mdCache:     markdown.NewBlockCache(512),
		tools:       toolrender.NewLocalizedRegistry(i18n.ZhCN),
		txHits:      &TranscriptHits{Base: alloc.Range(4096), Max: 4096, GroupByID: map[uint32]string{}, LogByID: map[uint32]string{}, SubByID: map[uint32]string{}, SessionByID: map[uint32]string{}},
		apprBase:          alloc.Range(4),
		qTabBase:          alloc.Range(maxQuestionTabs),
		qOptBase:          alloc.Range(maxQuestionRows),
		hitModel:          alloc.One(),
		hitMode:           alloc.One(),
		hitDiff:           alloc.One(),
		hitSubagent:       alloc.One(),
		hitCtx:            alloc.One(),
		hitTodoStrip:      alloc.One(),
		hitTrustOpen:      alloc.One(),
		hitTrustDismiss:   alloc.One(),
		queueWithdrawBase: alloc.Range(maxQueueVisible),
		connState:   "connecting",
		expanded:    map[string]bool{},
		sideOpen:    sideOpen,
		splitDiff:   splitDiff,
		appCtx:         appCtx,
		appCancel:      appCancel,
		rejectNote:     edit.NewBuffer(),
		cachedRowBySeq: make(map[int64]int),
	}
	r.scroll.JumpPillHitID = alloc.One()
	if client != nil || strings.TrimSpace(opts.HomeDir) != "" {
		r.composer.SetHistory(LoadPromptHistory(opts.HomeDir))
		home := opts.HomeDir
		r.composer.OnHistoryAdd = func(string) {
			snapshot := r.composer.History()
			go func() { _ = SavePromptHistory(home, snapshot) }()
		}
	}

	r.composer.MenuLimit = 10
	r.composer.Providers = edit.ChainProvider{
		&edit.SlashProvider{Commands: func() []edit.SlashCommand { return MergedSlashCommandsWithSkills(r.extCmds, r.skills) }},
		&edit.AtFileProvider{
			Files: func() []string { return r.filesCache },
			RootDir: func() string {
				if r.state != nil && r.state.Loaded && strings.TrimSpace(r.state.Snap.Session.Workspace) != "" {
					return r.state.Snap.Session.Workspace
				}
				return r.opts.Workspace
			},
			Limit: 60,
		},
	}
	r.composer.OnSubmit = r.handleSubmit
	r.composer.OnToggleSteer = func(ctx *scene.Context) {
		if r.state == nil || r.state.ActiveRun() == nil {
			ctx.ShowToast("运行中按 Tab 可切换立即转向（»）", scene.ToastInfo)
			return
		}
		r.composer.Steer = !r.composer.Steer
	}
	r.composer.OnOpenHelp = r.openHelp

	r.scroll.OnRowClick = func(ctx *scene.Context, hitID uint32) bool {
		if key, ok := r.txHits.GroupByID[hitID]; ok {
			r.expanded[key] = !r.expanded[key]
			r.expandedVer++
			return true
		}
		if callID, ok := r.txHits.LogByID[hitID]; ok {
			r.openToolLog(ctx, callID)
			return true
		}
		if subID, ok := r.txHits.SubByID[hitID]; ok {
			r.openSubagents(ctx, subID)
			return true
		}
		if sid, ok := r.txHits.SessionByID[hitID]; ok {
			r.attachSession(ctx, sid)
			return true
		}
		return false
	}
	return r
}

// SetSnapshot injects an initial snapshot directly (handy for headless tests and --dump).
func (r *Root) SetSnapshot(snap app.Snapshot) {
	r.state = NewSessionState(snap)
	r.cachedValid = false
	r.connState = "connected"
	r.started = true
}

// Close cancels background SSE and metadata requests.
func (r *Root) Close() {
	if r.sseCancel != nil {
		r.sseCancel()
		r.sseCancel = nil
	}
	if r.appCancel != nil {
		r.appCancel()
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
	r.approvalID = ""
	r.approvalSel = 0
	r.approvalSending = false
	r.rejectNote.Clear()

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
			ctx.Post(func(*scene.Context) {
				r.state = NewSessionState(snap)
				r.cachedValid = false
				r.connState = "connected"
				r.connErr = ""
				r.scroll.ResetTracking()
			})

			go r.refreshSessionMeta(sctx, ctx, sessionID, ws)

			streamErr := r.client.StreamSessionEvents(sctx, sessionID, after,
				func(ev app.Event) {
					after = max(after, ev.ID)
					ctx.Post(func(ui *scene.Context) {
						if r.state == nil || r.state.Snap.Session.ID != sessionID {
							return
						}
						if r.state.ApplyEvent(ev) {
							switch ev.Type {
							case "run.queued", "run.started":
								r.activeRunStart = ui.Now
							case "approval.requested":
								if !ui.Focused {
									var appr app.Approval
									_ = json.Unmarshal(ev.Data, &appr)
									if appr.Kind == "question" || appr.Tool == "ask_user" {
										ui.Notify("cobo · 等待回答", "Agent 提出了需要确认的问题")
									} else {
										ui.Notify("cobo · 等待审批", "工具 "+appr.Tool+" 需要你的确认")
									}
								}
							case "run.completed":
								r.composer.Steer = false
								if !ui.Focused && !r.activeRunStart.IsZero() && ui.Now.Sub(r.activeRunStart) >= 5*time.Second {
									ui.Notify("cobo · 任务完成", filepath.Base(r.state.Snap.Session.Workspace))
								}
								r.activeRunStart = time.Time{}
							case "run.failed", "run.interrupted":
								r.composer.Steer = false
								if !ui.Focused {
									ui.Notify("cobo · 任务中断/失败", filepath.Base(r.state.Snap.Session.Workspace))
								}
								r.activeRunStart = time.Time{}
							case "run.cancelled":
								r.composer.Steer = false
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

func (r *Root) refreshSessionMeta(sctx context.Context, ui *scene.Context, sessionID, workspace string) {
	if files, err := r.client.SessionFiles(sctx, sessionID, "", 1000); err == nil {
		ui.Post(func(*scene.Context) { r.filesCache = files })
	}
	if exts, err := r.client.Extensions(sctx, workspace, sessionID); err == nil {
		ui.Post(func(*scene.Context) {
			r.extensions = exts
			r.extCmds = CollectExtensionCommands(exts)
		})
	}
	if skills, err := r.client.Skills(sctx, workspace, sessionID); err == nil {
		ui.Post(func(*scene.Context) {
			r.skills = skills
		})
	}
	if workspace != "" {
		if st, err := r.client.WorkspaceTrust(sctx, workspace); err == nil {
			ui.Post(func(*scene.Context) {
				r.SetWorkspaceTrust(st)
			})
		}
	}
	hctx, cancel := context.WithTimeout(sctx, 8*time.Second)
	defer cancel()
	if statuses, err := r.client.MCPHealth(hctx, workspace, sessionID); err == nil {
		ui.Post(func(*scene.Context) { r.mcpHealth = statuses })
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

func (r *Root) NeedsTick(_ time.Time) bool {
	if r.connState == "connecting" || r.connState == "reconnecting" {
		return true
	}
	if r.state == nil {
		return false
	}
	if ar := r.state.ActiveRun(); ar != nil && ar.State != "waiting" {
		return true
	}
	for _, sa := range r.state.Snap.Subagents {
		if IsSubagentRunning(sa) {
			return true
		}
	}
	return false
}

func (r *Root) Tick(_ *scene.Context) bool { return r.NeedsTick(time.Now()) }

func (r *Root) HandleAction(ctx *scene.Context, action string) {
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
		r.editorDraft = r.composer.ExpandDraft(r.composer.Buf.Text())
		ctx.Quit()
	case "clear_attach":
		if len(r.attachments) > 0 {
			r.attachments = nil
			ctx.ShowToast("已清空待发送图片附件", scene.ToastInfo)
		}
	case "quit":
		ctx.Quit()
	}
}

// HandleInterrupt implements layered Ctrl+C protection so accidental Ctrl+C
// never destroys an unsent draft or closes the TUI unexpectedly:
//  1. Active text selection -> copy & clear selection
//  2. Non-empty approval/question note -> clear note
//  3. Open completion menu -> dismiss menu
//  4. Non-empty composer draft -> clear draft (with undo hint)
//  5. Double-press within 1.2s on empty draft -> quit cleanly
func (r *Root) HandleInterrupt(ctx *scene.Context) bool {
	if r.scroll.Sel.Active {
		copied := ctx.Buf.ExtractText(r.scroll.Sel.Scope, r.scroll.Sel.Anchor, r.scroll.Sel.Focus)
		r.scroll.Sel.Clear()
		if strings.TrimSpace(copied) != "" {
			method := ctx.Copy(copied)
			if method == "" {
				method = "buffer"
			}
			ctx.ShowToast("已复制选中文本 · "+method, scene.ToastOK)
		}
		return true
	}
	if appr := r.state.PendingApproval(); appr != nil {
		if isQuestionApproval(appr) && r.qCard != nil && !r.qCard.onSummary() && r.qCard.step < len(r.qCard.answers) {
			if buf := r.qCard.answers[r.qCard.step].custom; buf != nil && !buf.Empty() {
				buf.Clear()
				r.lastCtrlCAt = time.Time{}
				ctx.ShowToast("已清空回答输入（再按 Ctrl+C 退出）", scene.ToastInfo)
				return true
			}
		} else if !r.rejectNote.Empty() {
			r.rejectNote.Clear()
			r.lastCtrlCAt = time.Time{}
			ctx.ShowToast("已清空输入（再按 Ctrl+C 退出）", scene.ToastInfo)
			return true
		}
	}
	if r.composer.DismissMenu() {
		r.lastCtrlCAt = time.Time{}
		return true
	}
	if !r.composer.Buf.Empty() {
		r.composer.Clear()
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

func (r *Root) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if appr := r.state.PendingApproval(); appr != nil {
		if isQuestionApproval(appr) {
			return r.handleQuestionKey(ctx, appr, ev)
		}
		return r.handleApprovalKey(ctx, appr, ev)
	}
	if ev.Code == input.KeyTab && ev.Mod&input.ModShift != 0 {
		r.cycleMode(ctx)
		return true
	}
	if ev.Code == input.KeyEscape {
		if r.composer.MenuRows() > 0 {
			return r.composer.HandleKey(ctx, ev)
		}
		if r.state != nil && r.state.ActiveRun() != nil {
			if ctx.Now.Sub(r.lastEscAt) <= 900*time.Millisecond {
				r.lastEscAt = time.Time{}
				r.cancelActiveRun(ctx)
			} else {
				r.lastEscAt = ctx.Now
				ctx.ShowToast("再按一次 Esc 取消当前执行（或 Ctrl+X k）", scene.ToastWarn)
			}
			return true
		}
	}
	switch ev.Code {
	case input.KeyPageUp:
		r.scroll.ScrollBy(-max(4, r.scroll.LastRect().H-2))
		return true
	case input.KeyPageDown:
		r.scroll.ScrollBy(max(4, r.scroll.LastRect().H-2))
		return true
	case input.KeyHome:
		if r.composer.Buf.Empty() || ev.Mod&(input.ModCtrl|input.ModAlt) != 0 {
			r.scroll.ScrollToTop()
			return true
		}
	case input.KeyEnd:
		if r.composer.Buf.Empty() || ev.Mod&(input.ModCtrl|input.ModAlt) != 0 {
			r.scroll.ScrollToBottom()
			return true
		}
	}
	if r.connState == "error" && ev.Code == input.KeyText && ev.Text == "r" && ev.Mod == 0 && r.composer.Buf.Empty() {
		r.started = false
		r.connState = "connecting"
		r.connErr = ""
		r.bootstrap(ctx)
		return true
	}
	return r.composer.HandleKey(ctx, ev)
}

func (r *Root) handleApprovalKey(ctx *scene.Context, appr *app.Approval, ev input.KeyEvent) bool {
	if r.approvalID != appr.ID {
		r.approvalID = appr.ID
		r.approvalSel = 0
		r.approvalSending = false
		r.rejectNote.Clear()
	}
	if r.approvalSending {
		return true
	}
	switch ev.Code {
	case input.KeyUp:
		r.approvalSel = (r.approvalSel + 3) % 4
		return true
	case input.KeyDown:
		r.approvalSel = (r.approvalSel + 1) % 4
		return true
	case input.KeyEscape:
		if isQuestionApproval(appr) {
			r.sendApprovalCancel(ctx, appr)
			return true
		}
		r.sendApproval(ctx, appr, 3)
		return true
	case input.KeyEnter:
		r.sendApproval(ctx, appr, r.approvalSel)
		return true
	case input.KeyBackspace:
		if r.approvalSel == 3 {
			return r.rejectNote.Backspace(ctx.Now)
		}
	case input.KeyLeft:
		if r.approvalSel == 3 {
			r.rejectNote.MoveLeft(false)
		}
	case input.KeyRight:
		if r.approvalSel == 3 {
			r.rejectNote.MoveRight(false)
		}
	case input.KeyText:
		if ev.Mod == 0 {
			if (ev.Text == "1" || ev.Text == "2" || ev.Text == "3" || ev.Text == "4") &&
				(r.approvalSel != 3 || r.rejectNote.Empty()) {
				r.sendApproval(ctx, appr, int(ev.Text[0]-'1'))
				return true
			}
			r.approvalSel = 3
			r.rejectNote.Insert(ev.Text, ctx.Now)
			return true
		}
	}
	return true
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
			Approve: false, Scope: "deny", Note: strings.TrimSpace(r.rejectNote.Text()),
		})
		ctx.Post(func(c *scene.Context) {
			r.approvalSending = false
			if err != nil {
				c.ShowToast("提交失败："+err.Error(), scene.ToastError)
				return
			}
			r.rejectNote.Clear()
			c.ShowToast("已跳过提问", scene.ToastWarn)
		})
	}()
}

func (r *Root) sendApproval(ctx *scene.Context, appr *app.Approval, choice int) {
	if r.approvalSending || r.client == nil {
		return
	}
	r.approvalSending = true
	rule := strings.TrimSpace(appr.SuggestedRule)
	note := strings.TrimSpace(r.rejectNote.Text())
	var ans app.ApprovalAnswer
	switch choice {
	case 0:
		ans = app.ApprovalAnswer{Approve: true, Scope: "allow_once"}
	case 1:
		ans = app.ApprovalAnswer{Approve: true, Scope: "allow_session", Rule: rule}
	case 2:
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
			r.rejectNote.Clear()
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

func (r *Root) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	if appr := r.state.PendingApproval(); appr != nil {
		if isQuestionApproval(appr) {
			qc := r.ensureQuestionCard(appr)
			if qc != nil && !qc.onSummary() && qc.questions[qc.step].customAllowed() {
				a := &qc.answers[qc.step]
				a.cursor = len(qc.questions[qc.step].Options)
				a.custom.Insert(strings.ReplaceAll(ev.Text, "\n", " "), ctx.Now)
			}
			return true
		}
		if r.approvalID != appr.ID {
			r.approvalID = appr.ID
			r.rejectNote.Clear()
		}
		r.approvalSel = 3
		r.rejectNote.Insert(strings.ReplaceAll(ev.Text, "\n", " "), ctx.Now)
		return true
	}
	ws := ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
	}
	if imgPath, ok := DetectDroppedImagePath(ws, ev.Text); ok {
		r.attachImage(ctx, imgPath)
		return true
	}
	return r.composer.HandlePaste(ctx, ev)
}

func (r *Root) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	if appr := r.state.PendingApproval(); appr != nil && isQuestionApproval(appr) {
		if r.handleQuestionMouse(ctx, appr, ev, hitID) {
			return true
		}
	}
	if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft {
		if appr := r.state.PendingApproval(); appr != nil && !isQuestionApproval(appr) && hitID >= r.apprBase && hitID < r.apprBase+4 {
			r.sendApproval(ctx, appr, int(hitID-r.apprBase))
			return true
		}
		if hitID >= r.queueWithdrawBase && hitID < r.queueWithdrawBase+maxQueueVisible {
			r.withdrawQueuedInput(ctx, int(hitID-r.queueWithdrawBase))
			return true
		}
		switch hitID {
		case r.hitTrustOpen:
			r.openTrust(ctx, "")
			return true
		case r.hitTrustDismiss:
			r.trustDismissed = true
			return true
		case r.hitTodoStrip:
			r.toggleTodosInline(ctx)
			return true
		case r.hitModel:
			r.openModels(ctx)
			return true
		case r.hitMode:
			r.openModes(ctx)
			return true
		case r.hitDiff:
			r.openDiff(ctx, "")
			return true
		case r.hitSubagent:
			r.openSubagents(ctx, "")
			return true
		case r.hitCtx:
			r.openInspector(ctx)
			return true
		}
	}
	if r.state.PendingApproval() == nil && r.composer.HandleMouse(ctx, ev, hitID) {
		return true
	}
	return r.scroll.HandleMouse(ctx, ev, hitID)
}

func (r *Root) Paint(ctx *scene.Context, screen buffer.Rect) {
	r.lastCursor = render.CursorSpec{}
	if !r.started {
		r.bootstrap(ctx)
	}
	if screen.Empty() {
		return
	}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	g := computeTapeGrid(screen.W)

	// 1. Minimal single-line instrument top bar + hairline rule on the global left/right axis.
	hdr, rest := layout.SplitV(screen, 2, 0)
	r.paintTopBar(ctx, hdr, g)

	// Offline state (only before any snapshot is hydrated).
	if r.connState == "error" && (r.state == nil || !r.state.Loaded) {
		msg := r.connErr
		if msg == "" {
			msg = "无法连接 cobod"
		}
		y := rest.Y + max(2, rest.H/3)
		b.SetRune(g.padX, y, '✕', t.Danger, color.None, buffer.AttrBold)
		b.DrawTextTrunc(g.padX+3, y, max(0, g.frameW-3), msg, t.TextPrimary, color.None, buffer.AttrBold)
		b.DrawTextTrunc(g.padX+3, y+2, max(0, g.frameW-3), "按 r 重试连接 · 启动后台：./build/cobod · 离线体验：./build/cobo-tui --demo", t.TextMuted, color.None, 0)
		return
	}

	appr := r.state.PendingApproval()
	if appr != nil && r.approvalID != appr.ID {
		r.approvalID = appr.ID
		r.approvalSel = 0
		r.approvalSending = false
		r.rejectNote.Clear()
		r.qCard = nil
	}
	if appr == nil {
		r.qCard = nil
	}

	// 2. Seamless full-width bottom dock (Borderless Prompt Dock OR Morphed Approval/Question Dock)
	// plus optional ultra-quiet above-dock strips (untrusted warning, live status/todo, queued inputs).
	var dockH, stripH int
	attachRows := 0
	airy := rest.H >= 14
	if appr != nil {
		if isQuestionApproval(appr) {
			dockH = r.ensureQuestionCard(appr).desiredHeight(rest.H)
		} else {
			dockH = min(13, max(7, rest.H/2))
		}
	} else {
		if len(r.attachments) > 0 {
			attachRows = 1
		}
		inputRows := r.composer.DesiredHeight(g.frameW, mode)
		padRows := 0
		if airy {
			padRows = 1 // subtle breathing gap between prompt and hint row
		}
		dockH = 1 + attachRows + inputRows + padRows + 1 // rule + attach + prompt + breath + hints
		stripH = r.aboveDockStripHeight(max(0, rest.H-dockH))
	}

	topArea, dockArea := layout.SplitBottom(rest, min(dockH, max(1, rest.H-2)), 0)
	feedArea, stripArea := layout.SplitBottom(topArea, min(stripH, max(0, topArea.H-2)), 0)
	feedPad := 1
	if stripH > 0 {
		feedPad = 0
	}
	feedRect := buffer.Rect{X: screen.X, Y: feedArea.Y, W: screen.W, H: max(0, feedArea.H-feedPad)}

	// 3. Full-width Chronicle Tape transcript stream (cached across idle/pulse frames).
	var ws, modeID, wtBranch, sid string
	var stateVer uint64
	if r.state != nil {
		sid = r.state.Snap.Session.ID
		stateVer = r.state.Version
		ws = r.state.Snap.Session.Workspace
		modeID = r.state.Snap.Session.Mode
		wtBranch = r.state.Snap.Session.WorktreeBranch
	}
	modelName := r.activeModelName()
	ctxWin := r.activeContextWindow()
	recentHead := ""
	if len(r.recentSessions) > 0 {
		recentHead = r.recentSessions[0].ID + ":" + r.recentSessions[0].Title
	}
	cacheKey := transcriptCacheKey{
		sessionID:     sid,
		stateVer:      stateVer,
		screenW:       screen.W,
		viewportH:     feedRect.H,
		splitDiff:     r.splitDiff,
		showReasoning: r.showReasoning,
		expandedVer:   r.expandedVer,
		connState:     r.connState,
		modelName:     modelName,
		contextWindow: ctxWin,
		modeID:        modeID,
		workspace:     ws,
		wtBranch:      wtBranch,
		recentCount:   len(r.recentSessions),
		recentHead:    recentHead,
		themeID:       t.ID,
		transparent:   t.Transparent,
	}
	if !r.cachedValid || r.cachedKey != cacheKey {
		if r.cachedRowBySeq == nil {
			r.cachedRowBySeq = make(map[int64]int)
		}
		r.cachedRows = BuildTranscriptRows(ctx, r.state, TranscriptConfig{
			ScreenW:        screen.W,
			ViewportH:      feedRect.H,
			SplitDiff:      r.splitDiff,
			ShowReasoning:  r.showReasoning,
			Expanded:       r.expanded,
			RowIndexBySeq:  r.cachedRowBySeq,
			Cache:          r.mdCache,
			Tools:          r.tools,
			Hits:           r.txHits,
			ModelName:      modelName,
			ContextWindow:  ctxWin,
			ModeID:         modeID,
			Workspace:      ws,
			WorktreeBranch: wtBranch,
			ConnState:      r.connState,
			RecentSessions: r.recentSessions,
		})
		r.cachedKey = cacheKey
		r.cachedValid = true
	}
	rows := r.cachedRows
	r.syncTerminalTitle(ctx, ws, appr)
	r.scroll.BarX = screen.Right() - 1
	r.scroll.ShowBar = len(rows) > feedRect.H && screen.W >= 40
	r.scroll.PaintRows(ctx, feedRect, rows)

	if appr != nil {
		if isQuestionApproval(appr) {
			r.paintQuestionDock(ctx, appr, dockArea, g)
		} else {
			r.paintApprovalDock(ctx, appr, dockArea, g)
		}
		return
	}

	if !stripArea.Empty() {
		r.paintAboveDockStrips(ctx, stripArea, g)
	}

	// Inline floating autocomplete popup directly above the graduated dock rule, locked to padX.
	if mRows := min(r.composer.MenuRows(), max(0, topArea.H-1)); mRows > 0 {
		menuR := buffer.Rect{X: g.padX, Y: dockArea.Y - mRows, W: min(g.frameW, 92), H: mRows}
		r.composer.PaintMenu(ctx, menuR)
	}

	r.paintPromptDock(ctx, dockArea, g, attachRows, airy)
}

func (r *Root) paintTopBar(ctx *scene.Context, hdr buffer.Rect, g tapeGrid) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	x := g.padX
	rightX := g.padX + g.frameW

	// Right readout (NEVER duplicates a running spinner or bottom ctx percentage).
	var rightSegs []widget.RuleSeg
	if r.connState == "reconnecting" {
		rightSegs = []widget.RuleSeg{{Text: "reconnecting…", FG: t.Warning}}
	} else if r.connState == "error" {
		rightSegs = []widget.RuleSeg{{Text: "offline", FG: t.Danger}}
	} else if r.state.PendingApproval() != nil {
		rightSegs = []widget.RuleSeg{{Text: "◇ awaiting approval", FG: t.Warning}}
	} else {
		cu := r.state.ComputeContextUsage(r.activeContextWindow())
		if cu.HasData && cu.LastInput > 0 && cu.ContextWindow > 0 && !cu.Compacted {
			lbl := fmt.Sprintf("%s / %s", formatCompactTokens(cu.LastInput), formatCompactTokens(cu.ContextWindow))
			rightSegs = []widget.RuleSeg{{Text: lbl, FG: t.TextMuted}}
		} else if r.connState == "connected" && (r.state == nil || len(r.state.Snap.Messages) == 0) {
			rightSegs = []widget.RuleSeg{{Text: "● ", FG: t.Success}, {Text: "cobod", FG: t.TextMuted}}
		}
	}
	rw := 0
	for _, s := range rightSegs {
		rw += text.StringWidth(s.Text, mode)
	}

	limitX := rightX
	if rw > 0 && g.frameW > rw+18 {
		rx := rightX - rw
		for _, s := range rightSegs {
			rx += b.DrawText(rx, hdr.Y, rightX-rx, s.Text, s.FG, color.None, s.Attr)
		}
		limitX = rightX - rw - 2
	}

	cx := x
	cx += b.DrawText(cx, hdr.Y, max(0, limitX-cx), "cobo", t.TextPrimary, color.None, buffer.AttrBold)
	if r.state != nil && r.state.Loaded {
		sess := r.state.Snap.Session
		title := CleanText(sess.Title)
		wsShort := shortHomePath(CleanText(sess.Workspace))
		if title == "" {
			title = filepath.Base(sess.Workspace)
		}
		if title != "" && !strings.EqualFold(title, "cobo") && cx+4 < limitX {
			cx += b.DrawText(cx, hdr.Y, max(0, limitX-cx), " / ", t.Rail, color.None, 0)
			cx += b.DrawTextTrunc(cx, hdr.Y, max(0, limitX-cx), title, t.TextSecondary, color.None, 0)
		}
		if wsShort != "" && wsShort != title && cx+2+text.StringWidth(wsShort, mode) <= limitX {
			cx += b.DrawText(cx, hdr.Y, max(0, limitX-cx), "  "+wsShort, t.TextMuted, color.None, 0)
		}
		if sess.WorktreeBranch != "" && cx+5 < limitX {
			cx += b.DrawText(cx, hdr.Y, max(0, limitX-cx), " · ", t.Rail, color.None, 0)
			b.DrawTextTrunc(cx, hdr.Y, max(0, limitX-cx), CleanText(sess.WorktreeBranch), t.TextMuted, color.None, 0)
		}
	}

	if hdr.H >= 2 {
		b.DrawHLine(g.padX, hdr.Y+1, g.frameW, '─', t.Hairline, color.None)
	}
}

func (r *Root) paintPromptDock(ctx *scene.Context, area buffer.Rect, g tapeGrid, attachRows int, airy bool) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()

	// Build inline graduated rule badges (only show non-empty telemetry — zero "无本会话编辑"!).
	dotCol := t.Success
	if r.connState == "reconnecting" || r.connState == "connecting" {
		dotCol = t.Warning
	} else if r.connState == "error" {
		dotCol = t.Danger
	}
	modelName := CleanText(r.activeModelName())
	if modelName == "" {
		modelName = "未配置模型"
	}
	modeID := "workspace-write"
	if r.state != nil {
		modeID = r.state.Snap.Session.Mode
	}
	modeCol := t.TextMuted
	if modeID == "full-access" {
		modeCol = t.Warning
	}

	leftBadges := []widget.RuleBadge{
		{
			HitID:    r.hitModel,
			Priority: 100,
			Segs: []widget.RuleSeg{
				{Text: "● ", FG: dotCol},
				{Text: modelName, FG: t.TextSecondary},
			},
		},
		{
			HitID:    r.hitMode,
			Priority: 70,
			Segs:     []widget.RuleSeg{{Text: ModeShort(modeID), FG: modeCol}},
		},
	}

	// Only surface diff stat when files were actually edited in this session.
	if files := r.state.ChangedFilesFromHistory(); len(files) > 0 {
		addSum, remSum := 0, 0
		for _, f := range files {
			addSum += f.Added
			remSum += f.Removed
		}
		var dSegs []widget.RuleSeg
		if addSum > 0 || remSum > 0 {
			dSegs = append(dSegs, widget.RuleSeg{Text: fmt.Sprintf("+%d", addSum), FG: t.DiffAddFG})
			if remSum > 0 {
				dSegs = append(dSegs, widget.RuleSeg{Text: fmt.Sprintf(" -%d", remSum), FG: t.DiffDelFG})
			}
		} else {
			dSegs = append(dSegs, widget.RuleSeg{Text: fmt.Sprintf("%d files", len(files)), FG: t.TextSecondary})
		}
		leftBadges = append(leftBadges, widget.RuleBadge{HitID: r.hitDiff, Priority: 60, Segs: dSegs})
	}

	// Only surface subagent pill when subagents exist in this session.
	if r.state != nil && len(r.state.Snap.Subagents) > 0 {
		running, failed := 0, 0
		for _, sa := range r.state.Snap.Subagents {
			if IsSubagentRunning(sa) {
				running++
			} else if sa.Phase == "failed" {
				failed++
			}
		}
		var sSegs []widget.RuleSeg
		if running > 0 {
			sSegs = []widget.RuleSeg{
				{Text: "● ", FG: widget.PulseColor(ctx.Now, t.Accent, t.TextMuted)},
				{Text: fmt.Sprintf("%d sub", running), FG: t.AccentSoft},
			}
		} else if failed > 0 {
			sSegs = []widget.RuleSeg{{Text: fmt.Sprintf("✕ %d sub", failed), FG: t.Danger}}
		} else {
			sSegs = []widget.RuleSeg{{Text: fmt.Sprintf("✓ %d sub", len(r.state.Snap.Subagents)), FG: t.TextMuted}}
		}
		leftBadges = append(leftBadges, widget.RuleBadge{HitID: r.hitSubagent, Priority: 50, Segs: sSegs})
	}

	// Surface compact todo checklist progress badge when session todos are active.
	if r.state != nil && len(r.state.Snap.Todos) > 0 {
		doneCnt, activeCnt := 0, 0
		for _, td := range r.state.Snap.Todos {
			switch td.Status {
			case "completed":
				doneCnt++
			case "in_progress":
				activeCnt++
			}
		}
		total := len(r.state.Snap.Todos)
		tCol := t.TextMuted
		icon := "✓ "
		if activeCnt > 0 {
			icon = "● "
			tCol = t.AccentSoft
		} else if doneCnt < total {
			icon = "○ "
			tCol = t.TextSecondary
		}
		leftBadges = append(leftBadges, widget.RuleBadge{
			HitID:    r.hitTodoStrip,
			Priority: 45,
			Segs:     []widget.RuleSeg{{Text: fmt.Sprintf("%s%d/%d todo", icon, doneCnt, total), FG: tCol}},
		})
	}

	// Pure elapsed clock readout while a run is active (zero redundant spinner/status text).
	var rightBadges []widget.RuleBadge
	if el := formatElapsedCompact(r.runElapsed(ctx.Now)); el != "" && r.todoLiveStripRows() == 0 {
		rightBadges = append(rightBadges, widget.RuleBadge{
			Priority: 65,
			Segs:     []widget.RuleSeg{{Text: el, FG: t.TextMuted}},
		})
	}

	// Single context readout on the entire screen (fine hairline meter, zero chunky blocks).
	cu := r.state.ComputeContextUsage(r.activeContextWindow())
	if cu.HasData {
		if cu.Compacted {
			rightBadges = append(rightBadges, widget.RuleBadge{
				HitID: r.hitCtx,
				Segs:  []widget.RuleSeg{{Text: "已压缩", FG: t.TextMuted}},
			})
		} else if cu.LastInput > 0 && cu.ContextWindow > 0 {
			pct := min(100, int(cu.Ratio*100+0.5))
			meterCells := 8
			filled := int(cu.Ratio*float32(meterCells) + 0.5)
			if cu.Ratio > 0 && filled == 0 {
				filled = 1
			}
			mCol, pCol := t.Accent, t.TextSecondary
			if cu.Warning {
				mCol, pCol = t.Warning, t.Warning
			}
			segs := []widget.RuleSeg{
				{Text: strings.Repeat("━", filled), FG: mCol},
				{Text: strings.Repeat("─", meterCells-filled), FG: t.Rail},
				{Text: fmt.Sprintf(" %d%%", pct), FG: pCol},
			}
			ctxPrio := 80
			if cu.Warning {
				ctxPrio = 95
			}
			rightBadges = append(rightBadges, widget.RuleBadge{HitID: r.hitCtx, Priority: ctxPrio, Segs: segs})
			if cu.Warning {
				rightBadges = append(rightBadges, widget.RuleBadge{
					HitID:    r.hitCtx,
					Priority: 90,
					Segs:     []widget.RuleSeg{{Text: "/compact", FG: t.Warning}},
				})
			} else if cu.CachePct > 0 {
				rightBadges = append(rightBadges, widget.RuleBadge{
					HitID:    r.hitCtx,
					Priority: 20,
					Segs:     []widget.RuleSeg{{Text: fmt.Sprintf("%d%% cache", cu.CachePct), FG: t.TextMuted}},
				})
			}
		}
		if cu.CostUSD > 0 {
			costLabel := fmt.Sprintf("$%.3f", cu.CostUSD)
			if cu.CostUSD >= 0.1 {
				costLabel = fmt.Sprintf("$%.2f", cu.CostUSD)
			}
			rightBadges = append(rightBadges, widget.RuleBadge{
				HitID:    r.hitCtx,
				Priority: 30,
				Segs:     []widget.RuleSeg{{Text: costLabel, FG: t.TextMuted}},
			})
		}
	}

	y := area.Y
	ruleCol := t.Hairline
	if r.composer.Steer {
		ruleCol = t.Warning.WithAlpha(180)
	}
	widget.DrawGraduatedRule(ctx, g.padX, y, g.frameW, ruleCol, leftBadges, rightBadges)
	y++

	if attachRows > 0 && y < area.Bottom() {
		var labels []string
		for _, a := range r.attachments {
			labels = append(labels, "📎 "+a.label)
		}
		b.DrawTextTrunc(g.padX+2, y, max(0, g.frameW-2), strings.Join(labels, "  ")+"   (Ctrl+X c 清空)", t.AccentSoft, color.None, 0)
		y++
	}

	hintReserve := 1
	if airy && area.Bottom()-y >= 3 {
		hintReserve = 2
	}
	promptH := max(1, area.Bottom()-hintReserve-y)
	r.composer.Paint(ctx, buffer.Rect{X: g.padX, Y: y, W: g.frameW, H: promptH})
	r.lastCursor = r.composer.Cursor(ctx)

	// Ultra-quiet bottom hint row sharing the EXACT Canvas surface and padX alignment.
	hy := area.Bottom() - 1
	if hy > y {
		if ctx.Keymap != nil && ctx.Keymap.LeaderArmed(ctx.Now) {
			widget.DrawHints(ctx, g.padX, hy, g.frameW, []widget.Hint{
				{Key: "LEADER", Desc: ""},
				{Key: "p", Desc: "面板"},
				{Key: "s", Desc: "会话"},
				{Key: "a", Desc: "子Agent"},
				{Key: "u", Desc: "Todo"},
				{Key: "w", Desc: "撤回"},
				{Key: "y", Desc: "复制"},
				{Key: "o", Desc: "工具"},
				{Key: "d", Desc: "Diff"},
				{Key: "m", Desc: "模式"},
				{Key: "e", Desc: "编辑"},
				{Key: "k", Desc: "取消"},
				{Key: "q", Desc: "退出"},
			})
			return
		}
		rightHints := []widget.Hint{
			{Key: "Ctrl+X", Desc: "leader"},
			{Key: "?", Desc: "帮助"},
		}
		rw := widget.MeasureHints(rightHints, mode)
		var leftHints []widget.Hint
		if r.composer.Steer {
			leftHints = []widget.Hint{
				{Key: "»", Desc: "立即转向模式"},
				{Key: "Enter", Desc: "跳过本轮剩余工具"},
				{Key: "Tab", Desc: "退出转向"},
			}
		} else if r.state != nil && r.state.ActiveRun() != nil {
			leftHints = []widget.Hint{
				{Key: "Enter", Desc: "排队追问"},
				{Key: "Tab", Desc: "立即转向 »"},
				{Key: "Esc×2", Desc: "取消"},
			}
			if r.pendingQueueCount() > 0 && g.frameW >= 64 {
				leftHints = append(leftHints, widget.Hint{Key: "Ctrl+X w", Desc: "撤回排队"})
			}
		} else {
			leftHints = []widget.Hint{
				{Key: "Ctrl+P", Desc: "面板"},
				{Key: "Ctrl+T", Desc: "主题"},
				{Key: "Ctrl+D", Desc: "Diff"},
				{Key: "Ctrl+B", Desc: "概览"},
				{Key: "Shift+Tab", Desc: "切模式"},
			}
		}
		availL := g.frameW
		if g.frameW > rw+22 {
			widget.DrawHints(ctx, g.padX+g.frameW-rw, hy, rw, rightHints)
			availL = g.frameW - rw - 3
		}
		widget.DrawHints(ctx, g.padX, hy, max(0, availL), leftHints)
	}
}

func (r *Root) paintApprovalDock(ctx *scene.Context, appr *app.Approval, area buffer.Rect, g tapeGrid) {
	t := ctx.Theme
	b := ctx.Buf
	b.FillRect(area, t.Recess)

	args := decodeArgs(appr.Args)
	info := toolrender.CallInfo{Name: appr.Tool, Args: args}
	title := strings.TrimPrefix(r.tools.ApprovalHeadline(info), "确认")
	if p, ok := args["path"].(string); ok && p != "" {
		title = strings.TrimSuffix(title, "文件") + " " + CleanText(p)
	}

	leftBadges := []widget.RuleBadge{
		{Segs: []widget.RuleSeg{
			{Text: "◇ 审批 · ", FG: t.Warning, Attr: buffer.AttrBold},
			{Text: title, FG: t.TextPrimary, Attr: buffer.AttrBold},
		}},
	}
	var editDiff *diffview.Diff
	if appr.Tool == "edit_file" {
		if newS, ok := args["new"].(string); ok {
			p, _ := args["path"].(string)
			oldS, _ := args["old"].(string)
			create, _ := args["create"].(bool)
			d := diffview.Compute(p, oldS, newS, create)
			editDiff = &d
			leftBadges = append(leftBadges, widget.RuleBadge{
				Segs: []widget.RuleSeg{
					{Text: fmt.Sprintf("+%d", d.Added), FG: t.DiffAddFG},
					{Text: fmt.Sprintf(" -%d", d.Removed), FG: t.DiffDelFG},
				},
			})
		}
	}
	var rightBadges []widget.RuleBadge
	if appr.Reason != "" && g.frameW >= 64 {
		reasonMax := 28
		if g.frameW < 80 {
			reasonMax = 16
		}
		rightBadges = append(rightBadges, widget.RuleBadge{
			Segs: []widget.RuleSeg{{Text: "原因：" + singleLineSnippet(CleanText(appr.Reason), reasonMax), FG: t.TextMuted}},
		})
	}
	widget.DrawGraduatedRule(ctx, g.padX, area.Y, g.frameW, t.Warning.WithAlpha(180), leftBadges, rightBadges)

	y := area.Y + 1
	if area.H >= 11 {
		y++ // balanced vertical padding below approval rule
	}
	optStart := max(y, area.Bottom()-5)
	previewMax := max(0, optStart-y)
	if area.H >= 12 && previewMax > 1 {
		previewMax-- // leave 1 calm breathing row between diff preview and options
	}
	if previewMax > 0 {
		if editDiff != nil {
			urows, _ := editDiff.UnifiedRows(previewMax)
			for _, ur := range urows {
				diffview.PaintUnifiedRow(b, g.padX+2, y, max(0, g.frameW-2), ur, t)
				y++
			}
		} else if appr.Tool == "shell" || appr.Tool == "start_terminal" {
			b.DrawTextTrunc(g.padX+2, y, max(0, g.frameW-2), "$ "+r.tools.Describe(info), t.TextSecondary, color.None, 0)
			y++
		} else if appr.Tool == "apply_patch" {
			b.DrawTextTrunc(g.padX+2, y, max(0, g.frameW-2), r.tools.Describe(info), t.TextSecondary, color.None, 0)
			y++
		} else if len(appr.Args) > 0 && string(appr.Args) != "{}" {
			b.DrawTextTrunc(g.padX+2, y, max(0, g.frameW-2), CleanText(string(appr.Args)), t.TextMuted, color.None, 0)
			y++
		}
	}

	optY := max(y, area.Bottom()-5)
	ruleTag := ""
	if appr.SuggestedRule != "" {
		ruleTag = " (" + CleanText(appr.SuggestedRule) + ")"
	}
	notePlaceholder := "直接打字输入替代方案…"
	opts := [4]string{
		"1  仅本次允许",
		"2  本会话放行" + ruleTag,
		"3  永久记住规则" + ruleTag,
		"4  拒绝并附指导：",
	}
	for i, lbl := range opts {
		ry := optY + i
		if ry >= area.Bottom()-1 {
			break
		}
		active := i == r.approvalSel
		if active {
			b.FillRect(buffer.Rect{X: g.padX, Y: ry, W: g.frameW, H: 1}, t.Selected)
		}
		b.RegisterHit(buffer.Rect{X: g.padX, Y: ry, W: g.frameW, H: 1}, r.apprBase+uint32(i))
		fg, prefix := t.TextSecondary, "  "
		var attr buffer.Attr
		if active {
			prefix = "❯ "
			attr = buffer.AttrBold
			if i == 3 {
				fg = t.Danger
			} else {
				fg = t.AccentSoft
			}
		}
		used := b.DrawTextTrunc(g.padX, ry, g.frameW, prefix+lbl, fg, color.None, attr)
		if i == 3 {
			nx := g.padX + used
			nw := max(0, g.padX+g.frameW-nx)
			note := r.rejectNote.Text()
			if note == "" {
				b.DrawTextTrunc(nx, ry, nw, notePlaceholder, t.TextMuted, color.None, 0)
			} else {
				b.DrawTextTrunc(nx, ry, nw, note, t.TextPrimary, color.None, 0)
			}
			if active && nw > 0 {
				bw := text.StringWidth(r.rejectNote.Slice(0, r.rejectNote.Cursor()), b.WidthMode())
				r.lastCursor = render.CursorSpec{X: nx + min(nw-1, bw), Y: ry, Visible: true, Style: render.CursorBar}
			}
		}
	}

	hy := area.Bottom() - 1
	widget.DrawHints(ctx, g.padX, hy, max(0, g.frameW-10), []widget.Hint{
		{Key: "↑↓", Desc: "选择"},
		{Key: "1–4", Desc: "快捷确认"},
		{Key: "直接打字", Desc: "拒签并指导"},
	})
	escHint := []widget.Hint{{Key: "Esc", Desc: "拒绝"}}
	ew := widget.MeasureHints(escHint, b.WidthMode())
	if g.frameW > ew+12 {
		widget.DrawHints(ctx, g.padX+g.frameW-ew, hy, ew, escHint)
	}
}

// openInspector opens a crisp on-demand floating session overview (Ctrl+B / click ctx meter)
// replacing the permanent empty right-hand dashboard sidebar.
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

func (r *Root) Cursor(_ *scene.Context) render.CursorSpec { return r.lastCursor }

// Run launches the interactive Cobo TUI bound to stdio, supporting clean external $EDITOR handoff.
func Run(opts Options) error {
	cli := NewClient(opts.HomeDir, opts.URL, opts.Token)
	root := NewRoot(cli, opts)
	defer root.Close()
	km := BuildKeymap()
	th := ResolveInitialTheme(opts)

	for {
		tty, err := term.NewUnix(os.Stdin, os.Stdout)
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
			appInst.OnAction(root.HandleAction)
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
			root.composer.Buf.SetText(edited)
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
