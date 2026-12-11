package cobotui

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/theme"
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

	if strings.HasPrefix(trimmed, "/") {
		name, args, _ := strings.Cut(trimmed, " ")
		args = strings.TrimSpace(args)
		if command := findSlashCommand(name); command != nil {
			r.lastCtx = ctx
			command.run(r, ctx, args)
			return
		}
		if skill, ok := strings.CutPrefix(name, "/skill:"); ok {
			r.execSkillCommand(ctx, strings.TrimSpace(skill), args)
			return
		}
		if rest, ok := strings.CutPrefix(name, "/mcp:"); ok {
			r.execMCPPromptCommand(ctx, strings.TrimSpace(rest), args)
			return
		}
		if expanded, ok := ExpandExtensionCommand(trimmed, r.extCmds); ok {
			r.sendPrompt(ctx, expanded, "")
			return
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
		ctx.ShowToast(r.tr("Offline preview mode · run `cobo` to connect to daemon", "离线预览模式 · 运行 cobo 连接真实后台"), scene.ToastInfo)
		return
	}
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("Connecting to session…", "尚未连接到会话，请稍候"), scene.ToastWarn)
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
				c.ShowToast(r.tr("Send failed (draft kept): ", "发送失败（已保留草稿）：")+err.Error(), scene.ToastError)
				return
			}
			if ar != nil {
				if kind == "steering" {
					c.ShowToast(r.tr("Sent steering instruction", "已发送立即转向指令"), scene.ToastWarn)
				} else {
					c.ShowToast(r.tr("Added to follow-up queue", "已加入追问队列"), scene.ToastInfo)
				}
			}
			r.shell.Transcript().ScrollToBottom()
		})
	}()
}

func (r *Root) attachImage(ctx *scene.Context, arg string) {
	if len(r.attachments) >= maxAttachmentsPerDraft {
		ctx.ShowToast(r.tr(fmt.Sprintf("At most %d images per message", maxAttachmentsPerDraft), fmt.Sprintf("每条消息最多附带 %d 张图片", maxAttachmentsPerDraft)), scene.ToastWarn)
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
	ctx.ShowToast(r.tr("Attached image: ", "已附加图片：")+label, scene.ToastOK)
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
				c.ShowToast(r.tr("Cancel failed: ", "取消失败：")+err.Error(), scene.ToastError)
			} else {
				c.ShowToast(r.tr("Cancellation requested", "已请求取消当前执行"), scene.ToastWarn)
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
				c.ShowToast(r.tr("Failed to switch mode: ", "切换模式失败：")+err.Error(), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.Session.Mode = mode
			}
			c.ShowToast(r.tr("Mode: ", "执行模式：")+ModeLabelLoc(r.locale, mode), scene.ToastOK)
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
	ctx.ShowToast(r.tr("Compacting context…", "正在压缩上下文…"), scene.ToastInfo)
	go func() {
		_, err := r.client.CompactWithInstructions(r.appCtx, sid, hint)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Compaction failed: ", "压缩失败：")+err.Error(), scene.ToastError)
			} else {
				c.ShowToast(r.tr("Context compacted", "上下文压缩完成"), scene.ToastOK)
			}
		})
	}()
}

