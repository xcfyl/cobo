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
	go func() {
		items, err := r.client.Triggers(r.appCtx)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Failed to load triggers: ", "读取触发器失败：")+err.Error(), scene.ToastError)
				return
			}
			d := newListDialog(r.alloc, r.locale, r.tr("Scheduled Triggers (/triggers)", "定时触发器 (/triggers)"), r.tr("Enter run preflight · Esc close", "Enter 立即预检 · Esc 关闭"), 26)
			if len(items) == 0 {
				d.list.SetItems([]widget.ListItem{{
					ID:          "empty",
					Label:       r.tr("No scheduled triggers", "暂无定时触发器"),
					Description: r.tr("Example: cobo trigger add --name ci --schedule '*/10 * * * *' --preflight 'git status -s'", "示例：cobo trigger add --name ci --schedule '*/10 * * * *' --preflight 'git status -s'"),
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
			_, err := r.client.ToggleMCPServer(r.appCtx, s.Name, !enabled)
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
	d := newListDialog(r.alloc, r.locale, r.tr("Loaded Extensions", "已加载本地扩展"), r.tr("↑↓ browse · Esc close", "↑↓ 浏览 · Esc 关闭"), 32)
	d.list.EmptyText = r.tr("No local extensions loaded", "未加载本地扩展")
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
