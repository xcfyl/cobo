package agentkit

import (
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

const maxExpandedToolOutputLines = 12

type telemetrySeg struct {
	text  string
	fg    color.RGBA
	attr  buffer.Attr
	noDot bool // join to previous segment with a single space instead of " · "
}

func formatMoreLinesShort(loc i18n.Bundle, n int) string {
	if n <= 0 {
		return ""
	}
	if n == 1 {
		return loc.T(i18n.KeyMoreLineShort)
	}
	return loc.T(i18n.KeyMoreLinesShort, "n", n)
}

// swissVerbColumnWidth returns the fixed optical verb column width (including trailing
// gap) so Explored / Shell / Read / Search / Edit align their objects onto one crisp
// Swiss vertical rail in both English and Simplified Chinese.
func swissVerbColumnWidth(loc i18n.Bundle, proseW int) int {
	if proseW < 52 {
		return 0
	}
	if strings.HasPrefix(strings.ToLower(loc.ID), "zh") {
		return 6 // 4-col two-character CJK verb + 2 spaces
	}
	return 10 // "Explored" (8) + 2 spaces
}

func paintSwissVerbTarget(
	buf *buffer.Buffer, x, y, maxW int, verb, target string,
	verbCol, targetCol color.RGBA, verbAttr, targetAttr buffer.Attr,
	loc i18n.Bundle, proseW int,
) {
	if maxW <= 0 {
		return
	}
	mode := buf.WidthMode()
	if verb == "" {
		buf.DrawTextTrunc(x, y, maxW, target, targetCol, color.None, targetAttr)
		return
	}
	vw := text.StringWidth(verb, mode)
	colW := swissVerbColumnWidth(loc, proseW)
	if colW < vw+1 {
		colW = vw + 1
	}
	if colW+4 >= maxW {
		buf.DrawTextTrunc(x, y, maxW, verb+" "+target, targetCol, color.None, targetAttr)
		return
	}
	buf.DrawText(x, y, vw, verb, verbCol, color.None, verbAttr)
	if target != "" {
		buf.DrawTextTrunc(x+colW, y, maxW-colW, target, targetCol, color.None, targetAttr)
	}
}

// paintRightTelemetry draws right-aligned tabular telemetry segments flush to rightEdge
// and returns the total columns consumed (0 if space was insufficient).
func paintRightTelemetry(buf *buffer.Buffer, minX, rightEdge, y int, segs []telemetrySeg, th theme.Theme) int {
	if len(segs) == 0 || rightEdge <= minX {
		return 0
	}
	mode := buf.WidthMode()
	totalW := 0
	for i, s := range segs {
		if i > 0 {
			if s.noDot {
				totalW += 1
			} else {
				totalW += 3 // " · "
			}
		}
		totalW += text.StringWidth(s.text, mode)
	}
	if rightEdge-totalW < minX {
		return 0
	}
	cx := rightEdge - totalW
	for i, s := range segs {
		if i > 0 {
			if s.noDot {
				cx += buf.DrawText(cx, y, rightEdge-cx, " ", th.Rail, color.None, 0)
			} else {
				cx += buf.DrawText(cx, y, rightEdge-cx, " · ", th.Rail, color.None, 0)
			}
		}
		cx += buf.DrawText(cx, y, rightEdge-cx, s.text, s.fg, color.None, s.attr)
	}
	return totalW
}

func (tr *transcriptRenderer) splitToolVerbTarget(c ToolCall, info toolrender.CallInfo, loc i18n.Bundle) (verb, target string) {
	cat := tr.tv.tools.Lookup(c.Name).Category()
	switch cat {
	case toolrender.CatCommand:
		verb = loc.T(i18n.KeyVerbShell)
		lbl, _ := tr.tv.tools.ShellHeadline(info)
		if lbl == "" {
			lbl = tr.tv.tools.Describe(info)
		}
		target = strings.TrimPrefix(lbl, "$ ")
		return verb, target
	case toolrender.CatRead:
		verb = loc.T(i18n.KeyVerbRead)
		desc := tr.tv.tools.Describe(info)
		target = trimKnownVerbPrefix(desc, verb, strings.TrimSpace(loc.T(i18n.KeyToolRead, "target", "")))
		return verb, target
	case toolrender.CatSearch:
		verb = loc.T(i18n.KeyVerbSearch)
		desc := tr.tv.tools.Describe(info)
		target = trimKnownVerbPrefix(desc, verb, strings.TrimSpace(loc.T(i18n.KeyToolSearch, "target", "")), strings.TrimSpace(loc.T(i18n.KeyToolGlob)))
		return verb, target
	case toolrender.CatList:
		verb = loc.T(i18n.KeyVerbList)
		desc := tr.tv.tools.Describe(info)
		target = trimKnownVerbPrefix(desc, verb, strings.TrimSpace(loc.T(i18n.KeyToolList, "target", "")))
		return verb, target
	case toolrender.CatEdit:
		create, _ := c.Args["create"].(bool)
		if c.Name == "write_file" || create {
			verb = loc.T(i18n.KeyVerbCreate)
		} else {
			verb = loc.T(i18n.KeyVerbEdit)
		}
		desc := tr.tv.tools.Describe(info)
		target = trimKnownVerbPrefix(desc,
			verb,
			strings.TrimSpace(loc.T(i18n.KeyToolEdit, "target", "")),
			strings.TrimSpace(loc.T(i18n.KeyToolCreate, "target", "")),
		)
		return verb, target
	default:
		verb = loc.T(i18n.KeyVerbTool)
		return verb, tr.tv.tools.Describe(info)
	}
}

func trimKnownVerbPrefix(desc string, prefixes ...string) string {
	trimmed := strings.TrimSpace(desc)
	for _, p := range prefixes {
		if p == "" {
			continue
		}
		if strings.HasPrefix(trimmed, p+" ") {
			rest := strings.TrimSpace(trimmed[len(p)+1:])
			if rest != "" {
				return rest
			}
		}
	}
	return trimmed
}

func (tr *transcriptRenderer) toolApertureOpen(b Block) bool {
	if tr.tv.expanded[b.ID] {
		return true
	}
	return tr.tv.showReasoning && strings.TrimSpace(b.Reasoning) != ""
}

func (tr *transcriptRenderer) toolReasoningLimit() int {
	if tr.tv.showReasoning {
		return maxXRayReasoningLines
	}
	return maxBeatReasoningLines
}

func isLiveStreamingTool(cat toolrender.Category, c ToolCall) bool {
	if c.State != "running" && c.State != "pending" {
		return false
	}
	return cat != toolrender.CatRead && cat != toolrender.CatSearch && cat != toolrender.CatList && cat != toolrender.CatEdit
}

func (tr *transcriptRenderer) measureToolGroup(b Block, g TapeGrid, ctx *ui.MeasureCtx) int {
	if len(b.Calls) == 0 {
		return 1
	}

	// Single-call layout: Swiss Telemetry row (resting) <-> Unified Aperture Plate (expanded).
	if len(b.Calls) == 1 {
		c := b.Calls[0]
		cat := tr.tv.tools.Lookup(c.Name).Category()
		if isLiveStreamingTool(cat, c) {
			extra := 0
			if tr.tv.showReasoning && strings.TrimSpace(b.Reasoning) != "" {
				lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), ctx.WidthMode)
				extra = 1 + min(len(lines), tr.toolReasoningLimit()) + 1
			}
			return extra + 1 + min(len(c.Preview), 3) + 1
		}
		if tr.toolApertureOpen(b) {
			manualExp := tr.tv.expanded[b.ID]
			rows := 1 // unified Plane header
			hasReason := strings.TrimSpace(b.Reasoning) != ""
			var outLines []string
			if manualExp {
				outLines, _ = expandedToolOutputLines(c, maxExpandedToolOutputLines)
			} else {
				outLines, _ = tr.collapsedToolOutcomeLines(c)
			}
			info := c.ToCallInfo()
			_, hasDesc := tr.tv.tools.ShellHeadline(info)
			showRawCmd := manualExp && hasDesc

			if hasReason {
				rLines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), ctx.WidthMode)
				rows += 1 + min(len(rLines), tr.toolReasoningLimit()) // "Thinking" label + lines
				if showRawCmd || len(outLines) > 0 {
					rows++ // subtle hairline divider between Thinking and output
				}
			}
			if showRawCmd {
				rows++
			}
			rows += len(outLines)
			return rows + 1 // +1 Canvas breathing row below plate
		}
		outLines, _ := tr.collapsedToolOutcomeLines(c)
		return 1 + len(outLines) + 1 // header + recessed Telemetry Well (overflow tucked right) + breathing row
	}

	// Multi-call fallback for direct external BlockToolGroup callers.
	reasonExtra := 0
	if tr.toolApertureOpen(b) && strings.TrimSpace(b.Reasoning) != "" {
		lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), ctx.WidthMode)
		reasonExtra = 1 + min(len(lines), tr.toolReasoningLimit()) + 1
	}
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
	if len(b.Calls) == 0 || r.Empty() {
		return
	}
	stageX := r.X + g.PadX
	stageW := max(10, g.FrameW)
	spineX := stageX + g.SpineOff
	textX := stageX + g.TextOff
	if len(b.Calls) == 1 {
		tr.paintSingleToolCall(b, b.Calls[0], r, stageX, stageW, spineX, textX, g, ctx)
		return
	}
	tr.paintMultiToolGroup(b, r, spineX, textX, g, ctx)
}

