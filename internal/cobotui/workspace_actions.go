package cobotui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func (r *Root) commandWorktree(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		ctx.ShowToast(r.tr("No active session", "当前没有活跃会话"), scene.ToastWarn)
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" || strings.EqualFold(trimmed, "status") {
		r.openWorktreeManager(ctx)
		return
	}
	fields := strings.Fields(trimmed)
	sub := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	sid := r.state.Snap.Session.ID
	switch sub {
	case "new":
		if r.client == nil {
			ctx.ShowToast(r.tr("Worktree creation requires a connected daemon", "创建 Worktree 需要连接后台守护进程"), scene.ToastWarn)
			return
		}
		ws := r.state.Snap.Session.Workspace
		if r.state.Snap.Session.WorktreeRepo != "" {
			ws = r.state.Snap.Session.WorktreeRepo
		}
		ctx.ShowToast(r.tr("Creating isolated Git worktree session…", "正在创建隔离 Git Worktree 会话…"), scene.ToastInfo)
		go func() {
			s, err := r.client.CreateSession(r.appCtx, ws, rest, r.state.Snap.Session.ProfileID, r.state.Snap.Session.Mode, true)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast(r.tr("Create worktree failed: ", "创建 Worktree 失败：")+CleanText(err.Error()), scene.ToastError)
					return
				}
				r.attachSession(c, s.ID)
				c.ShowToast(r.tr("Switched to worktree: ", "已切换至 Worktree：")+CleanText(s.WorktreeBranch), scene.ToastOK)
			})
		}()
	case "switch":
		r.openWorktreeSwitch(ctx)
	case "merge":
		if r.client == nil {
			return
		}
		ctx.ShowToast(r.tr("Merging worktree…", "正在合并 Worktree…"), scene.ToastInfo)
		go func() {
			summary, err := r.client.MergeWorktree(r.appCtx, sid)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast(r.tr("Merge failed: ", "合并失败：")+err.Error(), scene.ToastError)
					return
				}
				if summary == "" {
					summary = r.tr("Worktree merged", "Worktree 合并完成")
				}
				c.ShowToast(CleanText(summary), scene.ToastOK)
			})
		}()
	case "cleanup", "clean", "delete":
		if r.client == nil {
			return
		}
		go func() {
			sess, err := r.client.CleanupWorktree(r.appCtx, sid)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast(r.tr("Cleanup failed: ", "清理失败：")+err.Error(), scene.ToastError)
					return
				}
				if r.state != nil && r.state.Snap.Session.ID == sid {
					r.state.Snap.Session = sess
					r.state.Version++
				}
				c.ShowToast(r.tr("Worktree cleaned up", "Worktree 已清理"), scene.ToastOK)
			})
		}()
	default:
		ctx.ShowToast(r.tr("Usage: /worktree [status | new [title] | switch | merge | cleanup]", "用法：/worktree [status | new [标题] | switch | merge | cleanup]"), scene.ToastInfo)
	}
}

func (r *Root) openWorktreeManager(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sess := r.state.Snap.Session
	d := newListDialog(r.alloc, r.locale, r.tr("Git Worktree (/worktree)", "Git Worktree 管理 (/worktree)"), r.tr("Enter run action · Esc close", "Enter 执行操作 · Esc 关闭"), 12)
	d.list.LabelWidth = 26
	if sess.WorktreeBranch != "" {
		d.subtitle = r.tr("Active worktree: ", "当前 Worktree：") + CleanText(sess.WorktreeBranch) + " · " + shortHomePath(sess.Workspace)
	} else {
		d.subtitle = r.tr("Current session runs directly in workspace: ", "当前会话直接运行在主工作区：") + shortHomePath(sess.Workspace)
	}
	items := []widget.ListItem{
		{ID: "new", Label: r.tr("New isolated worktree session", "新建隔离 Git Worktree 会话"), Description: r.tr("Create a dedicated Git branch and directory for safe parallel edits", "创建独立 Git 分支与工作目录，避免改动污染主分支"), Tag: "new"},
		{ID: "switch", Label: r.tr("Switch to worktree session", "切换到已有 Worktree 会话"), Description: r.tr("Browse and attach to other active Git worktree sessions", "浏览并切换到其他隔离 Worktree 会话"), Tag: "switch"},
	}
	if sess.WorktreeBranch != "" {
		items = append(items,
			widget.ListItem{ID: "merge", Label: r.tr("Merge worktree into main", "合并当前 Worktree 到主分支"), Description: r.tr("Merge branch ", "合并分支 ") + CleanText(sess.WorktreeBranch), Tag: "merge"},
			widget.ListItem{ID: "cleanup", Label: r.tr("Clean up & remove worktree", "清理并移除当前 Worktree"), Description: r.tr("Remove isolated directory and return session to base repo", "删除隔离目录并将当前会话恢复到主仓库"), Tag: "cleanup"},
		)
	}
	d.list.SetItems(items)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		r.commandWorktree(c, it.ID)
	}
	ctx.PushOverlay(d)
}

