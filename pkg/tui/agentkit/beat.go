package agentkit

import (
	"path/filepath"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// maxCollapsedReasoningLines caps per-step reasoning inside an individually expanded
// Aperture Plate so clicking one step never blows the viewport off-screen. Global
// Ctrl+R mode (TranscriptView.ShowReasoning == true) shows up to maxXRayReasoningLines.
const (
	maxBeatReasoningLines = 12
	maxXRayReasoningLines = 64
	maxBeatCmdWrapLines   = 4
)

// FormatWorkMetrics formats shared micro-counters (e.g. "read 3 · search 2").
func FormatWorkMetrics(loc i18n.Bundle, reads, searches, lists, cmds, edits, recovered int) string {
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	var parts []string
	if reads > 0 {
		parts = append(parts, loc.T(i18n.KeyBeatReadCount, "n", reads))
	}
	if searches > 0 {
		parts = append(parts, loc.T(i18n.KeyBeatSearchCount, "n", searches))
	}
	if lists > 0 {
		parts = append(parts, loc.T(i18n.KeyBeatListCount, "n", lists))
	}
	if cmds > 0 {
		parts = append(parts, loc.T(i18n.KeyBeatCmdCount, "n", cmds))
	}
	if edits > 0 {
		parts = append(parts, loc.T(i18n.KeyBeatEditCount, "n", edits))
	}
	if recovered > 0 {
		parts = append(parts, loc.T(i18n.KeyBeatRecovered, "n", recovered))
	}
	return strings.Join(parts, " · ")
}

// FormatBeatHeader formats the honest, clue-rich headline + meta suffix for a BlockWorkBeat.
func FormatBeatHeader(loc i18n.Bundle, beat *WorkBeatSummary) (main, meta string) {
	if beat == nil {
		return "", ""
	}
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	if beat.Kind == "commands" {
		main = loc.T(i18n.KeyEarlierCmds, "n", max(1, beat.Commands))
		if beat.RecoveredErrors > 0 {
			main += " · " + loc.T(i18n.KeyBeatRecovered, "n", beat.RecoveredErrors)
		}
		if beat.TotalMs > 0 {
			meta = toolrender.FormatDuration(beat.TotalMs)
		}
		return main, meta
	}

	metrics := FormatWorkMetrics(loc, beat.Reads, beat.Searches, beat.Lists, beat.Commands, beat.Edits, beat.RecoveredErrors)
	title := strings.TrimSpace(beat.Title)
	if title == "" {
		if beat.Commands > 0 || beat.Edits > 0 || beat.Other > 0 {
			title = loc.T(i18n.KeyBeatWorking)
		} else {
			title = loc.T(i18n.KeyBeatExplore)
			if len(beat.SampleFiles) > 0 {
				files := beat.SampleFiles
				if len(files) > 2 {
					files = files[:2]
				}
				title += " " + strings.Join(files, ", ")
			}
		}
	}
	if metrics != "" {
		main = title + " · " + metrics
	} else {
		main = title
	}
	if beat.TotalMs > 0 {
		meta = toolrender.FormatDuration(beat.TotalMs)
	}
	return main, meta
}

// LatestThoughtLine extracts the newest crisp non-empty sentence/line from live
// streaming reasoning. Kept exported for downstream pkg/tui/agentkit callers.
func LatestThoughtLine(raw string) string {
	norm := raw
	if strings.IndexByte(norm, '\r') >= 0 {
		norm = strings.ReplaceAll(strings.ReplaceAll(norm, "\r\n", "\n"), "\r", "\n")
	}
	lines := strings.Split(norm, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		s := strings.TrimSpace(lines[i])
		if s == "" {
			continue
		}
		s = strings.TrimLeft(s, "#>-*• ")
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		for _, sep := range []string{"。", ". ", "; "} {
			if idx := strings.LastIndex(s, sep); idx >= 0 {
				tail := strings.TrimSpace(s[idx+len(sep):])
				if len([]rune(tail)) >= 8 {
					return tail
				}
			}
		}
		return s
	}
	return ""
}

func beatHasReasoning(beat *WorkBeatSummary) bool {
	if beat == nil {
		return false
	}
	for _, st := range beat.Steps {
		if strings.TrimSpace(st.Reasoning) != "" {
			return true
		}
	}
	return false
}

func beatCombinedReasoning(beat *WorkBeatSummary) string {
	if beat == nil {
		return ""
	}
	var parts []string
	for _, st := range beat.Steps {
		if rs := strings.TrimSpace(st.Reasoning); rs != "" {
			parts = append(parts, rs)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (tr *transcriptRenderer) beatExpanded(b Block) bool {
	if b.Beat == nil {
		return false
	}
	return tr.tv.expanded[b.ID] || b.Beat.HasUnresolvedError
}

func (tr *transcriptRenderer) beatCallLines(b Block, c ToolCall, g TapeGrid, loc i18n.Bundle, mode text.WidthMode) ([]string, int) {
	if loc.ID == "" {
		loc = tr.tv.tools.Locale()
	}
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	info := c.ToCallInfo()
	desc := tr.describeCallCompact(c, info, loc)
	stageW := max(10, g.FrameW)
	rowSpan := max(4, stageW-1-(g.TextOff+2))
	rightUsed := 0
	if c.DurationMs > 0 {
		rightUsed = measureRightTelemetryWidth(12, rowSpan, []telemetrySeg{{
			text: toolrender.FormatDuration(c.DurationMs),
		}}, mode)
	}
	rowW := rowSpan
	if rightUsed > 0 {
		rowW = max(4, rowW-rightUsed-2)
	}
	if b.Beat != nil && b.Beat.Kind == "commands" && tr.tv.expanded[b.ID] && text.StringWidth(desc, mode) > rowW {
		raw := rawShellCommand(c, info, tr.tv.tools)
		if raw != "" {
			if !strings.HasPrefix(raw, "$ ") {
				raw = "$ " + raw
			}
			return wrapExpandedPayload(raw, rowW, maxBeatCmdWrapLines, mode)
		}
		return wrapExpandedPayload(desc, rowW, maxBeatCmdWrapLines, mode)
	}
	return []string{desc}, 0
}

func (tr *transcriptRenderer) measureWorkBeat(b Block, g TapeGrid, ctx *ui.MeasureCtx) int {
	if b.Beat == nil {
		return 1
	}
	exp := tr.beatExpanded(b)
	thinkingOpen := tr.tv.isBlockThinkingOpen(b) && beatHasReasoning(b.Beat)
	if !exp {
		eyebrowH := 0
		if thinkingOpen {
			eyebrowH = measureCausalThinkingEyebrow(beatCombinedReasoning(b.Beat), g, tr.toolReasoningLimit(), ctx.WidthMode)
		}
		return eyebrowH + 2 // optional Causal Thinking Eyebrow + 1 Swiss telemetry row + 1 Canvas breathing row
	}
	reasonLimit := tr.toolReasoningLimit()
	rows := 1 // unified Plane header
	stageW := max(10, g.FrameW)
	innerW := max(10, stageW-1-g.TextOff)
	for _, st := range b.Beat.Steps {
		if thinkingOpen {
			if rs := strings.TrimSpace(st.Reasoning); rs != "" {
				lines := wrapSimple(rs, innerW, ctx.WidthMode)
				rows += min(len(lines), reasonLimit)
			}
		}
		for _, c := range st.Calls {
			callLines, _ := tr.beatCallLines(b, c, g, ctx.Locale, ctx.WidthMode)
			rows += max(1, len(callLines))
			if c.State == "running" || c.State == "pending" {
				rows += tr.tv.livePreviewHeight(c)
			} else if isToolFailedState(c.State) && strings.TrimSpace(c.Outcome) != "" {
				rows++
			}
		}
	}
	return rows + 1 // +1 trailing Canvas breathing row
}

func (tr *transcriptRenderer) paintWorkBeat(b Block, r buffer.Rect, g TapeGrid, ctx *ui.PaintCtx) {
	if b.Beat == nil || r.Empty() {
		return
	}
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	beat := b.Beat
	exp := tr.beatExpanded(b)
	hasReason := beatHasReasoning(beat)
	thinkingOpen := hasReason && tr.tv.isBlockThinkingOpen(b)

	stageX := r.X + g.PadX
	stageW := max(10, g.FrameW)
	stageRight := stageX + stageW
	spineX := stageX + g.SpineOff
	textX := stageX + g.TextOff

	delete(tr.tv.thinkingToggleRects, b.ID)
	delete(tr.tv.thinkingBodyRects, b.ID)

	// When beat is collapsed and Thinking is open, paint the Causal Thinking Eyebrow
	// directly ABOVE the collapsed beat row (Cause -> Effect).
	cardY := r.Y
	if !exp && thinkingOpen && r.H > 2 {
		eyeH, eyeRect := paintCausalThinkingEyebrow(
			buf, stageX, cardY, stageW, spineX, textX, max(0, r.H-2),
			beatCombinedReasoning(beat), tr.toolReasoningLimit(), th, ctx.Locale,
		)
		if eyeH > 0 {
			tr.tv.thinkingBodyRects[b.ID] = eyeRect
			cardY += eyeH
		}
	}
	if cardY >= r.Bottom() {
		return
	}

	// Build left verb + target and right-aligned Swiss telemetry segments.
	var verb, target string
	var segs []telemetrySeg

	if beat.Kind == "commands" {
		verb = ctx.T(i18n.KeyVerbShell)
		target = ctx.T(i18n.KeyEarlierCmds, "n", max(1, beat.Commands))
		if beat.HasUnresolvedError {
			segs = append(segs, telemetrySeg{text: ctx.T(i18n.KeyToolFailed), fg: th.Danger, attr: buffer.AttrBold})
		}
		if beat.RecoveredErrors > 0 {
			segs = append(segs, telemetrySeg{text: ctx.T(i18n.KeyBeatRecovered, "n", beat.RecoveredErrors), fg: th.TextMuted})
		}
		if hasReason {
			segs = append(segs, thinkingTelemetrySeg(thinkingOpen, ctx.Locale, th))
		}
		if beat.TotalMs > 0 {
			segs = append(segs, telemetrySeg{text: toolrender.FormatDuration(beat.TotalMs), fg: th.TextMuted})
		}
	} else {
		verb = ctx.T(i18n.KeyBeatExplore)
		if strings.TrimSpace(beat.Title) != "" {
			target = strings.TrimSpace(beat.Title)
		} else if len(beat.SampleFiles) > 0 {
			files := beat.SampleFiles
			if len(files) > 2 {
				files = files[:2]
			}
			target = strings.Join(files, ", ")
		}
		if beat.HasUnresolvedError {
			segs = append(segs, telemetrySeg{text: ctx.T(i18n.KeyToolFailed), fg: th.Danger, attr: buffer.AttrBold})
		}
		if hasReason {
			segs = append(segs, thinkingTelemetrySeg(thinkingOpen, ctx.Locale, th))
		}
		if m := FormatWorkMetrics(ctx.Locale, beat.Reads, beat.Searches, beat.Lists, beat.Commands, beat.Edits, beat.RecoveredErrors); m != "" {
			segs = append(segs, telemetrySeg{text: m, fg: th.TextMuted})
		}
		if beat.TotalMs > 0 {
			segs = append(segs, telemetrySeg{text: toolrender.FormatDuration(beat.TotalMs), fg: th.TextMuted})
		}
	}

	if exp {
		railCol := th.Accent
		if beat.HasUnresolvedError {
			railCol = th.Danger
		}
		widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: cardY, W: stageW, H: 1}, th.Plane, railCol)
	}

	caret := "◇ "
	caretCol := th.TextMuted
	verbCol, targetCol := th.TextMuted, th.TextSecondary
	var verbAttr, targetAttr buffer.Attr
	if exp {
		caret, caretCol = "◈ ", th.Accent
		verbCol, targetCol = th.TextSecondary, th.TextPrimary
		verbAttr, targetAttr = buffer.AttrBold, buffer.AttrBold
	}
	if beat.HasUnresolvedError {
		caret, caretCol = "✕ ", th.Danger
		verbCol = th.Danger
	}
	buf.DrawText(spineX, cardY, 2, caret, caretCol, color.None, 0)

	rightUsed, thinkRect := paintRightTelemetryWithHit(buf, textX+18, stageRight-1, cardY, segs, th)
	if !thinkRect.Empty() {
		tr.tv.thinkingToggleRects[b.ID] = thinkRect
	}
	availW := max(4, stageRight-1-textX)
	if rightUsed > 0 {
		availW = max(4, availW-rightUsed-3)
	}
	paintSwissVerbTarget(buf, textX, cardY, availW, verb, target, verbCol, targetCol, verbAttr, targetAttr, ctx.Locale, g.ProseW)

	if !exp {
		return
	}

	// Unified recessed Aperture Plate body below Plane header.
	bodyY := cardY + 1
	bodyH := max(0, r.Bottom()-bodyY-1)
	if bodyH <= 0 {
		return
	}
	bodyBottom := bodyY + bodyH
	bodyBG := th.Recess
	if bodyBG.IsNone() {
		bodyBG = th.Plane
	}
	buf.FillRect(buffer.Rect{X: stageX, Y: bodyY, W: stageW, H: bodyH}, bodyBG)
	for row := bodyY; row < bodyBottom; row++ {
		buf.SetRune(stageX, row, '│', th.Hairline, color.None, 0)
	}

	reasonLimit := tr.toolReasoningLimit()
	innerW := max(10, stageRight-1-textX)
	y := bodyY

	for _, st := range beat.Steps {
		if y >= bodyBottom {
			break
		}
		if thinkingOpen {
			if rs := strings.TrimSpace(st.Reasoning); rs != "" {
				lines := wrapSimple(rs, innerW, mode)
				shown := min(len(lines), reasonLimit)
				rOmit := max(0, len(lines)-shown)
				for li := 0; li < shown && y < bodyBottom; li++ {
					lineW := innerW
					if li == shown-1 && rOmit > 0 {
						tag := formatMoreLinesShort(ctx.Locale, rOmit)
						tw := text.StringWidth(tag, mode)
						if tw+10 < innerW {
							buf.DrawText(stageRight-1-tw, y, tw, tag, th.TextMuted, color.None, 0)
							lineW = innerW - tw - 2
						}
					}
					buf.DrawTextTrunc(textX, y, lineW, lines[li], th.TextMuted, color.None, buffer.AttrItalic)
					y++
				}
			}
		}
		for _, c := range st.Calls {
			if y >= bodyBottom {
				break
			}
			stGlyph, stCol := "✓", th.Success
			switch {
			case isToolFailedState(c.State):
				stGlyph, stCol = "✕", th.Danger
			case c.State == "running" || c.State == "pending":
				stGlyph = "●"
				if ctx.ReducedMotion() {
					stCol = th.Accent
				} else {
					stCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
				}
			}
			buf.DrawText(textX, y, 2, stGlyph+" ", stCol, color.None, 0)

			callLines, callOmit := tr.beatCallLines(b, c, g, ctx.Locale, mode)
			descCol := th.TextSecondary
			if c.State == "running" || c.State == "pending" {
				descCol = th.TextPrimary
			}
			rowRightUsed := 0
			if c.DurationMs > 0 {
				rowRightUsed = paintRightTelemetry(buf, textX+14, stageRight-1, y, []telemetrySeg{{
					text: toolrender.FormatDuration(c.DurationMs),
					fg:   th.TextMuted,
				}}, th)
			}
			rowW := max(4, stageRight-1-(textX+2))
			firstW := rowW
			if rowRightUsed > 0 {
				firstW = max(4, rowW-rowRightUsed-2)
			}
			for ci, cl := range callLines {
				if y >= bodyBottom {
					break
				}
				lx := textX + 2
				lw := firstW
				if ci > 0 {
					lx = textX + 4
					lw = max(4, stageRight-1-lx)
				}
				if ci == len(callLines)-1 && callOmit > 0 {
					tag := formatMoreLinesShort(ctx.Locale, callOmit)
					tw := text.StringWidth(tag, mode)
					if tw+8 < lw {
						buf.DrawText(stageRight-1-tw, y, tw, tag, th.TextMuted, color.None, 0)
						lw -= tw + 2
					}
				}
				buf.DrawTextTrunc(lx, y, lw, cl, descCol, color.None, 0)
				y++
			}

			if isToolFailedState(c.State) && strings.TrimSpace(c.Outcome) != "" && y < bodyBottom {
				buf.SetRune(textX+2, y, '│', th.Danger, color.None, 0)
				buf.DrawTextTrunc(textX+4, y, max(0, stageRight-1-(textX+4)), cleanInline(c.Outcome), th.Danger, color.None, 0)
				y++
			}
		}
	}
}

func (tr *transcriptRenderer) describeCallCompact(c ToolCall, info toolrender.CallInfo, _ i18n.Bundle) string {
	if lbl, ok := tr.tv.tools.ShellHeadline(info); ok || lbl != "" {
		return lbl
	}
	desc := tr.tv.tools.Describe(info)
	if tr.tv.tools.Lookup(c.Name).Category() == toolrender.CatCommand && desc != "" && !strings.HasPrefix(desc, "$ ") {
		desc = "$ " + desc
	}
	return desc
}

func shortBeatFile(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return filepath.Base(raw)
}
