package cobotui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/daemonctl"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func normalizeEffortArg(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "inherit", "default", "auto", "reset":
		return "", true
	case "off", "low", "medium", "high", "max":
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func (r *Root) commandEffort(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed != "" {
		effort, ok := normalizeEffortArg(trimmed)
		if !ok {
			ctx.ShowToast(r.tr("Usage: /effort [inherit | off | low | medium | high | max]", "用法：/effort [inherit | off | low | medium | high | max]"), scene.ToastWarn)
			return
		}
		r.applySessionEffort(ctx, effort)
		return
	}

	type effortOpt struct {
		id     string
		label  string
		descEN string
		descZH string
	}
	opts := []effortOpt{
		{id: "", label: r.tr("inherit (default)", "inherit（跟随全局）"), descEN: "Use profile or global config reasoningEffort", descZH: "使用模型配置或全局默认的 reasoningEffort"},
		{id: "off", label: "off", descEN: "Disable extended reasoning for lowest latency", descZH: "关闭深度推理，响应最快"},
		{id: "low", label: "low", descEN: "Light reasoning for straightforward edits", descZH: "轻度推理，适合简单修改与快速查询"},
		{id: "medium", label: "medium", descEN: "Balanced reasoning for everyday coding", descZH: "均衡推理深度，适合日常开发"},
		{id: "high", label: "high", descEN: "Deep reasoning for complex debugging and refactors", descZH: "深度推理，适合复杂排错与架构改造"},
		{id: "max", label: "max", descEN: "Maximum thinking budget for hardest problems", descZH: "最大思考预算，适合高难度问题"},
	}

	cur := strings.TrimSpace(r.state.Snap.Session.Effort)
	d := newListDialog(r.alloc, r.locale, r.tr("Reasoning Effort (/effort)", "推理深度 (/effort)"), r.tr("Enter apply to session · g set global default · Esc close", "Enter 应用到当前会话 · g 设为全局默认 · Esc 关闭"), 10)
	d.list.LabelWidth = 20
	items := make([]widget.ListItem, len(opts))
	sel := 0
	for i, o := range opts {
		tag := ""
		if o.id == cur {
			sel = i
			tag = r.tr("● session", "● 当前会话")
		}
		items[i] = widget.ListItem{
			ID:          o.id,
			Label:       o.label,
			Description: r.tr(o.descEN, o.descZH),
			Tag:         tag,
			Data:        o.id,
		}
	}
	d.list.SetItems(items)
	d.list.Selected = sel
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		r.applySessionEffort(c, it.Data.(string))
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "g" {
			if it, ok := d.list.Current(); ok {
				val := it.Data.(string)
				if val == "" {
					val = "medium"
				}
				c.PopOverlay(false)
				r.persistDaemonPrefs(c, map[string]any{"reasoningEffort": val})
				c.ShowToast(r.tr("Saved global reasoningEffort: ", "已保存全局推理深度：")+val, scene.ToastOK)
			}
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
}

func (r *Root) applySessionEffort(ctx *scene.Context, effort string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	label := effort
	if label == "" {
		label = r.tr("inherit (default)", "跟随全局默认")
	}
	if r.client == nil {
		r.state.Snap.Session.Effort = effort
		r.state.Version++
		ctx.ShowToast(r.tr("Session effort: ", "当前会话推理深度：")+label, scene.ToastOK)
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		err := r.client.SelectEffort(r.appCtx, sid, effort)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to update effort: ", "更新推理深度失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.Session.Effort = effort
				r.state.Version++
			}
			c.ShowToast(r.tr("Session effort: ", "当前会话推理深度：")+label, scene.ToastOK)
		})
	}()
}

func (r *Root) commandPlan(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	task := strings.TrimSpace(arg)
	if task == "" {
		if r.state.Snap.Session.Mode == "read-only" {
			r.applyMode(ctx, "workspace-write")
			return
		}
		r.applyMode(ctx, "read-only")
		return
	}
	prompt := "Plan mode (read-only): explore the codebase thoroughly and produce a clear, concrete step-by-step implementation plan with exact file paths, trade-offs, and verification steps. Do not modify files.\n\nTask: " + task
	if r.client == nil || r.state.Snap.Session.Mode == "read-only" {
		if r.client == nil {
			r.state.Snap.Session.Mode = "read-only"
			r.state.Version++
		}
		r.sendPrompt(ctx, prompt, "")
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		err := r.client.SelectPermission(r.appCtx, sid, "read-only")
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to enter Plan mode: ", "进入规划模式失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.Session.Mode = "read-only"
				r.state.Version++
			}
			c.ShowToast(r.tr("Entered Plan mode (read-only)", "已进入只读规划模式"), scene.ToastOK)
			r.sendPrompt(c, prompt, "")
		})
	}()
}

func parseGoalArg(raw string) (objective, verifyCmd string) {
	trimmed := strings.TrimSpace(raw)
	if idx := strings.Index(trimmed, " --verify "); idx >= 0 {
		return strings.TrimSpace(trimmed[:idx]), strings.TrimSpace(trimmed[idx+len(" --verify "):])
	}
	return trimmed, ""
}

