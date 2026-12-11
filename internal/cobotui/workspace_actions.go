package cobotui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

func (r *Root) execWorktree(ctx *scene.Context, arg string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	switch strings.ToLower(arg) {
	case "merge":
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
		go func() {
			sess, err := r.client.CleanupWorktree(r.appCtx, sid)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast(r.tr("Cleanup failed: ", "清理失败：")+err.Error(), scene.ToastError)
					return
				}
				if r.state != nil && r.state.Snap.Session.ID == sid {
					r.state.Snap.Session = sess
				}
				c.ShowToast(r.tr("Worktree cleaned up", "Worktree 已清理"), scene.ToastOK)
			})
		}()
	default:
		ctx.ShowToast(r.tr("Usage: /worktree merge | cleanup", "用法：/worktree merge | cleanup"), scene.ToastInfo)
	}
}

func (r *Root) execUndo(ctx *scene.Context, scope, runID string) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	go func() {
		res, err := r.client.Undo(r.appCtx, sid, scope, runID)
		ctx.Post(func(c *scene.Context) {
			if err != nil {
				c.ShowToast(r.tr("Rollback failed: ", "回滚失败：")+err.Error(), scene.ToastError)
				return
			}
			c.ShowToast(FormatUndoSummaryLoc(r.locale, res), scene.ToastOK)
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
		r.shell.Transcript().SetSplitDiff(sp)
		r.savePrefs(ctx.Theme)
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

func (r *Root) openUndo(ctx *scene.Context) {
	if r.state == nil || !r.state.Loaded {
		return
	}
	sid := r.state.Snap.Session.ID
	d := newListDialog(r.alloc, r.locale, r.tr("Rollback Checkpoints (/undo)", "回滚检查点 (/undo)"), r.tr("↑↓ select · Enter restore · t rollback turn · Esc close", "↑↓ 选择 · Enter 回滚 · t 回滚本轮 · Esc 关闭"), 32)
	d.list.EmptyText = r.tr("Loading…", "加载中…")
	hasCheckpoints := false
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		cp := it.Data.(app.UndoCheckpoint)
		c.PopOverlay(false)
		r.execUndo(c, "run", cp.RunID)
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "t" {
			if !hasCheckpoints {
				return true
			}
			c.PopOverlay(false)
			r.execUndo(c, "turn", "")
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	go func() {
		status, err := r.client.UndoStatus(r.appCtx, sid)
		ctx.Post(func(*scene.Context) {
			if err != nil {
				d.list.EmptyText = r.tr("Load failed: ", "读取失败：") + err.Error()
				return
			}
			d.list.EmptyText = r.tr("No restorable checkpoints in this session", "当前会话无可回滚检查点")
			switch status.State {
			case "unsupported":
				d.list.EmptyText = r.tr("Workspace does not support Git checkpoints", "当前工作区不支持 Git 检查点")
			case "disabled":
				d.list.EmptyText = r.tr("Git snapshots disabled for this project", "项目已关闭 Git 快照")
			}
			cps := status.Checkpoints
			hasCheckpoints = len(cps) != 0
			type userTurnInfo struct {
				seq    int64
				turn   int
				prompt string
			}
			var userTurns []userTurnInfo
			if r.state != nil {
				for _, m := range r.state.Snap.Messages {
					if m.Role == "user" {
						userTurns = append(userTurns, userTurnInfo{
							seq:    m.Seq,
							turn:   len(userTurns) + 1,
							prompt: singleLineSnippet(CleanText(m.Text), 220),
						})
					}
				}
			}
			items := make([]widget.ListItem, len(cps))
			for i := range cps {
				cp := cps[len(cps)-1-i]
				turnLabel := cp.Turn
				desc := ""
				for j := len(userTurns) - 1; j >= 0; j-- {
					if cp.Seq == 0 || userTurns[j].seq <= cp.Seq {
						turnLabel = userTurns[j].turn
						desc = userTurns[j].prompt
						break
					}
				}
				if desc == "" {
					desc = r.tr("Workspace snapshot", "工作区文件快照")
				}
				items[i] = widget.ListItem{
					ID:          fmt.Sprintf("%d", cp.ID),
					Label:       r.tr(fmt.Sprintf("Checkpoint #%d · Turn %d", cp.ID, max(1, turnLabel)), fmt.Sprintf("检查点 #%d · 第 %d 轮", cp.ID, max(1, turnLabel))),
					Description: desc,
					Tag:         formatLocalTimestampLoc(r.locale, cp.Created),
					Data:        cp,
				}
			}
			d.list.SetItems(items)
		})
	}()
}
