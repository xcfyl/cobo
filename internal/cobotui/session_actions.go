package cobotui

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func (r *Root) execClearSession(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	if r.client == nil {
		var maxSeq int64
		for _, m := range r.state.Snap.Messages {
			if m.Seq > maxSeq {
				maxSeq = m.Seq
			}
		}
		r.state.Snap.ClearedThrough = maxSeq
		r.state.Snap.Todos = nil
		r.state.Rewound = nil
		r.state.Version++
		r.state.MetaVersion++
		r.shell.Transcript().ScrollToBottom()
		ctx.ShowToast(r.tr("Context cleared (preview)", "上下文已清空（预览模式）"), scene.ToastOK)
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		res, err := r.client.ClearSession(r.appCtx, sid)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Clear failed: ", "清空上下文失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.ClearedThrough = res.ClearedThrough
				r.state.Snap.Todos = nil
				r.state.Rewound = nil
				r.state.Version++
				r.state.MetaVersion++
			}
			r.attachments = nil
			r.syncComposerAttachments()
			r.composer.SteerMode = false
			r.shell.Transcript().ScrollToBottom()
			c.ShowToast(r.tr("Context cleared · session, model & worktree preserved", "上下文已清空 · 保留当前会话、模型与 Worktree"), scene.ToastOK)
		})
	}()
}

func (r *Root) commandRename(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	sid := r.state.Snap.Session.ID
	title := strings.TrimSpace(arg)
	if title != "" {
		r.applySessionRename(ctx, sid, title, nil)
		return
	}
	r.openRenameForm(ctx, sid, CleanText(r.state.Snap.Session.Title), nil)
}

func (r *Root) openRenameForm(ctx *scene.Context, sid, currentTitle string, onDone func(*scene.Context)) {
	fm := widget.NewForm(r.tr("Rename Session (/rename)", "重命名会话 (/rename)"), []*widget.FormField{
		{Name: "title", Label: r.tr("Title", "标题"), Kind: widget.FieldText, Value: currentTitle, Placeholder: r.tr("Enter session title…", "输入新的会话标题…")},
	})
	fm.Locale = r.locale
	fm.OnCancel = func(c *scene.Context) { c.PopOverlay(true) }
	fm.OnSave = func(c *scene.Context, vals map[string]string) {
		next := strings.TrimSpace(vals["title"])
		if next == "" {
			fm.Error = r.tr("Title cannot be empty", "标题不能为空")
			return
		}
		c.PopOverlay(false)
		r.applySessionRename(c, sid, next, onDone)
	}
	ctx.PushOverlay(&formDialog{
		form:   fm,
		footer: r.tr("Enter save · Esc cancel", "Enter 保存 · Esc 取消"),
		hitID:  r.alloc.One(),
	})
}

func (r *Root) applySessionRename(ctx *scene.Context, sid, title string, onDone func(*scene.Context)) {
	updateLocalTitle := func(nextTitle string) {
		if r.state != nil && r.state.Snap.Session.ID == sid {
			r.state.Snap.Session.Title = nextTitle
			r.state.Version++
		}
		changedRecent := false
		for i := range r.recentSessions {
			if r.recentSessions[i].ID == sid {
				r.recentSessions[i].Title = nextTitle
				changedRecent = true
			}
		}
		if changedRecent {
			r.syncRecentSignal()
		}
	}
	if r.client == nil {
		updateLocalTitle(title)
		ctx.ShowToast(r.tr("Renamed session: ", "已重命名会话：")+CleanText(title), scene.ToastOK)
		if onDone != nil {
			onDone(ctx)
		}
		return
	}
	go func() {
		updated, err := r.client.UpdateSession(r.appCtx, sid, &title, nil)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Rename failed: ", "重命名失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			updateLocalTitle(updated.Title)
			c.ShowToast(r.tr("Renamed session: ", "已重命名会话：")+CleanText(updated.Title), scene.ToastOK)
			if onDone != nil {
				onDone(c)
			}
		})
	}()
}

