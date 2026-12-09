package cobotui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/config"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func (r *Root) handleSubmit(ctx *scene.Context, value string) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" && len(r.attachments) == 0 {
		return
	}

	// Quick local shell command (!cmd).
	if strings.HasPrefix(trimmed, "!") && len(trimmed) > 1 {
		r.runQuickShell(ctx, strings.TrimSpace(trimmed[1:]))
		return
	}

	// Slash command routing (all 16 canonical commands + TUI helpers + extensions).
	if strings.HasPrefix(trimmed, "/") {
		cmdName, arg, _ := strings.Cut(trimmed, " ")
		arg = strings.TrimSpace(arg)
		switch cmdName {
		case "/model":
			r.openModels(ctx)
			return
		case "/setup":
			r.openSetupWithArg(ctx, arg)
			return
		case "/mode":
			if arg == "read-only" || arg == "workspace-write" || arg == "full-access" {
				r.applyMode(ctx, arg)
			} else {
				r.openModes(ctx)
			}
			return
		case "/policy":
			r.openPolicy(ctx)
			return
		case "/undo":
			if arg != "" {
				r.execUndo(ctx, "run", arg)
			} else {
				r.openUndo(ctx)
			}
			return
		case "/attach":
			r.attachImage(ctx, arg)
			return
		case "/fork":
			r.execFork(ctx, arg)
			return
		case "/steer":
			if arg == "" {
				if r.state != nil && r.state.ActiveRun() != nil {
					r.composer.SteerMode = !r.composer.SteerMode
				} else {
					ctx.ShowToast("用法：/steer 转向指令（运行中可用）", scene.ToastInfo)
				}
			} else {
				r.sendPrompt(ctx, arg, "steering")
			}
			return
		case "/worktree":
			r.execWorktree(ctx, arg)
			return
		case "/compact":
			r.execCompactWithHint(ctx, arg)
			return
		case "/think":
			r.execThink(ctx, arg)
			return
		case "/init":
			r.sendPrompt(ctx, "Inspect this repository's structure, build/test commands, key architecture invariants, and conventions, then create or update a concise AGENTS.md at the workspace root.", "")
			return
		case "/logs":
			r.openLogs(ctx)
			return
		case "/agents":
			r.openSubagents(ctx, "")
			return
		case "/diff":
			r.openDiff(ctx, "")
			return
		case "/new":
			r.execNewSession(ctx, arg)
			return
		case "/sessions":
			r.openSessions(ctx)
			return
		case "/mcp":
			r.openMCP(ctx)
			return
		case "/extensions":
			r.openExtensions(ctx)
			return
		case "/config":
			r.openConfig(ctx)
			return
		case "/reload":
			r.execReload(ctx)
			return
		case "/triggers":
			r.openTriggers(ctx, arg)
			return
		case "/trust":
			r.openTrust(ctx, arg)
			return
		case "/theme":
			r.openThemes(ctx)
			return
		case "/copy":
			r.execCopy(ctx, arg)
			return
		case "/find":
			r.openFind(ctx, arg)
			return
		case "/sidebar", "/info":
			r.HandleAction(ctx, "sidebar")
			return
		case "/edit":
			r.HandleAction(ctx, "editor")
			return
		case "/help":
			r.openHelp(ctx)
			return
		case "/exit", "/quit", "/q":
			ctx.Quit()
			return
		default:
			if strings.HasPrefix(cmdName, "/skill:") {
				skillName := strings.TrimSpace(strings.TrimPrefix(cmdName, "/skill:"))
				r.execSkillCommand(ctx, skillName, arg)
				return
			}
			if expanded, ok := ExpandExtensionCommand(trimmed, r.extCmds); ok {
				r.sendPrompt(ctx, expanded, "")
				return
			}
		}
	}

	kind := ""
	if r.composer.SteerMode {
		kind = "steering"
		r.composer.SteerMode = false
	}
	r.sendPrompt(ctx, trimmed, kind)
}

func (r *Root) sendPrompt(ctx *scene.Context, textInput, kind string) {
	if r.client == nil {
		ctx.ShowToast("离线预览模式 · 运行 ./build/cobo 连接真实后台", scene.ToastInfo)
		return
	}
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast("尚未连接到会话，请稍候", scene.ToastWarn)
		return
	}
	sid := r.state.Snap.Session.ID
	stagedCopy := append([]stagedAttachment(nil), r.attachments...)
	var atts []app.AttachmentInput
	for _, sa := range stagedCopy {
		atts = append(atts, sa.input)
	}
	r.attachments = nil
	r.syncComposerAttachments()
	subID := agent.ID()
	ar := r.state.ActiveRun()

	go func() {
		var err error
		if ar != nil {
			k := kind
			if k == "" {
				k = "followup"
			}
			_, err = r.client.AddInput(r.appCtx, ar.ID, subID, textInput, k, atts)
		} else {
			_, err = r.client.Submit(r.appCtx, sid, subID, textInput, atts)
		}
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				// Preserve unsent draft & attachments so the user never loses typing on transient failure.
				if r.composer.Buf.Empty() && strings.TrimSpace(textInput) != "" {
					r.composer.Buf.SetText(textInput)
				}
				if len(r.attachments) == 0 && len(stagedCopy) > 0 {
					r.attachments = stagedCopy
					r.syncComposerAttachments()
				}
				c.ShowToast("发送失败（已保留草稿）："+err.Error(), scene.ToastError)
				return
			}
			if ar != nil {
				if kind == "steering" {
					c.ShowToast("已发送立即转向指令", scene.ToastWarn)
				} else {
					c.ShowToast("已加入追问队列", scene.ToastInfo)
				}
			}
			r.shell.Transcript().ScrollToBottom()
		})
	}()
}

func (r *Root) attachImage(ctx *scene.Context, arg string) {
	if len(r.attachments) >= maxAttachmentsPerDraft {
		ctx.ShowToast(fmt.Sprintf("每条消息最多附带 %d 张图片", maxAttachmentsPerDraft), scene.ToastWarn)
		return
	}
	ws := ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
	}
	att, label, err := LoadImageAttachment(ws, arg)
	if err != nil {
		ctx.ShowToast(err.Error(), scene.ToastError)
		return
	}
	r.attachments = append(r.attachments, stagedAttachment{label: label, input: att})
	r.syncComposerAttachments()
	ctx.ShowToast("已附加图片："+label, scene.ToastOK)
}

func (r *Root) cancelActiveRun(ctx *scene.Context) {
	ar := r.state.ActiveRun()
	if ar == nil || r.client == nil {
		return
	}
	runID := ar.ID
	go func() {
		err := r.client.CancelRun(r.appCtx, runID)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("取消失败："+err.Error(), scene.ToastError)
			} else {
				c.ShowToast("已请求取消当前执行", scene.ToastWarn)
			}
		})
	}()
}

func (r *Root) cycleMode(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	next := NextMode(r.state.Snap.Session.Mode)
	r.applyMode(ctx, next)
}

func (r *Root) applyMode(ctx *scene.Context, mode string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		err := r.client.SelectMode(r.appCtx, sid, mode)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("切换模式失败："+err.Error(), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.Session.Mode = mode
			}
			c.ShowToast("执行模式："+ModeLabel(mode), scene.ToastOK)
		})
	}()
}

func (r *Root) execCompact(ctx *scene.Context) {
	r.execCompactWithHint(ctx, "")
}

func (r *Root) execCompactWithHint(ctx *scene.Context, hint string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	ctx.ShowToast("正在压缩上下文…", scene.ToastInfo)
	go func() {
		_, err := r.client.CompactWithInstructions(r.appCtx, sid, hint)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("压缩失败："+err.Error(), scene.ToastError)
			} else {
				c.ShowToast("上下文压缩完成", scene.ToastOK)
			}
		})
	}()
}

func (r *Root) execThink(ctx *scene.Context, arg string) {
	level := strings.ToLower(strings.TrimSpace(arg))
	if level == "" {
		d := newListDialog(r.alloc, "推理深度 (/think)", "Enter 保存到 ~/.cobo/config.json · Esc 关闭", 24)
		d.list.SetItems([]widget.ListItem{
			{ID: "off", Label: "off", Description: "关闭扩展思考（最快/最省）"},
			{ID: "low", Label: "low", Description: "轻度思考 (~2K budget)"},
			{ID: "medium", Label: "medium", Description: "均衡思考 (~8K budget)"},
			{ID: "high", Label: "high", Description: "深度思考 (~16K budget)"},
			{ID: "max", Label: "max", Description: "最大思考 (~32K budget)"},
		})
		d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
			c.PopOverlay(false)
			r.execThink(c, it.ID)
		}
		ctx.PushOverlay(d)
		return
	}
	go func() {
		_, err := r.client.PatchConfig(r.appCtx, "global", "", map[string]any{"reasoningEffort": level})
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("设置失败："+CleanText(err.Error()), scene.ToastError)
				return
			}
			c.ShowToast("已将默认 reasoningEffort 设为 "+level, scene.ToastOK)
		})
	}()
}

