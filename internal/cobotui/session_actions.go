package cobotui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func (r *Root) execFork(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		d := newListDialog(r.alloc, r.locale, r.tr("Fork Session (/fork)", "分叉会话 (/fork)"), r.tr("Enter confirm · Esc close", "Enter 确认 · Esc 关闭"), 18)
		d.list.SetItems([]widget.ListItem{
			{ID: "conv", Label: r.tr("Fork conversation", "仅分叉对话"), Description: r.tr("Share current workspace directory and branch chat", "共享当前工作区目录，立即开启新对话分支"), Tag: "/fork"},
			{ID: "wt", Label: r.tr("Fork + Git Worktree", "分叉对话 + 独立 Git Worktree"), Description: r.tr("Create an isolated branch & worktree for clean edits", "同时创建隔离分支与工作树，文件改动互不污染"), Tag: "--worktree"},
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
				ctx.ShowToast(r.tr("Usage: /fork [seq] [--worktree] [--branch name]", "用法：/fork [消息序号] [--worktree] [--branch 名称]"), scene.ToastWarn)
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
				ctx.ShowToast(r.tr("Usage: /fork [seq] [--worktree] [--branch name]", "用法：/fork [消息序号] [--worktree] [--branch 名称]"), scene.ToastWarn)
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
		ctx.ShowToast(r.tr("Creating isolated worktree and forking session…", "正在创建独立 Worktree 并分叉会话…"), scene.ToastInfo)
	}
	go func() {
		forked, err := r.client.ForkSessionWithOptions(r.appCtx, sid, seq, "", worktree, branch)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Fork failed: ", "分叉失败：")+err.Error(), scene.ToastError)
				return
			}
			if forked.WorktreeBranch != "" {
				c.ShowToast(r.tr("Forked to worktree: ", "已分叉到 Worktree：")+CleanText(forked.WorktreeBranch), scene.ToastOK)
			} else {
				c.ShowToast(r.tr("Forked session: ", "已分叉新会话：")+CleanText(forked.Title), scene.ToastOK)
			}
			r.attachSession(c, forked.ID)
		})
	}()
}

func (r *Root) execNewSession(ctx *scene.Context, title string) {
	if r.client == nil {
		ctx.ShowToast(r.tr("Offline preview mode · run `cobo` to connect to daemon", "离线预览模式 · 运行 cobo 连接真实后台"), scene.ToastInfo)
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
				c.ShowToast(r.tr("Failed to create session: ", "新建会话失败：")+err.Error(), scene.ToastError)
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
			c.ShowToast(r.tr("Switched to new session: ", "已切换至新会话：")+CleanText(created.Title), scene.ToastOK)
		})
	}()
}

func (r *Root) openSessions(ctx *scene.Context) {
	archived := "false"
	d := newListDialog(r.alloc, r.locale, r.tr("Sessions", "会话列表"), r.tr("Enter switch · n new · w worktree · a archive view · x archive", "Enter 切换 · n 新建 · w Worktree · a 归档视图 · x 归档/恢复"), 64)
	d.list.EmptyText = r.tr("Loading…", "加载中…")

	reload := func() {
		go func() {
			items, err := r.client.Sessions(r.appCtx, "", archived)
			ctx.Post(func(*scene.Context) {
				if err != nil {
					d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + err.Error()
					d.list.SetItems(nil)
					return
				}
				if archived == "true" {
					d.title = r.tr("Sessions (Archived)", "会话列表（已归档）")
				} else {
					d.title = r.tr("Sessions", "会话列表")
				}
				d.list.EmptyText = r.tr("No sessions yet (press n to create)", "暂无会话（按 n 新建）")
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
						tag = r.tr("● current", "● 当前")
					}
					title := CleanText(s.Title)
					wsBase := filepath.Base(s.Workspace)
					desc := wsBase
					if ts := formatLocalTimestampLoc(r.locale, s.Created); ts != "" {
						if title == wsBase {
							desc = ts
						} else {
							desc = wsBase + " · " + ts
						}
					}
					listItems[i] = widget.ListItem{
						ID:          s.ID,
						Label:       title,
						Description: desc,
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
					uc.ShowToast(r.tr("Failed to create session: ", "新建会话失败：")+err.Error(), scene.ToastError)
					return
				}
				uc.PopOverlay(false)
				r.attachSession(uc, s.ID)
				uc.ShowToast(r.tr("Created session: ", "已新建会话：")+CleanText(s.Title), scene.ToastOK)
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
							uc.ShowToast(r.tr("Action failed: ", "操作失败：")+err.Error(), scene.ToastError)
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