func (r *Root) formatSessionMarkdown() string {
	if r.state == nil {
		return ""
	}
	s := r.state.Snap.Session
	var sb strings.Builder
	title := strings.TrimSpace(CleanText(s.Title))
	if title == "" {
		title = "Cobo Session"
	}
	sb.WriteString("# " + title + "\n\n")
	sb.WriteString("- **Session ID**: `" + s.ID + "`\n")
	if s.Workspace != "" {
		sb.WriteString("- **Workspace**: `" + s.Workspace + "`\n")
	}
	if s.WorktreeBranch != "" {
		sb.WriteString("- **Worktree Branch**: `" + s.WorktreeBranch + "`\n")
	}
	if m := r.activeModelName(); m != "" {
		sb.WriteString("- **Model**: `" + m + "`\n")
	}
	if s.Mode != "" {
		sb.WriteString("- **Permission**: `" + s.Mode + "`\n")
	}
	if s.Effort != "" {
		sb.WriteString("- **Effort**: `" + s.Effort + "`\n")
	}
	if strings.TrimSpace(s.Goal) != "" {
		sb.WriteString("- **Goal**: " + CleanText(s.Goal) + "\n")
	}
	sb.WriteString("- **Exported**: " + time.Now().Format(time.RFC3339) + "\n\n---\n\n")

	cleared := r.state.Snap.ClearedThrough
	turn := 0
	for _, m := range r.state.Snap.Messages {
		if cleared > 0 && m.Seq <= cleared {
			continue
		}
		switch m.Role {
		case "user":
			turn++
			txt := strings.TrimSpace(CleanText(m.Text))
			if txt == "" {
				continue
			}
			sb.WriteString(fmt.Sprintf("## User (Turn %d)\n\n%s\n\n", turn, txt))
		case "assistant":
			txt := strings.TrimSpace(CleanText(m.Text))
			if txt != "" {
				sb.WriteString("## Assistant\n\n" + txt + "\n\n")
			}
			if len(m.Calls) > 0 {
				var names []string
				for _, cl := range m.Calls {
					names = append(names, "`"+cl.Name+"`")
				}
				sb.WriteString("> Tools called: " + strings.Join(names, ", ") + "\n\n")
			}
		}
	}
	return sb.String()
}

func (r *Root) commandExport(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session to export", "当前没有可导出的活跃会话"), scene.ToastWarn)
		return
	}
	md := r.formatSessionMarkdown()
	ws := r.state.Snap.Session.Workspace
	if ws == "" {
		ws = r.opts.Workspace
	}
	writePath := func(c *scene.Context, rawPath string) {
		p := strings.TrimSpace(rawPath)
		if strings.HasPrefix(p, "~/") {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, p[2:])
			}
		}
		if !filepath.IsAbs(p) && ws != "" {
			p = filepath.Join(ws, p)
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			c.ShowToast(r.tr("Export failed: ", "导出失败：")+err.Error(), scene.ToastError)
			return
		}
		if err := os.WriteFile(p, []byte(md), 0o644); err != nil {
			c.ShowToast(r.tr("Export failed: ", "导出失败：")+err.Error(), scene.ToastError)
			return
		}
		c.ShowToast(r.tr("Exported transcript to ", "已导出会话记录至 ")+shortHomePath(p), scene.ToastOK)
	}
	if p := strings.TrimSpace(arg); p != "" {
		writePath(ctx, p)
		return
	}
	defaultName := fmt.Sprintf("cobo-session-%s.md", time.Now().Format("20060102-150405"))
	d := newListDialog(r.alloc, r.locale, r.tr("Export Transcript (/export)", "导出会话记录 (/export)"), r.tr("Enter confirm · Esc close", "Enter 确认 · Esc 关闭"), 8)
	d.list.LabelWidth = 26
	d.list.SetItems([]widget.ListItem{
		{ID: "file", Label: r.tr("Save to Markdown file", "保存为 Markdown 文件"), Description: defaultName, Tag: "file"},
		{ID: "clip", Label: r.tr("Copy Markdown to clipboard", "复制 Markdown 到剪贴板"), Description: fmt.Sprintf("%d chars", len([]rune(md))), Tag: "clipboard"},
	})
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		if it.ID == "clip" {
			method := c.Copy(md)
			if method == "" {
				method = "buffer"
			}
			c.ShowToast(r.tr("Copied session Markdown ("+method+")", "已复制会话 Markdown（"+method+"）"), scene.ToastOK)
			return
		}
		writePath(c, defaultName)
	}
	ctx.PushOverlay(d)
}