func (r *Root) execFork(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		d := newListDialog(r.alloc, "分叉会话 (/fork)", "选择纯对话分叉或同时隔离 Git Worktree · Enter 确认", 18)
		d.list.SetItems([]widget.ListItem{
			{ID: "conv", Label: "仅分叉对话", Description: "共享当前工作区目录，立即开启新对话分支", Tag: "/fork"},
			{ID: "wt", Label: "分叉对话 + 独立 Git Worktree", Description: "同时创建隔离分支与工作树，文件改动互不污染", Tag: "--worktree"},
		})
		d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
			c.PopOverlay(false)
			r.runFork(c, 0, it.ID == "wt", "")
		}
		ctx.PushOverlay(d)
		return
	}
	var seq int64
	worktree := false
	branch := ""
	fields := strings.Fields(trimmed)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		switch {
		case f == "--worktree" || f == "-w" || f == "worktree":
			worktree = true
		case f == "--branch" || f == "-b":
			if i+1 >= len(fields) {
				ctx.ShowToast("用法：/fork [消息序号] [--worktree] [--branch 名称]", scene.ToastWarn)
				return
			}
			i++
			branch = fields[i]
			worktree = true
		case strings.HasPrefix(f, "--branch="):
			branch = strings.TrimPrefix(f, "--branch=")
			worktree = true
		default:
			n, err := strconv.ParseInt(f, 10, 64)
			if err != nil || n < 0 {
				ctx.ShowToast("用法：/fork [消息序号] [--worktree] [--branch 名称]", scene.ToastWarn)
				return
			}
			seq = n
		}
	}
	r.runFork(ctx, seq, worktree, branch)
}

func (r *Root) runFork(ctx *scene.Context, seq int64, worktree bool, branch string) {
	if r.state == nil || !r.state.Loaded || r.client == nil {
		return
	}
	sid := r.state.Snap.Session.ID
	if worktree {
		ctx.ShowToast("正在创建独立 Worktree 并分叉会话…", scene.ToastInfo)
	}
	go func() {
		forked, err := r.client.ForkSessionWithOptions(r.appCtx, sid, seq, "", worktree, branch)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("分叉失败："+err.Error(), scene.ToastError)
				return
			}
			if forked.WorktreeBranch != "" {
				c.ShowToast("已分叉到 Worktree："+CleanText(forked.WorktreeBranch), scene.ToastOK)
			} else {
				c.ShowToast("已分叉新会话："+CleanText(forked.Title), scene.ToastOK)
			}
			r.attachSession(c, forked.ID)
		})
	}()
}

func (r *Root) execReload(ctx *scene.Context) {
	if r.client == nil {
		ctx.ShowToast("离线模式无法热重载", scene.ToastWarn)
		return
	}
	ws, sid := "", ""
	if r.state != nil && r.state.Loaded {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	ctx.ShowToast("正在热重载配置、Skills、扩展与角色…", scene.ToastInfo)
	go func() {
		res, err := r.client.Reload(r.appCtx, ws, sid)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("热重载失败："+err.Error(), scene.ToastError)
				return
			}
			go r.refreshSessionMeta(r.appCtx, c, sid, ws)
			msg := fmt.Sprintf("已热重载：%d skills · %d ext · %d roles · %d MCP", res.Skills, res.Extensions, res.CustomAgents, res.MCPServers)
			c.ShowToast(msg, scene.ToastOK)
		})
	}()
}

func (r *Root) openTriggers(ctx *scene.Context, arg string) {
	if r.client == nil {
		ctx.ShowToast("离线模式无法管理触发器", scene.ToastWarn)
		return
	}
	fields := strings.Fields(strings.TrimSpace(arg))
	if len(fields) >= 2 && fields[0] == "run" {
		id := fields[1]
		ctx.ShowToast("正在执行零 token 预检…", scene.ToastInfo)
		go func() {
			res, err := r.client.RunTriggerNow(r.appCtx, id)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast("执行失败："+err.Error(), scene.ToastError)
					return
				}
				switch res.Status {
				case "skipped":
					c.ShowToast("预检无变化，已跳过（0 token）", scene.ToastInfo)
				case "fired":
					c.ShowToast("预检命中，已启动 Run "+res.RunID, scene.ToastOK)
				case "budget_blocked":
					c.ShowToast("已达每日费用上限，跳过触发", scene.ToastWarn)
				default:
					c.ShowToast("预检异常："+CleanText(res.Error), scene.ToastError)
				}
			})
		}()
		return
	}
	go func() {
		items, err := r.client.Triggers(r.appCtx)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("读取触发器失败："+err.Error(), scene.ToastError)
				return
			}
			d := newListDialog(r.alloc, "定时触发器 (/triggers)", "Enter 立即执行零 token 预检 · 用 `cobo trigger add` 新建 · Esc 关闭", 26)
			if len(items) == 0 {
				d.list.SetItems([]widget.ListItem{{
					ID:          "empty",
					Label:       "暂无定时触发器",
					Description: "示例：cobo trigger add --name ci --schedule '*/10 * * * *' --preflight 'git status -s' --prompt '检查变更'",
					Tag:         "0 token preflight",
				}})
				c.PushOverlay(d)
				return
			}
			rows := make([]widget.ListItem, 0, len(items))
			for _, tr := range items {
				dot := "● "
				if !tr.Enabled {
					dot = "○ "
				}
				desc := fmt.Sprintf("%s · fired %d / skipped %d", tr.Schedule, tr.FireCount, tr.SkipCount)
				if tr.LastStatus != "" {
					desc += " · last: " + tr.LastStatus
				}
				if tr.PreflightCmd != "" {
					desc += " · preflight: " + singleLineSnippet(CleanText(tr.PreflightCmd), 32)
				}
				rows = append(rows, widget.ListItem{
					ID:          tr.ID,
					Label:       dot + CleanText(tr.Name),
					Description: desc,
					Tag:         tr.ID,
					Data:        tr,
				})
			}
			d.list.SetItems(rows)
			d.list.OnConfirm = func(cc *scene.Context, _ int, it widget.ListItem) {
				tr, ok := it.Data.(app.Trigger)
				if !ok {
					return
				}
				cc.PopOverlay(false)
				r.openTriggers(cc, "run "+tr.ID)
			}
			c.PushOverlay(d)
		})
	}()
}

func (r *Root) execWorktree(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	switch strings.ToLower(arg) {
	case "merge":
		ctx.ShowToast("正在合并 Worktree…", scene.ToastInfo)
		go func() {
			summary, err := r.client.MergeWorktree(r.appCtx, sid)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast("合并失败："+err.Error(), scene.ToastError)
					return
				}
				if summary == "" {
					summary = "Worktree 合并完成"
				}
				c.ShowToast(CleanText(summary), scene.ToastOK)
			})
		}()
	case "cleanup", "clean", "delete":
		go func() {
			sess, err := r.client.CleanupWorktree(r.appCtx, sid)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast("清理失败："+err.Error(), scene.ToastError)
					return
				}
				if r.state != nil && r.state.Snap.Session.ID == sid {
					r.state.Snap.Session = sess
				}
				c.ShowToast("Worktree 已清理", scene.ToastOK)
			})
		}()
	default:
		ctx.ShowToast("用法：/worktree merge | cleanup", scene.ToastInfo)
	}
}

func (r *Root) execUndo(ctx *scene.Context, scope, runID string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		res, err := r.client.Undo(r.appCtx, sid, scope, runID)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("回滚失败："+err.Error(), scene.ToastError)
				return
			}
			c.ShowToast(FormatUndoSummary(res), scene.ToastOK)
		})
	}()
}

func (r *Root) runQuickShell(ctx *scene.Context, command string) {
	ws := ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
	}
	tv := newTextViewerOverlay(r.alloc, "! "+command, "running…", nil)
	tv.loading = true
	ctx.PushOverlay(tv)

	go func() {
		sctx, cancel := context.WithTimeout(r.appCtx, 20*time.Second)
		defer cancel()
		start := time.Now()
		cmd := exec.CommandContext(sctx, "/bin/sh", "-lc", command)
		if ws != "" {
			cmd.Dir = ws
		}
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		err := cmd.Run()
		dur := time.Since(start).Round(time.Millisecond)
		cleaned := CleanText(strings.TrimRight(out.String(), "\n"))
		var lines []string
		if cleaned != "" {
			lines = strings.Split(cleaned, "\n")
		}
		meta := fmt.Sprintf("exit 0 · %s", dur)
		if err != nil {
			meta = fmt.Sprintf("%v · %s", err, dur)
		}
		ctx.Post(func(*scene.Context) {
			tv.loading = false
			tv.lines = lines
			tv.meta = meta
		})
	}()
}

