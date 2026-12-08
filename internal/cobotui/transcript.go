package cobotui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/diffview"
	"cobo.local/agent/pkg/tui/markdown"
	"cobo.local/agent/pkg/tui/scene"
	"cobo.local/agent/pkg/tui/text"
	"cobo.local/agent/pkg/tui/theme"
	"cobo.local/agent/pkg/tui/toolrender"
	"cobo.local/agent/pkg/tui/widget"
)

// TranscriptHits records clickable group/call/subagent/session targets for the current frame.
type TranscriptHits struct {
	Base        uint32
	Max         uint32
	GroupByID   map[uint32]string // hitID -> tool group key ("seq:<n>")
	LogByID     map[uint32]string // hitID -> callID for log popup
	SubByID     map[uint32]string // hitID -> subagent ID for drill-down
	SessionByID map[uint32]string // hitID -> session ID on welcome recent list
	next        uint32
}

func (th *TranscriptHits) reset() {
	th.next = th.Base
	clear(th.GroupByID)
	clear(th.LogByID)
	clear(th.SubByID)
	clear(th.SessionByID)
}

func (th *TranscriptHits) allocGroup(key string) uint32 {
	if th == nil || th.next >= th.Base+th.Max {
		return 0
	}
	id := th.next
	th.next++
	th.GroupByID[id] = key
	return id
}

func (th *TranscriptHits) allocLog(callID string) uint32 {
	if th == nil || th.next >= th.Base+th.Max {
		return 0
	}
	id := th.next
	th.next++
	th.LogByID[id] = callID
	return id
}

func (th *TranscriptHits) allocSub(subID string) uint32 {
	if th == nil || th.next >= th.Base+th.Max {
		return 0
	}
	id := th.next
	th.next++
	th.SubByID[id] = subID
	return id
}

func (th *TranscriptHits) allocSession(sid string) uint32 {
	if th == nil || th.next >= th.Base+th.Max {
		return 0
	}
	id := th.next
	th.next++
	th.SessionByID[id] = sid
	return id
}

// tapeGrid defines the single global vertical alignment axes shared across
// top bar, turn anchor bands, git-graph action tracks, prose, dock rule, and prompt.
type tapeGrid struct {
	padX     int // outer left/right margin (top bar, turn num, dock rule, ❯ prompt, hints)
	spineOff int // offset from padX to ◆ / ├─ / └─ / ▸ (3 on normal, 0 on narrow)
	textOff  int // offset from padX to prompt text & assistant prose (6 on normal, 2 on narrow)
	frameW   int // screenW - padX*2
	proseW   int // comfortable capped reading measure inside frameW - textOff
}

func computeTapeGrid(screenW int) tapeGrid {
	padX := 3
	spineOff := 3
	textOff := 6
	if screenW < 64 {
		padX = 1
		spineOff = 0
		textOff = 2
	}
	frameW := max(12, screenW-padX*2)
	proseW := min(max(12, frameW-textOff), 104)
	return tapeGrid{
		padX:     padX,
		spineOff: spineOff,
		textOff:  textOff,
		frameW:   frameW,
		proseW:   proseW,
	}
}

// TranscriptConfig supplies renderer collaborators and layout context.
type TranscriptConfig struct {
	ScreenW        int
	ViewportH      int
	SplitDiff      bool
	ShowReasoning  bool
	Expanded       map[string]bool
	RowIndexBySeq  map[int64]int // optional out-map: message Seq -> first ScrollRow index
	Cache          *markdown.BlockCache
	Tools          *toolrender.Registry
	Hits           *TranscriptHits
	ModelName      string
	ContextWindow  int
	ModeID         string
	Workspace      string
	WorktreeBranch string
	ConnState      string
	RecentSessions []app.Session
}