func (r *Root) execThink(ctx *scene.Context, arg string) {
	level := strings.ToLower(strings.TrimSpace(arg))
	if level == "" {
		d := newListDialog(r.alloc, r.locale, r.tr("Reasoning Effort (/think)", "推理深度 (/think)"), r.tr("Enter save to ~/.cobo/config.json · Esc close", "Enter 保存到 ~/.cobo/config.json · Esc 关闭"), 24)
		d.list.SetItems([]widget.ListItem{
			{ID: "off", Label: "off", Description: r.tr("Disable extended thinking (fastest / lowest cost)", "关闭扩展思考（最快/最省）")},
			{ID: "low", Label: "low", Description: r.tr("Light reasoning (~2K budget)", "轻度思考 (~2K budget)")},
			{ID: "medium", Label: "medium", Description: r.tr("Balanced reasoning (~8K budget)", "均衡思考 (~8K budget)")},
			{ID: "high", Label: "high", Description: r.tr("Deep reasoning (~16K budget)", "深度思考 (~16K budget)")},
			{ID: "max", Label: "max", Description: r.tr("Maximum reasoning (~32K budget)", "最大思考 (~32K budget)")},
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
				c.ShowToast(r.tr("Update failed: ", "设置失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			c.ShowToast(r.tr("Default reasoningEffort set to "+level, "已将默认 reasoningEffort 设为 "+level), scene.ToastOK)
		})
	}()
}

func (r *Root) openThemes(ctx *scene.Context) {
	tp := widget.NewThemePicker(r.alloc, ctx.Theme, theme.Builtins, func(c *scene.Context, chosen theme.Theme) {
		r.savePrefs(chosen)
		mode := r.tr("Solid", "实色背景")
		if chosen.Transparent {
			mode = r.tr("Glass", "透明背景")
		}
		c.ShowToast(r.tr("Saved theme ", "已保存主题 ")+chosen.Name+" · "+mode, scene.ToastOK)
	})
	tp.Locale = r.locale
	ctx.PushOverlay(tp)
}

func (r *Root) openHelp(ctx *scene.Context) {
	left := []widget.Hint{
		{Key: "Ctrl+P", Desc: r.tr("Command palette", "命令面板")},
		{Key: "Ctrl+F", Desc: r.tr("Search session (/find)", "会话内搜索 (/find)")},
		{Key: "Ctrl+O", Desc: r.tr("Switch model", "快速切换模型")},
		{Key: "Ctrl+R", Desc: r.tr("Toggle thinking & steps", "展开/折叠思考与步骤")},
		{Key: "Ctrl+L", Desc: r.tr("Tool output logs", "工具输出日志")},
		{Key: "Ctrl+D", Desc: r.tr("Git diff inspector", "Git Diff 检视器")},
		{Key: "Ctrl+T", Desc: r.tr("Themes (g glass)", "主题切换（g 切换背景）")},
		{Key: "Ctrl+B", Desc: r.tr("Session inspector", "会话概览 Inspector")},
	}
	right := []widget.Hint{
		{Key: "↑ / ↓", Desc: r.tr("Prompt history", "翻阅输入历史")},
		{Key: "Ctrl+J / \\+↵", Desc: r.tr("Insert newline", "插入换行（兼容所有终端）")},
		{Key: "Home / End", Desc: r.tr("Jump top / bottom", "跳到顶部 / 最新输出")},
		{Key: "Tab / Shift+Tab", Desc: r.tr("Steer » / cycle mode", "转向 » / 切换执行模式")},
		{Key: "Ctrl+X y / o", Desc: r.tr("Copy reply / toggle tools", "复制回复 / 折叠全部工具")},
		{Key: "Ctrl+X u / w", Desc: r.tr("Toggle tasks / withdraw", "展开 Todo / 撤回排队消息")},
		{Key: "Ctrl+X s / a / e", Desc: r.tr("Sessions / agents / $EDITOR", "会话 / 子 Agent / $EDITOR")},
		{Key: "Esc×2 / Ctrl+C×2", Desc: r.tr("Cancel run / clear or quit", "取消任务 / 清空草稿或退出")},
		{Key: "/lang · !cmd", Desc: r.tr("Switch language / local shell", "切换语言 / 本地 Shell")},
	}
	hm := widget.NewHelpModal(r.alloc, r.tr("cobo · Keyboard & Mouse", "cobo · 快捷键与鼠标"), left, right)
	hm.Locale = r.locale
	ctx.PushOverlay(hm)
}

func (r *Root) openPolicy(ctx *scene.Context) {
	go func() {
		pol, err := r.client.ToolPolicy(r.appCtx)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to load policy: ", "读取策略失败：")+err.Error(), scene.ToastError)
				return
			}
			netVal := "false"
			if pol.AllowNetwork {
				netVal = "true"
			}
			fm := widget.NewForm(r.tr("Tool & Approval Policy", "工具与审批策略"), []*widget.FormField{
				{Name: "disabled", Label: r.tr("Disabled tools", "禁用工具"), Kind: widget.FieldText, Value: strings.Join(pol.Disabled, ", ")},
				{Name: "require", Label: r.tr("Require approval", "强制审批"), Kind: widget.FieldText, Value: strings.Join(pol.RequireApproval, ", ")},
				{Name: "allow", Label: r.tr("Always allow rules", "永久放行规则"), Kind: widget.FieldText, Value: strings.Join(pol.Allow, ", ")},
				{Name: "network", Label: r.tr("Allow sandbox network", "允许沙箱网络"), Kind: widget.FieldBool, Value: netVal},
			})
			fm.Locale = r.locale
			fm.Subtitle = r.tr("Separate multiple entries with commas", "多个条目以英文逗号分隔")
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
						cc.ShowToast(r.tr("Tool policy saved", "已保存工具策略"), scene.ToastOK)
					})
				}()
			}
			c.PushOverlay(&formDialog{form: fm, footer: r.tr("Ctrl+S save · Space toggle · Esc cancel", "Ctrl+S 保存 · Space 切换开关 · Esc 取消"), hitID: r.alloc.One()})
		})
	}()
}