func (r *Root) execNewSession(ctx *scene.Context, title string) {
	if r.client == nil {
		ctx.ShowToast("离线预览模式 · 运行 ./build/cobo 连接真实后台", scene.ToastInfo)
		return
	}
	ws := strings.TrimSpace(r.opts.Workspace)
	profileID := ""
	mode := "workspace-write"
	var prev *app.Session
	if r.state != nil && r.state.Loaded {
		cp := r.state.Snap.Session
		prev = &cp
		if cp.Workspace != "" {
			ws = cp.Workspace
		}
		profileID = cp.ProfileID
		if cp.Mode != "" {
			mode = cp.Mode
		}
	}
	if ws == "" {
		if cwd, err := os.Getwd(); err == nil {
			ws = cwd
		}
	}
	go func() {
		created, err := r.client.CreateSession(r.appCtx, ws, strings.TrimSpace(title), profileID, mode, false)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("新建会话失败："+err.Error(), scene.ToastError)
				return
			}
			if prev != nil && prev.ID != "" && prev.ID != created.ID {
				next := make([]app.Session, 0, len(r.recentSessions)+1)
				next = append(next, *prev)
				for _, s := range r.recentSessions {
					if s.ID != prev.ID && s.ID != created.ID {
						next = append(next, s)
					}
				}
				r.recentSessions = next
			}
			r.attachments = nil
			r.syncComposerAttachments()
			r.syncRecentSignal()
			r.composer.SteerMode = false
			r.attachSession(c, created.ID)
			c.ShowToast("已切换至新会话："+CleanText(created.Title), scene.ToastOK)
		})
	}()
}

func (r *Root) openPalette(ctx *scene.Context) {
	actions := []widget.PaletteAction{
		{ID: "new", Name: "新建会话 (/new)", Description: "在当前工作区开启空白对话", Shortcut: "/new", Run: func(c *scene.Context) { r.execNewSession(c, "") }},
		{ID: "sessions", Name: "会话列表 (/sessions)", Description: "切换、新建或归档会话", Shortcut: "Ctrl+X s", Run: r.openSessions},
		{ID: "model", Name: "切换模型 (/model)", Description: "选择提供商或新增配置", Shortcut: "Ctrl+O", Run: r.openModels},
		{ID: "mode", Name: "切换执行模式 (/mode)", Description: "Plan / Write 沙箱 / Full", Shortcut: "Ctrl+X m", Run: r.openModes},
		{ID: "find", Name: "会话内搜索 (/find)", Description: "检索消息与工具输出并跳转", Shortcut: "Ctrl+F", Run: func(c *scene.Context) { r.openFind(c, "") }},
		{ID: "copy", Name: "复制最新回复 (/copy)", Description: "复制最后一条 AI 正文（/copy code 复制代码块）", Shortcut: "Ctrl+X y", Run: func(c *scene.Context) { r.execCopy(c, "") }},
		{ID: "reasoning", Name: "展开/折叠思考过程", Description: "切换全部思考块显示状态", Shortcut: "Ctrl+R", Run: r.toggleReasoning},
		{ID: "tools", Name: "展开/折叠全部工具组", Description: "一键切换会话内所有工具调用树", Shortcut: "Ctrl+X o", Run: r.toggleAllTools},
		{ID: "todos", Name: "展开/折叠任务清单", Description: "在输入框上方就地切换 Todo 清单", Shortcut: "Ctrl+X u", Run: r.toggleTodosInline},
		{ID: "withdraw", Name: "撤回排队消息", Description: "撤回最近一条未消费追问/转向并放回草稿", Shortcut: "Ctrl+X w", Run: r.withdrawLatestQueuedInput},
		{ID: "trust", Name: "工作区信任设置 (/trust)", Description: "查看或信任 .cobo/ 配置、MCP 与扩展", Shortcut: "/trust", Run: func(c *scene.Context) { r.openTrust(c, "") }},
		{ID: "reload", Name: "热重载运行时 (/reload)", Description: "重读配置、Skills、扩展、自定义角色与空闲 MCP", Shortcut: "/reload", Run: r.execReload},
		{ID: "triggers", Name: "定时触发器 (/triggers)", Description: "管理与手动预检零 token Cron 触发器", Shortcut: "/triggers", Run: func(c *scene.Context) { r.openTriggers(c, "") }},
		{ID: "fork", Name: "分叉会话 (/fork)", Description: "仅分叉对话或同时创建独立 Git Worktree", Shortcut: "/fork", Run: func(c *scene.Context) { r.execFork(c, "") }},
		{ID: "diff", Name: "工作区 Git Diff (/diff)", Description: "双栏 Split / 统一 Unified 视图", Shortcut: "Ctrl+D", Run: func(c *scene.Context) { r.openDiff(c, "") }},
		{ID: "agents", Name: "子 Agent (/agents)", Description: "查看状态、实时钻取与发送消息", Shortcut: "Ctrl+X a", Run: func(c *scene.Context) { r.openSubagents(c, "") }},
		{ID: "logs", Name: "工具输出日志 (/logs)", Description: "懒加载完整 stdout/stderr", Shortcut: "Ctrl+L", Run: r.openLogs},
		{ID: "undo", Name: "文件回滚 (/undo)", Description: "按 Run 检查点恢复工作区", Shortcut: "/undo", Run: r.openUndo},
		{ID: "compact", Name: "压缩上下文 (/compact)", Description: "手动生成摘要释放窗口", Shortcut: "/compact", Run: r.execCompact},
		{ID: "policy", Name: "工具与审批策略 (/policy)", Description: "禁用工具、允许规则、沙箱网络", Shortcut: "/policy", Run: r.openPolicy},
		{ID: "mcp", Name: "MCP 服务管理 (/mcp)", Description: "健康检查、启停切换与新增", Shortcut: "/mcp", Run: r.openMCP},
		{ID: "ext", Name: "本地扩展 (/extensions)", Description: "查看已加载工具、命令与 Hook", Shortcut: "/extensions", Run: r.openExtensions},
		{ID: "theme", Name: "切换光学主题 (/theme)", Description: "6 套原创主题实时预览 + g 透明玻璃", Shortcut: "Ctrl+T", Run: r.openThemes},
		{ID: "sidebar", Name: "会话概览 (/info)", Description: "上下文窗口、改动文件、检查点与 MCP 健康", Shortcut: "Ctrl+B", Run: func(c *scene.Context) { r.HandleAction(c, "sidebar") }},
		{ID: "editor", Name: "外部编辑器 ($EDITOR)", Description: "挂起 TUI 编辑长提示词", Shortcut: "Ctrl+X e", Run: func(c *scene.Context) { r.HandleAction(c, "editor") }},
		{ID: "help", Name: "快捷键与鼠标说明", Description: "查看按键与 m 鼠标捕获开关", Shortcut: "?", Run: r.openHelp},
		{ID: "quit", Name: "退出 Cobo", Description: "安全恢复终端状态（后台继续运行）", Shortcut: "Ctrl+X q", Run: func(c *scene.Context) { c.Quit() }},
	}
	cp := widget.NewCommandPalette(r.alloc, actions)
	cp.Locale = i18n.ZhCN
	ctx.PushOverlay(cp)
}

func (r *Root) openThemes(ctx *scene.Context) {
	tp := widget.NewThemePicker(r.alloc, ctx.Theme, theme.Builtins, func(c *scene.Context, chosen theme.Theme) {
		r.savePrefs(chosen)
		mode := "实色"
		if chosen.Transparent {
			mode = "透明玻璃"
		}
		c.ShowToast("已保存主题 "+chosen.Name+" · "+mode, scene.ToastOK)
	})
	tp.Locale = i18n.ZhCN
	ctx.PushOverlay(tp)
}

func (r *Root) openHelp(ctx *scene.Context) {
	left := []widget.Hint{
		{Key: "Ctrl+P", Desc: "命令面板"},
		{Key: "Ctrl+F", Desc: "会话内搜索 (/find)"},
		{Key: "Ctrl+O", Desc: "快速切换模型"},
		{Key: "Ctrl+R", Desc: "展开/折叠思考块"},
		{Key: "Ctrl+L", Desc: "工具输出日志"},
		{Key: "Ctrl+D", Desc: "Git Diff 检视器"},
		{Key: "Ctrl+T", Desc: "主题切换（g 透明）"},
		{Key: "Ctrl+B", Desc: "会话概览 Inspector"},
	}
	right := []widget.Hint{
		{Key: "↑ / ↓", Desc: "翻阅输入历史"},
		{Key: "Ctrl+J / \\+↵", Desc: "插入换行（兼容所有终端）"},
		{Key: "Home / End", Desc: "跳到顶部 / 最新输出"},
		{Key: "Tab / Shift+Tab", Desc: "转向 » / 切换执行模式"},
		{Key: "Ctrl+X y / o", Desc: "复制回复 / 折叠全部工具"},
		{Key: "Ctrl+X u / w", Desc: "展开Todo / 撤回排队消息"},
		{Key: "Ctrl+X s / a / e", Desc: "会话 / 子Agent / $EDITOR"},
		{Key: "Esc×2 / Ctrl+C×2", Desc: "取消任务 / 清空草稿或退出"},
		{Key: "拖入图片 / !cmd", Desc: "自动附带图片 / 本地 Shell"},
	}
	hm := widget.NewHelpModal(r.alloc, "cobo · 快捷键与鼠标", left, right)
	hm.Locale = i18n.ZhCN
	ctx.PushOverlay(hm)
}