// BuildTranscriptRows projects s into Cobo's Chronicle Tape single-axis row stream:
// numbered turn anchor bands (`01 ◆ … ⟲ cp1`), git-graph tool branches (`├─` / `└─`),
// strict single-pulse live execution (zero triple spinners), Kinsoku-safe Markdown,
// and inline unified/split diffs.
func BuildTranscriptRows(ctx *scene.Context, s *SessionState, cfg TranscriptConfig) []widget.ScrollRow {
	t := ctx.Theme
	mode := ctx.Buf.WidthMode()
	g := computeTapeGrid(max(24, cfg.ScreenW))
	if cfg.Hits != nil {
		cfg.Hits.reset()
	}
	if cfg.RowIndexBySeq != nil {
		clear(cfg.RowIndexBySeq)
	}

	if s == nil || !s.Loaded {
		return []widget.ScrollRow{
			{},
			{Paint: func(c *scene.Context, x, y, w int) {
				dotCol := widget.PulseColor(c.Now, t.Accent, t.TextMuted)
				c.Buf.DrawText(x+g.padX, y, 2, "● ", dotCol, color.None, 0)
				c.Buf.DrawTextTrunc(x+g.padX+2, y, max(0, g.frameW-2), "正在连接 cobod 并加载会话…", t.TextSecondary, color.None, 0)
			}},
		}
	}

	if len(s.Snap.Messages) == 0 && s.Snap.Partial.Phase == "" && s.Snap.Partial.Text == "" {
		return buildWelcomeRows(ctx, g, cfg)
	}

	results := s.ToolResultMap()
	subByCall := make(map[string]app.SubagentEvent, len(s.Snap.Subagents))
	for _, sa := range s.Snap.Subagents {
		if sa.CallID != "" {
			subByCall[sa.CallID] = sa
		}
	}
	compactAfter := make(map[int64]app.Compaction, len(s.Snap.Compactions))
	for _, cp := range s.Snap.Compactions {
		if cp.Through > 0 {
			compactAfter[cp.Through] = cp
		}
	}
	// Map each user message seq to the undo checkpoint captured for that turn, if any.
	cpBySeq := make(map[int64]app.UndoCheckpoint, len(s.Snap.Undo))
	for _, cp := range s.Snap.Undo {
		if cp.Seq > 0 {
			cpBySeq[cp.Seq] = cp
		}
	}

	var rows []widget.ScrollRow
	blank := widget.ScrollRow{}
	lastKind := "" // "", "user", "tool", "prose", "rule"
	turnNum := 0
	anyActiveTool := false

	emitRule := func(label string, col color.RGBA) {
		if lastKind != "" {
			rows = append(rows, blank)
		}
		textLabel := "  " + label + "  "
		rows = append(rows, widget.ScrollRow{
			Paint: func(c *scene.Context, x, y, w int) {
				rx := x + g.padX
				rw := min(g.frameW, max(0, w-g.padX))
				lw := text.StringWidth(textLabel, c.Buf.WidthMode())
				if rw <= lw+4 {
					c.Buf.DrawTextTrunc(rx, y, rw, label, col, color.None, 0)
					return
				}
				left := (rw - lw) / 2
				c.Buf.DrawHLine(rx, y, left, '─', t.Hairline, color.None)
				c.Buf.DrawText(rx+left, y, lw, textLabel, col, color.None, 0)
				c.Buf.DrawHLine(rx+left+lw, y, max(0, rw-left-lw), '─', t.Hairline, color.None)
			},
		})
		lastKind = "rule"
	}

	// Leading top breathing row beneath header rule.
	rows = append(rows, blank)

	msgs := s.Snap.Messages
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == "tool" {
			if cp, ok := compactAfter[m.Seq]; ok {
				emitRule(fmt.Sprintf("上下文已压缩 · 至 #%d", cp.Through), t.TextMuted)
			}
			continue
		}

		if m.Role == "user" {
			turnNum++
			if lastKind != "" {
				rows = append(rows, blank, blank) // 2-line harmonic turn beat
			}
			if cfg.RowIndexBySeq != nil {
				cfg.RowIndexBySeq[m.Seq] = len(rows)
			}
			body := CleanText(strings.TrimSpace(m.Text))
			if body == "" && len(m.Attachments) > 0 {
				body = "[图片附件]"
			}
			meta := ""
			if cp, ok := cpBySeq[m.Seq]; ok {
				meta = fmt.Sprintf("⟲ cp%d", cp.ID)
			}
			metaW := 0
			if meta != "" {
				metaW = text.StringWidth(meta, mode) + 2
			}
			numStr := fmt.Sprintf("%02d", turnNum)
			firstWrapW := max(10, g.frameW-g.textOff-metaW)
			wrapped := text.Wrap(body, firstWrapW, mode)
			for wi, wl := range wrapped {
				ln := wl
				isFirst := wi == 0
				mTag := meta
				mTagW := metaW
				nLabel := numStr
				rows = append(rows, widget.ScrollRow{
					Wrapped: ln.Wrapped,
					Paint: func(c *scene.Context, x, y, w int) {
						c.Buf.FillRect(buffer.Rect{X: x, Y: y, W: w, H: 1}, t.Plane)
						bx := x + g.padX
						if isFirst {
							if g.spineOff >= 3 {
								c.Buf.DrawText(bx, y, 2, nLabel, t.TextMuted, color.None, 0)
							}
							c.Buf.SetRune(bx+g.spineOff, y, '◆', t.Accent, color.None, buffer.AttrBold)
						}
						c.Buf.DrawText(bx+g.textOff, y, max(0, g.frameW-g.textOff), ln.Text, t.TextPrimary, color.None, buffer.AttrBold)
						if isFirst && mTag != "" && g.frameW > mTagW+16 {
							c.Buf.DrawText(bx+g.frameW-mTagW+2, y, mTagW-2, mTag, t.TextMuted, color.None, 0)
						}
					},
				})
			}
			if len(m.Attachments) > 0 {
				var names []string
				for _, att := range m.Attachments {
					lbl := CleanText(att.Path)
					if lbl == "" {
						lbl = att.MimeType
					}
					names = append(names, "📎 "+lbl)
				}
				attLine := strings.Join(names, "  ")
				rows = append(rows, widget.ScrollRow{
					Paint: func(c *scene.Context, x, y, w int) {
						c.Buf.FillRect(buffer.Rect{X: x, Y: y, W: w, H: 1}, t.Plane)
						c.Buf.DrawTextTrunc(x+g.padX+g.textOff, y, max(0, g.frameW-g.textOff), attLine, t.TextMuted, color.None, 0)
					},
				})
			}
			lastKind = "user"
			if cp, ok := compactAfter[m.Seq]; ok {
				emitRule(fmt.Sprintf("上下文已压缩 · 至 #%d", cp.Through), t.TextMuted)
			}
			continue
		}

		if m.Role == "assistant" {
			if cfg.RowIndexBySeq != nil {
				cfg.RowIndexBySeq[m.Seq] = len(rows)
			}
			if len(m.Calls) > 0 {
				// 0/1/2 harmonic rhythm: 0 blank lines between consecutive tool groups!
				if lastKind != "" && lastKind != "tool" {
					rows = append(rows, blank)
				}
				if cfg.RowIndexBySeq != nil {
					cfg.RowIndexBySeq[m.Seq] = len(rows)
				}
				groupKey := fmt.Sprintf("seq:%d", m.Seq)
				tRows, active := buildToolGroupRows(ctx, s, m, groupKey, results, subByCall, cfg, g)
				if active {
					anyActiveTool = true
				}
				rows = append(rows, tRows...)
				lastKind = "tool"
			} else if rawReason := CleanText(strings.TrimSpace(m.Reasoning)); rawReason != "" {
				if lastKind != "" && lastKind != "tool" {
					rows = append(rows, blank)
				}
				if cfg.RowIndexBySeq != nil {
					cfg.RowIndexBySeq[m.Seq] = len(rows)
				}
				reasonKey := fmt.Sprintf("reason:%d", m.Seq)
				reasonHit := cfg.Hits.allocGroup(reasonKey)
				reasonOpen := cfg.ShowReasoning || cfg.Expanded[reasonKey]
				if !reasonOpen {
					snippet := singleLineSnippet(rawReason, max(16, g.proseW-10))
					rows = append(rows, widget.ScrollRow{
						HitID: reasonHit,
						Paint: func(c *scene.Context, x, y, w int) {
							bx := x + g.padX + g.textOff
							c.Buf.DrawText(bx, y, 2, "▸ ", t.Rail, color.None, 0)
							c.Buf.DrawTextTrunc(bx+2, y, max(0, g.proseW-2), "思考 · "+snippet, t.TextMuted, color.None, buffer.AttrItalic)
						},
					})
				} else {
					rows = append(rows, widget.ScrollRow{
						HitID: reasonHit,
						Paint: func(c *scene.Context, x, y, w int) {
							bx := x + g.padX + g.textOff
							c.Buf.DrawText(bx, y, 2, "▾ ", t.AccentSoft, color.None, 0)
							c.Buf.DrawTextTrunc(bx+2, y, max(0, g.proseW-2), "思考过程（点击或 Ctrl+R 折叠）", t.TextMuted, color.None, buffer.AttrItalic)
						},
					})
					for _, wl := range text.Wrap(rawReason, max(12, g.proseW-3), mode) {
						ln := wl
						rows = append(rows, widget.ScrollRow{
							Wrapped: ln.Wrapped,
							HitID:   reasonHit,
							Paint: func(c *scene.Context, x, y, w int) {
								bx := x + g.padX + g.textOff
								c.Buf.DrawText(bx, y, 2, "│ ", t.Hairline, color.None, 0)
								c.Buf.DrawTextTrunc(bx+2, y, max(0, g.proseW-2), ln.Text, t.TextMuted, color.None, buffer.AttrItalic)
							},
						})
					}
				}
				lastKind = "tool"
			}

			answer := CleanText(strings.TrimSpace(m.Text))
			if answer != "" {
				if lastKind != "" {
					rows = append(rows, blank)
				}
				if cfg.RowIndexBySeq != nil && len(m.Calls) == 0 && strings.TrimSpace(m.Reasoning) == "" {
					cfg.RowIndexBySeq[m.Seq] = len(rows)
				}
				id := fmt.Sprintf("%s:msg:%d", s.Snap.Session.ID, m.Seq)
				mdLines := cfg.Cache.RenderCached(id, answer, g.proseW, t, mode, false)
				for _, ml := range mdLines {
					ln := ml
					rows = append(rows, widget.ScrollRow{
						Wrapped: ln.Wrapped,
						Paint: func(c *scene.Context, x, y, w int) {
							markdown.PaintLine(c.Buf, x+g.padX+g.textOff, y, g.proseW, ln)
						},
					})
				}
				lastKind = "prose"
			}

			if cp, ok := compactAfter[m.Seq]; ok {
				emitRule(fmt.Sprintf("上下文已压缩 · 至 #%d", cp.Through), t.TextMuted)
			}
		}
	}

	for _, ue := range s.Undone {
		emitRule(FormatUndoSummary(ue.Result), t.Warning)
	}

	if len(s.Snap.Runs) > 0 {
		last := s.Snap.Runs[len(s.Snap.Runs)-1]
		switch last.State {
		case "failed":
			msg := CleanText(strings.TrimSpace(last.Error))
			if msg == "" {
				msg = "本轮执行失败"
			}
			rows = append(rows, blank, widget.ScrollRow{
				Paint: func(c *scene.Context, x, y, w int) {
					bx := x + g.padX + g.spineOff
					c.Buf.DrawText(bx, y, 2, "✕ ", t.Danger, color.None, buffer.AttrBold)
					c.Buf.DrawTextTrunc(x+g.padX+g.textOff, y, g.proseW, msg, t.Danger, color.None, 0)
				},
			})
		case "cancelled":
			emitRule("本轮已取消", t.TextMuted)
		case "interrupted":
			emitRule("本轮因后台中断而停止", t.Warning)
		}
	}

	// Strict single-pulse rule:
	// - When streaming answer text exists, stream it via RenderStreaming.
	// - When waiting for approval, the bottom Approval Dock itself carries the status (only show quiet branch if no tool row did).
	// - When an active tool is ALREADY pulsing above, DO NOT emit a duplicate "执行中…" spinner!
	if ar := s.ActiveRun(); ar != nil {
		p := s.Snap.Partial
		if ar.State == "waiting" {
			if appr := s.PendingApproval(); appr != nil {
				info := toolrender.CallInfo{Name: appr.Tool, Args: decodeArgs(appr.Args)}
				desc := cfg.Tools.Describe(info)
				rows = append(rows, widget.ScrollRow{
					Paint: func(c *scene.Context, x, y, w int) {
						bx := x + g.padX + g.spineOff
						c.Buf.DrawText(bx, y, 3, "└─ ", t.Rail, color.None, 0)
						c.Buf.DrawText(bx+3, y, 2, "◇ ", t.Warning, color.None, 0)
						c.Buf.DrawTextTrunc(bx+5, y, max(0, g.frameW-g.spineOff-5), "等待确认："+desc, t.Warning, color.None, 0)
					},
				})
			}
		} else if strings.TrimSpace(p.Text) != "" {
			if lastKind != "" {
				rows = append(rows, blank)
			}
			liveID := fmt.Sprintf("%s:partial:%s", s.Snap.Session.ID, ar.ID)
			liveText := CleanText(p.Text)
			mdLines := cfg.Cache.RenderCached(liveID, liveText, g.proseW, t, mode, true)
			for _, ml := range mdLines {
				ln := ml
				rows = append(rows, widget.ScrollRow{
					Wrapped: ln.Wrapped,
					Paint: func(c *scene.Context, x, y, w int) {
						markdown.PaintLine(c.Buf, x+g.padX+g.textOff, y, g.proseW, ln)
					},
				})
			}
		} else if !anyActiveTool {
			status := phaseLabel(p, ar)
			rows = append(rows, blank, widget.ScrollRow{
				Paint: func(c *scene.Context, x, y, w int) {
					bx := x + g.padX + g.spineOff
					dotCol := widget.PulseColor(c.Now, t.Accent, t.TextMuted)
					c.Buf.DrawText(bx, y, 3, "└─ ", t.Rail, color.None, 0)
					c.Buf.DrawText(bx+3, y, 2, "● ", dotCol, color.None, 0)
					c.Buf.DrawTextTrunc(bx+5, y, max(0, g.frameW-g.spineOff-5), status, t.TextSecondary, color.None, 0)
				},
			})
			if rSnip := singleLineSnippet(CleanText(p.Reasoning), max(16, g.proseW-4)); rSnip != "" {
				rows = append(rows, widget.ScrollRow{
					Paint: func(c *scene.Context, x, y, w int) {
						c.Buf.DrawTextTrunc(x+g.padX+g.textOff, y, g.proseW, rSnip, t.TextMuted, color.None, buffer.AttrItalic)
					},
				})
			}
		}
	}

	return rows
}