func (r *Root) openWorktreeSwitch(ctx *scene.Context) {
	if r.client == nil {
		ctx.ShowToast(r.tr("Requires connected daemon", "需要连接后台守护进程"), scene.ToastWarn)
		return
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Switch Worktree Session", "切换 Worktree 会话"), r.tr("Enter attach · Esc close", "Enter 切换 · Esc 关闭"), 32)
	d.list.EmptyText = r.tr("Loading…", "加载中…")
	ctx.PushOverlay(d)
	go func() {
		sessions, err := r.client.Sessions(r.appCtx, "", "false")
		ctx.Post(func(*scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Load failed: ", "加载失败：") + err.Error()
				return
			}
			curID := ""
			if r.state != nil {
				curID = r.state.Snap.Session.ID
			}
			var items []widget.ListItem
			for _, s := range sessions {
				if strings.TrimSpace(s.WorktreeBranch) == "" {
					continue
				}
				tag := CleanText(s.WorktreeBranch)
				if s.ID == curID {
					tag = r.tr("● current · ", "● 当前 · ") + tag
				}
				items = append(items, widget.ListItem{
					ID:          s.ID,
					Label:       CleanText(s.Title),
					Description: shortHomePath(s.Workspace),
					Tag:         tag,
					Data:        s,
				})
			}
			d.list.EmptyText = r.tr("No active worktree sessions (use /worktree new)", "暂无活跃 Worktree 会话（可用 /worktree new 新建）")
			d.list.SetItems(items)
		})
	}()
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		s := it.Data.(app.Session)
		c.PopOverlay(false)
		r.attachSession(c, s.ID)
	}
}

func (r *Root) commandRewind(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		r.openRewind(ctx)
		return
	}
	fields := strings.Fields(trimmed)
	switch strings.ToLower(fields[0]) {
	case "files":
		req := app.RewindRequest{Target: "files", Scope: "turn"}
		if len(fields) > 1 {
			req.Scope = "run"
			req.RunID = fields[1]
		}
		r.execRewind(ctx, req)
	case "conversation", "chat":
		req := app.RewindRequest{Target: "conversation"}
		if len(fields) > 1 {
			if seq, err := strconv.ParseInt(fields[1], 10, 64); err == nil && seq >= 0 {
				req.ThroughSeq = seq
			} else {
				req.RunID = fields[1]
			}
		}
		r.execRewind(ctx, req)
	case "both":
		req := app.RewindRequest{Target: "both", Scope: "turn"}
		if len(fields) > 1 {
			req.Scope = "run"
			req.RunID = fields[1]
		}
		r.execRewind(ctx, req)
	default:
		r.execRewind(ctx, app.RewindRequest{Target: "both", Scope: "run", RunID: fields[0]})
	}
}

func (r *Root) execRewind(ctx *scene.Context, req app.RewindRequest) {
	if r.state == nil || !r.state.Loaded || r.client == nil {
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		res, err := r.client.Rewind(r.appCtx, sid, req)
		var freshSnap *app.Snapshot
		if err == nil && res.DeletedMessages > 0 {
			if snap, sErr := r.client.Snapshot(r.appCtx, sid); sErr == nil {
				freshSnap = &snap
			}
		}
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Rewind failed: ", "回滚失败：")+CleanText(err.Error()), scene.ToastError)
				return
			}
			if freshSnap != nil && r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap = *freshSnap
				r.state.Version++
				r.state.MetaVersion++
				r.projValid = false
			}
			if strings.TrimSpace(res.RestoredPrompt) != "" && r.composer.Buf.Empty() {
				r.composer.Buf.SetText(res.RestoredPrompt)
			}
			c.ShowToast(FormatRewindSummaryLoc(r.locale, res), scene.ToastOK)
		})
	}()
}