func (tr *transcriptRenderer) buildToolTelemetry(b Block, c ToolCall, info toolrender.CallInfo, loc i18n.Bundle, th theme.Theme) []telemetrySeg {
	isRunning := c.State == "running" || c.State == "pending"
	isFailed := c.State == "failed"
	segs := make([]telemetrySeg, 0, 4)
	if isFailed {
		segs = append(segs, telemetrySeg{text: loc.T(i18n.KeyToolFailed), fg: th.Danger, attr: buffer.AttrBold})
	}
	if strings.TrimSpace(b.Reasoning) != "" {
		segs = append(segs, telemetrySeg{text: loc.T(i18n.KeyTagThinking), fg: th.TextMuted})
	}
	if !isRunning {
		// Shell rows already display concise output + right-aligned "+N lines" in their
		// Telemetry Well, so omit redundant line-count badges on the shell header row.
		if tr.tv.tools.Lookup(c.Name).Category() != toolrender.CatCommand {
			if badge := tr.tv.tools.Badge(info); badge != "" {
				segs = append(segs, telemetrySeg{text: badge, fg: th.TextMuted})
			}
		}
		if c.DurationMs > 0 {
			segs = append(segs, telemetrySeg{text: toolrender.FormatDuration(c.DurationMs), fg: th.TextMuted})
		}
	}
	return segs
}