func (r *Root) openConfig(ctx *scene.Context) {
	ws, sid := "", ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Effective Configuration", "生效配置"), r.tr("↑↓ browse · Esc close", "↑↓ 浏览 · Esc 关闭"), 34)
	d.list.LabelWidth = 28
	d.list.EmptyText = r.locale.T(i18n.KeyLoading)
	ctx.PushOverlay(d)
	go func() {
		res, err := r.client.Config(r.appCtx, ws, sid)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + CleanText(err.Error())
				return
			}
			if res.Paths.Global != "" {
				d.title = r.tr("Config · ", "生效配置 · ") + shortHomePath(res.Paths.Global)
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
		ctx.ShowToast(r.tr("No active workspace", "当前没有活跃工作区"), scene.ToastWarn)
		return
	}
	arg = strings.ToLower(strings.TrimSpace(arg))
	if arg == "allow" || arg == "yes" || arg == "on" || arg == "deny" || arg == "revoke" || arg == "off" {
		trust := arg == "allow" || arg == "yes" || arg == "on"
		go func() {
			st, err := r.client.SetWorkspaceTrust(r.appCtx, ws, trust)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast(r.tr("Failed to update trust: ", "更新信任状态失败：")+CleanText(err.Error()), scene.ToastError)
					return
				}
				r.SetWorkspaceTrust(st)
				if st.Trusted {
					c.ShowToast(r.tr("Workspace trusted (applies on next run)", "已信任当前工作区配置（下一次 Run 生效）"), scene.ToastOK)
				} else {
					c.ShowToast(r.tr("Workspace trust revoked", "已撤销当前工作区信任"), scene.ToastInfo)
				}
				if r.state != nil {
					sid := r.state.Snap.Session.ID
					go r.refreshSessionMeta(r.appCtx, c, sid, ws)
				}
			})
		}()
		return
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Workspace Trust (/trust)", "工作区信任 (/trust)"), r.tr("Enter toggle · Esc close", "Enter 切换 · Esc 关闭"), 24)
	d.list.LabelWidth = 28
	d.list.EmptyText = r.locale.T(i18n.KeyLoading)
	ctx.PushOverlay(d)
	go func() {
		st, err := r.client.WorkspaceTrust(r.appCtx, ws)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Load failed: ", "读取失败：") + CleanText(err.Error())
				return
			}
			statusLabel := r.tr("Untrusted (project MCP / extensions blocked)", "未信任（项目级 MCP / 扩展已拦截）")
			if !st.HasProject {
				statusLabel = r.tr("No executable project config in this repo", "该仓库无项目级可执行配置")
			} else if st.Trusted {
				statusLabel = r.tr("Trusted", "已信任")
			}
			d.list.SetItems([]widget.ListItem{
				{ID: "allow", Label: r.tr("Trust .cobo/ config in this repo", "信任此仓库的 .cobo/ 配置"), Description: statusLabel, Tag: r.tr("Trust", "信任")},
				{ID: "revoke", Label: r.tr("Revoke workspace trust", "撤销工作区信任"), Description: shortHomePath(CleanText(st.Workspace)), Tag: r.tr("Revoke", "撤销")},
			})
			d.list.OnConfirm = func(cc *scene.Context, _ int, it widget.ListItem) {
				cc.PopOverlay(false)
				r.openTrust(cc, it.ID)
			}
		})
	}()
}