func (r *Root) commandGoal(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		r.openGoalManager(ctx)
		return
	}
	lower := strings.ToLower(trimmed)
	if lower == "clear" || lower == "off" || lower == "reset" || lower == "done" {
		r.execClearGoal(ctx)
		return
	}
	objective, verifyCmd := parseGoalArg(trimmed)
	if objective == "" {
		r.openGoalManager(ctx)
		return
	}
	r.applySetGoal(ctx, objective, verifyCmd, true)
}

func (r *Root) openGoalManager(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sess := r.state.Snap.Session
	curGoal := strings.TrimSpace(sess.Goal)
	curVerify := strings.TrimSpace(sess.GoalVerify)

	d := newListDialog(r.alloc, r.locale, r.tr("Session Goal (/goal)", "持久化目标 (/goal)"), r.tr("Enter select · e edit · x clear · Esc close", "Enter 执行 · e 编辑 · x 清除 · Esc 关闭"), 8)
	d.list.LabelWidth = 26
	if curGoal != "" {
		sub := CleanText(curGoal)
		if curVerify != "" {
			sub += " · verify: " + CleanText(curVerify)
		}
		d.subtitle = sub
	} else {
		d.subtitle = r.tr("No active session goal — goals stay anchored across turns and compactions.", "当前未设置持久化目标——设置后将跨轮次、跨压缩持续锚定。")
	}

	var items []widget.ListItem
	if curGoal != "" {
		items = append(items,
			widget.ListItem{ID: "continue", Label: r.tr("Continue working toward goal", "继续推进当前目标"), Description: singleLineSnippet(CleanText(curGoal), 160), Tag: "run"},
			widget.ListItem{ID: "edit", Label: r.tr("Edit goal & verify command", "编辑目标与验收命令"), Description: r.tr("Update the persistent objective or verification check", "更新持久化目标内容或验收命令"), Tag: "e"},
			widget.ListItem{ID: "clear", Label: r.tr("Clear session goal", "清除当前目标"), Description: r.tr("Remove the persistent goal anchor from this session", "移除当前会话的持久化目标锚点"), Tag: "x"},
		)
	} else {
		items = append(items,
			widget.ListItem{ID: "edit", Label: r.tr("Set a persistent session goal", "设置持久化会话目标"), Description: r.tr("Define an objective and optional verification command", "输入明确目标及可选的自动验收命令（如 go test ./...）"), Tag: "e"},
		)
	}
	d.list.SetItems(items)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		switch it.ID {
		case "continue":
			prompt := "Continue making concrete progress toward our active session goal. Verify remaining gaps and keep working until complete."
			if curVerify != "" {
				prompt += " Run `" + curVerify + "` to verify completion."
			}
			r.sendPrompt(c, prompt, "")
		case "edit":
			r.openGoalForm(c, curGoal, curVerify)
		case "clear":
			r.execClearGoal(c)
		}
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "e":
			c.PopOverlay(false)
			r.openGoalForm(c, curGoal, curVerify)
			return true
		case "x":
			if curGoal != "" {
				c.PopOverlay(false)
				r.execClearGoal(c)
			}
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
}

func (r *Root) openGoalForm(ctx *scene.Context, curGoal, curVerify string) {
	fm := widget.NewForm(r.tr("Set Session Goal (/goal)", "设置持久化目标 (/goal)"), []*widget.FormField{
		{Name: "goal", Label: r.tr("Objective", "目标描述"), Kind: widget.FieldText, Value: curGoal, Placeholder: r.tr("e.g. Migrate auth middleware and pass all unit tests", "例如：完成鉴权中间件重构并确保全部单测通过")},
		{Name: "verify", Label: r.tr("Verify cmd", "验收命令（可选）"), Kind: widget.FieldText, Value: curVerify, Placeholder: r.tr("Optional command, e.g. go test ./...", "可选命令，例如 go test ./...")},
	})
	fm.Locale = r.locale
	fm.Subtitle = r.tr("Goal stays pinned in system context across all turns and compactions.", "目标会跨轮次、跨上下文压缩始终保持锚定，直至执行 /goal clear。")
	fm.OnCancel = func(c *scene.Context) { c.PopOverlay(true) }
	fm.OnSave = func(c *scene.Context, vals map[string]string) {
		obj := strings.TrimSpace(vals["goal"])
		ver := strings.TrimSpace(vals["verify"])
		if obj == "" {
			fm.Error = r.tr("Goal objective cannot be empty", "目标描述不能为空")
			return
		}
		c.PopOverlay(false)
		r.applySetGoal(c, obj, ver, false)
	}
	ctx.PushOverlay(&formDialog{
		form:   fm,
		footer: r.tr("↑↓ move · ^S / Enter save · Esc cancel", "↑↓ 移动 · ^S / Enter 保存 · Esc 取消"),
		hitID:  r.alloc.One(),
	})
}

