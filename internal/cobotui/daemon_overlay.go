package cobotui

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/daemonctl"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// daemonOverlay presents cobod operational telemetry (version, PID, uptime,
// staleness, active runs, paths, and trailing cobod.log lines) with one-key
// graceful restart and seamless SSE reconnection.
type daemonOverlay struct {
	root   *Root
	hitID  uint32
	busy   bool
	busyOp string

	status         daemonctl.Status
	logLines       []string
	logScroll      int
	lastLogH       int
	lastWrappedLen int
	stickBottom    bool
	errMsg         string

	// Optional test hooks overriding daemonctl calls.
	onInspect func() (daemonctl.Status, []string)
	onRestart func(force bool) (daemonctl.RestartResult, error)
	onToggle  func(running bool) error
}

func newDaemonOverlay(root *Root) *daemonOverlay {
	var hitID uint32
	if root != nil && root.alloc != nil {
		hitID = root.alloc.One()
	}
	return &daemonOverlay{
		root:  root,
		hitID: hitID,
	}
}

func (do *daemonOverlay) locale() i18n.Bundle {
	if do.root != nil && do.root.locale.ID != "" {
		return do.root.locale
	}
	return i18n.EnUS
}

func (do *daemonOverlay) tr(en, zh string) string {
	return trLoc(do.locale(), en, zh)
}

func (do *daemonOverlay) homeDir() string {
	if do.root != nil {
		return do.root.opts.HomeDir
	}
	return ""
}

func (do *daemonOverlay) clientVersion() string {
	if do.root != nil {
		return do.root.opts.ClientVersion
	}
	return ""
}

func (do *daemonOverlay) refresh(ctx *scene.Context) {
	if do.onInspect != nil {
		st, logs := do.onInspect()
		do.status = st
		do.logLines = logs
		do.errMsg = ""
		do.scrollLogsToBottom()
		return
	}
	if do.root == nil || do.root.client == nil {
		// Synthetic --demo preview state (pure in-memory, zero host probing).
		do.status = daemonctl.Status{
			DataDir:         "~/.cobo",
			EndpointPath:    "~/.cobo/endpoint.json",
			LogPath:         "~/.cobo/cobod.log",
			Running:         true,
			Healthy:         true,
			InstalledBinary: "/opt/homebrew/Cellar/cobo/0.1.16/bin/cobod",
			Endpoint: daemonctl.Endpoint{
				URL:       "http://127.0.0.1:51842",
				PID:       28419,
				Version:   "v0.1.16",
				Commit:    "a9c4e12",
				Binary:    "/opt/homebrew/Cellar/cobo/0.1.16/bin/cobod",
				StartedAt: time.Now().Add(-2*time.Hour - 14*time.Minute).UTC().Format(time.RFC3339),
			},
			Health: daemonctl.Health{
				Ready:      true,
				Version:    "v0.1.16",
				Commit:     "a9c4e12",
				PID:        28419,
				ActiveRuns: 0,
			},
		}
		do.logLines = []string{
			`time=2026-12-11T13:02:11.104+08:00 level=INFO msg="Cobo backend ready" address=127.0.0.1:51842`,
			`time=2026-12-11T13:18:40.422+08:00 level=INFO msg="workspace trusted" workspace=/Users/dev/cobo`,
			`time=2026-12-11T14:05:19.008+08:00 level=INFO msg="hot reload completed" skills=6 mcp=2`,
			`time=2026-12-11T15:10:02.771+08:00 level=INFO msg="config patched" scope=global keys=[ui.language]`,
		}
		do.scrollLogsToBottom()
		return
	}
	do.busy = true
	do.busyOp = do.tr("Checking…", "检测中…")
	home := do.homeDir()
	ver := do.clientVersion()
	go func() {
		st := daemonctl.Inspect(do.root.appCtx, home, ver)
		_, logs, _ := daemonctl.TailLog(home, 80)
		ctx.Post(func(*scene.Context) {
			do.busy = false
			do.busyOp = ""
			do.status = st
			do.logLines = logs
			do.errMsg = ""
			do.scrollLogsToBottom()
		})
	}()
}

func (do *daemonOverlay) scrollLogsToBottom() {
	do.stickBottom = true
	total := max(len(do.logLines), do.lastWrappedLen)
	if do.lastLogH <= 0 {
		do.logScroll = max(0, total-6)
		return
	}
	do.logScroll = max(0, total-do.lastLogH)
}