func (tr *transcriptRenderer) paintSingleToolCall(
	b Block, c ToolCall, r buffer.Rect, stageX, stageW, spineX, textX int, g TapeGrid, ctx *ui.PaintCtx,
) {
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	info := c.ToCallInfo()
	cat := tr.tv.tools.Lookup(c.Name).Category()
	isFailed := c.State == "failed"
	isReadOnly := cat == toolrender.CatRead || cat == toolrender.CatSearch || cat == toolrender.CatList
	stageRight := stageX + stageW

	// 1. Live running tool: breathing ● + Swiss verb/target + recessed live stdout preview well.
	//    Fast read-only / edit tools skip the transient bright flash and render directly
	//    in calm resting form so 5–15ms SSD reads never strobe between bright ● and muted ◇.
	if isLiveStreamingTool(cat, c) {
		y := r.Y
		if tr.tv.showReasoning && strings.TrimSpace(b.Reasoning) != "" && y < r.Bottom() {
			lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), mode)
			shown := min(len(lines), tr.toolReasoningLimit())
			buf.DrawTextTrunc(textX, y, g.ProseW, ctx.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, buffer.AttrItalic)
			y++
			for i := 0; i < shown && y < r.Bottom(); i++ {
				buf.SetRune(textX, y, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(textX+2, y, max(0, g.ProseW-2), lines[i], th.TextSecondary, color.None, 0)
				y++
			}
			y++
		}
		if y >= r.Bottom() {
			return
		}
		shownPrev := min(len(c.Preview), min(3, max(0, r.Bottom()-y-1)))
		if cat == toolrender.CatCommand || shownPrev > 0 {
			widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: y, W: stageW, H: 1}, th.Plane, th.Accent)
		}
		dotCol := th.Accent
		if !ctx.ReducedMotion() {
			dotCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
		}
		buf.DrawText(spineX, y, 2, "● ", dotCol, color.None, 0)
		verb, target := tr.splitToolVerbTarget(c, info, ctx.Locale)
		segs := tr.buildToolTelemetry(b, c, info, ctx.Locale, th)
		rightUsed := paintRightTelemetry(buf, textX+18, stageRight-1, y, segs, th)
		availW := max(4, stageRight-1-textX)
		if rightUsed > 0 {
			availW = max(4, availW-rightUsed-3)
		}
		paintSwissVerbTarget(buf, textX, y, availW, verb, target, th.AccentSoft, th.TextPrimary, buffer.AttrBold, 0, ctx.Locale, g.ProseW)
		y++

		if shownPrev > 0 {
			bodyBG := th.Recess
			if bodyBG.IsNone() {
				bodyBG = th.Plane
			}
			buf.FillRect(buffer.Rect{X: stageX, Y: y, W: stageW, H: shownPrev}, bodyBG)
			innerW := max(8, stageRight-1-textX)
			for pi := range shownPrev {
				line := c.Preview[pi]
				buf.SetRune(stageX, y, '│', th.Accent.WithAlpha(155), color.None, 0)
				buf.DrawTextTrunc(textX, y, innerW, cleanInline(line), previewLineColor(line, th), color.None, 0)
				y++
			}
		}
		return
	}

	// 2. Expanded state (clicked or Ctrl+R with reasoning): Unified Aperture Inspection Plate.
	//    ONE cohesive darkroom card (Plane header + Recess body) — zero competing ◈ headers!
	if tr.toolApertureOpen(b) {
		manualExp := tr.tv.expanded[b.ID]
		hasReason := strings.TrimSpace(b.Reasoning) != ""
		var outLines []string
		var omitted int
		if manualExp {
			outLines, omitted = expandedToolOutputLines(c, maxExpandedToolOutputLines)
		} else {
			outLines, omitted = tr.collapsedToolOutcomeLines(c)
		}
		_, hasDesc := tr.tv.tools.ShellHeadline(info)
		showRawCmd := manualExp && hasDesc

		railCol := th.Accent
		if isFailed {
			railCol = th.Danger
		}
		bodyBG := th.Recess
		if bodyBG.IsNone() {
			bodyBG = th.Plane
		}

		// Header bar on Plane with crisp left ┃ rail.
		widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: r.Y, W: stageW, H: 1}, th.Plane, railCol)
		glyph, glyphCol := "◈ ", th.Accent
		if isFailed {
			glyph, glyphCol = "✕ ", th.Danger
		}
		buf.DrawText(spineX, r.Y, 2, glyph, glyphCol, color.None, 0)
		verb, target := tr.splitToolVerbTarget(c, info, ctx.Locale)
		segs := tr.buildToolTelemetry(b, c, info, ctx.Locale, th)
		rightUsed := paintRightTelemetry(buf, textX+18, stageRight-1, r.Y, segs, th)
		availW := max(4, stageRight-1-textX)
		if rightUsed > 0 {
			availW = max(4, availW-rightUsed-3)
		}
		paintSwissVerbTarget(buf, textX, r.Y, availW, verb, target, th.TextSecondary, th.TextPrimary, buffer.AttrBold, buffer.AttrBold, ctx.Locale, g.ProseW)

		// Recessed inspection body below header.
		bodyH := max(0, r.H-2) // leave 1 trailing Canvas breathing row
		if bodyH <= 0 {
			return
		}
		bodyY := r.Y + 1
		bodyBottom := bodyY + bodyH
		buf.FillRect(buffer.Rect{X: stageX, Y: bodyY, W: stageW, H: bodyH}, bodyBG)
		for row := bodyY; row < bodyBottom; row++ {
			buf.SetRune(stageX, row, '│', th.Hairline, color.None, 0)
		}

		y := bodyY
		innerW := max(8, stageRight-1-textX)

		if hasReason && y < bodyBottom {
			buf.DrawTextTrunc(textX, y, innerW, ctx.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, buffer.AttrItalic)
			y++
			rLines := wrapSimple(b.Reasoning, max(10, innerW), mode)
			limit := tr.toolReasoningLimit()
			shown := min(len(rLines), limit)
			rOmit := max(0, len(rLines)-shown)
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
				buf.DrawTextTrunc(textX, y, lineW, rLines[li], th.TextSecondary, color.None, 0)
				y++
			}
			if (showRawCmd || len(outLines) > 0) && y < bodyBottom {
				buf.DrawHLine(textX, y, max(4, innerW), '─', th.Hairline, color.None)
				y++
			}
		}

		if showRawCmd && y < bodyBottom {
			rawCmd := tr.tv.tools.Describe(info)
			if rawCmd != "" && !strings.HasPrefix(rawCmd, "$ ") {
				rawCmd = "$ " + rawCmd
			}
			buf.DrawTextTrunc(textX, y, innerW, rawCmd, th.TextMuted, color.None, 0)
			y++
		}

		for li, line := range outLines {
			if y >= bodyBottom {
				break
			}
			col := previewLineColor(line, th)
			if isFailed {
				col = th.Danger
			} else if li == 0 && outcomeLooksPositive(line, ctx.Locale) {
				col = th.Success
			}
			lineW := innerW
			if li == len(outLines)-1 && omitted > 0 {
				tag := formatMoreLinesShort(ctx.Locale, omitted)
				tw := text.StringWidth(tag, mode)
				if tw+10 < innerW {
					buf.DrawText(stageRight-1-tw, y, tw, tag, th.TextMuted, color.None, 0)
					lineW = innerW - tw - 3
				}
			}
			paintOutputRow(buf, textX, y, lineW, cleanInline(line), col, isFailed, th)
			y++
		}
		return
	}

	// 3. Collapsed resting state:
	//    - Multi-line cards (with settled output well or failure) share the EXACT SAME
	//      full-width stageX Two-Tone Architectural Plate (Plane header + ┃ rail,
	//      Recess interior + │ hairline) as Edit DiffCard — 100% unified design grammar
	//      with zero horizontal jump when expanded.
	//    - Single-line quiet milestones (Read / Search / List / 0-output commands) float
	//      cleanly on Canvas so the timeline stays calm and airy.
	outLines, omitted := tr.collapsedToolOutcomeLines(c)
	hasWell := len(outLines) > 0 && r.Y+1 < r.Bottom()
	looksNeg := isFailed || anyOutcomeNegative(outLines)
	looksPos := !looksNeg && len(outLines) > 0 && outcomeLooksPositive(outLines[0], ctx.Locale)

	caret, caretCol := "▪ ", th.TextMuted
	verbCol, targetCol := th.TextMuted, th.TextPrimary
	var verbAttr buffer.Attr
	switch {
	case isFailed:
		caret, caretCol = "✕ ", th.Danger
		verbCol, targetCol = th.Danger, th.TextPrimary
		verbAttr = buffer.AttrBold
	case looksNeg:
		caret, caretCol = "▪ ", th.Danger
		verbCol, targetCol = th.Danger, th.TextPrimary
		verbAttr = buffer.AttrBold
	case looksPos:
		caret, caretCol = "▪ ", th.Success
		verbCol, targetCol = th.Success, th.TextPrimary
		verbAttr = buffer.AttrBold
	case isReadOnly:
		caret, caretCol = "◇ ", th.TextMuted
		verbCol, targetCol = th.TextMuted, th.TextSecondary
	case cat == toolrender.CatEdit:
		caret, caretCol = "▪ ", th.AccentSoft
		verbCol, targetCol = th.AccentSoft, th.TextPrimary
		verbAttr = buffer.AttrBold
	default:
		caret, caretCol = "▪ ", th.TextSecondary
		verbCol, targetCol = th.TextSecondary, th.TextPrimary
		if hasWell {
			verbAttr = buffer.AttrBold
		}
	}

	if hasWell || isFailed {
		hdrRail := th.Rail
		switch {
		case isFailed:
			hdrRail = th.Danger
		case looksNeg:
			hdrRail = th.Danger.WithAlpha(205)
		case looksPos:
			hdrRail = th.Success.WithAlpha(190)
		}
		widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: r.Y, W: stageW, H: 1}, th.Plane, hdrRail)
	}
	buf.DrawText(spineX, r.Y, 2, caret, caretCol, color.None, 0)

	verb, target := tr.splitToolVerbTarget(c, info, ctx.Locale)
	segs := tr.buildToolTelemetry(b, c, info, ctx.Locale, th)
	rightUsed := paintRightTelemetry(buf, textX+18, stageRight-1, r.Y, segs, th)
	availW := max(4, stageRight-1-textX)
	if rightUsed > 0 {
		availW = max(4, availW-rightUsed-3)
	}
	paintSwissVerbTarget(buf, textX, r.Y, availW, verb, target, verbCol, targetCol, verbAttr, 0, ctx.Locale, g.ProseW)

	if !hasWell {
		return
	}
	wellY := r.Y + 1
	wellH := min(len(outLines), max(0, r.Bottom()-wellY))
	wellBG := th.Recess
	if wellBG.IsNone() {
		wellBG = th.Plane
	}
	buf.FillRect(buffer.Rect{X: stageX, Y: wellY, W: stageW, H: wellH}, wellBG)

	bodyRail := th.Hairline
	if isFailed {
		bodyRail = th.Danger.WithAlpha(135)
	}
	innerW := max(8, stageRight-1-textX)

	for li := range wellH {
		y := wellY + li
		line := outLines[li]
		buf.SetRune(stageX, y, '│', bodyRail, color.None, 0)

		echoCol := previewLineColor(line, th)
		if isFailed {
			echoCol = th.Danger
		} else if li == 0 && outcomeLooksPositive(line, ctx.Locale) {
			echoCol = th.Success
		}
		outW := innerW
		if li == wellH-1 && omitted > 0 {
			tag := formatMoreLinesShort(ctx.Locale, omitted)
			tw := text.StringWidth(tag, mode)
			if tw+10 < outW {
				buf.DrawText(stageRight-1-tw, y, tw, tag, th.TextMuted, color.None, 0)
				outW -= tw + 3
			}
		}
		paintOutputRow(buf, textX, y, outW, cleanInline(line), echoCol, isFailed, th)
	}
}