func (r *Root) applySetGoal(ctx *scene.Context, objective, verifyCmd string, launchNow bool) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	launch := func(c *scene.Context) {
		if !launchNow {
			return
		}
		prompt := "New persistent session goal set:\n" + objective
		if verifyCmd != "" {
			prompt += "\n\nVerification command: `" + verifyCmd + "`"
		}
		prompt += "\n\nInspect the workspace and execute the work systematically until the goal is achieved."
		r.sendPrompt(c, prompt, "")
	}
	if r.client == nil {
		r.state.Snap.Session.Goal = objective
		r.state.Snap.Session.GoalVerify = verifyCmd
		r.state.Version++
		ctx.ShowToast(r.tr("Goal set: ", "已设置目标：")+singleLineSnippet(CleanText(objective), 64), scene.ToastOK)
		launch(ctx)
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		sess, err := r.client.SetGoal(r.appCtx, sid, objective, verifyCmd)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to set goal: ", "设置目标失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.Session = sess
				r.state.Version++
			}
			c.ShowToast(r.tr("Goal anchored: ", "已锚定目标：")+singleLineSnippet(CleanText(sess.Goal), 64), scene.ToastOK)
			launch(c)
		})
	}()
}

func (r *Root) execClearGoal(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	if r.client == nil {
		r.state.Snap.Session.Goal = ""
		r.state.Snap.Session.GoalVerify = ""
		r.state.Version++
		ctx.ShowToast(r.tr("Session goal cleared", "已清除持久化目标"), scene.ToastInfo)
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		sess, err := r.client.ClearGoal(r.appCtx, sid)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to clear goal: ", "清除目标失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.Session = sess
				r.state.Version++
			}
			c.ShowToast(r.tr("Session goal cleared", "已清除持久化目标"), scene.ToastOK)
		})
	}()
}

func (r *Root) commandReview(ctx *scene.Context, arg string) {
	target := strings.TrimSpace(arg)
	var prompt string
	if target == "" {
		prompt = "Perform a thorough, read-only code review of the current uncommitted workspace changes (`git status` and `git diff`). Prioritize concrete findings by severity (Critical / High / Medium / Low): correctness bugs, race conditions, security flaws, edge cases, regressions, and missing tests. Cite exact file paths and line numbers. Do not edit files."
	} else {
		prompt = fmt.Sprintf("Perform a thorough, read-only code review of `%s` (use git diff / file inspection as appropriate). Prioritize concrete findings by severity (Critical / High / Medium / Low): correctness bugs, race conditions, security flaws, edge cases, regressions, and missing tests. Cite exact file paths and line numbers. Do not edit files.", target)
	}
	r.sendPrompt(ctx, prompt, "")
}

func (r *Root) commandBtw(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	q := strings.TrimSpace(arg)
	if q == "" {
		fm := widget.NewForm(r.tr("Side Question (/btw)", "旁路快问 (/btw)"), []*widget.FormField{
			{Name: "question", Label: r.tr("Question", "问题"), Kind: widget.FieldText, Placeholder: r.tr("Ask an ephemeral question without polluting history…", "基于当前上下文快问一句（不写入对话历史）…")},
		})
		fm.Locale = r.locale
		fm.Subtitle = r.tr("Zero-tool stateless side Q&A using active session context.", "无工具、无副作用旁路问答，不污染主历史与任务。")
		fm.OnCancel = func(c *scene.Context) { c.PopOverlay(true) }
		fm.OnSave = func(c *scene.Context, vals map[string]string) {
			textQ := strings.TrimSpace(vals["question"])
			if textQ == "" {
				fm.Error = r.tr("Please enter a question", "请输入问题")
				return
			}
			c.PopOverlay(false)
			r.execBtw(c, textQ)
		}
		ctx.PushOverlay(&formDialog{
			form:   fm,
			footer: r.tr("Enter ask · Esc cancel", "Enter 提问 · Esc 取消"),
			hitID:  r.alloc.One(),
		})
		return
	}
	r.execBtw(ctx, q)
}

func (r *Root) execBtw(ctx *scene.Context, question string) {
	if r.client == nil {
		ctx.ShowToast(r.tr("/btw requires a connected daemon", "/btw 需要连接后台守护进程"), scene.ToastWarn)
		return
	}
	sid := r.state.Snap.Session.ID
	tv := newTextViewerOverlay(r.alloc, r.locale, r.tr("Side Question (/btw)", "旁路快问 (/btw)"), r.tr("thinking…", "思考中…"), nil)
	tv.loading = true
	ctx.PushOverlay(tv)

	go func() {
		ans, err := r.client.AskSideQuestion(r.appCtx, sid, question)
		ctx.Post(func(*scene.Context) {
			tv.loading = false
			if err != nil {
				tv.meta = r.tr("error", "错误")
				tv.lines = []string{"✕ " + CleanText(err.Error())}
				return
			}
			meta := CleanText(ans.Model)
			if ans.Usage != nil {
				if total := ans.Usage.InputTokens + ans.Usage.OutputTokens; total > 0 {
					if meta != "" {
						meta += " · "
					}
					meta += fmt.Sprintf("%d tok", total)
				}
			}
			tv.meta = meta
			var lines []string
			lines = append(lines, "Q: "+CleanText(question), "")
			lines = append(lines, strings.Split(CleanText(strings.TrimSpace(ans.Answer)), "\n")...)
			tv.lines = lines
		})
	}()
}