func (do *daemonOverlay) maxLogScroll() int {
	total := max(len(do.logLines), do.lastWrappedLen)
	return max(0, total-max(1, do.lastLogH))
}

func (do *daemonOverlay) runRestart(ctx *scene.Context, force bool) {
	if do.busy {
		return
	}
	if do.onRestart != nil {
		rr, err := do.onRestart(force)
		if err != nil {
			do.errMsg = CleanText(err.Error())
			ctx.ShowToast(do.tr("Restart failed: ", "重启失败：")+do.errMsg, scene.ToastError)
			return
		}
		do.status = rr.Current
		do.errMsg = ""
		ctx.ShowToast(do.tr("Restarted cobod", "已重启 cobod"), scene.ToastOK)
		return
	}
	if do.root == nil || do.root.client == nil {
		ctx.ShowToast(do.tr("Preview mode — connect to cobod to restart daemon", "预览模式 — 连接真实 cobod 后可重启守护进程"), scene.ToastInfo)
		return
	}
	do.busy = true
	do.errMsg = ""
	if force {
		do.busyOp = do.tr("Force restarting…", "强制重启中…")
	} else {
		do.busyOp = do.tr("Restarting…", "重启中…")
	}
	home := do.homeDir()
	ver := do.clientVersion()
	go func() {
		rr, err := daemonctl.Restart(do.root.appCtx, home, ver, daemonctl.StopOptions{Force: force})
		_, logs, _ := daemonctl.TailLog(home, 80)
		ctx.Post(func(c *scene.Context) {
			do.busy = false
			do.busyOp = ""
			if err != nil {
				var activeErr *daemonctl.ActiveRunsError
				if errors.As(err, &activeErr) {
					do.errMsg = do.tr(
						fmt.Sprintf("%d active run(s) in progress — wait or press f to force restart", activeErr.ActiveRuns),
						fmt.Sprintf("当前有 %d 个运行中的任务 — 请等待完成，或按 f 强制重启", activeErr.ActiveRuns),
					)
				} else {
					do.errMsg = CleanText(err.Error())
				}
				c.ShowToast(do.tr("Restart blocked: ", "重启失败：")+do.errMsg, scene.ToastError)
				return
			}
			do.status = rr.Current
			do.logLines = logs
			do.scrollLogsToBottom()
			// Reattach SSE stream seamlessly against the fresh cobod endpoint.
			if do.root != nil && do.root.state != nil && do.root.state.Loaded && do.root.state.Snap.Session.ID != "" {
				do.root.attachSession(c, do.root.state.Snap.Session.ID)
			}
			c.ShowToastKey("daemon-restart", do.tr(
				fmt.Sprintf("Restarted cobod (PID %d) and reconnected", rr.Current.Endpoint.PID),
				fmt.Sprintf("已重启 cobod（PID %d）并自动重连", rr.Current.Endpoint.PID),
			), scene.ToastOK)
		})
	}()
}

func (do *daemonOverlay) toggleStartStop(ctx *scene.Context) {
	if do.busy {
		return
	}
	if do.onToggle != nil {
		if err := do.onToggle(do.status.Healthy); err != nil {
			do.errMsg = CleanText(err.Error())
			ctx.ShowToast(do.errMsg, scene.ToastError)
			return
		}
		do.refresh(ctx)
		return
	}
	if do.root == nil || do.root.client == nil {
		ctx.ShowToast(do.tr("Preview mode — connect to cobod to manage daemon", "预览模式 — 连接真实 cobod 后可启停守护进程"), scene.ToastInfo)
		return
	}
	running := do.status.Healthy
	do.busy = true
	do.errMsg = ""
	if running {
		do.busyOp = do.tr("Stopping…", "停止中…")
	} else {
		do.busyOp = do.tr("Starting…", "启动中…")
	}
	home := do.homeDir()
	ver := do.clientVersion()
	go func() {
		var opErr error
		if running {
			_, opErr = daemonctl.Stop(do.root.appCtx, home, daemonctl.StopOptions{})
		} else {
			_, opErr = daemonctl.Start(do.root.appCtx, home, "")
		}
		st := daemonctl.Inspect(do.root.appCtx, home, ver)
		_, logs, _ := daemonctl.TailLog(home, 80)
		ctx.Post(func(c *scene.Context) {
			do.busy = false
			do.busyOp = ""
			do.status = st
			do.logLines = logs
			do.scrollLogsToBottom()
			if opErr != nil {
				do.errMsg = CleanText(opErr.Error())
				c.ShowToast(do.errMsg, scene.ToastError)
				return
			}
			if !running && st.Healthy && do.root != nil && do.root.state != nil && do.root.state.Loaded && do.root.state.Snap.Session.ID != "" {
				do.root.attachSession(c, do.root.state.Snap.Session.ID)
			}
			if running {
				c.ShowToast(do.tr("Stopped cobod", "已停止 cobod"), scene.ToastWarn)
			} else {
				c.ShowToast(do.tr(fmt.Sprintf("Started cobod (PID %d)", st.Endpoint.PID), fmt.Sprintf("已启动 cobod（PID %d）", st.Endpoint.PID)), scene.ToastOK)
			}
		})
	}()
}