func (r *Root) execSkillCommand(ctx *scene.Context, name, args string) {
	if r.client == nil {
		ctx.ShowToast(r.tr("Skills cannot be expanded in offline demo", "离线预览模式无法展开 skill"), scene.ToastWarn)
		return
	}
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("Connecting to session…", "尚未连接到会话，请稍候"), scene.ToastWarn)
		return
	}
	if name == "" {
		ctx.ShowToast(r.tr("Usage: /skill:<name> [args]", "用法：/skill:<名称> [参数]"), scene.ToastInfo)
		return
	}
	sid := r.state.Snap.Session.ID
	ws := r.state.Snap.Session.Workspace
	go func() {
		_, err := r.client.ExpandSkill(r.appCtx, ws, sid, name, args)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to expand skill: ", "展开 skill 失败：")+err.Error(), scene.ToastError)
				return
			}
			directive := "/skill:" + name
			if trimmed := strings.TrimSpace(args); trimmed != "" {
				directive += " " + trimmed
			}
			r.sendPrompt(c, directive, "")
		})
	}()
}

func (r *Root) execMCPPromptCommand(ctx *scene.Context, target, rawArgs string) {
	if r.state == nil {
		ctx.ShowToast(r.tr("Select or create a session first", "请先选择或创建会话"), scene.ToastInfo)
		return
	}
	serverName, promptName, ok := strings.Cut(target, ":")
	serverName = strings.TrimSpace(serverName)
	promptName = strings.TrimSpace(promptName)
	if !ok || serverName == "" || promptName == "" {
		ctx.ShowToast(r.tr("Usage: /mcp:<server>:<prompt> [args]", "用法：/mcp:<服务名>:<提示词> [参数]"), scene.ToastInfo)
		return
	}
	sid := r.state.Snap.Session.ID
	ws := r.state.Snap.Session.Workspace
	go func() {
		pctx, cancel := context.WithTimeout(r.appCtx, 15*time.Second)
		defer cancel()
		exp, err := r.client.ExpandMCPPrompt(pctx, ws, sid, serverName, promptName, rawArgs)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to expand MCP prompt: ", "展开 MCP prompt 失败：")+err.Error(), scene.ToastError)
				return
			}
			if strings.TrimSpace(exp.Text) == "" {
				c.ShowToast(r.tr("MCP prompt returned empty content", "MCP prompt 返回内容为空"), scene.ToastInfo)
				return
			}
			r.sendPrompt(c, exp.Text, "")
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
		ctx.ShowToast(r.tr("No tasks in this session", "当前会话暂无任务清单"), scene.ToastInfo)
		return
	}
	r.shell.Todos().Toggle()
}

func (r *Root) withdrawLatestQueuedInput(ctx *scene.Context) {
	if r.state == nil || len(r.state.Snap.PendingInputs) == 0 {
		ctx.ShowToast(r.tr("No queued messages to withdraw", "当前没有待消费的排队消息"), scene.ToastInfo)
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
		c.ShowToast(r.tr("Withdrawn queued message to draft", "已撤回排队消息并放回输入框"), scene.ToastOK)
	}
	if r.client == nil {
		restore(ctx, pi)
		return
	}
	go func() {
		withdrawn, err := r.client.WithdrawInput(r.appCtx, pi.RunID, pi.ID)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Withdraw failed (may already be consumed): ", "撤回失败（可能已被模型读取）：")+CleanText(err.Error()), scene.ToastWarn)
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
		ctx.ShowToast(r.locale.T(i18n.KeyXRayOnToast), scene.ToastInfo)
	} else {
		ctx.ShowToast(r.locale.T(i18n.KeyXRayOffToast), scene.ToastInfo)
	}
}

func (r *Root) toggleAllTools(ctx *scene.Context) {
	tv := r.shell.Transcript()
	groupCount := 0
	for _, b := range tv.Blocks() {
		if b.Kind == agentkit.BlockToolGroup || b.Kind == agentkit.BlockWorkBeat {
			groupCount++
		}
	}
	if groupCount == 0 {
		ctx.ShowToast(r.tr("No tool calls in this session", "当前会话暂无工具或勘察记录"), scene.ToastInfo)
		return
	}
	expand := !tv.HasAnyExpandedTools()
	tv.SetAllToolsExpanded(expand)
	if expand {
		ctx.ShowToast(r.tr(fmt.Sprintf("Expanded all %d tool groups", groupCount), fmt.Sprintf("已展开全部 %d 组工作记录", groupCount)), scene.ToastInfo)
	} else {
		ctx.ShowToast(r.tr(fmt.Sprintf("Collapsed all %d tool groups", groupCount), fmt.Sprintf("已折叠全部 %d 组工作记录", groupCount)), scene.ToastInfo)
	}
}

