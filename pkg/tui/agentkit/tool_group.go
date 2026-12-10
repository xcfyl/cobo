package agentkit

import (
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

const maxExpandedToolOutputLines = 12

func (tr *transcriptRenderer) toolGroupShowsReasoning(b Block) bool {
	if strings.TrimSpace(b.Reasoning) == "" {
		return false
	}
	return tr.tv.showReasoning || tr.tv.expanded[b.ID]
}

func (tr *transcriptRenderer) toolReasoningLimit() int {
	if tr.tv.showReasoning {
		return maxXRayReasoningLines
	}
	return maxBeatReasoningLines
}

func (tr *transcriptRenderer) measureToolGroup(b Block, g TapeGrid, ctx *ui.MeasureCtx) int {
	reasonExtra := 0
	if tr.toolGroupShowsReasoning(b) {
		lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), ctx.WidthMode)
		shown := min(len(lines), tr.toolReasoningLimit())
		reasonExtra = 1 + shown + 1
		if len(lines) > shown {
			reasonExtra++
		}
	}
	if len(b.Calls) == 0 {
		return max(1, reasonExtra+1)
	}

	// Single-call clean layout: no redundant "Running 1 command" wrapper row!
	if len(b.Calls) == 1 {
		c := b.Calls[0]
		if c.State == "running" || c.State == "pending" {
			return reasonExtra + 1 + min(len(c.Preview), 3) + 1
		}
		if tr.tv.expanded[b.ID] {
			rows := 1 // headline
			info := c.ToCallInfo()
			if _, hasDesc := tr.tv.tools.ShellHeadline(info); hasDesc {
				rows++ // reveal raw `$ <command>`
			}
			outLines, omitted := expandedToolOutputLines(c, maxExpandedToolOutputLines)
			rows += len(outLines)
			if omitted > 0 {
				rows++
			}
			return reasonExtra + rows + 1
		}
		outLines, omitted := tr.collapsedToolOutcomeLines(c)
		extra := len(outLines)
		if omitted > 0 {
			extra++
		}
		return reasonExtra + 1 + extra + 1
	}

	// Multi-call fallback for direct external BlockToolGroup callers.
	hasActive := false
	extra := 0
	for _, c := range b.Calls {
		if c.State == "running" || c.State == "pending" {
			hasActive = true
			extra += min(len(c.Preview), 3)
		}
	}
	if hasActive || tr.tv.expanded[b.ID] {
		for _, c := range b.Calls {
			if c.State != "running" && c.State != "pending" && strings.TrimSpace(c.Outcome) != "" && tr.showOutcomeLine(b, c) {
				extra++
			}
		}
		return reasonExtra + 1 + len(b.Calls) + extra + 1
	}
	return reasonExtra + 2
}

func (tr *transcriptRenderer) paintToolGroup(b Block, r buffer.Rect, g TapeGrid, ctx *ui.PaintCtx) {
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	baseY := r.Y
	spineX := r.X + g.PadX + g.SpineOff
	textX := r.X + g.PadX + g.TextOff

	if tr.toolGroupShowsReasoning(b) && baseY < r.Bottom() {
		buf.DrawText(spineX, baseY, 2, "◈ ", th.TextMuted, color.None, 0)
		buf.DrawTextTrunc(textX, baseY, g.ProseW, ctx.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, 0)
		lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), mode)
		shown := min(len(lines), tr.toolReasoningLimit())
		for i := 0; i < shown && baseY+1+i < r.Bottom(); i++ {
			buf.SetRune(textX, baseY+1+i, '│', th.Rail, color.None, 0)
			buf.DrawTextTrunc(textX+2, baseY+1+i, max(0, g.ProseW-2), lines[i], th.TextSecondary, color.None, 0)
		}
		baseY += 1 + shown
		if len(lines) > shown && baseY < r.Bottom() {
			buf.SetRune(textX, baseY, '│', th.Rail, color.None, 0)
			buf.DrawTextTrunc(textX+2, baseY, max(0, g.ProseW-2), ctx.T(i18n.KeyMoreLines, "n", len(lines)-shown), th.TextMuted, color.None, 0)
			baseY++
		}
		baseY++ // 1 breathing row between reasoning and tool header
	}
	if baseY >= r.Bottom() || len(b.Calls) == 0 {
		return
	}

	if len(b.Calls) == 1 {
		tr.paintSingleToolCall(b, b.Calls[0], baseY, r.Bottom(), spineX, textX, g, ctx)
		return
	}
	tr.paintMultiToolGroup(b, baseY, r.Bottom(), spineX, textX, g, ctx)
}