func (do *daemonOverlay) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	switch ev.Code {
	case input.KeyEscape:
		ctx.PopOverlay(true)
		return true
	case input.KeyUp:
		if do.logScroll > 0 {
			do.logScroll--
			do.stickBottom = false
		}
		return true
	case input.KeyDown:
		maxOff := do.maxLogScroll()
		if do.logScroll < maxOff {
			do.logScroll++
		}
		do.stickBottom = do.logScroll >= maxOff
		return true
	case input.KeyPageUp:
		do.logScroll = max(0, do.logScroll-max(3, do.lastLogH-1))
		do.stickBottom = false
		return true
	case input.KeyPageDown:
		maxOff := do.maxLogScroll()
		do.logScroll = min(maxOff, do.logScroll+max(3, do.lastLogH-1))
		do.stickBottom = do.logScroll >= maxOff
		return true
	case input.KeyText:
		if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) != 0 {
			return true
		}
		switch ev.Text {
		case "r", "R":
			do.runRestart(ctx, false)
		case "f", "F":
			do.runRestart(ctx, true)
		case "s", "S":
			do.toggleStartStop(ctx)
		case "g", "G":
			do.refresh(ctx)
		}
		return true
	}
	return true
}

func (do *daemonOverlay) HandleMouse(_ *scene.Context, ev input.MouseEvent, _ uint32) bool {
	switch ev.Kind {
	case input.MouseWheelUp:
		if do.logScroll > 0 {
			do.logScroll--
			do.stickBottom = false
			return true
		}
	case input.MouseWheelDown:
		maxOff := do.maxLogScroll()
		if do.logScroll < maxOff {
			do.logScroll++
			do.stickBottom = do.logScroll >= maxOff
			return true
		}
	}
	return false
}

func (do *daemonOverlay) HandlePaste(_ *scene.Context, _ input.PasteEvent) bool { return true }
func (do *daemonOverlay) OnClose(_ *scene.Context, _ bool)                     {}
func (do *daemonOverlay) Cursor(_ *scene.Context) render.CursorSpec            { return render.CursorSpec{} }

