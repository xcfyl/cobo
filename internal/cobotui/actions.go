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

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/config"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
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

func (r *Root) openThemes(ctx *scene.Context) {
	tp := widget.NewThemePicker(r.alloc, ctx.Theme, theme.Builtins, func(c *scene.Context, chosen theme.Theme) {
		r.savePrefs(chosen)
		mode := "实色背景"
		if chosen.Transparent {
			mode = "透明背景"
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
		{Key: "Ctrl+T", Desc: "主题切换（g 切换背景）"},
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
		_, err := r.client.ExpandSkill(r.appCtx, ws, sid, name, args)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast("展开 skill 失败："+err.Error(), scene.ToastError)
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
		ctx.ShowToast("请先选择或创建会话", scene.ToastInfo)
		return
	}
	serverName, promptName, ok := strings.Cut(target, ":")
	serverName = strings.TrimSpace(serverName)
	promptName = strings.TrimSpace(promptName)
	if !ok || serverName == "" || promptName == "" {
		ctx.ShowToast("用法：/mcp:<服务名>:<提示词> [参数]", scene.ToastInfo)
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
				c.ShowToast("展开 MCP prompt 失败："+err.Error(), scene.ToastError)
				return
			}
			if strings.TrimSpace(exp.Text) == "" {
				c.ShowToast("MCP prompt 返回内容为空", scene.ToastInfo)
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