func (tr *transcriptRenderer) paintSingleToolCall(
	b Block, c ToolCall, baseY, bottom, spineX, textX int, g TapeGrid, ctx *ui.PaintCtx,
) {
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	info := c.ToCallInfo()
	cat := tr.tv.tools.Lookup(c.Name).Category()
	isRunning := c.State == "running" || c.State == "pending"
	isFailed := c.State == "failed"
	isReadOnly := cat == toolrender.CatRead || cat == toolrender.CatSearch || cat == toolrender.CatList
	exp := tr.tv.expanded[b.ID]

	// Chronicle Tape geometric spine:
	//   ● (running) / ✕ (failed) / ◈ (expanded) / ◇ (single read-only) / ▪ (edit / shell / other)
	caret := "▪ "
	caretCol := th.TextMuted
	switch {
	case isRunning:
		caret = "● "
		if ctx.ReducedMotion() {
			caretCol = th.Accent
		} else {
			caretCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
		}
	case isFailed:
		caret = "✕ "
		caretCol = th.Danger
	case exp:
		caret = "◈ "
		caretCol = th.Accent
	case isReadOnly:
		caret = "◇ "
		caretCol = th.TextMuted
	case cat == toolrender.CatEdit:
		caret = "▪ "
		caretCol = th.AccentSoft
	}
	buf.DrawText(spineX, baseY, 2, caret, caretCol, color.None, 0)

	mainSum, metaSum := tr.collapsedToolSummary(b, []toolrender.CallInfo{info}, ctx.Locale)
	failTag := ""
	if isFailed {
		failTag = ctx.T(i18n.KeyToolFailed)
	}
	var suffixParts []string
	if failTag != "" {
		suffixParts = append(suffixParts, failTag)
	}
	if !isRunning && metaSum != "" {
		suffixParts = append(suffixParts, metaSum)
	}

	mainCol := th.TextSecondary
	switch {
	case isRunning:
		mainCol = th.TextPrimary
	case isReadOnly && !exp && !isFailed:
		mainCol = th.TextMuted
	case isFailed || cat == toolrender.CatCommand:
		mainCol = th.TextPrimary
	}

	if len(suffixParts) == 0 {
		buf.DrawTextTrunc(textX, baseY, g.ProseW, mainSum, mainCol, color.None, 0)
	} else {
		tail := " · " + strings.Join(suffixParts, " · ")
		tw := text.StringWidth(tail, mode)
		if tw+12 < g.ProseW {
			drawn := buf.DrawTextTrunc(textX, baseY, g.ProseW-tw, mainSum, mainCol, color.None, 0)
			mx := textX + drawn
			mx += buf.DrawText(mx, baseY, max(0, textX+g.ProseW-mx), " · ", th.TextMuted, color.None, 0)
			if failTag != "" {
				mx += buf.DrawText(mx, baseY, max(0, textX+g.ProseW-mx), failTag, th.Danger, color.None, buffer.AttrBold)
				if !isRunning && metaSum != "" {
					mx += buf.DrawText(mx, baseY, max(0, textX+g.ProseW-mx), " · ", th.TextMuted, color.None, 0)
				}
			}
			if !isRunning && metaSum != "" {
				buf.DrawTextTrunc(mx, baseY, max(0, textX+g.ProseW-mx), metaSum, th.TextMuted, color.None, 0)
			}
		} else {
			buf.DrawTextTrunc(textX, baseY, g.ProseW, mainSum+tail, mainCol, color.None, 0)
		}
	}

	y := baseY + 1
	if y >= bottom {
		return
	}

	// 1. Live running tool: render 1–3 rolling stdout preview rows right in place!
	if isRunning {
		shownPrev := min(len(c.Preview), min(3, bottom-y))
		if shownPrev > 0 {
			wellW := max(8, g.ProseW)
			buf.FillRect(buffer.Rect{X: textX, Y: y, W: wellW, H: shownPrev}, th.Recess)
			for pi := range shownPrev {
				line := c.Preview[pi]
				buf.SetRune(textX, y, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(textX+2, y, max(0, wellW-3), line, previewLineColor(line, th), color.None, 0)
				y++
			}
		}
		return
	}

	// 2. Settled & expanded (clicked by user): reveal raw `$ cmd` (when description was shown)
	//    + up to 12 lines of actual result inside a crisp recessed rail well.
	if exp {
		if _, hasDesc := tr.tv.tools.ShellHeadline(info); hasDesc && y < bottom {
			rawCmd := tr.tv.tools.Describe(info)
			if rawCmd != "" && !strings.HasPrefix(rawCmd, "$ ") {
				rawCmd = "$ " + rawCmd
			}
			buf.DrawText(textX, y, 2, "│ ", th.Rail, color.None, 0)
			buf.DrawTextTrunc(textX+2, y, max(0, g.ProseW-2), rawCmd, th.TextMuted, color.None, 0)
			y++
		}
		outLines, omitted := expandedToolOutputLines(c, maxExpandedToolOutputLines)
		for _, line := range outLines {
			if y >= bottom {
				break
			}
			col := previewLineColor(line, th)
			if isFailed {
				col = th.Danger
			}
			buf.SetRune(textX, y, '│', th.Rail, color.None, 0)
			buf.DrawTextTrunc(textX+2, y, max(0, g.ProseW-2), cleanInline(line), col, color.None, 0)
			y++
		}
		if omitted > 0 && y < bottom {
			buf.SetRune(textX, y, '│', th.Rail, color.None, 0)
			buf.DrawTextTrunc(textX+2, y, max(0, g.ProseW-2), ctx.T(i18n.KeyMoreLines, "n", omitted), th.TextMuted, color.None, 0)
		}
		return
	}

	// 3. Settled & collapsed: 1–3 concise factual ⎿ outcome lines for commands & failures.
	outLines, omitted := tr.collapsedToolOutcomeLines(c)
	for li, line := range outLines {
		if y >= bottom {
			break
		}
		echoCol := th.TextMuted
		glyphCol := th.TextMuted
		if isFailed {
			echoCol = th.Danger
			glyphCol = th.Danger
		} else if li == 0 && outcomeLooksPositive(line, ctx.Locale) {
			echoCol = th.Success
			glyphCol = th.Success
		}
		if li == 0 {
			buf.DrawText(textX, y, 2, "⎿ ", glyphCol, color.None, 0)
		} else {
			railCol := th.Hairline
			if isFailed {
				railCol = th.Danger.WithAlpha(150)
			}
			buf.SetRune(textX, y, '│', railCol, color.None, 0)
		}
		cleaned := cleanInline(line)
		outX := textX + 2
		outW := max(0, g.ProseW-2)
		if !isFailed && echoCol == th.TextMuted {
			if locPrefix, rest, ok := splitFileLinePrefix(cleaned); ok && len(locPrefix)+4 < outW {
				drawn := buf.DrawTextTrunc(outX, y, outW, locPrefix, th.TextSecondary, color.None, 0)
				if rem := outW - drawn; rem > 0 {
					buf.DrawTextTrunc(outX+drawn, y, rem, rest, th.TextMuted, color.None, 0)
				}
				y++
				continue
			}
		}
		buf.DrawTextTrunc(outX, y, outW, cleaned, echoCol, color.None, 0)
		y++
	}
	if omitted > 0 && y < bottom {
		buf.DrawTextTrunc(textX+2, y, max(0, g.ProseW-2), ctx.T(i18n.KeyMoreLines, "n", omitted), th.TextMuted, color.None, 0)
	}
}

// splitFileLinePrefix splits grep/compiler style "path/to/file.go:123: rest" so the
// file:line locator reads cleanly in TextSecondary while matched code stays calm TextMuted.
func splitFileLinePrefix(s string) (prefix, rest string, ok bool) {
	colon := strings.IndexByte(s, ':')
	if colon <= 1 || colon > 72 {
		return "", "", false
	}
	pathPart := s[:colon]
	if strings.ContainsAny(pathPart, " \t") || (!strings.ContainsRune(pathPart, '/') && !strings.ContainsRune(pathPart, '.')) {
		return "", "", false
	}
	after := s[colon+1:]
	digits := 0
	for digits < len(after) && after[digits] >= '0' && after[digits] <= '9' {
		digits++
	}
	if digits == 0 || digits >= len(after) || after[digits] != ':' {
		return "", "", false
	}
	cut := colon + 1 + digits + 1
	return s[:cut], s[cut:], true
}

func (tr *transcriptRenderer) paintMultiToolGroup(
	b Block, baseY, bottom, spineX, textX int, g TapeGrid, ctx *ui.PaintCtx,
) {
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()

	infos := make([]toolrender.CallInfo, len(b.Calls))
	hasActive, anyFail := false, false
	for i, c := range b.Calls {
		infos[i] = c.ToCallInfo()
		if c.State == "running" || c.State == "pending" {
			hasActive = true
		}
		if c.State == "failed" {
			anyFail = true
		}
	}
	exp := hasActive || tr.tv.expanded[b.ID]
	caret, dotCol := "▪ ", th.TextMuted
	if exp {
		caret, dotCol = "◈ ", th.Accent
	}
	if anyFail {
		caret, dotCol = "✕ ", th.Danger
	}
	buf.DrawText(spineX, baseY, 2, caret, dotCol, color.None, 0)
	if !exp {
		mainSum, metaSum := tr.tv.tools.SplitNarrativeSummary(infos, false)
		if metaSum != "" {
			mainSum += " · " + metaSum
		}
		buf.DrawTextTrunc(textX, baseY, g.ProseW, mainSum, th.TextSecondary, color.None, 0)
		return
	}
	buf.DrawTextTrunc(textX, baseY, g.ProseW, tr.tv.tools.OverviewSummary(infos), th.TextSecondary, color.None, 0)
	y := baseY + 1
	for i, c := range b.Calls {
		if y >= bottom {
			break
		}
		conn := "├ "
		if i == len(b.Calls)-1 {
			conn = "└ "
		}
		buf.DrawText(spineX, y, 2, conn, th.Rail, color.None, 0)
		stGlyph, stCol := "✓", th.Success
		switch c.State {
		case "failed":
			stGlyph, stCol = "✕", th.Danger
		case "running", "pending":
			stGlyph = "●"
			if ctx.ReducedMotion() {
				stCol = th.Accent
			} else {
				stCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
			}
		}
		buf.DrawText(textX, y, 2, stGlyph+" ", stCol, color.None, 0)
		desc := tr.describeCallCompact(c, infos[i], ctx.Locale)
		rowW := max(0, g.ProseW-2)
		if c.DurationMs > 0 {
			tail := " · " + toolrender.FormatDuration(c.DurationMs)
			tw := text.StringWidth(tail, mode)
			if tw+10 < rowW {
				drawn := buf.DrawTextTrunc(textX+2, y, rowW-tw, desc, th.TextSecondary, color.None, 0)
				buf.DrawTextTrunc(textX+2+drawn, y, rowW-drawn, tail, th.TextMuted, color.None, 0)
			} else {
				buf.DrawTextTrunc(textX+2, y, rowW, desc+tail, th.TextSecondary, color.None, 0)
			}
		} else {
			buf.DrawTextTrunc(textX+2, y, rowW, desc, th.TextSecondary, color.None, 0)
		}
		y++
		if c.State == "running" || c.State == "pending" {
			shownPrev := min(len(c.Preview), min(3, bottom-y))
			for pi := range shownPrev {
				buf.SetRune(textX+2, y, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(textX+4, y, max(0, g.ProseW-4), c.Preview[pi], previewLineColor(c.Preview[pi], th), color.None, 0)
				y++
			}
		} else if strings.TrimSpace(c.Outcome) != "" && tr.showOutcomeLine(b, c) && y < bottom {
			col := th.TextMuted
			if c.State == "failed" {
				col = th.Danger
			}
			buf.DrawText(textX+2, y, 3, "⎿  ", col, color.None, 0)
			buf.DrawTextTrunc(textX+5, y, max(0, g.ProseW-5), cleanInline(c.Outcome), col, color.None, 0)
			y++
		}
	}
}

func (tr *transcriptRenderer) collapsedToolOutcomeLines(c ToolCall) ([]string, int) {
	cat := tr.tv.tools.Lookup(c.Name).Category()
	if c.State != "failed" && cat != toolrender.CatCommand {
		return nil, 0
	}
	if len(c.OutcomeLines) > 0 {
		if len(c.OutcomeLines) > 3 {
			return c.OutcomeLines[:3], c.OmittedLines + (len(c.OutcomeLines) - 3)
		}
		return c.OutcomeLines, c.OmittedLines
	}
	if strings.TrimSpace(c.Outcome) != "" {
		return []string{c.Outcome}, c.OmittedLines
	}
	return nil, 0
}

func expandedToolOutputLines(c ToolCall, limit int) ([]string, int) {
	if limit <= 0 {
		limit = maxExpandedToolOutputLines
	}
	raw := strings.ReplaceAll(strings.ReplaceAll(c.Result, "\r\n", "\n"), "\r", "\n")
	var nonEmpty []string
	for _, l := range strings.Split(raw, "\n") {
		t := strings.TrimRight(l, " \t")
		if strings.TrimSpace(t) == "" || strings.HasPrefix(strings.TrimSpace(t), "@spill/") {
			continue
		}
		nonEmpty = append(nonEmpty, t)
	}
	if len(nonEmpty) == 0 {
		if len(c.OutcomeLines) > 0 {
			return c.OutcomeLines, c.OmittedLines
		}
		if strings.TrimSpace(c.Outcome) != "" {
			return []string{c.Outcome}, 0
		}
		return nil, 0
	}
	if len(nonEmpty) <= limit {
		return nonEmpty, 0
	}
	return nonEmpty[:limit], len(nonEmpty) - limit
}

// isPureCreateDiff reports whether d represents a brand-new file creation (all lines added).
// Pure creations render full-width Unified instead of leaving an empty left Split pane.
func isPureCreateDiff(d *diffview.Diff) bool {
	if d == nil || d.Removed != 0 || d.Added == 0 {
		return false
	}
	for _, h := range d.Hunks {
		for _, l := range h.Lines {
			if l.Kind != diffview.LineAdd {
				return false
			}
		}
	}
	return true
}