func buildToolGroupRows(
	ctx *scene.Context,
	s *SessionState,
	m agent.Entry,
	groupKey string,
	results map[string]agent.Entry,
	subByCall map[string]app.SubagentEvent,
	cfg TranscriptConfig,
	g tapeGrid,
) ([]widget.ScrollRow, bool) {
	t := ctx.Theme
	mode := ctx.Buf.WidthMode()
	var rows []widget.ScrollRow

	infos := make([]toolrender.CallInfo, 0, len(m.Calls))
	states := make([]string, 0, len(m.Calls))
	recs := make([]*app.ToolRecord, 0, len(m.Calls))
	anyActive := false
	anyFailed := false
	var totalMs int64

	for i := range m.Calls {
		c := &m.Calls[i]
		args := decodeArgs(c.Args)
		res, hasRes := results[c.ID]
		rec := s.ToolByID(c.ID)
		recs = append(recs, rec)
		var durMs int64
		if rec != nil && rec.Execution != nil {
			durMs = rec.Execution.DurationMs
			totalMs += durMs
		}
		failed := (hasRes && res.Failed) || (rec != nil && rec.State == "failed")
		if failed {
			anyFailed = true
		}
		st := "done"
		if failed {
			st = "failed"
		} else if rec != nil && (rec.State == "running" || rec.State == "pending") {
			st = rec.State
			anyActive = true
		}
		states = append(states, st)
		infos = append(infos, toolrender.CallInfo{
			Name:       c.Name,
			Args:       args,
			Result:     CleanText(res.Text),
			Failed:     failed,
			DurationMs: durMs,
		})
	}

	groupHit := cfg.Hits.allocGroup(groupKey)
	expanded := cfg.Expanded[groupKey]

	// Hot live state: render git-graph tree keeping ALL active calls visible (up to 8 parallel calls).
	if anyActive {
		var indices []int
		for i := range m.Calls {
			if states[i] == "running" || states[i] == "pending" {
				indices = append(indices, i)
			}
		}
		if len(indices) < 4 {
			start := max(0, len(m.Calls)-4)
			seen := make(map[int]bool, len(indices))
			for _, idx := range indices {
				seen[idx] = true
			}
			for i := start; i < len(m.Calls); i++ {
				if !seen[i] {
					indices = append(indices, i)
					seen[i] = true
				}
			}
			// Keep chronological call order.
			for a := 1; a < len(indices); a++ {
				for b := a; b > 0 && indices[b] < indices[b-1]; b-- {
					indices[b], indices[b-1] = indices[b-1], indices[b]
				}
			}
		} else if len(indices) > 8 {
			indices = indices[len(indices)-8:]
		}
		for pos, idx := range indices {
			c := m.Calls[idx]
			info := infos[idx]
			st := states[idx]
			rec := recs[idx]
			isLast := pos == len(indices)-1
			branch := "├─ "
			if isLast {
				branch = "└─ "
			}
			if sa, hasSub := subByCall[c.ID]; hasSub {
				rows = append(rows, makeSubagentRow(sa, branch, cfg.Hits.allocSub(sa.ID), g))
				continue
			}
			desc := stripWorkspaceCD(cfg.Tools.Describe(info), s.Snap.Session.Workspace)
			badge := cfg.Tools.Badge(info)
			dur := ""
			if info.DurationMs > 0 {
				dur = toolrender.FormatDuration(info.DurationMs)
			}
			verbTag := toolVerbTag(c.Name)
			rows = append(rows, widget.ScrollRow{
				HitID: groupHit,
				Paint: func(c *scene.Context, x, y, w int) {
					bx := x + g.padX + g.spineOff
					rightX := x + g.padX + g.frameW
					c.Buf.DrawText(bx, y, 3, branch, t.Rail, color.None, 0)
					cx := bx + 3
					switch st {
					case "running":
						dotCol := widget.PulseColor(c.Now, t.Accent, t.TextMuted)
						cx += c.Buf.DrawText(cx, y, 2, "● ", dotCol, color.None, 0)
					case "pending":
						cx += c.Buf.DrawText(cx, y, 2, "○ ", t.TextMuted, color.None, 0)
					case "failed":
						cx += c.Buf.DrawText(cx, y, 2, "✕ ", t.Danger, color.None, 0)
					default:
						cx += c.Buf.DrawText(cx, y, 2, "✓ ", t.Success, color.None, 0)
					}
					if st == "running" && verbTag != "" {
						cx += c.Buf.DrawText(cx, y, max(0, rightX-cx), verbTag+" ", t.TextMuted, color.None, 0)
					}
					durW := 0
					if dur != "" {
						durW = text.StringWidth(dur, c.Buf.WidthMode()) + 2
					}
					descCol := t.TextSecondary
					if st == "running" {
						descCol = t.TextPrimary
					} else if st == "failed" {
						descCol = t.Danger
					}
					used := c.Buf.DrawTextTrunc(cx, y, max(0, rightX-durW-cx), desc, descCol, color.None, 0)
					if badge != "" && cx+used+2 < rightX-durW {
						drawStatBadge(c.Buf, cx+used+2, y, max(0, rightX-durW-(cx+used+2)), badge, t)
					}
					if dur != "" && rightX-durW+2 > cx {
						c.Buf.DrawText(rightX-durW+2, y, durW-2, dur, t.TextMuted, color.None, 0)
					}
				},
			})
			if st == "running" && rec != nil && len(rec.Preview) > 0 {
				tail := previewTailLines(rec.Preview, 3)
				wellW := min(max(12, g.frameW-g.textOff), g.proseW)
				for ti, tl := range tail {
					line := tl
					isLatest := ti == len(tail)-1
					rows = append(rows, widget.ScrollRow{
						Paint: func(c *scene.Context, x, y, w int) {
							wx := x + g.padX + g.textOff
							c.Buf.FillRect(buffer.Rect{X: wx, Y: y, W: wellW, H: 1}, t.Plane)
							c.Buf.SetRune(wx, y, '│', t.Accent, color.None, 0)
							fg := t.TextMuted
							if isLatest {
								fg = t.TextSecondary
							}
							c.Buf.DrawTextTrunc(wx+2, y, max(0, wellW-3), line, fg, color.None, 0)
						},
					})
				}
			}
		}
		return rows, true
	}

	// Cool folded state: single quiet editorial git-graph node with right-aligned duration.
	summary := stripWorkspaceCD(cfg.Tools.NarrativeSummary(infos, strings.TrimSpace(m.Reasoning) != ""), s.Snap.Session.Workspace)
	durStr := ""
	if totalMs > 0 {
		durStr = toolrender.FormatDuration(totalMs)
		summary = strings.TrimSuffix(summary, " · "+durStr)
	}
	// Use 3-column prefix (`▸  ` / `▾  `) so `✓`/`✕` aligns in the exact same column as `├─ ✓` / `└─ ●`.
	glyph := "▸  "
	if expanded {
		glyph = "▾  "
	}
	mark, markCol := "✓ ", t.Success
	textCol := t.TextSecondary
	if anyFailed {
		mark, markCol = "✕ ", t.Danger
		textCol = t.Danger
	}
	durW := 0
	if durStr != "" {
		durW = text.StringWidth(durStr, mode) + 2
	}
	rows = append(rows, widget.ScrollRow{
		HitID: groupHit,
		Paint: func(c *scene.Context, x, y, w int) {
			bx := x + g.padX + g.spineOff
			rightX := x + g.padX + g.frameW
			cx := bx
			cx += c.Buf.DrawText(cx, y, 3, glyph, t.Rail, color.None, 0)
			cx += c.Buf.DrawText(cx, y, 2, mark, markCol, color.None, 0)
			drawNarrativeWithDiffTint(c.Buf, cx, y, max(0, rightX-durW-cx), summary, textCol, t)
			if durStr != "" && rightX-durW+2 > cx {
				c.Buf.DrawText(rightX-durW+2, y, durW-2, durStr, t.TextMuted, color.None, 0)
			}
		},
	})

	if !expanded {
		var subs []app.SubagentEvent
		for _, c := range m.Calls {
			if sa, ok := subByCall[c.ID]; ok {
				subs = append(subs, sa)
			}
		}
		for i, sa := range subs {
			br := "├─ "
			if i == len(subs)-1 {
				br = "└─ "
			}
			rows = append(rows, makeSubagentRow(sa, br, cfg.Hits.allocSub(sa.ID), g))
		}
		return rows, false
	}

	// Expanded tree view: reasoning (full when ShowReasoning) + git-graph branch per call + inline diff well.
	if rawReason := CleanText(strings.TrimSpace(m.Reasoning)); rawReason != "" {
		if cfg.ShowReasoning {
			for _, wl := range text.Wrap(rawReason, max(12, g.proseW), mode) {
				ln := wl
				rows = append(rows, widget.ScrollRow{
					Wrapped: ln.Wrapped,
					HitID:   groupHit,
					Paint: func(c *scene.Context, x, y, w int) {
						c.Buf.SetRune(x+g.padX+g.spineOff, y, '│', t.Hairline, color.None, 0)
						c.Buf.DrawTextTrunc(x+g.padX+g.textOff, y, g.proseW, ln.Text, t.TextMuted, color.None, buffer.AttrItalic)
					},
				})
			}
		} else {
			rSnip := singleLineSnippet(rawReason, max(16, g.proseW-6))
			rows = append(rows, widget.ScrollRow{
				HitID: groupHit,
				Paint: func(c *scene.Context, x, y, w int) {
					c.Buf.SetRune(x+g.padX+g.spineOff, y, '│', t.Hairline, color.None, 0)
					c.Buf.DrawTextTrunc(x+g.padX+g.textOff, y, g.proseW, "思考："+rSnip, t.TextMuted, color.None, buffer.AttrItalic)
				},
			})
		}
	}
	for idx, c := range m.Calls {
		info := infos[idx]
		desc := cfg.Tools.Describe(info)
		badge := cfg.Tools.Badge(info)
		logHit := cfg.Hits.allocLog(c.ID)
		failed := info.Failed
		branch := "├─ "
		if idx == len(m.Calls)-1 {
			branch = "└─ "
		}
		dur := ""
		if info.DurationMs > 0 {
			dur = toolrender.FormatDuration(info.DurationMs)
		}
		rows = append(rows, widget.ScrollRow{
			HitID: logHit,
			Paint: func(ctx *scene.Context, x, y, w int) {
				bx := x + g.padX + g.spineOff
				rightX := x + g.padX + g.frameW
				ctx.Buf.DrawText(bx, y, 3, branch, t.Rail, color.None, 0)
				cm, mc := "✓ ", t.Success
				if failed {
					cm, mc = "✕ ", t.Danger
				}
				ctx.Buf.DrawText(bx+3, y, 2, cm, mc, color.None, 0)
				dw := 0
				if dur != "" {
					dw = text.StringWidth(dur, ctx.Buf.WidthMode()) + 2
				}
				cx := bx + 5
				used := ctx.Buf.DrawTextTrunc(cx, y, max(0, rightX-dw-cx), desc, t.TextSecondary, color.None, 0)
				if badge != "" && cx+used+2 < rightX-dw {
					drawStatBadge(ctx.Buf, cx+used+2, y, max(0, rightX-dw-(cx+used+2)), badge, t)
				}
				if dur != "" && rightX-dw+2 > cx {
					ctx.Buf.DrawText(rightX-dw+2, y, dw-2, dur, t.TextMuted, color.None, 0)
				}
			},
		})
		if sa, ok := subByCall[c.ID]; ok {
			subBr := "└─ "
			if idx < len(m.Calls)-1 {
				subBr = "├─ "
			}
			rows = append(rows, makeSubagentRow(sa, subBr, cfg.Hits.allocSub(sa.ID), g))
		}
		if c.Name == "edit_file" {
			args := info.Args
			if newS, ok := args["new"].(string); ok {
				p, _ := args["path"].(string)
				oldS, _ := args["old"].(string)
				create, _ := args["create"].(bool)
				d := diffview.Compute(p, oldS, newS, create)
				diffW := max(16, g.frameW-g.textOff)
				if cfg.SplitDiff && diffW >= 88 {
					for _, sr := range d.SplitRows() {
						srow := sr
						rows = append(rows, widget.ScrollRow{
							Paint: func(ctx *scene.Context, x, y, w int) {
								wx := x + g.padX + g.textOff
								ctx.Buf.FillRect(buffer.Rect{X: wx, Y: y, W: diffW, H: 1}, t.Plane)
								ctx.Buf.SetRune(wx, y, '│', t.Rail, color.None, 0)
								diffview.PaintSplitRow(ctx.Buf, wx+2, y, max(0, diffW-3), srow, t)
							},
						})
					}
				} else {
					urows, omitted := d.UnifiedRows(10)
					uW := min(diffW, g.proseW)
					for _, ur := range urows {
						urow := ur
						rows = append(rows, widget.ScrollRow{
							Paint: func(ctx *scene.Context, x, y, w int) {
								wx := x + g.padX + g.textOff
								ctx.Buf.FillRect(buffer.Rect{X: wx, Y: y, W: uW, H: 1}, t.Plane)
								ctx.Buf.SetRune(wx, y, '│', t.Rail, color.None, 0)
								diffview.PaintUnifiedRow(ctx.Buf, wx+2, y, max(0, uW-3), urow, t)
							},
						})
					}
					if omitted > 0 {
						msg := fmt.Sprintf("… 省略 %d 行（Ctrl+D 查看完整 Diff）", omitted)
						rows = append(rows, widget.ScrollRow{
							Paint: func(ctx *scene.Context, x, y, w int) {
								wx := x + g.padX + g.textOff
								ctx.Buf.SetRune(wx, y, '│', t.Rail, color.None, 0)
								ctx.Buf.DrawTextTrunc(wx+2, y, max(0, uW-2), msg, t.TextMuted, color.None, 0)
							},
						})
					}
				}
			}
		}
	}
	return rows, false
}