func (r *Root) runQuickShell(ctx *scene.Context, command string) {
	ws := ""
	if r.state != nil {
		ws = r.state.Snap.Session.Workspace
	}
	tv := newTextViewerOverlay(r.alloc, r.locale, "! "+command, "running…", nil)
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

func (r *Root) openDiff(ctx *scene.Context, focusPath string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	ov := newDiffInspectorOverlay(r.alloc, r.locale, nil, 0, r.splitDiff, func(sp bool) {
		r.splitDiff = sp
		r.prefs.SplitDiff = boolPtr(sp)
		r.shell.Transcript().SetSplitDiff(sp)
		r.persistDaemonPrefs(ctx, map[string]any{"ui.splitDiff": sp})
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
	d := newListDialog(r.alloc, r.locale, r.tr("Tool Call Logs", "工具调用日志"), r.tr("↑↓ select · Enter inspect output · Esc close", "↑↓ 选择 · Enter 查看完整输出 · Esc 关闭"), 64)
	d.list.EmptyText = r.tr("No tool calls in this session", "当前会话暂无工具调用记录")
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
		tag := localizeToolStateLoc(r.locale, rec.State)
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

func (r *Root) toolDisplayTitle(callID string) string {
	if r.state == nil {
		return callID
	}
	var toolName string
	var args map[string]any
	for _, m := range r.state.Snap.Messages {
		for _, c := range m.Calls {
			if c.ID == callID {
				toolName = c.Name
				args = decodeArgs(c.Args)
				break
			}
		}
		if toolName != "" {
			break
		}
	}
	if toolName == "" {
		if rec := r.state.ToolByID(callID); rec != nil {
			toolName = rec.Name
		}
	}
	if toolName == "" {
		return singleLineSnippet(callID, 16)
	}
	desc := r.tools.Describe(toolrender.CallInfo{Name: toolName, Args: args})
	if desc == "" || desc == toolName {
		return toolName
	}
	return toolName + " · " + singleLineSnippet(desc, 52)
}

func (r *Root) openToolLog(ctx *scene.Context, callID string) {
	if r.state == nil {
		return
	}
	tv := newTextViewerOverlay(r.alloc, r.locale, r.tr("Tool Output · ", "工具输出 · ")+r.toolDisplayTitle(callID), "", nil)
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
						tv.meta = r.tr(fmt.Sprintf("%d lines", len(tv.lines)), fmt.Sprintf("%d 行", len(tv.lines)))
						return
					}
				}
				tv.lines = []string{r.tr("Load failed: ", "加载失败：") + err.Error()}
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
				tv.meta = r.tr("truncated", "已截断")
			} else {
				tv.meta = r.tr(fmt.Sprintf("%d lines", len(tv.lines)), fmt.Sprintf("%d 行", len(tv.lines)))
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
										tv.meta = r.tr(fmt.Sprintf("spill tail 2 MiB · @spill/%s", spillName), fmt.Sprintf("溢写尾部 2 MiB · @spill/%s", spillName))
									} else {
										tv.lines = strings.Split(CleanText(strings.TrimRight(string(raw), "\n")), "\n")
										tv.meta = r.tr(fmt.Sprintf("full spill %d lines · @spill/%s", len(tv.lines), spillName), fmt.Sprintf("完整溢写 %d 行 · @spill/%s", len(tv.lines), spillName))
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

func (r *Root) openRewind(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	type rewindItem struct {
		cp         *app.RewindCheckpoint
		throughSeq int64
	}
	sid := r.state.Snap.Session.ID
	d := newListDialog(r.alloc, r.locale, r.tr("Rewind Checkpoints (/rewind)", "回滚检查点 (/rewind)"), r.tr("Enter both · f files only · c conversation only · t latest turn · Esc close", "Enter 文件+对话 · f 仅文件 · c 仅对话 · t 回滚本轮 · Esc 关闭"), 40)
	d.list.LabelWidth = 26
	d.list.EmptyText = r.tr("Loading…", "加载中…")
	hasCheckpoints := false

	trigger := func(c *scene.Context, target string, it widget.ListItem) {
		ri, ok := it.Data.(rewindItem)
		if !ok {
			return
		}
		if (target == "files" || target == "both") && ri.cp == nil {
			if target == "files" {
				c.ShowToast(r.tr("This turn has no file checkpoint; use c to rewind conversation only", "该轮无文件快照，请按 c 仅回退对话"), scene.ToastWarn)
				return
			}
			target = "conversation"
		}
		c.PopOverlay(false)
		req := app.RewindRequest{Target: target}
		if ri.cp != nil {
			req.Scope = "run"
			req.RunID = ri.cp.RunID
		} else {
			req.ThroughSeq = ri.throughSeq
		}
		r.execRewind(c, req)
	}

	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		trigger(c, "both", it)
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "f":
			if it, ok := d.list.Current(); ok {
				trigger(c, "files", it)
			}
			return true
		case "c":
			if it, ok := d.list.Current(); ok {
				trigger(c, "conversation", it)
			}
			return true
		case "t":
			if !hasCheckpoints {
				return true
			}
			c.PopOverlay(false)
			r.execRewind(c, app.RewindRequest{Target: "files", Scope: "turn"})
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	if r.client == nil {
		d.list.EmptyText = r.tr("Rewind requires a connected daemon", "回滚需要连接后台守护进程")
		return
	}
	go func() {
		status, err := r.client.RewindStatus(r.appCtx, sid)
		ctx.Post(func(*scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Load failed: ", "读取失败：") + err.Error()
				return
			}
			cps := status.Checkpoints
			hasCheckpoints = len(cps) != 0
			type userTurnInfo struct {
				seq     int64
				prevSeq int64
				turn    int
				prompt  string
			}
			var userTurns []userTurnInfo
			if r.state != nil {
				cleared := r.state.Snap.ClearedThrough
				var lastSeq int64
				for _, m := range r.state.Snap.Messages {
					if cleared > 0 && m.Seq <= cleared {
						lastSeq = m.Seq
						continue
					}
					if m.Role == "user" {
						userTurns = append(userTurns, userTurnInfo{
							seq:     m.Seq,
							prevSeq: lastSeq,
							turn:    len(userTurns) + 1,
							prompt:  singleLineSnippet(CleanText(m.Text), 200),
						})
					}
					lastSeq = m.Seq
				}
			}
			var items []widget.ListItem
			usedTurns := make(map[int]bool)
			for i := len(cps) - 1; i >= 0; i-- {
				cp := cps[i]
				cpCopy := cp
				turnLabel := cp.Turn
				desc := ""
				for j := len(userTurns) - 1; j >= 0; j-- {
					if cp.Seq == 0 || userTurns[j].seq <= cp.Seq {
						turnLabel = userTurns[j].turn
						desc = userTurns[j].prompt
						usedTurns[userTurns[j].turn] = true
						break
					}
				}
				if desc == "" {
					desc = r.tr("Workspace file & conversation checkpoint", "工作区文件与对话检查点")
				}
				items = append(items, widget.ListItem{
					ID:          fmt.Sprintf("cp:%d", cp.ID),
					Label:       r.tr(fmt.Sprintf("Checkpoint #%d · Turn %d", cp.ID, max(1, turnLabel)), fmt.Sprintf("检查点 #%d · 第 %d 轮", cp.ID, max(1, turnLabel))),
					Description: desc,
					Tag:         formatLocalTimestampLoc(r.locale, cp.Created),
					Data:        rewindItem{cp: &cpCopy},
				})
			}
			// Also include user turns without file checkpoints so conversation-only rewind always works.
			for i := len(userTurns) - 1; i >= 0; i-- {
				ut := userTurns[i]
				if usedTurns[ut.turn] {
					continue
				}
				items = append(items, widget.ListItem{
					ID:          fmt.Sprintf("turn:%d", ut.seq),
					Label:       r.tr(fmt.Sprintf("Turn #%02d (chat only)", ut.turn), fmt.Sprintf("第 #%02d 轮（仅对话）", ut.turn)),
					Description: ut.prompt,
					Tag:         r.tr("chat", "对话"),
					Data:        rewindItem{throughSeq: ut.prevSeq},
				})
			}
			if len(items) == 0 {
				switch status.State {
				case "unsupported":
					d.list.EmptyText = r.tr("No turns or Git checkpoints in this session", "当前会话暂无可回滚记录或 Git 检查点")
				case "disabled":
					d.list.EmptyText = r.tr("Git snapshots disabled and no turns to rewind", "项目已关闭 Git 快照且暂无可回退轮次")
				default:
					d.list.EmptyText = r.tr("No restorable checkpoints or turns in this session", "当前会话暂无可回滚检查点或对话轮次")
				}
			}
			d.list.SetItems(items)
		})
	}()
}