func (r *Root) commandAddDir(ctx *scene.Context, arg string) {
	if r.client == nil {
		ctx.ShowToast(r.tr("/add-dir requires a connected daemon", "/add-dir 需要连接后台守护进程"), scene.ToastWarn)
		return
	}
	ws, sid := r.opts.Workspace, ""
	if r.state != nil && r.state.Loaded {
		if r.state.Snap.Session.Workspace != "" {
			ws = r.state.Snap.Session.Workspace
		}
		sid = r.state.Snap.Session.ID
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		r.openAddDirManager(ctx, ws, sid)
		return
	}
	fields := strings.Fields(trimmed)
	writable := false
	var pathParts []string
	for _, f := range fields {
		if f == "--write" || f == "-w" {
			writable = true
		} else {
			pathParts = append(pathParts, f)
		}
	}
	rawPath := strings.TrimSpace(strings.Join(pathParts, " "))
	if rawPath == "" {
		r.openAddDirManager(ctx, ws, sid)
		return
	}
	r.addSandboxDir(ctx, ws, sid, rawPath, writable, nil)
}

func resolveSandboxDirPath(ws, raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("empty path")
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) && ws != "" {
		p = filepath.Join(ws, p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("not a directory: %s", abs)
	}
	return abs, nil
}

func (r *Root) addSandboxDir(ctx *scene.Context, ws, sid, rawPath string, writable bool, onDone func()) {
	abs, err := resolveSandboxDirPath(ws, rawPath)
	if err != nil {
		ctx.ShowToast(r.tr("Invalid directory: ", "无效目录：")+err.Error(), scene.ToastError)
		return
	}
	scope := "local"
	if strings.TrimSpace(ws) == "" {
		scope = "global"
	}
	key := "sandbox.extraReadDirs"
	if writable {
		key = "sandbox.writablePaths"
	}
	go func() {
		cfgRes, err := r.client.Config(r.appCtx, ws, sid)
		if err != nil {
			ctx.Post(func(c *scene.Context) {
				c.ShowToast(r.tr("Failed to load config: ", "读取配置失败：")+CleanText(err.Error()), scene.ToastError)
			})
			return
		}
		var cur []string
		if cfgRes.Effective.Sandbox != nil {
			if writable {
				cur = append(cur, cfgRes.Effective.Sandbox.WritablePaths...)
			} else {
				cur = append(cur, cfgRes.Effective.Sandbox.ExtraReadDirs...)
			}
		}
		if !slices.Contains(cur, abs) {
			cur = append(cur, abs)
		}
		_, err = r.client.PatchConfig(r.appCtx, scope, ws, map[string]any{key: cur})
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to mount directory: ", "挂载目录失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			access := r.tr("read-only", "只读")
			if writable {
				access = r.tr("writable", "可写")
			}
			c.ShowToast(r.tr("Mounted (", "已挂载（")+access+r.tr("): ", "）：")+shortHomePath(abs), scene.ToastOK)
			if onDone != nil {
				onDone()
			}
		})
	}()
}