func (r *Root) openModes(ctx *scene.Context) {
	d := newListDialog(r.alloc, "选择执行模式", "↑↓ 选择 · Enter 应用 · Esc 关闭", 8)
	d.list.LabelWidth = 18
	cur := ""
	if r.state != nil {
		cur = r.state.Snap.Session.Mode
	}
	items := make([]widget.ListItem, len(ExecutionModes))
	sel := 0
	for i, m := range ExecutionModes {
		if m.ID == cur {
			sel = i
		}
		tag := ""
		if m.ID == cur {
			tag = "当前"
		}
		items[i] = widget.ListItem{ID: m.ID, Label: m.Label, Description: m.Description, Tag: tag, Data: m.ID}
	}
	d.list.SetItems(items)
	d.list.Selected = sel
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		r.applyMode(c, it.Data.(string))
	}
	ctx.PushOverlay(d)
}

func (r *Root) openModels(ctx *scene.Context) {
	d := newListDialog(r.alloc, "模型与提供商", "Enter 选用 · d 设为默认 · n 新增 · e 编辑 · Esc 关闭", 32)
	d.list.EmptyText = "暂无已配置模型（按 n 新增）"
	fill := func() {
		curID := ""
		if r.state != nil {
			curID = r.state.Snap.Session.ProfileID
		}
		items := make([]widget.ListItem, len(r.profiles))
		sel := 0
		for i, p := range r.profiles {
			if p.ID == curID {
				sel = i
			}
			tag := p.Protocol
			if p.ID == r.defaultProfID {
				tag = "★ 默认 · " + tag
			}
			items[i] = widget.ListItem{ID: p.ID, Label: CleanText(p.Name), Description: CleanText(p.Model), Tag: tag, Data: p}
		}
		d.list.SetItems(items)
		d.list.Selected = sel
	}
	fill()
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		p := it.Data.(app.Profile)
		c.PopOverlay(false)
		if r.state == nil {
			return
		}
		sid := r.state.Snap.Session.ID
		go func() {
			err := r.client.SelectModel(r.appCtx, sid, p.ID)
			c.Post(func(uc *scene.Context) {
				if err != nil {
					uc.ShowToast("切换模型失败："+err.Error(), scene.ToastError)
					return
				}
				if r.state != nil && r.state.Snap.Session.ID == sid {
					r.state.Snap.Session.ProfileID = p.ID
				}
				uc.ShowToast("已切换模型："+CleanText(p.Model), scene.ToastOK)
			})
		}()
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "n":
			c.PopOverlay(false)
			r.openSetup(c, nil)
			return true
		case "e":
			if it, ok := d.list.Current(); ok {
				p := it.Data.(app.Profile)
				c.PopOverlay(false)
				r.openSetup(c, &p)
			}
			return true
		case "d":
			if it, ok := d.list.Current(); ok {
				p := it.Data.(app.Profile)
				go func() {
					err := r.client.SetDefaultProfile(r.appCtx, p.ID)
					c.Post(func(uc *scene.Context) {
						if err != nil {
							uc.ShowToast("设置默认失败："+err.Error(), scene.ToastError)
							return
						}
						r.defaultProfID = p.ID
						fill()
						uc.ShowToast("已设为默认模型："+CleanText(p.Name), scene.ToastOK)
					})
				}()
			}
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	go func() {
		if resp, err := r.client.Profiles(r.appCtx); err == nil {
			ctx.Post(func(*scene.Context) {
				r.profiles = resp.Profiles
				r.defaultProfID = resp.DefaultID
				fill()
			})
		}
	}()
}

type providerPreset struct {
	ID       string
	Label    string
	Desc     string
	Tag      string
	Profile  app.Profile
	EnvVar   string
	FocusIdx int // 6 = API Key, 3 = Model ID, 0 = Name
}

var builtinProviderPresets = []providerPreset{
	{
		ID: "deepseek", Label: "DeepSeek Chat (V3)", Desc: "官方 API · deepseek-chat · 128K 上下文（性价比首选）", Tag: "chat-completions",
		Profile:  app.Profile{Name: "deepseek", Protocol: "chat-completions", URL: "https://api.deepseek.com/v1", Model: "deepseek-chat", Context: 128000, Output: 8192},
		EnvVar:   "DEEPSEEK_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "deepseek-reasoner", Label: "DeepSeek Reasoner (R1)", Desc: "官方 API · deepseek-reasoner · 深度推理", Tag: "chat-completions",
		Profile:  app.Profile{Name: "deepseek-reasoner", Protocol: "chat-completions", URL: "https://api.deepseek.com/v1", Model: "deepseek-reasoner", Context: 128000, Output: 8192},
		EnvVar:   "DEEPSEEK_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "anthropic", Label: "Anthropic Claude", Desc: "官方 Messages API · claude-sonnet-4-5 · 原生缓存断点", Tag: "anthropic",
		Profile:  app.Profile{Name: "claude", Protocol: "anthropic", URL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", Context: 200000, Output: 8192},
		EnvVar:   "ANTHROPIC_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "openai", Label: "OpenAI (Responses API)", Desc: "官方 Responses API · gpt-5 · 原生 reasoning", Tag: "responses",
		Profile:  app.Profile{Name: "openai", Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Context: 200000, Output: 16384},
		EnvVar:   "OPENAI_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "gemini", Label: "Google Gemini", Desc: "OpenAI 兼容端点 · gemini-2.5-pro · 1M 上下文", Tag: "chat-completions",
		Profile:  app.Profile{Name: "gemini", Protocol: "chat-completions", URL: "https://generativelanguage.googleapis.com/v1beta/openai", Model: "gemini-2.5-pro", Context: 1000000, Output: 8192},
		EnvVar:   "GEMINI_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "openrouter", Label: "OpenRouter", Desc: "聚合网关 · 支持多家主流模型", Tag: "chat-completions",
		Profile:  app.Profile{Name: "openrouter", Protocol: "chat-completions", URL: "https://openrouter.ai/api/v1", Model: "anthropic/claude-sonnet-4", Context: 200000, Output: 8192},
		EnvVar:   "OPENROUTER_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "minimax", Label: "MiniMax", Desc: "Anthropic 兼容端点 · MiniMax-M2.5", Tag: "anthropic",
		Profile:  app.Profile{Name: "minimax", Protocol: "anthropic", URL: "https://api.minimaxi.com/anthropic", Model: "MiniMax-M2.5", Context: 200000, Output: 8192},
		EnvVar:   "MINIMAX_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "ollama", Label: "Ollama（本机免 Key）", Desc: "本机 OpenAI 兼容端点 · http://127.0.0.1:11434/v1", Tag: "local",
		Profile:  app.Profile{Name: "ollama", Protocol: "chat-completions", URL: "http://127.0.0.1:11434/v1", Model: "qwen2.5-coder:14b", Context: 65536, Output: 8192},
		FocusIdx: 3,
	},
	{
		ID: "custom", Label: "自定义提供商…", Desc: "手动填写中转站 / 私有网关 / 任意兼容端点", Tag: "custom",
		Profile:  app.Profile{Protocol: "chat-completions", Context: 128000, Output: 8192},
		FocusIdx: 0,
	},
}

func (r *Root) openSetupWithArg(ctx *scene.Context, arg string) {
	q := strings.ToLower(strings.TrimSpace(arg))
	if q != "" {
		for i := range builtinProviderPresets {
			pr := &builtinProviderPresets[i]
			if pr.ID == q || strings.ToLower(pr.Profile.Name) == q || strings.Contains(strings.ToLower(pr.Label), q) {
				r.openProviderForm(ctx, nil, pr)
				return
			}
		}
	}
	r.openSetup(ctx, nil)
}

func (r *Root) openSetup(ctx *scene.Context, existing *app.Profile) {
	if existing != nil {
		r.openProviderForm(ctx, existing, nil)
		return
	}
	d := newListDialog(r.alloc, "选择模型提供商 (/setup)", "选预设自动预填地址与模型，粘贴 API Key 回车即保存", 26)
	items := make([]widget.ListItem, 0, len(builtinProviderPresets))
	for i := range builtinProviderPresets {
		pr := builtinProviderPresets[i]
		items = append(items, widget.ListItem{
			ID:          pr.ID,
			Label:       pr.Label,
			Description: pr.Desc,
			Tag:         pr.Tag,
			Data:        pr,
		})
	}
	d.list.SetItems(items)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		pr := it.Data.(providerPreset)
		c.PopOverlay(false)
		r.openProviderForm(c, nil, &pr)
	}
	ctx.PushOverlay(d)
}