func (r *Root) execFork(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		type forkTarget struct {
			seq      int64
			worktree bool
		}
		d := newListDialog(r.alloc, r.locale, r.tr("Fork Session (/fork)", "分叉会话 (/fork)"), r.tr("Enter fork · w fork + worktree · Esc close", "Enter 分叉 · w 分叉到 Worktree · Esc 关闭"), 32)
		d.list.LabelWidth = 24
		items := []widget.ListItem{
			{ID: "conv", Label: r.tr("Fork conversation", "分叉当前对话"), Description: r.tr("Share current workspace directory and branch chat", "共享当前工作区目录，立即开启新对话分支"), Tag: "/fork", Data: forkTarget{seq: 0, worktree: false}},
			{ID: "wt", Label: r.tr("Fork + Git Worktree", "分叉 + Git Worktree"), Description: r.tr("Create an isolated branch & worktree for clean edits", "同时创建隔离分支与工作树，文件改动互不污染"), Tag: "--worktree", Data: forkTarget{seq: 0, worktree: true}},
		}
		cleared := r.state.Snap.ClearedThrough
		type turnItem struct {
			turn   int
			seq    int64
			prompt string
		}
		var turns []turnItem
		for _, m := range r.state.Snap.Messages {
			if cleared > 0 && m.Seq <= cleared {
				continue
			}
			if m.Role == "user" {
				turns = append(turns, turnItem{
					turn:   len(turns) + 1,
					seq:    m.Seq,
					prompt: singleLineSnippet(CleanText(m.Text), 180),
				})
			}
		}
		for i := len(turns) - 1; i >= 0; i-- {
			t := turns[i]
			items = append(items, widget.ListItem{
				ID:          fmt.Sprintf("turn:%d", t.seq),
				Label:       r.tr(fmt.Sprintf("From Turn #%02d", t.turn), fmt.Sprintf("从第 #%02d 轮分叉", t.turn)),
				Description: t.prompt,
				Tag:         fmt.Sprintf("seq %d", t.seq),
				Data:        forkTarget{seq: t.seq, worktree: false},
			})
		}
		d.list.SetItems(items)
		d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
			ft := it.Data.(forkTarget)
			c.PopOverlay(false)
			r.runFork(c, ft.seq, ft.worktree, "")
		}
		d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
			if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "w" {
				if it, ok := d.list.Current(); ok {
					ft := it.Data.(forkTarget)
					c.PopOverlay(false)
					r.runFork(c, ft.seq, true, "")
					return true
				}
			}
			return false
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
	r.openSessionsWithQuery(ctx, "")
}

func (r *Root) openSessionsWithQuery(ctx *scene.Context, query string) {
	archived := "false"
	query = strings.TrimSpace(query)
	baseTitle := r.tr("Sessions", "会话列表")
	if query != "" {
		baseTitle = r.tr("Sessions · ", "会话列表 · ") + query
	}
	d := newListDialog(r.alloc, r.locale, baseTitle, r.tr("Enter switch · n new · r rename · w worktree · a archive · x toggle", "Enter 切换 · n 新建 · r 重命名 · w Worktree · a 归档视图 · x 归档/恢复"), 64)
	d.list.EmptyText = r.tr("Loading…", "加载中…")

	populate := func(items []app.Session) {
		if archived == "true" {
			d.title = r.tr("Sessions (Archived)", "会话列表（已归档）")
		} else {
			d.title = baseTitle
		}
		d.list.EmptyText = r.tr("No sessions found (press n to create)", "未找到会话（按 n 新建）")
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
	}

	reload := func() {
		if r.client == nil {
			var local []app.Session
			if r.state != nil && r.state.Loaded {
				local = append(local, r.state.Snap.Session)
			}
			for _, s := range r.recentSessions {
				if len(local) == 0 || s.ID != local[0].ID {
					local = append(local, s)
				}
			}
			populate(local)
			return
		}
		go func() {
			items, err := r.client.Sessions(r.appCtx, query, archived)
			ctx.Post(func(*scene.Context) {
				if err != nil {
					d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + err.Error()
					d.list.SetItems(nil)
					return
				}
				populate(items)
			})
		}()
	}

	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		s := it.Data.(app.Session)
		c.PopOverlay(false)
		if r.client != nil {
			r.attachSession(c, s.ID)
		}
	}
	createNew := func(c *scene.Context, worktree bool) {
		if r.client == nil {
			c.ShowToast(r.tr("Offline preview mode · run `cobo` to connect to daemon", "离线预览模式 · 运行 cobo 连接真实后台"), scene.ToastInfo)
			return
		}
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
		case "r":
			if it, ok := d.list.Current(); ok {
				s := it.Data.(app.Session)
				r.openRenameForm(c, s.ID, CleanText(s.Title), func(*scene.Context) { reload() })
			}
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
			if r.client == nil {
				c.ShowToast(r.tr("Offline preview mode · run `cobo` to connect to daemon", "离线预览模式 · 运行 cobo 连接真实后台"), scene.ToastInfo)
				return true
			}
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
