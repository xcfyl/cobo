package cobotui

import (
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type commandHandler func(*Root, *scene.Context, string)

type tuiCommand struct {
	name                       string
	title, titleZH             string
	description, descriptionZH string
	shortcut                   string
	action, key, chord         string
	run                        commandHandler
}

func (c tuiCommand) localizedTitle(loc i18n.Bundle) string {
	return trLoc(loc, c.title, c.titleZH)
}

func (c tuiCommand) localizedDesc(loc i18n.Bundle) string {
	return trLoc(loc, c.description, c.descriptionZH)
}

func withoutArguments(run func(*Root, *scene.Context)) commandHandler {
	return func(root *Root, ctx *scene.Context, _ string) { run(root, ctx) }
}

// tuiCommands is the single source of truth for slash dispatch, `/` autocomplete,
// keyboard bindings, and the Ctrl+P command palette.
// Zero aliases: every slash command has exactly one canonical name and meaning.
// Entries without a `name` stay out of `/` autocomplete (shortcuts / Ctrl+P only).
// Entries without a `title` stay out of the Ctrl+P palette (chord-only actions).
var tuiCommands []tuiCommand

func init() {
	tuiCommands = []tuiCommand{
	// 1. Session & Timeline (9)
	{name: "/new", title: "New session (/new)", titleZH: "新建会话 (/new)", description: "Create a new independent session in this workspace", descriptionZH: "在当前工作区新建独立会话并切换", run: (*Root).execNewSession},
	{name: "/clear", title: "Clear context (/clear)", titleZH: "清空上下文 (/clear)", description: "Clear active context window while staying in this session", descriptionZH: "清空当前会话上下文并清屏（保留会话与 Worktree）", run: withoutArguments((*Root).execClearSession)},
	{name: "/sessions", title: "Sessions (/sessions)", titleZH: "会话列表 (/sessions)", description: "Switch, create, rename, or archive sessions", descriptionZH: "切换、新建、重命名或归档会话", action: "sessions", chord: "s", run: (*Root).openSessionsWithQuery},
	{name: "/rename", title: "Rename session (/rename)", titleZH: "重命名会话 (/rename)", description: "Rename the current session title", descriptionZH: "修改当前会话标题", run: (*Root).commandRename},
	{name: "/compact", title: "Compact context (/compact)", titleZH: "压缩上下文 (/compact)", description: "Summarize history to free context window space", descriptionZH: "摘要压缩上下文历史以释放窗口", run: (*Root).execCompactWithHint},
	{name: "/fork", title: "Fork session (/fork)", titleZH: "分叉会话 (/fork)", description: "Fork conversation from a turn or into a Git worktree", descriptionZH: "按轮次分叉对话或同时创建隔离 Git Worktree", run: (*Root).execFork},
	{name: "/rewind", title: "Rewind session (/rewind)", titleZH: "回滚检查点 (/rewind)", description: "Rewind workspace files, conversation history, or both", descriptionZH: "回滚工作区文件、回退对话历史或同步回滚", run: (*Root).commandRewind},
	{name: "/copy", title: "Copy latest reply (/copy)", titleZH: "复制最新回复 (/copy)", description: "Copy latest assistant reply or code block", descriptionZH: "复制最新回复或指定代码块", action: "copy_last", chord: "y", run: (*Root).execCopy},
	{name: "/export", title: "Export transcript (/export)", titleZH: "导出会话记录 (/export)", description: "Export current conversation to Markdown or clipboard", descriptionZH: "将当前完整会话导出为 Markdown 或复制到剪贴板", run: (*Root).commandExport},

	// 2. Model & Workflow (7)
	{name: "/model", title: "Models & providers (/model)", titleZH: "模型与提供商 (/model)", description: "Switch model, filter profiles, or add a provider", descriptionZH: "切换模型、过滤配置或新增提供商", action: "models", key: "ctrl+o", run: (*Root).commandModel},
	{name: "/effort", title: "Reasoning effort (/effort)", titleZH: "推理深度 (/effort)", description: "Set reasoning effort for this session or globally", descriptionZH: "设置当前会话或全局默认推理深度", run: (*Root).commandEffort},
	{name: "/plan", title: "Plan mode (/plan)", titleZH: "只读规划模式 (/plan)", description: "Toggle read-only Plan mode or submit a planning task", descriptionZH: "进入/退出只读规划模式，或带任务直接规划", run: (*Root).commandPlan},
	{name: "/goal", title: "Session goal (/goal)", titleZH: "持久化目标 (/goal)", description: "Set, inspect, or clear the persistent session goal", descriptionZH: "设置、查看或清除持久化会话目标", run: (*Root).commandGoal},
	{name: "/review", title: "Code review (/review)", titleZH: "代码审查 (/review)", description: "Run read-only code review on local diff or branch", descriptionZH: "对工作区变更或指定分支执行只读代码审查", run: (*Root).commandReview},
	{name: "/init", title: "Initialize AGENTS.md (/init)", titleZH: "初始化 AGENTS.md (/init)", description: "Analyze this repository and generate AGENTS.md", descriptionZH: "分析当前仓库结构与约定并生成 AGENTS.md", run: (*Root).commandInit},
	{name: "/btw", title: "Side question (/btw)", titleZH: "旁路快问 (/btw)", description: "Ask an ephemeral zero-tool side question off history", descriptionZH: "基于当前上下文发起无工具旁路问答（不污染主历史）", run: (*Root).commandBtw},

	// 3. Permission, Sandbox & Workspace (4)
	{name: "/permission", title: "Permission mode (/permission)", titleZH: "权限模式 (/permission)", description: "Choose read-only, workspace-write, or full-access", descriptionZH: "选择只读、工作区写入或完全访问沙箱模式", shortcut: "Shift+Tab", run: (*Root).commandPermission},
	{name: "/add-dir", title: "Sandbox extra dirs (/add-dir)", titleZH: "挂载沙箱目录 (/add-dir)", description: "Manage extra readable or writable sandbox directories", descriptionZH: "查看或挂载沙箱额外可读/可写目录", run: (*Root).commandAddDir},
	{name: "/diff", title: "Workspace Git diff (/diff)", titleZH: "工作区 Git Diff (/diff)", description: "Inspect working tree changes in split or unified view", descriptionZH: "查看工作区改动的双栏或统一视图", action: "diff", key: "ctrl+d", chord: "d", run: (*Root).openDiff},
	{name: "/worktree", title: "Git worktree (/worktree)", titleZH: "Git Worktree 管理 (/worktree)", description: "Inspect, create, switch, merge, or clean up Git worktrees", descriptionZH: "查看、新建、切换、合并或清理 Git Worktree", run: (*Root).commandWorktree},

	// 4. Memory, Ecosystem & Automation (6)
	{name: "/memory", title: "Memory & instructions (/memory)", titleZH: "记忆与指令文件 (/memory)", description: "Inspect and edit MEMORY.md and project instruction files", descriptionZH: "查看与编辑 MEMORY.md 及项目指令文件", run: withoutArguments((*Root).openMemory)},
	{name: "/skills", title: "Skills (/skills)", titleZH: "Skills 列表 (/skills)", description: "Browse and run discovered cross-ecosystem Skills", descriptionZH: "浏览并触发已发现的跨生态 Skills", run: (*Root).openSkills},
	{name: "/mcp", title: "MCP servers (/mcp)", titleZH: "MCP 服务管理 (/mcp)", description: "Check MCP server health, toggle, or OAuth sign-in", descriptionZH: "检查服务健康状态、启停或 OAuth 登录", run: withoutArguments((*Root).openMCP)},
	{name: "/agents", title: "Agents & roles (/agents)", titleZH: "子 Agent 与角色 (/agents)", description: "Inspect delegated agents, stream logs, and view roles", descriptionZH: "查看子 Agent 状态、实时日志、发消息及自定义角色", action: "agents", chord: "a", run: func(r *Root, ctx *scene.Context, _ string) { r.openSubagents(ctx, "") }},
	{name: "/extensions", title: "Extensions & hooks (/extensions)", titleZH: "本地扩展与 Hooks (/extensions)", description: "Inspect loaded extension tools, commands, and hooks", descriptionZH: "查看已加载扩展工具、命令与生命周期 Hooks", run: withoutArguments((*Root).openExtensions)},
	{name: "/triggers", title: "Scheduled triggers (/triggers)", titleZH: "定时触发器 (/triggers)", description: "Create, toggle, delete, and preflight Cron triggers", descriptionZH: "新建、启停、删除与手动预检 Cron 触发器", run: (*Root).openTriggers},

	// 5. Observability, Diagnostics & System (11)
	{name: "/status", title: "Session overview (/status)", titleZH: "会话总览 (/status)", description: "Inspect model, mode, goal, context, diff, MCP, and daemon", descriptionZH: "总览模型、权限、目标、上下文、改动、MCP 与守护进程", action: "sidebar", key: "ctrl+b", chord: "b", run: withoutArguments((*Root).toggleInspector)},
	{name: "/context", title: "Context breakdown (/context)", titleZH: "上下文构成 (/context)", description: "Inspect token breakdown across prompt, memory, tools, history", descriptionZH: "拆解系统提示、记忆、工具与历史的 Token 占比", run: withoutArguments((*Root).openContext)},
	{name: "/cost", title: "Cost & budget (/cost)", titleZH: "费用与预算 (/cost)", description: "View session tokens, cache savings, and daily USD budget", descriptionZH: "查看会话 Token、缓存节省与今日美元预算进度", run: withoutArguments((*Root).openCost)},
	{name: "/doctor", title: "Diagnostics (/doctor)", titleZH: "环境体检 (/doctor)", description: "Diagnose sandbox, daemon, provider, MCP, rg, LSP, and trust", descriptionZH: "一键检测沙箱、守护进程、模型、MCP、rg/LSP 与信任状态", run: withoutArguments((*Root).openDoctor)},
	{name: "/daemon", title: "Daemon control (/daemon)", titleZH: "守护进程管理 (/daemon)", description: "Inspect cobod version, health, logs, or restart gracefully", descriptionZH: "查看 cobod 版本、状态、日志或一键重启", run: withoutArguments((*Root).openDaemon)},
	{name: "/reload", title: "Reload runtime (/reload)", titleZH: "热重载运行时 (/reload)", description: "Reload config, skills, extensions, roles, and idle MCP", descriptionZH: "重读配置、Skills、扩展、自定义角色与空闲 MCP", run: withoutArguments((*Root).execReload)},
	{name: "/config", title: "Configuration (/config)", titleZH: "配置中心 (/config)", description: "View and edit layered settings interactively", descriptionZH: "交互式查看与修改分层配置项（支持 /config 关键词）", run: (*Root).openConfigWithFilter},
	{name: "/theme", title: "Theme (/theme)", titleZH: "切换主题 (/theme)", description: "Live-preview themes and glass backdrop", descriptionZH: "预览 6 套光学主题与透明玻璃背景", action: "themes", key: "ctrl+t", chord: "t", run: withoutArguments((*Root).openThemes)},
	{name: "/editor", title: "External editor (/editor)", titleZH: "外部编辑器 (/editor)", description: "Edit the current prompt draft in $EDITOR", descriptionZH: "用外部编辑器 $EDITOR 编辑当前草稿", action: "editor", chord: "e", run: withoutArguments((*Root).editInExternalEditor)},
	{name: "/help", title: "Keyboard shortcuts & help (/help)", titleZH: "快捷键与帮助 (/help)", description: "View keybindings, command guide, and mouse-capture toggle", descriptionZH: "查看快捷键、命令速查与鼠标捕获开关", shortcut: "?", run: withoutArguments((*Root).openHelp)},
	{name: "/exit", title: "Exit Cobo (/exit)", titleZH: "退出 Cobo (/exit)", description: "Exit the TUI while keeping daemon sessions alive", descriptionZH: "退出终端界面，后台守护进程与会话继续运行", action: "quit", chord: "q", run: quitTUI},

	// Palette-only & shortcut-only UI actions (not exposed in `/` autocomplete)
	{title: "Search session", titleZH: "会话内搜索", description: "Search messages and tool outputs in this session", descriptionZH: "检索当前会话的消息与工具输出并跳转", action: "find", key: "ctrl+f", chord: "f", run: (*Root).openFind},
	{title: "Tool output logs", titleZH: "工具输出日志", description: "Inspect full spilled tool output logs", descriptionZH: "查看完整工具输出与溢写日志", action: "logs", key: "ctrl+l", chord: "l", run: withoutArguments((*Root).openLogs)},
	{title: "Language", titleZH: "界面语言", description: "Switch interface language (English / 简体中文)", descriptionZH: "切换界面语言（English / 简体中文）", run: (*Root).commandLanguage},
	{title: "Workspace trust", titleZH: "工作区信任设置", description: "Review or trust project config, MCP, and extensions", descriptionZH: "查看或信任当前仓库的项目级配置、MCP 与扩展", run: (*Root).openTrust},
	{title: "Toggle thinking & details", titleZH: "展开/折叠思考与步骤", description: "Expand or fold all thinking chains and exploration steps", descriptionZH: "一键展开/折叠全部思考过程与勘察明细", action: "toggle_reasoning", key: "ctrl+r", chord: "r", run: withoutArguments((*Root).toggleReasoning)},
	{title: "Toggle all tool groups", titleZH: "展开/折叠全部工具组", description: "Expand or collapse all tool calls in this session", descriptionZH: "切换会话内工具调用的展开状态", action: "toggle_tools", chord: "o", run: withoutArguments((*Root).toggleAllTools)},
	{title: "Toggle task list", titleZH: "展开/折叠任务清单", description: "Toggle the task checklist above the composer", descriptionZH: "切换输入框上方的 Todo 清单", action: "toggle_todos", chord: "u", run: withoutArguments((*Root).toggleTodosInline)},
	{title: "Withdraw queued message", titleZH: "撤回排队消息", description: "Pull the latest queued prompt back into the editor", descriptionZH: "撤回最近一条未消费消息并放回草稿", action: "withdraw_input", chord: "w", run: withoutArguments((*Root).withdrawLatestQueuedInput)},

	// Chord-only actions (not shown in `/` or Ctrl+P palette)
	{action: "cycle_mode", chord: "m", run: withoutArguments((*Root).cycleMode)},
	{action: "cancel", chord: "k", run: withoutArguments((*Root).cancelActiveRun)},
	{action: "clear_attach", chord: "c", run: withoutArguments((*Root).clearAttachments)},
	}
}

func findSlashCommand(name string) *tuiCommand {
	if name == "" {
		return nil
	}
	for i := range tuiCommands {
		command := &tuiCommands[i]
		if command.name != "" && name == command.name {
			return command
		}
	}
	return nil
}

func (r *Root) openPalette(ctx *scene.Context) {
	var actions []widget.PaletteAction
	for _, command := range tuiCommands {
		if command.title == "" {
			continue
		}
		cmd := command
		id := cmd.name
		if id == "" {
			id = cmd.action
		}
		if id == "" {
			id = cmd.title
		}
		shortcut := cmd.shortcutHint()
		if shortcut == "" {
			shortcut = cmd.name
		}
		actions = append(actions, widget.PaletteAction{
			ID: id, Name: cmd.localizedTitle(r.locale), Description: cmd.localizedDesc(r.locale), Shortcut: shortcut,
			Run: func(c *scene.Context) {
				r.lastCtx = c
				cmd.run(r, c, "")
			},
		})
	}
	palette := widget.NewCommandPalette(r.alloc, actions)
	palette.Locale = r.locale
	ctx.PushOverlay(palette)
}

func normalizeModeArg(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "read-only", "read", "ro", "plan":
		return "read-only"
	case "workspace-write", "write", "sandbox", "workspace":
		return "workspace-write"
	case "full-access", "full", "unrestricted":
		return "full-access"
	default:
		return ""
	}
}

