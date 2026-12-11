package cobotui

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func (r *Root) execReload(ctx *scene.Context) {
	if r.client == nil {
		ctx.ShowToast(r.tr("Hot reload unavailable in offline demo", "离线模式无法热重载"), scene.ToastWarn)
		return
	}
	ws, sid := "", ""
	if r.state != nil && r.state.Loaded {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	ctx.ShowToastKey("reload", r.tr("Reloading config, skills, extensions, and roles…", "正在热重载配置、Skills、扩展与角色…"), scene.ToastInfo)
	go func() {
		res, err := r.client.Reload(r.appCtx, ws, sid)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToastKey("reload", r.tr("Reload failed: ", "热重载失败：")+err.Error(), scene.ToastError)
				return
			}
			go r.refreshSessionMeta(r.appCtx, c, sid, ws)
			msg := r.tr(
				fmt.Sprintf("Reloaded: %d skills · %d ext · %d roles · %d MCP", res.Skills, res.Extensions, res.CustomAgents, res.MCPServers),
				fmt.Sprintf("已热重载：%d skills · %d ext · %d roles · %d MCP", res.Skills, res.Extensions, res.CustomAgents, res.MCPServers),
			)
			c.ShowToastKey("reload", msg, scene.ToastOK)
		})
	}()
}

func (r *Root) openTriggers(ctx *scene.Context, arg string) {
	if r.client == nil {
		ctx.ShowToast(r.tr("Triggers unavailable in offline demo", "离线模式无法管理触发器"), scene.ToastWarn)
		return
	}
	fields := strings.Fields(strings.TrimSpace(arg))
	if len(fields) >= 2 && fields[0] == "run" {
		id := fields[1]
		ctx.ShowToastKey("preflight", r.tr("Running zero-token preflight check…", "正在执行零 token 预检…"), scene.ToastInfo)
		go func() {
			res, err := r.client.RunTriggerNow(r.appCtx, id)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToastKey("preflight", r.tr("Preflight failed: ", "执行失败：")+err.Error(), scene.ToastError)
					return
				}
				switch res.Status {
				case "skipped":
					c.ShowToastKey("preflight", r.tr("No change detected — skipped (0 tokens)", "预检无变化，已跳过（0 token）"), scene.ToastInfo)
				case "fired":
					c.ShowToastKey("preflight", r.tr("Preflight matched — started run "+res.RunID, "预检命中，已启动 Run "+res.RunID), scene.ToastOK)
				case "budget_blocked":
					c.ShowToastKey("preflight", r.tr("Daily budget reached — trigger skipped", "已达每日费用上限，跳过触发"), scene.ToastWarn)
				default:
					c.ShowToastKey("preflight", r.tr("Preflight error: ", "预检异常：")+CleanText(res.Error), scene.ToastError)
				}
			})
		}()
		return
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Scheduled Triggers (/triggers)", "定时触发器 (/triggers)"), r.tr("Enter preflight · n new · Space toggle · x delete · Esc close", "Enter 预检 · n 新建 · Space 启停 · x 删除 · Esc 关闭"), 32)
	d.list.EmptyText = r.tr("Loading…", "加载中…")

	var reload func()
	openCreate := func(c *scene.Context) {
		ws := r.opts.Workspace
		if r.state != nil && strings.TrimSpace(r.state.Snap.Session.Workspace) != "" {
			ws = r.state.Snap.Session.Workspace
		}
		fm := widget.NewForm(r.tr("New Scheduled Trigger", "新建定时触发器"), []*widget.FormField{
			{Name: "name", Label: r.tr("Name", "名称"), Kind: widget.FieldText, Placeholder: "ci-watch"},
			{Name: "schedule", Label: r.tr("Cron schedule", "Cron 计划"), Kind: widget.FieldText, Value: "*/15 * * * *"},
			{Name: "preflight", Label: r.tr("Preflight cmd", "预检命令（0 token）"), Kind: widget.FieldText, Placeholder: r.tr("Optional shell command (non-empty stdout triggers)", "可选 Shell 命令（有输出且 exit 0 才触发）")},
			{Name: "prompt", Label: r.tr("Prompt", "触发指令"), Kind: widget.FieldText, Placeholder: r.tr("Task prompt for the agent…", "触发后发给 Agent 的任务指令…")},
			{Name: "mode", Label: r.tr("Permission", "权限模式"), Kind: widget.FieldEnum, Value: "workspace-write", Options: []string{"workspace-write", "read-only", "full-access"}},
		})
		fm.Locale = r.locale
		fm.OnCancel = func(cc *scene.Context) { cc.PopOverlay(true) }
		fm.OnSave = func(cc *scene.Context, vals map[string]string) {
			in := app.TriggerInput{
				Name:         strings.TrimSpace(vals["name"]),
				Workspace:    ws,
				Schedule:     strings.TrimSpace(vals["schedule"]),
				PreflightCmd: strings.TrimSpace(vals["preflight"]),
				Prompt:       strings.TrimSpace(vals["prompt"]),
				Mode:         strings.TrimSpace(vals["mode"]),
			}
			if in.Name == "" || in.Schedule == "" || in.Prompt == "" {
				fm.Error = r.tr("Name, schedule, and prompt are required", "名称、Cron 计划和触发指令均为必填")
				return
			}
			fm.Working = true
			fm.Error = ""
			go func() {
				created, err := r.client.CreateTrigger(r.appCtx, in)
				cc.Post(func(uc *scene.Context) {
					fm.Working = false
					if err != nil {
						fm.Error = CleanText(err.Error())
						return
					}
					uc.PopOverlay(false)
					uc.ShowToast(r.tr("Created trigger: ", "已创建触发器：")+CleanText(created.Name), scene.ToastOK)
					reload()
				})
			}()
		}
		c.PushOverlay(&formDialog{
			form:   fm,
			footer: r.tr("↑↓ move · ←→ permission · ^S save · Esc cancel", "↑↓ 移动 · ←→ 切换权限 · ^S 保存 · Esc 取消"),
			hitID:  r.alloc.One(),
		})
	}

	reload = func() {
		go func() {
			items, err := r.client.Triggers(r.appCtx)
			ctx.Post(func(*scene.Context) {
				if err != nil {
					d.list.EmptyText = r.tr("Load failed: ", "读取失败：") + err.Error()
					d.list.SetItems(nil)
					return
				}
				d.list.EmptyText = r.tr("No scheduled triggers yet (press n to create)", "暂无定时触发器（按 n 新建）")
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
						desc += " · preflight: " + singleLineSnippet(CleanText(tr.PreflightCmd), 160)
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
			})
		}()
	}

	d.list.OnConfirm = func(cc *scene.Context, _ int, it widget.ListItem) {
		tr, ok := it.Data.(app.Trigger)
		if !ok {
			return
		}
		cc.PopOverlay(false)
		r.openTriggers(cc, "run "+tr.ID)
	}
	d.onKey = func(cc *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "n":
			openCreate(cc)
			return true
		case " ":
			if it, ok := d.list.Current(); ok {
				if tr, ok := it.Data.(app.Trigger); ok {
					next := !tr.Enabled
					go func() {
						_, err := r.client.UpdateTrigger(r.appCtx, tr.ID, app.TriggerPatch{Enabled: &next})
						cc.Post(func(uc *scene.Context) {
							if err != nil {
								uc.ShowToast(r.tr("Toggle failed: ", "切换失败：")+CleanText(err.Error()), scene.ToastError)
								return
							}
							reload()
						})
					}()
				}
			}
			return true
		case "x":
			if it, ok := d.list.Current(); ok {
				if tr, ok := it.Data.(app.Trigger); ok {
					go func() {
						err := r.client.DeleteTrigger(r.appCtx, tr.ID)
						cc.Post(func(uc *scene.Context) {
							if err != nil {
								uc.ShowToast(r.tr("Delete failed: ", "删除失败：")+CleanText(err.Error()), scene.ToastError)
								return
							}
							uc.ShowToast(r.tr("Deleted trigger: ", "已删除触发器：")+CleanText(tr.Name), scene.ToastInfo)
							reload()
						})
					}()
				}
			}
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	reload()
}