func (r *Root) openAddDirManager(ctx *scene.Context, ws, sid string) {
	type dirEntry struct {
		path     string
		writable bool
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Sandbox Extra Directories (/add-dir)", "沙箱挂载目录 (/add-dir)"), r.tr("a add read dir · w add writable dir · x remove · Esc close", "a 挂载只读目录 · w 挂载可写目录 · x 移除 · Esc 关闭"), 32)
	d.list.LabelWidth = 14
	d.list.EmptyText = r.tr("Loading…", "加载中…")

	var curRead, curWrite []string
	var reload func()
	openForm := func(c *scene.Context, writable bool) {
		title := r.tr("Add Extra Read Directory", "挂载额外只读目录")
		if writable {
			title = r.tr("Add Extra Writable Directory", "挂载额外可写目录")
		}
		fm := widget.NewForm(title, []*widget.FormField{
			{Name: "path", Label: r.tr("Path", "目录路径"), Kind: widget.FieldText, Placeholder: r.tr("/abs/path or ../sibling-repo", "/绝对路径 或 ../相邻仓库")},
		})
		fm.Locale = r.locale
		fm.OnCancel = func(cc *scene.Context) { cc.PopOverlay(true) }
		fm.OnSave = func(cc *scene.Context, vals map[string]string) {
			cc.PopOverlay(false)
			r.addSandboxDir(cc, ws, sid, vals["path"], writable, reload)
		}
		c.PushOverlay(&formDialog{
			form:   fm,
			footer: r.tr("Enter add · Esc cancel", "Enter 添加 · Esc 取消"),
			hitID:  r.alloc.One(),
		})
	}

	reload = func() {
		go func() {
			res, err := r.client.Config(r.appCtx, ws, sid)
			ctx.Post(func(*scene.Context) {
				if err != nil {
					d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + CleanText(err.Error())
					return
				}
				curRead, curWrite = nil, nil
				if res.Effective.Sandbox != nil {
					curRead = append(curRead, res.Effective.Sandbox.ExtraReadDirs...)
					curWrite = append(curWrite, res.Effective.Sandbox.WritablePaths...)
				}
				var items []widget.ListItem
				for _, p := range curRead {
					items = append(items, widget.ListItem{
						ID:          "r:" + p,
						Label:       r.tr("read-only", "只读"),
						Description: shortHomePath(p),
						Tag:         "extraReadDirs",
						Data:        dirEntry{path: p, writable: false},
					})
				}
				for _, p := range curWrite {
					items = append(items, widget.ListItem{
						ID:          "w:" + p,
						Label:       r.tr("writable", "可写"),
						Description: shortHomePath(p),
						Tag:         "writablePaths",
						Data:        dirEntry{path: p, writable: true},
					})
				}
				d.list.EmptyText = r.tr("No extra directories mounted (press a or w to add)", "暂未挂载额外目录（按 a 添加只读目录，按 w 添加可写目录）")
				d.list.SetItems(items)
			})
		}()
	}

	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "a":
			openForm(c, false)
			return true
		case "w":
			openForm(c, true)
			return true
		case "x":
			if it, ok := d.list.Current(); ok {
				de := it.Data.(dirEntry)
				scope := "local"
				if strings.TrimSpace(ws) == "" {
					scope = "global"
				}
				var key string
				var next []string
				if de.writable {
					key = "sandbox.writablePaths"
					for _, p := range curWrite {
						if p != de.path {
							next = append(next, p)
						}
					}
				} else {
					key = "sandbox.extraReadDirs"
					for _, p := range curRead {
						if p != de.path {
							next = append(next, p)
						}
					}
				}
				if next == nil {
					next = []string{}
				}
				go func() {
					_, err := r.client.PatchConfig(r.appCtx, scope, ws, map[string]any{key: next})
					c.Post(func(uc *scene.Context) {
						if err != nil {
							uc.ShowToast(r.tr("Remove failed: ", "移除失败：")+CleanText(err.Error()), scene.ToastError)
							return
						}
						uc.ShowToast(r.tr("Removed: ", "已移除：")+shortHomePath(de.path), scene.ToastInfo)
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

func (r *Root) openMemory(ctx *scene.Context) {
	if r.client == nil {
		ctx.ShowToast(r.tr("/memory requires a connected daemon", "/memory 需要连接后台守护进程"), scene.ToastWarn)
		return
	}
	ws, sid := r.opts.Workspace, ""
	if r.state != nil && r.state.Loaded {
		if r.state.Snap.Session.Workspace != "" {
			ws = r.state.Snap.Session.Workspace
		}
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Memory & Instructions (/memory)", "记忆与指令文件 (/memory)"), r.tr("Enter edit in $EDITOR · n add memory note · Esc close", "Enter 用 $EDITOR 编辑 · n 新增记忆条目 · Esc 关闭"), 40)
	d.list.LabelWidth = 24
	d.list.EmptyText = r.tr("Loading…", "加载中…")

	var reload func()
	openNoteForm := func(c *scene.Context) {
		fm := widget.NewForm(r.tr("Add Memory Note", "新增持久化记忆"), []*widget.FormField{
			{Name: "scope", Label: r.tr("Scope", "作用域"), Kind: widget.FieldEnum, Value: "project", Options: []string{"project", "global"}},
			{Name: "file", Label: r.tr("File", "文件名"), Kind: widget.FieldText, Value: "MEMORY.md"},
			{Name: "content", Label: r.tr("Note", "记忆内容"), Kind: widget.FieldText, Placeholder: r.tr("Preference, project convention, or architecture note…", "输入编码偏好、项目约定或架构经验…")},
		})
		fm.Locale = r.locale
		fm.OnCancel = func(cc *scene.Context) { cc.PopOverlay(true) }
		fm.OnSave = func(cc *scene.Context, vals map[string]string) {
			body := strings.TrimSpace(vals["content"])
			if body == "" {
				fm.Error = r.tr("Content cannot be empty", "内容不能为空")
				return
			}
			fm.Working = true
			go func() {
				entry, err := r.client.SaveMemoryEntry(r.appCtx, app.MemorySaveInput{
					Workspace: ws,
					SessionID: sid,
					Scope:     vals["scope"],
					File:      strings.TrimSpace(vals["file"]),
					Content:   "- " + body,
					Append:    true,
				})
				cc.Post(func(uc *scene.Context) {
					fm.Working = false
					if err != nil {
						fm.Error = CleanText(err.Error())
						return
					}
					uc.PopOverlay(false)
					uc.ShowToast(r.tr("Saved memory: ", "已写入记忆：")+CleanText(entry.Name), scene.ToastOK)
					reload()
				})
			}()
		}
		c.PushOverlay(&formDialog{
			form:   fm,
			footer: r.tr("↑↓ move · ←→ scope · ^S save · Esc cancel", "↑↓ 移动 · ←→ 切换作用域 · ^S 保存 · Esc 取消"),
			hitID:  r.alloc.One(),
		})
	}

	reload = func() {
		go func() {
			ov, err := r.client.MemoryOverview(r.appCtx, ws, sid)
			ctx.Post(func(*scene.Context) {
				if err != nil {
					d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + CleanText(err.Error())
					return
				}
				stateTxt := r.tr("enabled", "已启用")
				if !ov.Enabled {
					stateTxt = r.tr("disabled", "已禁用")
				}
				d.subtitle = fmt.Sprintf("Memory: %s · index budget %d B", stateTxt, ov.MaxIndexBytes)
				items := make([]widget.ListItem, 0, len(ov.Entries))
				for _, e := range ov.Entries {
					desc := shortHomePath(e.Path)
					if e.Preview != "" {
						desc = singleLineSnippet(CleanText(e.Preview), 160) + " · " + desc
					}
					tag := fmt.Sprintf("%s · %s", e.Kind, e.Scope)
					if e.Exists && e.Bytes > 0 {
						tag = fmt.Sprintf("%s · %dB", e.Scope, e.Bytes)
					} else if !e.Exists {
						tag = fmt.Sprintf("%s · new", e.Scope)
					}
					items = append(items, widget.ListItem{
						ID:          e.Path,
						Label:       CleanText(e.Name),
						Description: desc,
						Tag:         tag,
						Data:        e,
					})
				}
				d.list.EmptyText = r.tr("No memory or instruction files found (press n to add)", "未发现记忆或指令文件（按 n 新增）")
				d.list.SetItems(items)
			})
		}()
	}

	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		e := it.Data.(app.MemoryEntry)
		if strings.TrimSpace(e.Path) == "" {
			return
		}
		c.PopOverlay(false)
		r.wantEditor = true
		r.editorFile = e.Path
		c.Quit()
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "n" {
			openNoteForm(c)
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	reload()
}

func (r *Root) openSkills(ctx *scene.Context, query string) {
	ws, sid := r.opts.Workspace, ""
	if r.state != nil && r.state.Loaded {
		if r.state.Snap.Session.Workspace != "" {
			ws = r.state.Snap.Session.Workspace
		}
		sid = r.state.Snap.Session.ID
	}
	q := strings.ToLower(strings.TrimSpace(query))
	title := r.tr("Discovered Skills (/skills)", "已发现 Skills (/skills)")
	if q != "" {
		title = r.tr("Skills · ", "Skills · ") + strings.TrimSpace(query)
	}
	d := newListDialog(r.alloc, r.locale, title, r.tr("Enter invoke or insert · r reload · Esc close", "Enter 触发或填入输入框 · r 热重载 · Esc 关闭"), 48)
	d.list.LabelWidth = 24
	d.list.EmptyText = r.tr("No skills discovered", "未发现可用 Skills")

	skillCmd := func(name string) string {
		if findSlashCommand("/"+name) != nil {
			return "/skill:" + name
		}
		return "/" + name
	}

	fill := func(skills []app.SkillInfo) {
		var items []widget.ListItem
		for _, sk := range skills {
			if q != "" && !strings.Contains(strings.ToLower(sk.Name), q) && !strings.Contains(strings.ToLower(sk.Description), q) && !strings.Contains(strings.ToLower(sk.Source), q) {
				continue
			}
			lbl := skillCmd(sk.Name)
			if !sk.UserInvocable {
				lbl = sk.Name + " (auto)"
			}
			desc := CleanText(sk.Description)
			if sk.ArgumentHint != "" {
				desc = CleanText(sk.ArgumentHint) + " · " + desc
			}
			tag := CleanText(sk.Source)
			if sk.Context == "fork" {
				tag += " · fork"
			}
			items = append(items, widget.ListItem{
				ID:          sk.Name,
				Label:       lbl,
				Description: desc,
				Tag:         tag,
				Data:        sk,
			})
		}
		d.list.SetItems(items)
	}
	fill(r.skills)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		sk := it.Data.(app.SkillInfo)
		c.PopOverlay(false)
		if !sk.UserInvocable {
			c.ShowToast(r.tr("This skill is auto-loaded by the agent when relevant", "该 Skill 由 Agent 按需自动加载"), scene.ToastInfo)
			return
		}
		cmd := skillCmd(sk.Name)
		if strings.TrimSpace(sk.ArgumentHint) != "" {
			r.composer.Buf.SetText(cmd + " ")
			return
		}
		r.execSkillCommand(c, sk.Name, "")
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "r" {
			c.PopOverlay(false)
			r.execReload(c)
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	if r.client != nil {
		go func() {
			if skills, err := r.client.Skills(r.appCtx, ws, sid); err == nil {
				ctx.Post(func(*scene.Context) {
					r.skills = skills
					fill(skills)
				})
			}
		}()
	}
}

func renderTokenBar(tokens, total, width int) string {
	if width <= 0 {
		width = 16
	}
	if total <= 0 || tokens <= 0 {
		return strings.Repeat("░", width)
	}
	filled := (tokens*width + total/2) / total
	if filled == 0 && tokens > 0 {
		filled = 1
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
}

func (r *Root) openContext(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Context Breakdown (/context)", "上下文构成 (/context)"), r.tr("c compact now · m inspect MCP · Esc close", "c 立即压缩 · m 查看 MCP · Esc 关闭"), 20)
	d.list.LabelWidth = 26
	d.list.EmptyText = r.tr("Loading…", "加载中…")

	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "c":
			c.PopOverlay(false)
			r.execCompact(c)
			return true
		case "m":
			c.PopOverlay(false)
			r.openMCP(c)
			return true
		}
		return false
	}
	ctx.PushOverlay(d)

	if r.client == nil {
		cu := r.state.ComputeContextUsage(r.activeContextWindow())
		d.subtitle = r.tr("Preview estimate · ", "预览估算 · ") + cu.Label
		d.list.SetItems([]widget.ListItem{
			{ID: "used", Label: r.tr("Estimated context", "估算占用"), Description: cu.Label, Tag: cu.FooterText},
		})
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		bd, err := r.client.ContextBreakdown(r.appCtx, sid)
		ctx.Post(func(*scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + CleanText(err.Error())
				return
			}
			pct := 0
			if bd.Window > 0 {
				pct = min(100, bd.Used*100/bd.Window)
			}
			d.subtitle = fmt.Sprintf(
				r.tr("Window %s · Used %s (%d%%) · Output reserve %s · Free %s", "窗口 %s · 已用 %s（%d%%）· 输出预留 %s · 剩余 %s"),
				formatCompactTokens(bd.Window), formatCompactTokens(bd.Used), pct, formatCompactTokens(bd.OutputReserve), formatCompactTokens(bd.Free),
			)
			items := make([]widget.ListItem, 0, len(bd.Segments)+2)
			for _, seg := range bd.Segments {
				segPct := 0
				if bd.Window > 0 {
					segPct = seg.Tokens * 100 / bd.Window
				}
				bar := renderTokenBar(seg.Tokens, max(1, bd.Window), 16)
				items = append(items, widget.ListItem{
					ID:          seg.Key,
					Label:       CleanText(seg.Label),
					Description: fmt.Sprintf("%s  %s tok (%d%%)", bar, formatCompactTokens(seg.Tokens), segPct),
					Tag:         fmt.Sprintf("%d B", seg.Bytes),
				})
			}
			freePct := 0
			if bd.Window > 0 {
				freePct = bd.Free * 100 / bd.Window
			}
			items = append(items, widget.ListItem{
				ID:          "free",
				Label:       r.tr("Available budget", "可用剩余预算"),
				Description: fmt.Sprintf("%s  %s tok (%d%%)", renderTokenBar(bd.Free, max(1, bd.Window), 16), formatCompactTokens(bd.Free), freePct),
				Tag:         r.tr("free", "剩余"),
			})
			d.list.SetItems(items)
		})
	}()
}

func (r *Root) openCost(ctx *scene.Context) {
	ws, sid := r.opts.Workspace, ""
	if r.state != nil && r.state.Loaded {
		if r.state.Snap.Session.Workspace != "" {
			ws = r.state.Snap.Session.Workspace
		}
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Cost & Budget (/cost)", "费用与预算 (/cost)"), r.tr("Enter adjust budget limits (/config) · Esc close", "Enter 调整预算上限 (/config) · Esc 关闭"), 16)
	d.list.LabelWidth = 24
	d.list.EmptyText = r.tr("Loading…", "加载中…")
	d.list.OnConfirm = func(c *scene.Context, _ int, _ widget.ListItem) {
		c.PopOverlay(false)
		r.openConfigWithFilter(c, "cost")
	}
	ctx.PushOverlay(d)

	if r.client == nil {
		cu := r.state.ComputeContextUsage(r.activeContextWindow())
		d.list.SetItems([]widget.ListItem{
			{ID: "est", Label: r.tr("Estimated session cost", "估算会话费用"), Description: fmt.Sprintf("$%.4f (saved $%.4f)", cu.CostUSD, cu.CacheSavedUSD), Tag: "preview"},
		})
		return
	}
	go func() {
		rep, err := r.client.CostReport(r.appCtx, ws, sid)
		ctx.Post(func(*scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + CleanText(err.Error())
				return
			}
			var items []widget.ListItem
			if rep.Session != nil {
				s := rep.Session
				items = append(items,
					widget.ListItem{
						ID:          "sess-cost",
						Label:       r.tr("Session estimated cost", "当前会话估算费用"),
						Description: fmt.Sprintf("$%.4f · %d runs", s.EstimatedCostUSD, s.Runs),
						Tag:         r.tr("session", "当前会话"),
					},
					widget.ListItem{
						ID:          "sess-tokens",
						Label:       r.tr("Session tokens", "会话 Token 用量"),
						Description: fmt.Sprintf("in %s · out %s", formatCompactTokens(s.InputTokens), formatCompactTokens(s.OutputTokens)),
						Tag:         formatCompactTokens(s.InputTokens + s.OutputTokens),
					},
					widget.ListItem{
						ID:          "sess-cache",
						Label:       r.tr("Prompt cache efficiency", "提示词缓存命中"),
						Description: fmt.Sprintf("%d%% hit · read %s · write %s · saved $%.4f", s.CacheHitPct, formatCompactTokens(s.CacheReadTokens), formatCompactTokens(s.CacheWriteTokens), s.CacheSavedUSD),
						Tag:         fmt.Sprintf("%d%%", s.CacheHitPct),
					},
				)
			}
			dailyDesc := fmt.Sprintf("$%.4f UTC today", rep.DailyCostUSD)
			dailyTag := "today"
			if rep.MaxDailyCostUSD != nil && *rep.MaxDailyCostUSD > 0 {
				capVal := *rep.MaxDailyCostUSD
				pct := min(100, int(rep.DailyCostUSD*100/capVal))
				dailyDesc = fmt.Sprintf("$%.4f / $%.2f (%d%%) %s", rep.DailyCostUSD, capVal, pct, renderTokenBar(pct, 100, 12))
				dailyTag = fmt.Sprintf("%d%% cap", pct)
			}
			items = append(items, widget.ListItem{
				ID:          "daily",
				Label:       r.tr("Today's UTC spend", "今日 UTC 累计费用"),
				Description: dailyDesc,
				Tag:         dailyTag,
			})
			runCap := r.tr("Unlimited (configure maxRunCostUSD)", "无上限（可配置 maxRunCostUSD）")
			if rep.MaxRunCostUSD != nil && *rep.MaxRunCostUSD > 0 {
				runCap = fmt.Sprintf("$%.2f / run", *rep.MaxRunCostUSD)
			}
			items = append(items, widget.ListItem{
				ID:          "run-cap",
				Label:       r.tr("Per-run cost cap", "单次 Run 费用上限"),
				Description: runCap,
				Tag:         "maxRunCostUSD",
			})
			dailyCap := r.tr("Unlimited (configure maxDailyCostUSD)", "无上限（可配置 maxDailyCostUSD）")
			if rep.MaxDailyCostUSD != nil && *rep.MaxDailyCostUSD > 0 {
				dailyCap = fmt.Sprintf("$%.2f / day", *rep.MaxDailyCostUSD)
			}
			items = append(items, widget.ListItem{
				ID:          "daily-cap",
				Label:       r.tr("Daily cost cap", "每日费用上限"),
				Description: dailyCap,
				Tag:         "maxDailyCostUSD",
			})
			d.list.SetItems(items)
		})
	}()
}

func (r *Root) openDoctor(ctx *scene.Context) {
	ws, sid := r.opts.Workspace, ""
	if r.state != nil && r.state.Loaded {
		if r.state.Snap.Session.Workspace != "" {
			ws = r.state.Snap.Session.Workspace
		}
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Environment Diagnostics (/doctor)", "环境体检 (/doctor)"), r.tr("↑↓ inspect · Enter jump to fix · Esc close", "↑↓ 查看 · Enter 跳转修复 · Esc 关闭"), 24)
	d.list.LabelWidth = 24
	d.list.EmptyText = r.tr("Running diagnostics…", "正在执行环境体检…")

	statusMark := func(st string) string {
		switch st {
		case "ok":
			return "✓ "
		case "warn":
			return "▲ "
		default:
			return "✕ "
		}
	}

	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		chk, ok := it.Data.(app.DoctorCheck)
		if !ok || strings.TrimSpace(chk.FixCommand) == "" {
			return
		}
		c.PopOverlay(false)
		switch chk.FixCommand {
		case "/model", "/model add":
			r.commandModel(c, strings.TrimSpace(strings.TrimPrefix(chk.FixCommand, "/model")))
		case "/mcp":
			r.openMCP(c)
		case "/daemon":
			r.openDaemon(c)
		case "/config":
			r.openConfig(c)
		case "/permission":
			r.openModes(c)
		case "/skills":
			r.openSkills(c, "")
		case "trust":
			r.openTrust(c, "")
		default:
			if cmd := findSlashCommand(chk.FixCommand); cmd != nil {
				cmd.run(r, c, "")
			}
		}
	}

	ctx.PushOverlay(d)
	if r.client == nil {
		d.list.SetItems([]widget.ListItem{
			{ID: "demo", Label: "✓ Preview Mode", Description: r.tr("Offline demo active — run `cobo` to check live daemon & sandbox", "离线预览模式——运行 cobo 检查真实守护进程与沙箱"), Tag: "ok"},
		})
		return
	}

	go func() {
		daemonSt := daemonctl.Inspect(r.appCtx, r.opts.HomeDir, r.opts.ClientVersion)
		rep, err := r.client.Doctor(r.appCtx, ws, sid)
		ctx.Post(func(*scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Diagnostics failed: ", "环境体检失败：") + CleanText(err.Error())
				return
			}
			var checks []app.DoctorCheck
			// Prepend local daemon version / staleness diagnostic.
			dChk := app.DoctorCheck{
				ID:         "daemon",
				Category:   "runtime",
				Label:      "Daemon (cobod)",
				Status:     "ok",
				Summary:    fmt.Sprintf("Healthy (%s · PID %d)", daemonSt.Endpoint.Version, daemonSt.Endpoint.PID),
				FixCommand: "/daemon",
			}
			if !daemonSt.Healthy {
				dChk.Status = "error"
				dChk.Summary = "Daemon unreachable or unhealthy"
			} else if daemonSt.Stale {
				dChk.Status = "warn"
				dChk.Summary = fmt.Sprintf("Outdated daemon (%s vs client %s) — restart via /daemon", daemonSt.Endpoint.Version, r.opts.ClientVersion)
			}
			checks = append(checks, dChk)
			checks = append(checks, rep.Checks...)

			okCount, warnCount, errCount := 0, 0, 0
			items := make([]widget.ListItem, 0, len(checks))
			for _, chk := range checks {
				switch chk.Status {
				case "ok":
					okCount++
				case "warn":
					warnCount++
				default:
					errCount++
				}
				desc := CleanText(chk.Summary)
				if chk.Detail != "" {
					desc += " · " + CleanText(chk.Detail)
				}
				tag := chk.Status
				if chk.FixCommand != "" && chk.Status != "ok" {
					tag = chk.FixCommand
				}
				items = append(items, widget.ListItem{
					ID:          chk.ID,
					Label:       statusMark(chk.Status) + CleanText(chk.Label),
					Description: desc,
					Tag:         tag,
					Data:        chk,
				})
			}
			d.subtitle = fmt.Sprintf(
				r.tr("%d ok · %d warnings · %d errors", "%d 正常 · %d 警告 · %d 错误"),
				okCount, warnCount, errCount,
			)
			d.list.SetItems(items)
		})
	}()
}