func (r *Root) commandPermission(ctx *scene.Context, mode string) {
	if canonical := normalizeModeArg(mode); canonical != "" {
		r.applyMode(ctx, canonical)
		return
	}
	r.openModes(ctx)
}

func (r *Root) commandInit(ctx *scene.Context, _ string) {
	r.sendPrompt(ctx, "Inspect this repository's structure, build/test commands, key architecture invariants, and conventions, then create or update a concise AGENTS.md at the workspace root.", "")
}

func (r *Root) toggleInspector(ctx *scene.Context) {
	r.sideOpen = !r.sideOpen
	r.persistTUILocal()
	if r.sideOpen {
		r.openInspector(ctx)
	}
}

func (r *Root) editInExternalEditor(ctx *scene.Context) {
	r.wantEditor = true
	r.editorDraft = r.composer.Buf.Expand()
	ctx.Quit()
}

func (r *Root) clearAttachments(ctx *scene.Context) {
	if len(r.attachments) > 0 {
		r.attachments = nil
		r.syncComposerAttachments()
		ctx.ShowToast(r.tr("Cleared staged image attachments", "已清空待发送图片附件"), scene.ToastInfo)
	}
}

func quitTUI(_ *Root, ctx *scene.Context, _ string) { ctx.Quit() }

func (command tuiCommand) shortcutHint() string {
	if command.shortcut != "" {
		return command.shortcut
	}
	if key, ok := strings.CutPrefix(command.key, "ctrl+"); ok {
		return "Ctrl+" + strings.ToUpper(key)
	}
	if command.chord != "" {
		return "Ctrl+X " + command.chord
	}
	return ""
}

// BuildKeymap builds the global keys for UI actions and the command palette.
func BuildKeymap() *input.Keymap {
	keys := input.NewKeymap("ctrl+x", 1200*time.Millisecond)
	keys.Bind("ctrl+p", "palette")
	keys.BindChord("p", "palette")
	for _, command := range tuiCommands {
		if command.key != "" {
			keys.Bind(command.key, command.action)
		}
		if command.chord != "" {
			keys.BindChord(command.chord, command.action)
		}
	}
	return keys
}
