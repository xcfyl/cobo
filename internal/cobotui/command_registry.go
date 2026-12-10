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
	name, title, description, shortcut string
	action, key, chord                 string
	aliases                            []string
	run                                commandHandler
}

func withoutArguments(run func(*Root, *scene.Context)) commandHandler {
	return func(root *Root, ctx *scene.Context, _ string) { run(root, ctx) }
}

// tuiCommands supplies slash dispatch, completion, keyboard actions and palette
// entries. The order controls the palette; commands without a title stay out of it.
var tuiCommands = []tuiCommand{
	{name: "/new", title: "新建会话 (/new)", description: "在当前工作区开启空白对话", run: (*Root).execNewSession},
	{name: "/sessions", title: "会话列表 (/sessions)", description: "切换、新建或归档会话", action: "sessions", chord: "s", run: withoutArguments((*Root).openSessions)},
	{name: "/model", title: "切换模型 (/model)", description: "选择模型或新增配置", action: "models", key: "ctrl+o", run: withoutArguments((*Root).openModels)},
	{name: "/mode", title: "切换执行模式 (/mode)", description: "选择只读、工作区写入或完全访问", shortcut: "Ctrl+X m", run: (*Root).commandMode},
	{name: "/find", title: "会话内搜索 (/find)", description: "检索消息与工具输出并跳转", action: "find", key: "ctrl+f", chord: "f", run: (*Root).openFind},
	{name: "/copy", title: "复制最新回复 (/copy)", description: "复制最新回复或指定代码块", action: "copy_last", chord: "y", run: (*Root).execCopy},
	{title: "X 光透视（思考与步骤）", description: "一键展开/折叠全部思考过程与勘察章节", action: "toggle_reasoning", key: "ctrl+r", chord: "r", run: withoutArguments((*Root).toggleReasoning)},
	{title: "展开/折叠全部工具组", description: "切换会话内工具调用的展开状态", action: "toggle_tools", chord: "o", run: withoutArguments((*Root).toggleAllTools)},
	{title: "展开/折叠任务清单", description: "切换输入框上方的 Todo 清单", action: "toggle_todos", chord: "u", run: withoutArguments((*Root).toggleTodosInline)},
	{title: "撤回排队消息", description: "撤回最近一条未消费消息并放回草稿", action: "withdraw_input", chord: "w", run: withoutArguments((*Root).withdrawLatestQueuedInput)},
	{name: "/trust", title: "工作区信任设置 (/trust)", description: "查看或信任工作区的配置、MCP 与扩展", run: (*Root).openTrust},
	{name: "/reload", title: "热重载运行时 (/reload)", description: "重读配置、Skills、扩展、自定义角色与空闲 MCP", run: withoutArguments((*Root).execReload)},
	{name: "/triggers", title: "定时触发器 (/triggers)", description: "管理和手动预检 Cron 触发器", run: (*Root).openTriggers},
	{name: "/fork", title: "分叉会话 (/fork)", description: "分叉对话或同时创建 Git Worktree", run: (*Root).execFork},
	{name: "/diff", title: "工作区 Git Diff (/diff)", description: "查看工作区改动的双栏或统一视图", action: "diff", key: "ctrl+d", chord: "d", run: func(r *Root, ctx *scene.Context, _ string) { r.openDiff(ctx, "") }},
	{name: "/agents", title: "子 Agent (/agents)", description: "查看状态、打开实时记录与发送消息", action: "agents", chord: "a", run: func(r *Root, ctx *scene.Context, _ string) { r.openSubagents(ctx, "") }},
	{name: "/logs", title: "工具输出日志 (/logs)", description: "查看完整工具输出", action: "logs", key: "ctrl+l", chord: "l", run: withoutArguments((*Root).openLogs)},
	{name: "/undo", title: "文件回滚 (/undo)", description: "按运行检查点恢复工作区", run: (*Root).commandUndo},
	{name: "/compact", title: "压缩上下文 (/compact)", description: "生成摘要以释放上下文窗口", run: (*Root).execCompactWithHint},
	{name: "/policy", title: "工具与审批策略 (/policy)", description: "管理禁用工具、审批规则与沙箱网络", run: withoutArguments((*Root).openPolicy)},
	{name: "/mcp", title: "MCP 服务管理 (/mcp)", description: "检查服务健康状态、启停或 OAuth 登录", run: withoutArguments((*Root).openMCP)},
	{name: "/extensions", title: "本地扩展 (/extensions)", description: "查看已加载工具、命令与 Hook", run: withoutArguments((*Root).openExtensions)},
	{name: "/theme", title: "切换主题 (/theme)", description: "预览主题与透明模式", action: "themes", key: "ctrl+t", chord: "t", run: withoutArguments((*Root).openThemes)},
	{name: "/info", title: "会话概览 (/info)", description: "查看上下文、改动、检查点和 MCP 状态", action: "sidebar", key: "ctrl+b", chord: "b", aliases: []string{"/sidebar"}, run: withoutArguments((*Root).toggleInspector)},
	{name: "/edit", title: "外部编辑器 ($EDITOR)", description: "用外部编辑器编辑当前草稿", action: "editor", chord: "e", run: withoutArguments((*Root).editInExternalEditor)},
	{name: "/help", title: "快捷键与鼠标说明", description: "查看按键与鼠标捕获开关", shortcut: "?", run: withoutArguments((*Root).openHelp)},
	{name: "/quit", title: "退出 Cobo", description: "退出终端界面，后台会话继续运行", action: "quit", chord: "q", aliases: []string{"/q"}, run: quitTUI},
	{name: "/exit", description: "退出终端界面，后台会话继续运行", shortcut: "Ctrl+C", run: quitTUI},
	{name: "/setup", description: "配置模型提供商", run: (*Root).openSetupWithArg},
	{name: "/attach", description: "附带本地图片或截图", run: (*Root).attachImage},
	{name: "/steer", description: "运行中转向，跳过本轮剩余工具调用", shortcut: "Tab", run: (*Root).commandSteer},
	{name: "/worktree", description: "合并或清理当前 Git Worktree", run: (*Root).execWorktree},
	{name: "/think", description: "设置默认推理深度", run: (*Root).execThink},
	{name: "/init", description: "分析当前仓库并生成 AGENTS.md", run: (*Root).commandInit},
	{name: "/config", description: "查看分层生效配置与文件路径", run: withoutArguments((*Root).openConfig)},
	{action: "cycle_mode", chord: "m", run: withoutArguments((*Root).cycleMode)},
	{action: "cancel", chord: "k", run: withoutArguments((*Root).cancelActiveRun)},
	{action: "clear_attach", chord: "c", run: withoutArguments((*Root).clearAttachments)},
}