func (do *daemonOverlay) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()

	w := min(100, max(54, screen.W-6))
	h := min(28, max(18, screen.H-4))
	box := layout.Center(screen, w, h)
	widget.PaintDialogFrame(ctx, box, do.hitID, t.Accent)

	// 1) Airy Header: ◆ Daemon · cobod         [● RUNNING] · Esc
	escLbl := "Esc"
	rx := box.Right() - 3
	escW := text.StringWidth(escLbl, mode)
	rx -= escW
	b.DrawText(rx, box.Y+1, escW, escLbl, t.TextMuted, color.None, 0)
	rx -= 3
	b.DrawText(rx+1, box.Y+1, 1, "·", t.Hairline, color.None, 0)

	pillText, pillFG, pillBG := do.statusPill(t)
	pillW := text.StringWidth(pillText, mode)
	if rx-pillW > box.X+22 {
		rx -= pillW
		b.DrawText(rx, box.Y+1, pillW, pillText, pillFG, pillBG, buffer.AttrBold)
		rx--
	}

	b.DrawText(box.X+3, box.Y+1, 2, "◆ ", t.Accent, color.None, 0)
	title := do.tr("Daemon", "守护进程")
	titleW := text.StringWidth(title, mode)
	titleMax := max(0, rx-box.X-6)
	b.DrawTextTrunc(box.X+5, box.Y+1, titleMax, title, t.TextPrimary, color.None, buffer.AttrBold)
	if titleMax > titleW+8 {
		b.DrawText(box.X+5+titleW, box.Y+1, 3, " · ", t.Hairline, color.None, 0)
		b.DrawTextTrunc(box.X+5+titleW+3, box.Y+1, max(0, titleMax-titleW-3), "cobod", t.TextMuted, color.None, 0)
	}

	// 2) Full-width hairline + 1 breathing row.
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	// 3) Structured Telemetry Readout starting at box.Y+4.
	innerX := box.X + 3
	innerW := max(16, box.W-6)
	y := box.Y + 4
	st := do.status

	type kvRow struct {
		label string
		val   string
		col   color.RGBA
	}
	var rows []kvRow
	if st.Healthy {
		stateStr := do.tr("Running · up-to-date", "运行中 · 已是最新版本")
		stateCol := t.Success
		if st.Stale {
			stateStr = do.tr("Running · outdated (", "运行中 · 版本较旧（") + st.StaleReason + do.tr(")", "）")
			stateCol = t.Warning
		}
		rows = append(rows, kvRow{do.tr("State", "运行状态"), stateStr, stateCol})

		verStr := st.Endpoint.Version
		if verStr == "" {
			verStr = do.tr("legacy (pre-v0.1.16)", "旧版（v0.1.16 之前）")
		} else if c := strings.TrimSpace(st.Endpoint.Commit); c != "" && c != "none" {
			if len(c) > 7 {
				c = c[:7]
			}
			verStr += " (" + c + ")"
		}
		meta := verStr
		if st.Endpoint.PID > 0 {
			meta += fmt.Sprintf("   ·   PID %d", st.Endpoint.PID)
		}
		if up := formatDaemonAge(st.Endpoint.StartedAt); up != "" {
			meta += do.tr("   ·   Uptime ", "   ·   已运行 ") + up
		}
		rows = append(rows, kvRow{do.tr("Process", "进程信息"), meta, t.TextPrimary})

		epLine := st.Endpoint.URL
		runBadge := do.tr(fmt.Sprintf("   ·   Active runs: %d", st.Health.ActiveRuns), fmt.Sprintf("   ·   活跃任务：%d", st.Health.ActiveRuns))
		epCol := t.TextSecondary
		if st.Health.ActiveRuns > 0 {
			epCol = t.AccentSoft
		}
		rows = append(rows, kvRow{do.tr("Endpoint", "监听地址"), epLine + runBadge, epCol})

		if st.Endpoint.Binary != "" {
			rows = append(rows, kvRow{do.tr("Binary", "运行程序"), shortHomePath(st.Endpoint.Binary), t.TextSecondary})
		}
		if st.InstalledBinary != "" && st.InstalledBinary != st.Endpoint.Binary {
			rows = append(rows, kvRow{do.tr("Installed", "磁盘新版"), shortHomePath(st.InstalledBinary), t.Warning})
		}
	} else {
		detail := do.tr("Stopped — press s to start cobod", "已停止 — 按 s 启动后台守护进程")
		if st.Error != "" {
			detail = do.tr("Stopped (", "已停止（") + CleanText(st.Error) + do.tr(")", "）")
		}
		rows = append(rows, kvRow{do.tr("State", "运行状态"), detail, t.Danger})
		if st.InstalledBinary != "" {
			rows = append(rows, kvRow{do.tr("Installed", "本地程序"), shortHomePath(st.InstalledBinary), t.TextSecondary})
		}
	}
	if st.DataDir != "" {
		rows = append(rows, kvRow{do.tr("Data Dir", "数据目录"), shortHomePath(st.DataDir), t.TextMuted})
	}
	if st.LogPath != "" {
		rows = append(rows, kvRow{do.tr("Log File", "日志文件"), shortHomePath(st.LogPath), t.TextMuted})
	}

	labelColW := 12
	valW := max(12, innerW-labelColW-2)
	for _, row := range rows {
		if y >= box.Bottom()-7 {
			break
		}
		b.DrawTextTrunc(innerX, y, labelColW, row.label, t.TextMuted, color.None, 0)
		wrapped := text.Wrap(row.val, valW, mode)
		if len(wrapped) == 0 {
			y++
			continue
		}
		for li := 0; li < len(wrapped) && li < 2 && y < box.Bottom()-7; li++ {
			line := wrapped[li].Text
			if li == 1 && len(wrapped) > 2 {
				line = text.Truncate(line, valW, "…", mode)
			}
			b.DrawTextTrunc(innerX+labelColW+2, y, valW, line, row.col, color.None, 0)
			y++
		}
	}

	if do.errMsg != "" && y < box.Bottom()-5 {
		y++
		for _, wl := range text.Wrap("✕ "+do.errMsg, innerW, mode) {
			if y >= box.Bottom()-5 {
				break
			}
			b.DrawTextTrunc(innerX, y, innerW, wl.Text, t.Danger, color.None, 0)
			y++
		}
	}

	// 4) Breathing row + Architectural Log Section Divider + Recessed Log Plate.
	y++
	footerY := box.Bottom() - 2
	if y+3 <= footerY {
		hdr := do.tr("RECENT LOGS", "近期运行日志")
		b.DrawText(box.X+2, y, 2, "▪ ", t.AccentSoft, color.None, 0)
		hdrW := text.StringWidth(hdr, mode)
		b.DrawTextTrunc(box.X+4, y, max(0, box.W-8), hdr, t.TextMuted, color.None, buffer.AttrBold)
		ruleX := box.X + 4 + hdrW + 2
		if ruleW := box.Right() - 3 - ruleX; ruleW > 3 {
			b.DrawHLine(ruleX, y, ruleW, '─', t.Hairline, color.None)
		}
		y++

		plateH := max(1, footerY-1-y)
		do.lastLogH = plateH
		plate := buffer.Rect{X: box.X + 2, Y: y, W: max(0, box.W-4), H: plateH}
		plateBG := t.Recess
		if plateBG.IsNone() {
			plateBG = t.Plane
		}
		railCol := t.Rail
		if st.Stale {
			railCol = t.Warning
		} else if st.Healthy {
			railCol = t.Accent
		} else {
			railCol = t.Danger
		}
		widget.DrawRailSurface(b, plate, plateBG, railCol)

		logX := plate.X + 2
		logW := max(8, plate.W-4)
		if len(do.logLines) == 0 {
			b.DrawTextTrunc(logX, plate.Y, logW, do.tr("No log entries yet.", "暂无日志记录。"), t.TextMuted, color.None, 0)
		} else {
			type wrappedLog struct {
				text string
				fg   color.RGBA
			}
			var display []wrappedLog
			wrapW := max(8, logW-2)
			for _, raw := range do.logLines {
				clean := CleanText(raw)
				fg := t.TextSecondary
				if strings.Contains(clean, "level=ERROR") || strings.Contains(clean, "error=") {
					fg = t.Danger
				} else if strings.Contains(clean, "level=WARN") {
					fg = t.Warning
				}
				for _, wl := range text.Wrap(clean, wrapW, mode) {
					display = append(display, wrappedLog{text: wl.Text, fg: fg})
				}
			}
			do.lastWrappedLen = len(display)
			maxOff := max(0, len(display)-plateH)
			if do.stickBottom || do.logScroll > maxOff {
				do.logScroll = maxOff
			}
			for i := 0; i < plateH && do.logScroll+i < len(display); i++ {
				row := display[do.logScroll+i]
				b.DrawTextTrunc(logX, plate.Y+i, wrapW, row.text, row.fg, color.None, 0)
				if i == 0 && do.logScroll > 0 {
					b.DrawText(plate.Right()-2, plate.Y+i, 1, "↑", t.TextMuted, color.None, 0)
				} else if i == plateH-1 && do.logScroll+plateH < len(display) {
					b.DrawText(plate.Right()-2, plate.Y+i, 1, "↓", t.TextMuted, color.None, 0)
				}
			}
		}
	}

	// 5) Footer hints.
	hints := do.tr("r restart · f force-restart · s stop/start · g refresh · ↑↓ logs · Esc close", "r 平滑重启 · f 强制重启 · s 启停 · g 刷新 · ↑↓ 滚动日志 · Esc 关闭")
	widget.PaintDialogFooterText(ctx, box, hints)
}

func (do *daemonOverlay) statusPill(t theme.Theme) (string, color.RGBA, color.RGBA) {
	if do.busy {
		return " ◌ " + do.busyOp + " ", t.AccentSoft, t.Selected
	}
	if !do.status.Healthy {
		return do.tr(" ○ STOPPED ", " ○ 已停止 "), t.Danger, t.Recess
	}
	if do.status.Stale {
		return do.tr(" ▲ OUTDATED ", " ▲ 版本较旧 "), t.Warning, t.Recess
	}
	return do.tr(" ● RUNNING ", " ● 运行中 "), t.Success, t.Selected
}

func formatDaemonAge(startedAt string) string {
	ts, err := time.Parse(time.RFC3339, strings.TrimSpace(startedAt))
	if err != nil {
		return ""
	}
	d := time.Since(ts)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}