func buildWelcomeRows(ctx *scene.Context, g tapeGrid, cfg TranscriptConfig) []widget.ScrollRow {
	t := ctx.Theme
	model := CleanText(cfg.ModelName)
	if model == "" {
		model = "未配置模型（输入 /setup）"
	}
	ctxStr := ""
	if cfg.ContextWindow > 0 {
		ctxStr = " · " + formatCompactTokens(cfg.ContextWindow)
	}
	ws := shortHomePath(CleanText(cfg.Workspace))
	if cfg.WorktreeBranch != "" {
		ws += " (" + CleanText(cfg.WorktreeBranch) + ")"
	}
	daemonDot, daemonCol, daemonLabel := "● ", t.Success, "cobod 已连接"
	if cfg.ConnState == "reconnecting" || cfg.ConnState == "connecting" {
		daemonDot, daemonCol, daemonLabel = "● ", t.Warning, "正在连接 cobod…"
	} else if cfg.ConnState == "error" {
		daemonDot, daemonCol, daemonLabel = "✕ ", t.Danger, "cobod 未连接"
	}

	var recent []app.Session
	for _, s := range cfg.RecentSessions {
		if len(recent) >= 3 {
			break
		}
		recent = append(recent, s)
	}

	content := []widget.ScrollRow{
		{Paint: func(c *scene.Context, x, y, w int) {
			bx := x + g.padX
			c.Buf.SetRune(bx, y, '◆', t.Accent, color.None, buffer.AttrBold)
			c.Buf.DrawText(bx+3, y, 6, "cobo", t.TextPrimary, color.None, buffer.AttrBold)
			c.Buf.DrawTextTrunc(bx+9, y, max(0, g.frameW-9), "常驻后台的本机工程代理", t.TextMuted, color.None, 0)
		}},
		{Paint: func(c *scene.Context, x, y, w int) {
			c.Buf.DrawTextTrunc(x+g.padX+3, y, max(0, g.frameW-3), "关闭终端不中断任务 · 每次修改自动记录检查点 /undo", t.TextMuted, color.None, 0)
		}},
		{},
		{Paint: func(c *scene.Context, x, y, w int) {
			bx := x + g.padX
			c.Buf.SetRune(bx, y, '│', t.Hairline, color.None, 0)
			c.Buf.DrawText(bx+3, y, 6, "目录  ", t.TextMuted, color.None, 0)
			c.Buf.DrawTextTrunc(bx+9, y, max(0, g.frameW-9), ws, t.TextSecondary, color.None, 0)
		}},
		{Paint: func(c *scene.Context, x, y, w int) {
			bx := x + g.padX
			c.Buf.SetRune(bx, y, '│', t.Hairline, color.None, 0)
			c.Buf.DrawText(bx+3, y, 6, "模型  ", t.TextMuted, color.None, 0)
			c.Buf.DrawTextTrunc(bx+9, y, max(0, g.frameW-9), model+ctxStr+" · "+ModeLabel(cfg.ModeID), t.TextSecondary, color.None, 0)
		}},
		{Paint: func(c *scene.Context, x, y, w int) {
			bx := x + g.padX
			c.Buf.SetRune(bx, y, '│', t.Hairline, color.None, 0)
			c.Buf.DrawText(bx+3, y, 6, "后台  ", t.TextMuted, color.None, 0)
			c.Buf.DrawText(bx+9, y, 2, daemonDot, daemonCol, color.None, 0)
			extra := ""
			if len(cfg.RecentSessions) > 0 {
				extra = fmt.Sprintf(" · %d 个会话可接回", len(cfg.RecentSessions))
			}
			c.Buf.DrawTextTrunc(bx+11, y, max(0, g.frameW-11), daemonLabel+extra, t.TextSecondary, color.None, 0)
		}},
	}

	if len(recent) > 0 {
		content = append(content,
			widget.ScrollRow{},
			widget.ScrollRow{Paint: func(c *scene.Context, x, y, w int) {
				c.Buf.DrawTextTrunc(x+g.padX+3, y, max(0, g.frameW-3), "最近会话（点击或 Ctrl+X s 切换）", t.TextMuted, color.None, 0)
			}},
		)
		for i, rs := range recent {
			sess := rs
			idxStr := fmt.Sprintf("%02d", i+1)
			hitID := cfg.Hits.allocSession(sess.ID)
			title := CleanText(sess.Title)
			if title == "" {
				title = filepath.Base(sess.Workspace)
			}
			isFirst := i == 0
			content = append(content, widget.ScrollRow{
				HitID: hitID,
				Paint: func(c *scene.Context, x, y, w int) {
					bx := x + g.padX + 3
					maxW := min(max(16, g.frameW-3), 68)
					numCol := t.TextMuted
					ttlCol := t.TextMuted
					if isFirst {
						numCol = t.Accent
						ttlCol = t.TextSecondary
					}
					c.Buf.DrawText(bx, y, 3, idxStr+" ", numCol, color.None, 0)
					tag := ModeShort(sess.Mode)
					tw := len(tag) + 2
					c.Buf.DrawTextTrunc(bx+4, y, max(0, maxW-4-tw), title, ttlCol, color.None, 0)
					if maxW > tw+12 {
						c.Buf.DrawText(bx+maxW-tw+2, y, tw-2, tag, t.TextMuted, color.None, 0)
					}
				},
			})
		}
	}

	content = append(content,
		widget.ScrollRow{},
		widget.ScrollRow{Paint: func(c *scene.Context, x, y, w int) {
			widget.DrawHints(c, x+g.padX+3, y, max(0, g.frameW-3), []widget.Hint{
				{Key: "/", Desc: "命令"},
				{Key: "@", Desc: "引用文件"},
				{Key: "!", Desc: "本地 Shell"},
				{Key: "/sessions", Desc: "历史会话"},
				{Key: "/setup", Desc: "配置模型"},
			})
		}},
	)

	// Anchor calmly near the upper third (capped at 4 blank rows so tall screens feel intentional, not empty).
	topPad := min(4, max(2, (cfg.ViewportH-len(content))/3))
	out := make([]widget.ScrollRow, 0, topPad+len(content))
	for range topPad {
		out = append(out, widget.ScrollRow{})
	}
	return append(out, content...)
}