func findSlashCommand(name string) *tuiCommand {
	if name == "" {
		return nil
	}
	for i := range tuiCommands {
		command := &tuiCommands[i]
		if name == command.name {
			return command
		}
		for _, alias := range command.aliases {
			if name == alias {
				return command
			}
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
		id := command.name
		if id == "" {
			id = command.action
		}
		shortcut := command.shortcutHint()
		if shortcut == "" {
			shortcut = command.name
		}
		actions = append(actions, widget.PaletteAction{
			ID: id, Name: command.title, Description: command.description, Shortcut: shortcut,
			Run: func(c *scene.Context) {
				r.lastCtx = c
				command.run(r, c, "")
			},
		})
	}
	palette := widget.NewCommandPalette(r.alloc, actions)
	palette.Locale = i18n.ZhCN
	ctx.PushOverlay(palette)
}

func (r *Root) commandMode(ctx *scene.Context, mode string) {
	switch mode {
	case "read-only", "workspace-write", "full-access":
		r.applyMode(ctx, mode)
	default:
		r.openModes(ctx)
	}
}

func (r *Root) commandUndo(ctx *scene.Context, runID string) {
	if runID == "" {
		r.openUndo(ctx)
		return
	}
	r.execUndo(ctx, "run", runID)
}

func (r *Root) commandSteer(ctx *scene.Context, input string) {
	if input != "" {
		r.sendPrompt(ctx, input, "steering")
	} else if r.state != nil && r.state.ActiveRun() != nil {
		r.composer.SteerMode = !r.composer.SteerMode
	} else {
		ctx.ShowToast("用法：/steer 转向指令（运行中可用）", scene.ToastInfo)
	}
}

func (r *Root) commandInit(ctx *scene.Context, _ string) {
	r.sendPrompt(ctx, "Inspect this repository's structure, build/test commands, key architecture invariants, and conventions, then create or update a concise AGENTS.md at the workspace root.", "")
}

func (r *Root) toggleInspector(ctx *scene.Context) {
	r.sideOpen = !r.sideOpen
	r.savePrefs(ctx.Theme)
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
		ctx.ShowToast("已清空待发送图片附件", scene.ToastInfo)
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