func anyOutcomeNegative(lines []string) bool {
	for _, ln := range lines {
		if outcomeLooksNegative(ln) {
			return true
		}
	}
	return false
}

func outcomeLooksNegative(line string) bool {
	trim := strings.TrimSpace(line)
	if trim == "" {
		return false
	}
	low := strings.ToLower(trim)
	return strings.HasPrefix(trim, "--- FAIL") ||
		trim == "FAIL" ||
		strings.HasPrefix(trim, "FAIL\t") ||
		strings.HasPrefix(trim, "FAIL ") ||
		strings.HasPrefix(low, "error trace:") ||
		strings.HasPrefix(low, "panic:") ||
		strings.HasPrefix(low, "fatal:") ||
		strings.Contains(low, "assertion failed")
}

func paintOutputRow(buf *buffer.Buffer, x, y, maxW int, cleaned string, col color.RGBA, isFailed bool, th theme.Theme) {
	if maxW <= 0 {
		return
	}
	if !isFailed && col == th.TextMuted {
		if locPrefix, rest, ok := splitFileLinePrefix(cleaned); ok && len(locPrefix)+4 < maxW {
			drawn := buf.DrawTextTrunc(x, y, maxW, locPrefix, th.TextSecondary, color.None, 0)
			if rem := maxW - drawn; rem > 0 {
				buf.DrawTextTrunc(x+drawn, y, rem, rest, th.TextMuted, color.None, 0)
			}
			return
		}
	}
	buf.DrawTextTrunc(x, y, maxW, cleaned, col, color.None, 0)
}