func (r *Root) openProviderForm(ctx *scene.Context, existing *app.Profile, preset *providerPreset) {
	p := app.Profile{Protocol: "chat-completions", Context: 128000, Output: 8192}
	title := "新增模型提供商"
	subtitle := "留空 API Key 保留已存密钥 · 支持 Cmd+V 粘贴 · Ctrl+T 测试连通性"
	focusIdx := 0
	if preset != nil {
		p = preset.Profile
		focusIdx = preset.FocusIdx
		if preset.ID != "custom" {
			title = "配置 " + preset.Label
			if preset.EnvVar != "" {
				subtitle = "已预填参数 · 直接粘贴 API Key 按 Enter 保存（或 Ctrl+T 测通）"
			} else {
				subtitle = "已预填本机地址 · 确认模型 ID 后按 Ctrl+S 保存"
			}
		}
	}
	if existing != nil {
		p = *existing
		title = "编辑提供商 · " + CleanText(p.Name)
		focusIdx = 0
	}
	fm := widget.NewForm(title, []*widget.FormField{
		{Name: "name", Label: "名称", Kind: widget.FieldText, Value: p.Name},
		{Name: "protocol", Label: "协议", Kind: widget.FieldEnum, Value: p.Protocol, Options: []string{"anthropic", "responses", "chat-completions"}},
		{Name: "url", Label: "Base URL", Kind: widget.FieldText, Value: p.URL},
		{Name: "model", Label: "模型 ID", Kind: widget.FieldText, Value: p.Model},
		{Name: "context", Label: "上下文窗口", Kind: widget.FieldText, Value: strconv.Itoa(p.Context)},
		{Name: "output", Label: "最大输出", Kind: widget.FieldText, Value: strconv.Itoa(p.Output)},
		{Name: "key", Label: "API Key", Kind: widget.FieldSecret, Value: ""},
	})
	fm.Selected = focusIdx
	buildProfile := func(vals map[string]string) (app.Profile, string) {
		out := p
		out.Name = strings.TrimSpace(vals["name"])
		out.Protocol = vals["protocol"]
		out.URL = strings.TrimSpace(vals["url"])
		out.Model = strings.TrimSpace(vals["model"])
		out.Context = parsePositiveInt(vals["context"], 32768)
		out.Output = parsePositiveInt(vals["output"], 4096)
		return out, strings.TrimSpace(vals["key"])
	}
	fm.Subtitle = subtitle
	fm.OnCancel = func(c *scene.Context) { c.PopOverlay(true) }
	fm.OnSave = func(c *scene.Context, vals map[string]string) {
		prof, key := buildProfile(vals)
		fm.Working = true
		fm.Error = ""
		wasEmpty := existing == nil && r.defaultProfID == ""
		curSessID := ""
		curSessHasProf := false
		if r.state != nil && r.state.Loaded {
			curSessID = r.state.Snap.Session.ID
			curSessHasProf = strings.TrimSpace(r.state.Snap.Session.ProfileID) != ""
		}
		go func() {
			saved, err := r.client.SaveProfile(r.appCtx, prof, key, false)
			if err == nil && wasEmpty {
				_ = r.client.SetDefaultProfile(r.appCtx, saved.ID)
			}
			if err == nil && existing == nil && curSessID != "" && !curSessHasProf {
				_ = r.client.SelectModel(r.appCtx, curSessID, saved.ID)
			}
			c.Post(func(uc *scene.Context) {
				fm.Working = false
				if err != nil {
					fm.Error = err.Error()
					return
				}
				uc.PopOverlay(false)
				if existing == nil && curSessID != "" && !curSessHasProf && r.state != nil && r.state.Snap.Session.ID == curSessID {
					r.state.Snap.Session.ProfileID = saved.ID
					r.state.Version++
				}
				msg := "已保存提供商：" + CleanText(saved.Name)
				if wasEmpty {
					msg += "（已设为默认）"
				}
				uc.ShowToast(msg, scene.ToastOK)
				go func() {
					if resp, err := r.client.Profiles(r.appCtx); err == nil {
						uc.Post(func(*scene.Context) {
							r.profiles = resp.Profiles
							r.defaultProfID = resp.DefaultID
						})
					}
				}()
			})
		}()
	}
	fd := &formDialog{
		form:   fm,
		footer: "↑↓ 移动 · ←→ 切协议 · Ctrl+T 测通 · Ctrl+S 保存 · Esc 取消",
		hitID:  r.alloc.One(),
		onKey: func(c *scene.Context, ev input.KeyEvent) bool {
			if ev.String() == "ctrl+t" && !fm.Working {
				prof, key := buildProfile(fm.Values())
				fm.Working = true
				fm.Error = ""
				c.ShowToast("正在探测提供商连通性…", scene.ToastInfo)
				go func() {
					probe, err := r.client.ProbeProfile(r.appCtx, prof, key, false)
					c.Post(func(uc *scene.Context) {
						fm.Working = false
						if err != nil {
							fm.Error = err.Error()
							return
						}
						uc.ShowToast(fmt.Sprintf("探测完成 · text:%v stream:%v tools:%v", probe.Text, probe.Streaming, probe.Tools), scene.ToastOK)
					})
				}()
				return true
			}
			return false
		},
	}
	ctx.PushOverlay(fd)
}

func (r *Root) openPolicy(ctx *scene.Context) {
	go func() {
		pol, err := r.client.ToolPolicy(r.appCtx)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("读取策略失败："+err.Error(), scene.ToastError)
				return
			}
			netVal := "false"
			if pol.AllowNetwork {
				netVal = "true"
			}
			fm := widget.NewForm("工具与审批策略", []*widget.FormField{
				{Name: "disabled", Label: "禁用工具", Kind: widget.FieldText, Value: strings.Join(pol.Disabled, ", ")},
				{Name: "require", Label: "强制审批", Kind: widget.FieldText, Value: strings.Join(pol.RequireApproval, ", ")},
				{Name: "allow", Label: "永久放行规则", Kind: widget.FieldText, Value: strings.Join(pol.Allow, ", ")},
				{Name: "network", Label: "允许沙箱网络", Kind: widget.FieldBool, Value: netVal},
			})
			fm.Subtitle = "多个条目以英文逗号分隔"
			fm.OnCancel = func(uc *scene.Context) { uc.PopOverlay(true) }
			fm.OnSave = func(uc *scene.Context, vals map[string]string) {
				next := app.ToolPolicy{
					Disabled:        parseCSVList(vals["disabled"]),
					RequireApproval: parseCSVList(vals["require"]),
					Allow:           parseCSVList(vals["allow"]),
					AllowNetwork:    vals["network"] == "true",
				}
				go func() {
					serr := r.client.SaveToolPolicy(r.appCtx, next)
					uc.Post(func(cc *scene.Context) {
						if serr != nil {
							fm.Error = serr.Error()
							return
						}
						cc.PopOverlay(false)
						cc.ShowToast("已保存工具策略", scene.ToastOK)
					})
				}()
			}
			c.PushOverlay(&formDialog{form: fm, footer: "Ctrl+S 保存 · Space 切换开关 · Esc 取消", hitID: r.alloc.One()})
		})
	}()
}

func (r *Root) openSessions(ctx *scene.Context) {
	archived := "false"
	d := newListDialog(r.alloc, "会话列表", "Enter 切换 · n 新建 · w 新建Worktree · a 归档视图 · x 归档/恢复 · Esc 关闭", 64)
	d.list.EmptyText = "加载中…"

	reload := func() {
		go func() {
			items, err := r.client.Sessions(r.appCtx, "", archived)
			ctx.Post(func(*scene.Context) {
				if err != nil {
					d.list.EmptyText = "加载失败：" + err.Error()
					d.list.SetItems(nil)
					return
				}
				if archived == "true" {
					d.title = "会话列表（已归档）"
				} else {
					d.title = "会话列表"
				}
				d.list.EmptyText = "暂无会话（按 n 新建）"
				curID := ""
				if r.state != nil {
					curID = r.state.Snap.Session.ID
				}
				listItems := make([]widget.ListItem, len(items))
				sel := 0
				for i, s := range items {
					if s.ID == curID {
						sel = i
					}
					tag := ModeShort(s.Mode)
					if s.ID == curID {
						tag = "● 当前"
					}
					listItems[i] = widget.ListItem{
						ID:          s.ID,
						Label:       CleanText(s.Title),
						Description: filepath.Base(s.Workspace),
						Tag:         tag,
						Data:        s,
					}
				}
				d.list.SetItems(listItems)
				d.list.Selected = sel
			})
		}()
	}

	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		s := it.Data.(app.Session)
		c.PopOverlay(false)
		r.attachSession(c, s.ID)
	}
	createNew := func(c *scene.Context, worktree bool) {
		ws := r.opts.Workspace
		if ws == "" && r.state != nil {
			ws = r.state.Snap.Session.Workspace
		}
		go func() {
			s, err := r.client.CreateSession(r.appCtx, ws, "", "", "workspace-write", worktree)
			c.Post(func(uc *scene.Context) {
				if err != nil {
					uc.ShowToast("新建会话失败："+err.Error(), scene.ToastError)
					return
				}
				uc.PopOverlay(false)
				r.attachSession(uc, s.ID)
				uc.ShowToast("已新建会话："+CleanText(s.Title), scene.ToastOK)
			})
		}()
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "n":
			createNew(c, false)
			return true
		case "w":
			createNew(c, true)
			return true
		case "a":
			if archived == "false" {
				archived = "true"
			} else {
				archived = "false"
			}
			reload()
			return true
		case "x":
			if it, ok := d.list.Current(); ok {
				s := it.Data.(app.Session)
				nextArch := !s.Archived
				go func() {
					_, err := r.client.UpdateSession(r.appCtx, s.ID, nil, &nextArch)
					c.Post(func(uc *scene.Context) {
						if err != nil {
							uc.ShowToast("操作失败："+err.Error(), scene.ToastError)
							return
						}
						reload()
					})
				}()
			}
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	reload()
}