func (r *Root) execCopy(ctx *scene.Context, arg string) {
	if r.state == nil || len(r.state.Snap.Messages) == 0 {
		ctx.ShowToast(r.tr("Nothing to copy in this session", "当前会话无可复制内容"), scene.ToastWarn)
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
			ctx.ShowToast(r.tr("No code blocks found in replies", "会话回复中未找到代码块"), scene.ToastWarn)
			return
		}
		if want > len(all) {
			ctx.ShowToast(r.tr(fmt.Sprintf("Only %d code blocks available (/copy code 1..%d)", len(all), len(all)), fmt.Sprintf("仅有 %d 个代码块（/copy code 1..%d）", len(all), len(all))), scene.ToastWarn)
			return
		}
		textToCopy := all[want-1]
		method := ctx.Copy(textToCopy)
		if method == "" {
			method = "buffer"
		}
		lines := strings.Count(textToCopy, "\n") + 1
		ctx.ShowToast(r.tr(fmt.Sprintf("Copied code block #%d (%d lines · %s)", want, lines, method), fmt.Sprintf("已复制代码块 #%d（%d 行 · %s）", want, lines, method)), scene.ToastOK)
		return
	}

	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && strings.TrimSpace(msgs[i].Text) != "" {
			txt := strings.TrimSpace(msgs[i].Text)
			method := ctx.Copy(txt)
			if method == "" {
				method = "buffer"
			}
			ctx.ShowToast(r.tr(fmt.Sprintf("Copied latest reply (%d chars · %s)", len([]rune(txt)), method), fmt.Sprintf("已复制最新回复（%d 字符 · %s）", len([]rune(txt)), method)), scene.ToastOK)
			return
		}
	}
	ctx.ShowToast(r.tr("No assistant reply found to copy", "未找到可复制的 AI 回复"), scene.ToastWarn)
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
		ctx.ShowToast(r.tr("No messages to search in this session", "当前会话暂无可搜索消息"), scene.ToastInfo)
		return
	}
	type hitTarget struct {
		seq  int64
		turn int
	}
	buildItems := func(query string) []widget.ListItem {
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
				roleTag = fmt.Sprintf("#%02d %s", turn, r.tr("You", "你"))
				body = m.Text
			case "assistant":
				if strings.TrimSpace(m.Text) != "" {
					roleTag = fmt.Sprintf("#%02d AI", turn)
					body = m.Text
				} else if strings.TrimSpace(m.Reasoning) != "" {
					roleTag = fmt.Sprintf("#%02d %s", turn, r.tr("Thought", "思考"))
					body = m.Reasoning
				} else if len(m.Calls) > 0 {
					var names []string
					for _, c := range m.Calls {
						names = append(names, c.Name+" "+string(c.Args))
					}
					roleTag = fmt.Sprintf("#%02d %s", turn, r.tr("Tool", "工具"))
					body = strings.Join(names, " · ")
				}
			case "tool":
				roleTag = fmt.Sprintf("#%02d %s", turn, r.tr("Output", "输出"))
				body = m.Text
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
				Description: excerptSnippet(body, query, 220),
				Data:        hitTarget{seq: targetSeq, turn: turn},
			})
		}
		return items
	}

	fd := newFindDialog(r.alloc, r.locale, initialQuery, buildItems, func(c *scene.Context, it widget.ListItem) {
		c.PopOverlay(false)
		tgt := it.Data.(hitTarget)
		if bid, ok := r.blockBySeq[tgt.seq]; ok {
			r.shell.Transcript().ScrollToBlock(bid)
			c.ShowToast(r.tr(fmt.Sprintf("Jumped to turn %d (End for bottom)", max(1, tgt.turn)), fmt.Sprintf("已跳转到第 %d 轮（End 回到底部）", max(1, tgt.turn))), scene.ToastInfo)
		}
	})
	ctx.PushOverlay(fd)
}