func makeSubagentRow(sa app.SubagentEvent, branch string, hitID uint32, g tapeGrid) widget.ScrollRow {
	if branch == "" {
		branch = "└─ "
	}
	return widget.ScrollRow{
		HitID: hitID,
		Paint: func(c *scene.Context, x, y, w int) {
			t := c.Theme
			bx := x + g.padX + g.spineOff
			rightX := x + g.padX + g.frameW
			c.Buf.DrawText(bx, y, 3, branch, t.Rail, color.None, 0)
			glyph, gCol := "✓ ", t.Success
			if IsSubagentRunning(sa) {
				glyph, gCol = "● ", widget.PulseColor(c.Now, t.Accent, t.TextMuted)
			} else if sa.Phase == "failed" {
				glyph, gCol = "✕ ", t.Danger
			} else if sa.Phase != "completed" {
				glyph, gCol = "⊘ ", t.TextMuted
			}
			c.Buf.DrawText(bx+3, y, 2, glyph, gCol, color.None, 0)
			role := CleanText(sa.Role)
			if role == "" {
				role = "task"
			}
			meta := role
			if sa.Turn > 0 {
				meta += fmt.Sprintf(" · t%d", sa.Turn)
			}
			if mName := CleanText(sa.Model); mName != "" && g.frameW >= 68 {
				meta += " · " + mName
			}
			detail := CleanText(sa.Summary)
			if detail == "" {
				detail = CleanText(sa.Detail)
			}
			if detail == "" {
				detail = CleanText(sa.Task)
			}
			label := fmt.Sprintf("[%s] %s", meta, subagentPhaseZH(sa.Phase))
			if detail != "" {
				snipCap := max(12, g.frameW-g.spineOff-len(label)-10)
				label += " · " + singleLineSnippet(detail, snipCap)
			}
			lblCol := t.TextSecondary
			if IsSubagentRunning(sa) {
				lblCol = t.TextPrimary
			} else if sa.Phase == "failed" {
				lblCol = t.Danger
			}
			avail := max(0, rightX-(bx+5))
			if avail > 2 {
				c.Buf.DrawTextTrunc(bx+5, y, avail-2, label, lblCol, color.None, 0)
				c.Buf.DrawText(rightX-2, y, 2, " ›", t.TextMuted, color.None, 0)
			}
		},
	}
}