func (r *Root) openDiff(ctx *scene.Context, focusPath string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	ov := newDiffInspectorOverlay(r.alloc, nil, 0, r.splitDiff, func(sp bool) {
		r.splitDiff = sp
		r.shell.Transcript().SetSplitDiff(sp)
		r.savePrefs(ctx.Theme)
	})
	if r.client == nil {
		var diffs []diffview.Diff
		for _, cf := range r.state.ChangedFilesFromHistory() {
			if cf.Diff != nil {
				diffs = append(diffs, *cf.Diff)
			}
		}
		ov.setDiffs(diffs, 0)
		ctx.PushOverlay(ov)
		return
	}
	ov.loading = true
	ctx.PushOverlay(ov)

	sid := r.state.Snap.Session.ID
	go func() {
		raw, err := r.client.Diff(r.appCtx, sid)
		ctx.Post(func(*scene.Context) {
			ov.loading = false
			if err != nil {
				ov.errMsg = err.Error()
				return
			}
			diffs := diffview.ParseUnified(raw)
			if len(diffs) == 0 && r.state != nil {
				for _, cf := range r.state.ChangedFilesFromHistory() {
					if cf.Diff != nil {
						diffs = append(diffs, *cf.Diff)
					}
				}
			}
			active := 0
			if focusPath != "" {
				for i, d := range diffs {
					if d.Path == focusPath || strings.HasSuffix(d.Path, focusPath) {
						active = i
						break
					}
				}
			}
			ov.setDiffs(diffs, active)
		})
	}()
}

func (r *Root) openLogs(ctx *scene.Context) {
	if r.state == nil {
		return
	}
	d := newListDialog(r.alloc, "工具调用日志", "↑↓ 选择 · Enter 查看完整输出 · Esc 关闭", 64)
	d.list.EmptyText = "当前会话暂无工具调用记录"
	callByID := make(map[string]agent.Call)
	for _, m := range r.state.Snap.Messages {
		for _, c := range m.Calls {
			callByID[c.ID] = c
		}
	}
	tools := r.state.Snap.Tools
	items := make([]widget.ListItem, len(tools))
	for i := range tools {
		rec := tools[len(tools)-1-i]
		info := toolrender.CallInfo{Name: rec.Name}
		if cl, ok := callByID[rec.ID]; ok {
			info.Args = decodeArgs(cl.Args)
		}
		tag := rec.State
		if rec.Execution != nil && rec.Execution.DurationMs > 0 {
			tag += " · " + toolrender.FormatDuration(rec.Execution.DurationMs)
		}
		items[i] = widget.ListItem{
			ID:          rec.ID,
			Label:       rec.Name,
			Description: r.tools.Describe(info),
			Tag:         tag,
			Data:        rec,
		}
	}
	d.list.SetItems(items)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		rec := it.Data.(app.ToolRecord)
		r.openToolLog(c, rec.ID)
	}
	ctx.PushOverlay(d)
}

func (r *Root) openToolLog(ctx *scene.Context, callID string) {
	if r.state == nil {
		return
	}
	tv := newTextViewerOverlay(r.alloc, "工具输出 · "+callID, "", nil)
	tv.loading = true
	ctx.PushOverlay(tv)
	sid := r.state.Snap.Session.ID
	go func() {
		logRes, err := r.client.ToolLog(r.appCtx, sid, callID)
		ctx.Post(func(*scene.Context) {
			tv.loading = false
			if err != nil {
				if r.state != nil {
					if res, ok := r.state.ToolResultMap()[callID]; ok && strings.TrimSpace(res.Text) != "" {
						tv.lines = strings.Split(CleanText(strings.TrimRight(res.Text, "\n")), "\n")
						tv.meta = fmt.Sprintf("%d 行", len(tv.lines))
						return
					}
				}
				tv.lines = []string{"加载失败：" + err.Error()}
				return
			}
			var sb strings.Builder
			for _, ch := range logRes.Chunks {
				sb.WriteString(CleanText(ch.Text))
			}
			body := strings.TrimRight(sb.String(), "\n")
			if body != "" {
				tv.lines = strings.Split(body, "\n")
			} else if r.state != nil {
				if res, ok := r.state.ToolResultMap()[callID]; ok && strings.TrimSpace(res.Text) != "" {
					tv.lines = strings.Split(CleanText(strings.TrimRight(res.Text, "\n")), "\n")
				}
			}
			if logRes.Truncated {
				tv.meta = "已截断"
			} else {
				tv.meta = fmt.Sprintf("%d 行", len(tv.lines))
			}
			// Detect @spill/<file>.log marker from tool result and load full local spill file when available.
			if r.state != nil {
				if res, ok := r.state.ToolResultMap()[callID]; ok {
					if spillName := extractSpillName(res.Text); spillName != "" {
						tv.meta += " · @spill/" + spillName
						if home, hErr := HomeDir(r.opts.HomeDir); hErr == nil {
							runID := ""
							if rec := r.state.ToolByID(callID); rec != nil {
								runID = rec.RunID
							}
							if runID != "" {
								p := filepath.Join(home, "tmp", "outputs", runID, spillName)
								if raw, rErr := os.ReadFile(p); rErr == nil && len(raw) > 0 {
									if len(raw) > 2<<20 {
										raw = raw[len(raw)-(2<<20):]
										tv.meta = fmt.Sprintf("溢写尾部 2 MiB · @spill/%s", spillName)
									} else {
										tv.lines = strings.Split(CleanText(strings.TrimRight(string(raw), "\n")), "\n")
										tv.meta = fmt.Sprintf("完整溢写 %d 行 · @spill/%s", len(tv.lines), spillName)
										return
									}
									tv.lines = strings.Split(CleanText(strings.TrimRight(string(raw), "\n")), "\n")
								}
							}
						}
					}
				}
			}
		})
	}()
}

func (r *Root) openSubagents(ctx *scene.Context, initialID string) {
	ctx.PushOverlay(newSubagentsOverlay(r, initialID))
}

func (r *Root) openMCP(ctx *scene.Context) {
	ws, sid := "", ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, "MCP 服务与健康状态", "Enter/Space 启停 · r 刷新健康 · Esc 关闭", 32)
	d.list.EmptyText = "加载中…"

	var servers []app.MCPServer
	healthMap := map[string]app.MCPServerStatus{}
	renderList := func() {
		d.list.EmptyText = "未配置 MCP 服务"
		items := make([]widget.ListItem, len(servers))
		for i, s := range servers {
			enabled := s.Enabled == nil || *s.Enabled
			desc := s.Command
			if s.URL != "" {
				desc = s.URL
			}
			tag := "○ 已禁用"
			if enabled {
				tag = "● 已启用"
				if st, ok := healthMap[s.Name]; ok {
					if st.Healthy {
						tag = fmt.Sprintf("● %d tools · %dms", len(st.Tools), st.LatencyMs)
					} else {
						tag = "✕ 异常"
					}
				}
			}
			items[i] = widget.ListItem{ID: s.Name, Label: CleanText(s.Name), Description: CleanText(desc), Tag: tag, Data: s}
		}
		d.list.SetItems(items)
	}
	reload := func(withHealth bool) {
		go func() {
			srvs, err := r.client.MCPServers(r.appCtx, ws, sid)
			ctx.Post(func(*scene.Context) {
				if err != nil {
					d.list.EmptyText = "读取失败：" + err.Error()
					return
				}
				servers = srvs
				for _, st := range r.mcpHealth {
					healthMap[st.Name] = st
				}
				renderList()
			})
			if withHealth {
				hctx, cancel := context.WithTimeout(r.appCtx, 8*time.Second)
				defer cancel()
				if sts, herr := r.client.MCPHealth(hctx, ws, sid); herr == nil {
					ctx.Post(func(*scene.Context) {
						r.mcpHealth = sts
						clear(healthMap)
						for _, st := range sts {
							healthMap[st.Name] = st
						}
						renderList()
					})
				}
			}
		}()
	}
	toggle := func(c *scene.Context) {
		it, ok := d.list.Current()
		if !ok {
			return
		}
		s := it.Data.(app.MCPServer)
		enabled := s.Enabled == nil || *s.Enabled
		go func() {
			_, err := r.client.ToggleMCPServer(r.appCtx, s.Name, !enabled)
			c.Post(func(uc *scene.Context) {
				if err != nil {
					uc.ShowToast("切换失败："+err.Error(), scene.ToastError)
					return
				}
				reload(true)
			})
		}()
	}
	d.list.OnConfirm = func(c *scene.Context, _ int, _ widget.ListItem) { toggle(c) }
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 {
			if ev.Text == " " {
				toggle(c)
				return true
			}
			if ev.Text == "r" {
				c.ShowToast("正在检查 MCP 健康状态…", scene.ToastInfo)
				reload(true)
				return true
			}
		}
		return false
	}
	ctx.PushOverlay(d)
	reload(true)
}