func (r *Root) openMCP(ctx *scene.Context) {
	ws, sid := "", ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, r.locale, r.tr("MCP Servers & Health", "MCP 服务与健康状态"), r.tr("Enter toggle · l OAuth · r refresh · Esc close", "Enter 启停 · l OAuth · r 刷新 · Esc 关闭"), 32)
	d.list.EmptyText = r.tr("Loading…", "加载中…")

	var servers []app.MCPServer
	healthMap := map[string]app.MCPServerStatus{}
	renderList := func() {
		d.list.EmptyText = r.tr("No MCP servers configured", "未配置 MCP 服务")
		items := make([]widget.ListItem, len(servers))
		for i, s := range servers {
			enabled := s.Enabled == nil || *s.Enabled
			desc := s.Command
			if s.URL != "" {
				desc = s.URL
			}
			tag := r.tr("○ disabled", "○ 已禁用")
			if enabled {
				tag = r.tr("● enabled", "● 已启用")
				if st, ok := healthMap[s.Name]; ok {
					if st.Healthy {
						tag = fmt.Sprintf("● %d tools · %dms", len(st.Tools), st.LatencyMs)
					} else {
						tag = r.tr("✕ error", "✕ 异常")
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
					d.list.EmptyText = r.tr("Load failed: ", "读取失败：") + err.Error()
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
			_, err := r.client.UpdateMCPServer(r.appCtx, s.Name, !enabled)
			c.Post(func(uc *scene.Context) {
				if err != nil {
					uc.ShowToast(r.tr("Toggle failed: ", "切换失败：")+err.Error(), scene.ToastError)
					return
				}
				reload(true)
			})
		}()
	}
	login := func(c *scene.Context) {
		it, ok := d.list.Current()
		if !ok {
			return
		}
		s := it.Data.(app.MCPServer)
		if strings.TrimSpace(s.URL) == "" {
			c.ShowToast(r.tr("Browser OAuth is only supported for remote HTTP MCP servers", "仅远程 HTTP MCP 服务支持浏览器 OAuth 登录"), scene.ToastInfo)
			return
		}
		c.ShowToastKey("oauth", r.tr("Starting OAuth sign-in for "+s.Name+"…", "正在启动 "+s.Name+" OAuth 登录…"), scene.ToastInfo)
		go func() {
			sctx, cancel := context.WithTimeout(r.appCtx, 20*time.Second)
			started, err := r.client.StartMCPOAuth(sctx, ws, sid, s.Name)
			cancel()
			if err != nil {
				c.Post(func(uc *scene.Context) { uc.ShowToastKey("oauth", r.tr("OAuth start failed: ", "OAuth 启动失败：")+err.Error(), scene.ToastError) })
				return
			}
			_ = launchBrowser(started.AuthURL)
			c.Post(func(uc *scene.Context) { uc.ShowToastKey("oauth", r.tr("Finish "+s.Name+" authorization in browser…", "请在浏览器完成 "+s.Name+" 授权…"), scene.ToastInfo) })
			wctx, wcancel := context.WithTimeout(r.appCtx, 3*time.Minute)
			st, werr := r.client.WaitMCPOAuth(wctx, s.Name, started.State)
			wcancel()
			c.Post(func(uc *scene.Context) {
				if werr != nil {
					uc.ShowToastKey("oauth", r.tr("OAuth wait failed: ", "OAuth 等待失败：")+werr.Error(), scene.ToastError)
					return
				}
				if st.Status != "completed" {
					uc.ShowToastKey("oauth", r.tr("OAuth incomplete: ", "OAuth 未完成：")+st.Error, scene.ToastError)
					return
				}
				uc.ShowToastKey("oauth", r.tr("Completed OAuth sign-in for "+s.Name, "已完成 "+s.Name+" OAuth 授权"), scene.ToastOK)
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
			if ev.Text == "l" {
				login(c)
				return true
			}
			if ev.Text == "r" {
				c.ShowToastKey("mcp-health", r.tr("Checking MCP health…", "正在检查 MCP 健康状态…"), scene.ToastInfo)
				reload(true)
				return true
			}
		}
		return false
	}
	ctx.PushOverlay(d)
	reload(true)
}

func launchBrowser(raw string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", raw)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", raw)
	default:
		cmd = exec.Command("xdg-open", raw)
	}
	return cmd.Start()
}

func (r *Root) openExtensions(ctx *scene.Context) {
	ws, sid := "", ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
		sid = r.state.Snap.Session.ID
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Extensions & Hooks (/extensions)", "本地扩展与 Hooks (/extensions)"), r.tr("↑↓ browse · r reload · Esc close", "↑↓ 浏览 · r 热重载 · Esc 关闭"), 32)
	d.list.EmptyText = r.tr("No local extensions loaded", "未加载本地扩展")
	fill := func(exts []app.ExtensionInfo) {
		items := make([]widget.ListItem, len(exts))
		for i, e := range exts {
			tag := fmt.Sprintf("%d tools · %d cmds · %d hooks", len(e.Tools), len(e.Commands), len(e.Hooks))
			if !e.Enabled {
				tag = r.tr("disabled", "已禁用")
			}
			desc := CleanText(e.Description)
			var details []string
			if len(e.Tools) > 0 {
				details = append(details, "tools: "+strings.Join(e.Tools, ", "))
			}
			if len(e.Commands) > 0 {
				names := make([]string, len(e.Commands))
				for j, c := range e.Commands {
					names[j] = c.Name
				}
				details = append(details, "cmds: "+strings.Join(names, ", "))
			}
			if len(e.Hooks) > 0 {
				details = append(details, "hooks: "+strings.Join(e.Hooks, ", "))
			}
			if len(details) > 0 {
				if desc != "" {
					desc += " · " + strings.Join(details, " · ")
				} else {
					desc = strings.Join(details, " · ")
				}
			}
			items[i] = widget.ListItem{ID: e.Name, Label: CleanText(e.Name), Description: desc, Tag: tag}
		}
		d.list.SetItems(items)
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "r" {
			c.PopOverlay(false)
			r.execReload(c)
			return true
		}
		return false
	}
	fill(r.extensions)
	ctx.PushOverlay(d)
	if r.client == nil {
		return
	}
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