func isSignedDigits(s string, sign byte) bool {
	if len(s) < 2 || s[0] != sign {
		return false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func stripWorkspaceCD(summary, workspace string) string {
	ws := strings.TrimSpace(workspace)
	if ws == "" || summary == "" {
		return summary
	}
	for _, prefix := range []string{
		"cd " + ws + " && ",
		"cd '" + ws + "' && ",
		`cd "` + ws + `" && `,
	} {
		summary = strings.ReplaceAll(summary, prefix, "")
	}
	return summary
}

func drawStatBadge(b *buffer.Buffer, x, y, maxW int, badge string, t theme.Theme) int {
	if maxW <= 0 || badge == "" {
		return 0
	}
	parts := strings.Fields(badge)
	cx := x
	for i, part := range parts {
		if cx >= x+maxW {
			break
		}
		if i > 0 {
			cx += b.DrawText(cx, y, x+maxW-cx, " ", t.TextMuted, color.None, 0)
		}
		fg := t.TextMuted
		if isSignedDigits(part, '+') {
			fg = t.DiffAddFG
		} else if isSignedDigits(part, '-') && i > 0 && isSignedDigits(parts[i-1], '+') {
			fg = t.DiffDelFG
		}
		cx += b.DrawTextTrunc(cx, y, x+maxW-cx, part, fg, color.None, 0)
	}
	return cx - x
}

func drawNarrativeWithDiffTint(b *buffer.Buffer, x, y, maxW int, summary string, baseFG color.RGBA, t theme.Theme) int {
	if maxW <= 0 || summary == "" {
		return 0
	}
	mode := b.WidthMode()
	if text.StringWidth(summary, mode) > maxW {
		return b.DrawTextTrunc(x, y, maxW, summary, baseFG, color.None, 0)
	}
	parts := strings.Split(summary, " ")
	cx := x
	for i, part := range parts {
		if cx >= x+maxW {
			break
		}
		if i > 0 {
			cx += b.DrawText(cx, y, x+maxW-cx, " ", baseFG, color.None, 0)
		}
		fg := baseFG
		if isSignedDigits(part, '+') {
			fg = t.DiffAddFG
		} else if isSignedDigits(part, '-') && i > 0 && isSignedDigits(parts[i-1], '+') {
			fg = t.DiffDelFG
		} else if part == "·" {
			fg = t.Rail
		}
		cx += b.DrawText(cx, y, x+maxW-cx, part, fg, color.None, 0)
	}
	return cx - x
}

func toolVerbTag(name string) string {
	switch name {
	case "shell", "start_terminal":
		return "exec"
	case "glob", "web_search", "session_search", "search_tools", "lsp":
		return "find"
	case "web_fetch":
		return "fetch"
	case "todo":
		return "plan"
	case "ask_user":
		return "ask"
	case "memory":
		return "mem"
	case "skill_manage":
		return "skill"
	case "read_file":
		return "read"
	case "edit_file", "apply_patch":
		return "edit"
	case "search":
		return "grep"
	case "list_files":
		return "ls"
	default:
		return ""
	}
}

func shortHomePath(p string) string {
	if p == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(os.PathSeparator)) {
			return "~" + p[len(home):]
		}
	}
	return p
}