func (r *Root) openExtensions(ctx *scene.Context) {
	ws, sid := "", ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, "已加载本地扩展", "↑↓ 浏览 · Esc 关闭", 32)
	d.list.EmptyText = "未加载本地扩展"
	fill := func(exts []app.ExtensionInfo) {
		items := make([]widget.ListItem, len(exts))
		for i, e := range exts {
			tag := fmt.Sprintf("%d tools · %d cmds", len(e.Tools), len(e.Commands))
			if !e.Enabled {
				tag = "disabled"
			}
			items[i] = widget.ListItem{ID: e.Name, Label: CleanText(e.Name), Description: CleanText(e.Description), Tag: tag}
		}
		d.list.SetItems(items)
	}
	fill(r.extensions)
	ctx.PushOverlay(d)
	go func() {
		if exts, err := r.client.Extensions(r.appCtx, ws, sid); err == nil {
			ctx.Post(func(*scene.Context) {
				r.extensions = exts
				r.extCmds = CollectExtensionCommands(exts)
				fill(exts)
			})
		}
	}()
}

func (r *Root) openConfig(ctx *scene.Context) {
	ws, sid := "", ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, "生效配置 (~/.cobo/config.json)", "↑↓ 浏览 · Esc 关闭", 34)
	d.list.EmptyText = "加载中…"
	ctx.PushOverlay(d)
	go func() {
		res, err := r.client.Config(r.appCtx, ws, sid)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				d.list.EmptyText = "加载失败：" + CleanText(err.Error())
				return
			}
			keys := make([]string, 0, len(res.Sources))
			for k := range res.Sources {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			items := []widget.ListItem{
				{ID: "_global", Label: "global path", Description: CleanText(res.Paths.Global), Tag: "file"},
			}
			if res.Paths.Project != "" {
				items = append(items, widget.ListItem{ID: "_project", Label: "project path", Description: CleanText(res.Paths.Project), Tag: "file"})
			}
			for _, k := range keys {
				v, ok, _ := config.Get(res.Effective, k)
				if !ok {
					continue
				}
				raw, _ := json.Marshal(v)
				items = append(items, widget.ListItem{
					ID:          k,
					Label:       k,
					Description: CleanText(string(raw)),
					Tag:         res.Sources[k],
				})
			}
			if len(res.IgnoredUntrusted) > 0 {
				items = append(items, widget.ListItem{
					ID:          "_ignored",
					Label:       "ignored (untrusted project)",
					Description: CleanText(strings.Join(res.IgnoredUntrusted, ", ")),
					Tag:         "blocked",
				})
			}
			d.list.SetItems(items)
		})
	}()
}

func (r *Root) openTrust(ctx *scene.Context, arg string) {
	ws := ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
	}
	if ws == "" {
		ctx.ShowToast("当前没有活跃工作区", scene.ToastWarn)
		return
	}
	arg = strings.ToLower(strings.TrimSpace(arg))
	if arg == "allow" || arg == "yes" || arg == "on" || arg == "deny" || arg == "revoke" || arg == "off" {
		trust := arg == "allow" || arg == "yes" || arg == "on"
		go func() {
			st, err := r.client.SetWorkspaceTrust(r.appCtx, ws, trust)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast("更新信任状态失败："+CleanText(err.Error()), scene.ToastError)
					return
				}
				r.SetWorkspaceTrust(st)
				if st.Trusted {
					c.ShowToast("已信任当前工作区配置（下一次 Run 生效）", scene.ToastOK)
				} else {
					c.ShowToast("已撤销当前工作区信任", scene.ToastInfo)
				}
				if r.state != nil {
					sid := r.state.Snap.Session.ID
					go r.refreshSessionMeta(r.appCtx, c, sid, ws)
				}
			})
		}()
		return
	}
	d := newListDialog(r.alloc, "工作区信任 (/trust)", "Enter 切换 · Esc 关闭", 24)
	d.list.EmptyText = "加载中…"
	ctx.PushOverlay(d)
	go func() {
		st, err := r.client.WorkspaceTrust(r.appCtx, ws)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				d.list.EmptyText = "读取失败：" + CleanText(err.Error())
				return
			}
			statusLabel := "未信任（项目级 MCP / 扩展 / 危险配置已拦截）"
			if !st.HasProject {
				statusLabel = "该仓库无项目级可执行配置"
			} else if st.Trusted {
				statusLabel = "已信任 (hash: " + st.ConfigHash + ")"
			}
			d.list.SetItems([]widget.ListItem{
				{ID: "allow", Label: "信任此仓库的 .cobo/ 配置与扩展", Description: statusLabel, Tag: "allow"},
				{ID: "revoke", Label: "撤销信任（沙箱外项目配置将被跳过）", Description: CleanText(st.Workspace), Tag: "deny"},
			})
			d.list.OnConfirm = func(cc *scene.Context, _ int, it widget.ListItem) {
				cc.PopOverlay(false)
				r.openTrust(cc, it.ID)
			}
		})
	}()
}

func (r *Root) openUndo(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	d := newListDialog(r.alloc, "回滚检查点 (/undo)", "↑↓ 选择 · Enter 回滚该 Run · t 回滚最近一轮 · Esc 取消", 32)
	d.list.EmptyText = "加载中…"
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		cp := it.Data.(app.UndoCheckpoint)
		c.PopOverlay(false)
		r.execUndo(c, "run", cp.RunID)
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "t" {
			c.PopOverlay(false)
			r.execUndo(c, "turn", "")
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	go func() {
		cps, err := r.client.UndoCheckpoints(r.appCtx, sid)
		ctx.Post(func(*scene.Context) {
			if err != nil {
				d.list.EmptyText = "读取失败：" + err.Error()
				return
			}
			d.list.EmptyText = "当前会话无可回滚检查点"
			items := make([]widget.ListItem, len(cps))
			for i := range cps {
				cp := cps[len(cps)-1-i]
				items[i] = widget.ListItem{
					ID:          fmt.Sprintf("%d", cp.ID),
					Label:       fmt.Sprintf("#%d · Turn %d", cp.ID, cp.Turn),
					Description: "run " + cp.RunID,
					Tag:         cp.Created,
					Data:        cp,
				}
			}
			d.list.SetItems(items)
		})
	}()
}

func (r *Root) execSkillCommand(ctx *scene.Context, name, args string) {
	if r.client == nil {
		ctx.ShowToast("离线预览模式无法展开 skill", scene.ToastWarn)
		return
	}
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast("尚未连接到会话，请稍候", scene.ToastWarn)
		return
	}
	if name == "" {
		ctx.ShowToast("用法：/skill:<名称> [参数]", scene.ToastInfo)
		return
	}
	sid := r.state.Snap.Session.ID
	ws := r.state.Snap.Session.Workspace
	go func() {
		exp, err := r.client.ExpandSkill(r.appCtx, ws, sid, name, args)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("展开 skill 失败："+err.Error(), scene.ToastError)
				return
			}
			r.sendPrompt(c, exp.Prompt, "")
		})
	}()
}