func (tr *transcriptRenderer) paintMultiToolGroup(
	b Block, r buffer.Rect, spineX, textX int, g TapeGrid, ctx *ui.PaintCtx,
) {
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()
	baseY := r.Y

	if tr.toolApertureOpen(b) && strings.TrimSpace(b.Reasoning) != "" && baseY < r.Bottom() {
		buf.DrawTextTrunc(textX, baseY, g.ProseW, ctx.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, buffer.AttrItalic)
		lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), mode)
		shown := min(len(lines), tr.toolReasoningLimit())
		for i := 0; i < shown && baseY+1+i < r.Bottom(); i++ {
			buf.SetRune(textX, baseY+1+i, '│', th.Rail, color.None, 0)
			buf.DrawTextTrunc(textX+2, baseY+1+i, max(0, g.ProseW-2), lines[i], th.TextSecondary, color.None, 0)
		}
		baseY += 1 + shown + 1
	}
	if baseY >= r.Bottom() {
		return
	}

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
		if y >= r.Bottom() {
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
			shownPrev := min(len(c.Preview), min(3, r.Bottom()-y))
			for pi := range shownPrev {
				buf.SetRune(textX+2, y, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(textX+4, y, max(0, g.ProseW-4), cleanInline(c.Preview[pi]), previewLineColor(c.Preview[pi], th), color.None, 0)
				y++
			}
		} else if strings.TrimSpace(c.Outcome) != "" && tr.showOutcomeLine(b, c) && y < r.Bottom() {
			col := th.TextMuted
			if c.State == "failed" {
				col = th.Danger
			}
			buf.SetRune(textX+2, y, '│', col, color.None, 0)
			buf.DrawTextTrunc(textX+4, y, max(0, g.ProseW-4), cleanInline(c.Outcome), col, color.None, 0)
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
		trim := strings.TrimSpace(t)
		if trim == "" || strings.HasPrefix(trim, "@spill/") || strings.HasPrefix(trim, "[note] ") || strings.HasPrefix(trim, "[system] ") {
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