func phaseLabel(p app.Partial, ar *app.Run) string {
	switch p.Phase {
	case "requesting":
		if p.Attempt > 1 {
			return fmt.Sprintf("正在请求模型（第 %d 次）…", p.Attempt)
		}
		return "正在请求模型…"
	case "retrying":
		return fmt.Sprintf("请求重试中（第 %d 次）…", max(1, p.Attempt))
	case "compacting":
		return "正在压缩会话上下文…"
	case "streaming":
		return "正在思考与生成…"
	default:
		if ar.State == "queued" {
			return "排队等待执行…"
		}
		return "思考中…"
	}
}

func previewTailLines(chunks []agent.OutputChunk, limit int) []string {
	var sb strings.Builder
	for _, ch := range chunks {
		sb.WriteString(CleanText(ch.Text))
	}
	raw := strings.TrimRight(sb.String(), "\n")
	if raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines
}

func singleLineSnippet(s string, maxChars int) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if s == "" || maxChars <= 0 {
		return ""
	}
	gs := text.Graphemes(s)
	if len(gs) <= maxChars {
		return s
	}
	return strings.Join(gs[:max(1, maxChars-1)], "") + "…"
}

func subagentPhaseZH(phase string) string {
	switch phase {
	case "queued":
		return "排队中"
	case "started":
		return "启动中"
	case "running":
		return "运行中"
	case "completed":
		return "已完成"
	case "failed":
		return "失败"
	case "cancelled":
		return "已取消"
	case "interrupted":
		return "已中断"
	default:
		return CleanText(phase)
	}
}