func extractSpillName(text string) string {
	idx := strings.Index(text, "@spill/")
	if idx < 0 {
		return ""
	}
	rest := text[idx+len("@spill/"):]
	end := strings.IndexAny(rest, " \"'`)]},;\n\r\t，。；）")
	if end >= 0 {
		rest = rest[:end]
	}
	if rest == "" || !filepath.IsLocal(rest) || strings.ContainsAny(rest, `/\`) {
		return ""
	}
	return rest
}

func (r *Root) toggleTodosInline(ctx *scene.Context) {
	if r.state == nil || len(r.state.Snap.Todos) == 0 {
		ctx.ShowToast("当前会话暂无任务清单", scene.ToastInfo)
		return
	}
	r.shell.Todos().Toggle()
}

func (r *Root) withdrawLatestQueuedInput(ctx *scene.Context) {
	if r.state == nil || len(r.state.Snap.PendingInputs) == 0 {
		ctx.ShowToast("当前没有待消费的排队消息", scene.ToastInfo)
		return
	}
	r.withdrawQueuedInput(ctx, len(r.state.Snap.PendingInputs)-1)
}

func (r *Root) withdrawQueuedInput(ctx *scene.Context, idx int) {
	if r.state == nil || idx < 0 || idx >= len(r.state.Snap.PendingInputs) {
		return
	}
	pi := r.state.Snap.PendingInputs[idx]
	restore := func(c *scene.Context, inp app.RunInput) {
		// Optimistically remove from local projection in case SSE lags behind HTTP response.
		if r.state != nil {
			kept := r.state.Snap.PendingInputs[:0]
			for _, cur := range r.state.Snap.PendingInputs {
				if cur.ID != inp.ID {
					kept = append(kept, cur)
				}
			}
			r.state.Snap.PendingInputs = kept
			r.state.Version++
		}
		if strings.TrimSpace(inp.Text) != "" {
			if r.composer.Buf.Empty() {
				r.composer.Buf.SetText(inp.Text)
			} else {
				r.composer.Buf.Insert("\n"+inp.Text, c.Now)
			}
		}
		if inp.Kind == "steering" {
			r.composer.SteerMode = true
		}
		c.ShowToast("已撤回排队消息并放回输入框", scene.ToastOK)
	}
	if r.client == nil {
		restore(ctx, pi)
		return
	}
	go func() {
		withdrawn, err := r.client.WithdrawInput(r.appCtx, pi.RunID, pi.ID)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("撤回失败（可能已被模型读取）："+CleanText(err.Error()), scene.ToastWarn)
				return
			}
			restore(c, withdrawn)
		})
	}()
}

func (r *Root) toggleReasoning(ctx *scene.Context) {
	next := !r.shell.Transcript().ShowReasoning()
	r.shell.Transcript().SetShowReasoning(next)
	if next {
		ctx.ShowToast("已展开思考过程（Ctrl+R 折叠）", scene.ToastInfo)
	} else {
		ctx.ShowToast("已折叠思考过程", scene.ToastInfo)
	}
}

func (r *Root) toggleAllTools(ctx *scene.Context) {
	tv := r.shell.Transcript()
	groupCount := 0
	for _, b := range tv.Blocks() {
		if b.Kind == agentkit.BlockToolGroup {
			groupCount++
		}
	}
	if groupCount == 0 {
		ctx.ShowToast("当前会话暂无工具调用记录", scene.ToastInfo)
		return
	}
	expand := !tv.HasAnyExpandedTools()
	tv.SetAllToolsExpanded(expand)
	if expand {
		ctx.ShowToast(fmt.Sprintf("已展开全部 %d 组工具调用", groupCount), scene.ToastInfo)
	} else {
		ctx.ShowToast(fmt.Sprintf("已折叠全部 %d 组工具调用", groupCount), scene.ToastInfo)
	}
}

func (r *Root) execCopy(ctx *scene.Context, arg string) {
	if r.state == nil || len(r.state.Snap.Messages) == 0 {
		ctx.ShowToast("当前会话无可复制内容", scene.ToastWarn)
		return
	}
	fields := strings.Fields(strings.TrimSpace(arg))
	msgs := r.state.Snap.Messages
	if len(fields) > 0 && strings.EqualFold(fields[0], "code") {
		want := 1
		if len(fields) > 1 {
			if n, err := strconv.Atoi(fields[1]); err == nil && n > 0 {
				want = n
			}
		}
		var all []string
		for i := len(msgs) - 1; i >= 0; i-- {
			if msgs[i].Role != "assistant" || strings.TrimSpace(msgs[i].Text) == "" {
				continue
			}
			bs := ExtractCodeBlocks(msgs[i].Text)
			for j := len(bs) - 1; j >= 0; j-- {
				all = append(all, bs[j])
			}
		}
		if len(all) == 0 {
			ctx.ShowToast("会话回复中未找到代码块", scene.ToastWarn)
			return
		}
		if want > len(all) {
			ctx.ShowToast(fmt.Sprintf("仅有 %d 个代码块（/copy code 1..%d）", len(all), len(all)), scene.ToastWarn)
			return
		}
		textToCopy := all[want-1]
		method := ctx.Copy(textToCopy)
		if method == "" {
			method = "buffer"
		}
		lines := strings.Count(textToCopy, "\n") + 1
		ctx.ShowToast(fmt.Sprintf("已复制代码块 #%d（%d 行 · %s）", want, lines, method), scene.ToastOK)
		return
	}

	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && strings.TrimSpace(msgs[i].Text) != "" {
			txt := strings.TrimSpace(msgs[i].Text)
			method := ctx.Copy(txt)
			if method == "" {
				method = "buffer"
			}
			ctx.ShowToast(fmt.Sprintf("已复制最新回复（%d 字符 · %s）", len([]rune(txt)), method), scene.ToastOK)
			return
		}
	}
	ctx.ShowToast("未找到可复制的 AI 回复", scene.ToastWarn)
}

func excerptSnippet(raw, query string, maxLen int) string {
	flat := strings.Join(strings.Fields(CleanText(raw)), " ")
	if flat == "" {
		return ""
	}
	if len(flat) <= maxLen || query == "" {
		if len(flat) > maxLen {
			return strings.ToValidUTF8(flat[:maxLen], "") + "…"
		}
		return flat
	}
	idx := strings.Index(strings.ToLower(flat), strings.ToLower(query))
	if idx < 0 {
		return strings.ToValidUTF8(flat[:maxLen], "") + "…"
	}
	start := max(0, idx-maxLen/3)
	end := min(len(flat), start+maxLen)
	prefix, suffix := "", ""
	if start > 0 {
		prefix = "…"
	}
	if end < len(flat) {
		suffix = "…"
	}
	return prefix + strings.ToValidUTF8(flat[start:end], "") + suffix
}

func (r *Root) openFind(ctx *scene.Context, initialQuery string) {
	if r.state == nil || len(r.state.Snap.Messages) == 0 {
		ctx.ShowToast("当前会话暂无可搜索消息", scene.ToastInfo)
		return
	}
	d := newListDialog(r.alloc, "会话内搜索 · /find", "直接输入关键词 · ↑↓ 选择 · Enter 跳转 · Esc 关闭", 64)
	d.list.LabelWidth = 14
	query := strings.TrimSpace(initialQuery)

	type hitTarget struct {
		seq int64
	}
	refresh := func() {
		qLower := strings.ToLower(query)
		var items []widget.ListItem
		turn := 0
		for _, m := range r.state.Snap.Messages {
			if m.Role == "user" {
				turn++
			}
			var roleTag, body string
			targetSeq := m.Seq
			switch m.Role {
			case "user":
				roleTag = fmt.Sprintf("#%02d 你", turn)
				body = m.Text
			case "assistant":
				if strings.TrimSpace(m.Text) != "" {
					roleTag = fmt.Sprintf("#%02d AI", turn)
					body = m.Text
				} else if strings.TrimSpace(m.Reasoning) != "" {
					roleTag = fmt.Sprintf("#%02d 思考", turn)
					body = m.Reasoning
				} else if len(m.Calls) > 0 {
					var names []string
					for _, c := range m.Calls {
						names = append(names, c.Name+" "+string(c.Args))
					}
					roleTag = fmt.Sprintf("#%02d 工具", turn)
					body = strings.Join(names, " · ")
				}
			case "tool":
				roleTag = fmt.Sprintf("#%02d 输出", turn)
				body = m.Text
				// Map tool result back to nearest preceding assistant message row.
				for k := len(r.state.Snap.Messages) - 1; k >= 0; k-- {
					pm := r.state.Snap.Messages[k]
					if pm.Seq < m.Seq && pm.Role == "assistant" && len(pm.Calls) > 0 {
						targetSeq = pm.Seq
						break
					}
				}
			}
			if strings.TrimSpace(body) == "" {
				continue
			}
			if qLower != "" && !strings.Contains(strings.ToLower(body), qLower) {
				continue
			}
			items = append(items, widget.ListItem{
				ID:          fmt.Sprintf("seq:%d", m.Seq),
				Label:       roleTag,
				Description: excerptSnippet(body, query, 90),
				Tag:         fmt.Sprintf("seq %d", m.Seq),
				Data:        hitTarget{seq: targetSeq},
			})
		}
		if query == "" {
			d.subtitle = fmt.Sprintf("输入关键词过滤 · 共 %d 条", len(items))
		} else {
			d.subtitle = fmt.Sprintf("关键词：%s · 匹配 %d 条", query, len(items))
		}
		d.list.EmptyText = "未找到匹配消息"
		d.list.SetItems(items)
	}
	refresh()

	d.onKey = func(_ *scene.Context, ev input.KeyEvent) bool {
		switch ev.Code {
		case input.KeyBackspace:
			if len(query) > 0 {
				rs := []rune(query)
				query = string(rs[:len(rs)-1])
				refresh()
				return true
			}
		case input.KeyText:
			if ev.Mod == 0 && ev.Text != "" {
				query += ev.Text
				refresh()
				return true
			}
			if ev.Mod == input.ModCtrl && strings.EqualFold(ev.Text, "u") {
				query = ""
				refresh()
				return true
			}
		}
		return false
	}
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		tgt := it.Data.(hitTarget)
		if bid, ok := r.blockBySeq[tgt.seq]; ok {
			r.shell.Transcript().ScrollToBlock(bid)
			c.ShowToast(fmt.Sprintf("已跳转到 seq #%d（End 回到底部）", tgt.seq), scene.ToastInfo)
		}
	}
	ctx.PushOverlay(d)
}
