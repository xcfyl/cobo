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

const (
	maxExpandedToolOutputLines = 16
	maxExpandedCmdLines        = 20
)

type telemetrySeg struct {
	text   string
	fg     color.RGBA
	bg     color.RGBA
	attr   buffer.Attr
	noDot  bool // join to previous segment with a single space instead of " · "
	hitKey string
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

// measureRightTelemetryWidth returns the columns consumed by right-aligned telemetry
// segments when they fit inside [minX, rightEdge), or 0 when space is insufficient.
func measureRightTelemetryWidth(minX, rightEdge int, segs []telemetrySeg, mode text.WidthMode) int {
	if len(segs) == 0 || rightEdge <= minX {
		return 0
	}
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
	return totalW
}

// paintRightTelemetry draws right-aligned tabular telemetry segments flush to rightEdge
// and returns the total columns consumed (0 if space was insufficient).
func paintRightTelemetry(buf *buffer.Buffer, minX, rightEdge, y int, segs []telemetrySeg, th theme.Theme) int {
	used, _ := paintRightTelemetryWithHit(buf, minX, rightEdge, y, segs, th)
	return used
}

// paintRightTelemetryWithHit draws right-aligned tabular telemetry segments flush to
// rightEdge and also returns the clickable hit rect for any segment tagged hitKey="thinking".
func paintRightTelemetryWithHit(buf *buffer.Buffer, minX, rightEdge, y int, segs []telemetrySeg, th theme.Theme) (used int, thinkingRect buffer.Rect) {
	totalW := measureRightTelemetryWidth(minX, rightEdge, segs, buf.WidthMode())
	if totalW == 0 {
		return 0, buffer.Rect{}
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
		segX := cx
		drawn := buf.DrawText(cx, y, rightEdge-cx, s.text, s.fg, s.bg, s.attr)
		if s.hitKey == "thinking" && drawn > 0 {
			rx0 := max(minX, segX-1)
			rx1 := min(rightEdge, segX+drawn+1)
			thinkingRect = buffer.Rect{X: rx0, Y: y, W: max(1, rx1-rx0), H: 1}
		}
		cx += drawn
	}
	return totalW, thinkingRect
}

// measureCausalThinkingEyebrow returns the exact row height of the Causal Thinking
// Eyebrow rendered directly ABOVE an action plate (0 when hidden or empty).
func measureCausalThinkingEyebrow(reasoning string, g TapeGrid, limit int, mode text.WidthMode) int {
	if strings.TrimSpace(reasoning) == "" {
		return 0
	}
	stageW := max(10, g.FrameW)
	innerW := max(10, stageW-1-g.TextOff)
	lines := wrapSimple(reasoning, innerW, mode)
	shown := min(len(lines), limit)
	if shown <= 0 {
		return 0
	}
	return 1 + shown
}

// paintCausalThinkingEyebrow renders Cobo's airy Causal Thinking Eyebrow directly ABOVE
// a tool, diff, or exploration plate (Cause -> Effect): a delicate │ accent rail on bare
// Canvas descending seamlessly into the card's ┃ rail below, with ◇ Thinking header and
// wrapped reasoning lines. Returns rows consumed and the clickable collapse rect.
func paintCausalThinkingEyebrow(
	buf *buffer.Buffer, stageX, y, stageW, spineX, textX, maxH int,
	reasoning string, limit int, th theme.Theme, loc i18n.Bundle,
) (int, buffer.Rect) {
	if maxH <= 1 || strings.TrimSpace(reasoning) == "" {
		return 0, buffer.Rect{}
	}
	mode := buf.WidthMode()
	stageRight := stageX + stageW
	innerW := max(10, stageRight-1-textX)
	rLines := wrapSimple(reasoning, innerW, mode)
	shown := min(len(rLines), min(limit, maxH-1))
	if shown <= 0 {
		return 0, buffer.Rect{}
	}
	rOmit := max(0, len(rLines)-shown)
	eyeRail := th.Accent.WithAlpha(115)

	curY := y
	buf.SetRune(stageX, curY, '│', eyeRail, color.None, 0)
	buf.DrawText(spineX, curY, 2, "◇ ", th.AccentSoft, color.None, 0)
	buf.DrawTextTrunc(textX, curY, innerW, loc.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, 0)
	curY++

	for li := range shown {
		buf.SetRune(stageX, curY, '│', eyeRail, color.None, 0)
		lineW := innerW
		if li == shown-1 && rOmit > 0 {
			tag := formatMoreLinesShort(loc, rOmit)
			tw := text.StringWidth(tag, mode)
			if tw+10 < innerW {
				buf.DrawText(stageRight-1-tw, curY, tw, tag, th.TextMuted, color.None, 0)
				lineW = innerW - tw - 2
			}
		}
		buf.DrawTextTrunc(textX, curY, lineW, rLines[li], th.TextSecondary, color.None, 0)
		curY++
	}
	eyebrowH := curY - y
	return eyebrowH, buffer.Rect{X: stageX, Y: y, W: stageW, H: eyebrowH}
}

// toolHeaderTargetBudget computes the exact display column width available for the
// target string in row 0 of a single-call tool plate (shared by Measure and Paint).
func toolHeaderTargetBudget(verb string, segs []telemetrySeg, g TapeGrid, loc i18n.Bundle, mode text.WidthMode) int {
	stageW := max(10, g.FrameW)
	rightSpan := stageW - 1 - g.TextOff
	rightUsed := measureRightTelemetryWidth(18, rightSpan, segs, mode)
	availW := max(4, rightSpan)
	if rightUsed > 0 {
		availW = max(4, availW-rightUsed-3)
	}
	if verb == "" {
		return availW
	}
	vw := text.StringWidth(verb, mode)
	colW := swissVerbColumnWidth(loc, g.ProseW)
	if colW < vw+1 {
		colW = vw + 1
	}
	if colW+4 >= availW {
		return max(0, availW-vw-1)
	}
	return max(0, availW-colW)
}

func rawShellCommand(c ToolCall, info toolrender.CallInfo, reg *toolrender.Registry) string {
	var raw string
	for _, k := range []string{"command", "cmd"} {
		if s, ok := c.Args[k].(string); ok && strings.TrimSpace(s) != "" {
			raw = s
			break
		}
	}
	if raw == "" {
		raw = strings.TrimPrefix(reg.Describe(info), "$ ")
	}
	if strings.IndexByte(raw, '\r') >= 0 {
		raw = strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	}
	lines := strings.Split(raw, "\n")
	start := 0
	for start < len(lines) && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	end := len(lines)
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if start >= end {
		return ""
	}
	cleaned := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		ln := strings.ReplaceAll(lines[i], "\t", "  ")
		cleaned = append(cleaned, strings.TrimRight(ln, " "))
	}
	if cwd, _ := c.Args["cwd"].(string); strings.TrimSpace(cwd) != "" && strings.TrimSpace(cwd) != "." {
		cleaned[0] = "(" + strings.TrimSpace(cwd) + ") " + strings.TrimLeft(cleaned[0], " ")
	}
	return strings.Join(cleaned, "\n")
}

func wrapExpandedPayload(raw string, wrapW, maxLines int, mode text.WidthMode) ([]string, int) {
	if raw == "" || wrapW <= 0 || maxLines <= 0 {
		return nil, 0
	}
	wrapped := wrapSimple(raw, max(8, wrapW), mode)
	if len(wrapped) <= maxLines {
		return wrapped, 0
	}
	return wrapped[:maxLines], len(wrapped) - maxLines
}

func (tr *transcriptRenderer) expandedToolCommandLines(
	b Block, c ToolCall, info toolrender.CallInfo, g TapeGrid, loc i18n.Bundle, mode text.WidthMode, th theme.Theme,
) (lines []string, omitted int, isShell bool) {
	if !tr.tv.expanded[b.ID] {
		return nil, 0, false
	}
	if loc.ID == "" {
		loc = tr.tv.tools.Locale()
	}
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	stageW := max(10, g.FrameW)
	innerW := max(8, stageW-1-g.TextOff)
	verb, target := tr.splitToolVerbTarget(c, info, loc)
	segs := tr.buildToolTelemetry(b, c, info, loc, th)
	targetBudget := toolHeaderTargetBudget(verb, segs, g, loc, mode)
	truncated := text.StringWidth(target, mode) > targetBudget

	cat := tr.tv.tools.Lookup(c.Name).Category()
	if cat == toolrender.CatCommand {
		_, hasDesc := tr.tv.tools.ShellHeadline(info)
		raw := rawShellCommand(c, info, tr.tv.tools)
		if raw != "" && (hasDesc || strings.Contains(raw, "\n") || truncated) {
			lns, omit := wrapExpandedPayload(raw, max(8, innerW-2), maxExpandedCmdLines, mode)
			return lns, omit, true
		}
		return nil, 0, false
	}
	if truncated && strings.TrimSpace(target) != "" {
		lns, omit := wrapExpandedPayload(target, innerW, maxExpandedCmdLines, mode)
		return lns, omit, false
	}
	return nil, 0, false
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

func (tr *transcriptRenderer) toolHasExpandableDetail(b Block) bool {
	if len(b.Calls) != 1 {
		return len(b.Calls) > 1
	}
	c := b.Calls[0]
	if strings.TrimSpace(c.Result) != "" || len(c.OutcomeLines) > 0 || strings.TrimSpace(c.Outcome) != "" {
		return true
	}
	info := c.ToCallInfo()
	cat := tr.tv.tools.Lookup(c.Name).Category()
	if cat == toolrender.CatCommand {
		_, hasDesc := tr.tv.tools.ShellHeadline(info)
		raw := rawShellCommand(c, info, tr.tv.tools)
		if hasDesc || strings.Contains(raw, "\n") || len(raw) > 52 {
			return true
		}
	}
	return false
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

	// Single-call layout: optional Causal Thinking Eyebrow ABOVE the pure Action Plate.
	// Clicking card body toggles ONLY tool detail; clicking the header "thinking" tag
	// toggles ONLY the Causal Thinking Eyebrow (zero intent mixing, true Cause -> Effect).
	if len(b.Calls) == 1 {
		c := b.Calls[0]
		cat := tr.tv.tools.Lookup(c.Name).Category()
		eyebrowH := 0
		if tr.tv.isBlockThinkingOpen(b) && strings.TrimSpace(b.Reasoning) != "" {
			eyebrowH = measureCausalThinkingEyebrow(b.Reasoning, g, tr.toolReasoningLimit(), ctx.WidthMode)
		}
		if isLiveStreamingTool(cat, c) {
			return eyebrowH + 1 + tr.tv.livePreviewHeight(c) + 1
		}
		if tr.tv.expanded[b.ID] {
			rows := 1 // unified Plane header
			stageW := max(10, g.FrameW)
			innerW := max(8, stageW-1-g.TextOff)
			outLines, _ := expandedWrappedToolOutputLines(c, innerW, maxExpandedToolOutputLines, ctx.WidthMode)
			info := c.ToCallInfo()
			cmdLines, _, _ := tr.expandedToolCommandLines(b, c, info, g, ctx.Locale, ctx.WidthMode, ctx.Theme)
			if len(cmdLines) > 0 {
				rows += len(cmdLines)
				if len(outLines) > 0 {
					rows++ // subtle hairline divider between full command and output
				}
			}
			rows += len(outLines)
			return eyebrowH + rows + 1 // +1 Canvas breathing row below plate
		}
		outLines, _ := tr.collapsedToolOutcomeLines(c)
		return eyebrowH + 1 + len(outLines) + 1 // header + recessed Telemetry Well + breathing row
	}

	// Multi-call fallback for direct external BlockToolGroup callers.
	reasonExtra := 0
	if tr.tv.isBlockThinkingOpen(b) && strings.TrimSpace(b.Reasoning) != "" {
		reasonExtra = measureCausalThinkingEyebrow(b.Reasoning, g, tr.toolReasoningLimit(), ctx.WidthMode)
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

func thinkingTelemetrySeg(active bool, loc i18n.Bundle, th theme.Theme) telemetrySeg {
	lbl := loc.T(i18n.KeyTagThinking)
	if active {
		bg := th.Float
		if bg.IsNone() {
			bg = th.Hover
		}
		return telemetrySeg{
			text:   " " + lbl + " ",
			fg:     th.AccentSoft,
			bg:     bg,
			hitKey: "thinking",
		}
	}
	return telemetrySeg{
		text:   lbl,
		fg:     th.TextMuted,
		hitKey: "thinking",
	}
}

func (tr *transcriptRenderer) buildToolTelemetry(b Block, c ToolCall, info toolrender.CallInfo, loc i18n.Bundle, th theme.Theme) []telemetrySeg {
	isRunning := c.State == "running" || c.State == "pending"
	isFailed := isToolFailedState(c.State)
	segs := make([]telemetrySeg, 0, 4)
	if isFailed {
		segs = append(segs, telemetrySeg{text: loc.T(i18n.KeyToolFailed), fg: th.Danger, attr: buffer.AttrBold})
	}
	if strings.TrimSpace(b.Reasoning) != "" {
		segs = append(segs, thinkingTelemetrySeg(tr.tv.isBlockThinkingOpen(b), loc, th))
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
	isFailed := isToolFailedState(c.State)
	isReadOnly := cat == toolrender.CatRead || cat == toolrender.CatSearch || cat == toolrender.CatList
	stageRight := stageX + stageW

	delete(tr.tv.thinkingToggleRects, b.ID)
	delete(tr.tv.thinkingBodyRects, b.ID)

	// 0. Optional Causal Thinking Eyebrow directly ABOVE the Action Plate (Cause -> Effect).
	cardY := r.Y
	if tr.tv.isBlockThinkingOpen(b) && strings.TrimSpace(b.Reasoning) != "" && r.H > 2 {
		eyeH, eyeRect := paintCausalThinkingEyebrow(
			buf, stageX, cardY, stageW, spineX, textX, max(0, r.H-2),
			b.Reasoning, tr.toolReasoningLimit(), th, ctx.Locale,
		)
		if eyeH > 0 {
			tr.tv.thinkingBodyRects[b.ID] = eyeRect
			cardY += eyeH
		}
	}
	if cardY >= r.Bottom() {
		return
	}

	// 1. Live running tool: calm steady accent indicator + Swiss verb/target + monotonic
	//    recessed live stdout preview well.
	if isLiveStreamingTool(cat, c) {
		y := cardY
		shownPrev := min(tr.tv.livePreviewHeight(c), max(0, r.Bottom()-y-1))
		if shownPrev > 0 {
			widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: y, W: stageW, H: 1}, th.Plane, th.Accent)
		}
		buf.DrawText(spineX, y, 2, "▪ ", th.Accent, color.None, 0)
		verb, target := tr.splitToolVerbTarget(c, info, ctx.Locale)
		segs := tr.buildToolTelemetry(b, c, info, ctx.Locale, th)
		rightUsed, thinkRect := paintRightTelemetryWithHit(buf, textX+18, stageRight-1, y, segs, th)
		if !thinkRect.Empty() {
			tr.tv.thinkingToggleRects[b.ID] = thinkRect
		}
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
				buf.SetRune(stageX, y, '│', th.Accent.WithAlpha(155), color.None, 0)
				if pi < len(c.Preview) {
					line := c.Preview[pi]
					buf.DrawTextTrunc(textX, y, innerW, cleanInline(line), previewLineColor(line, th), color.None, 0)
				}
				y++
			}
		}
		return
	}

	// 2. Expanded tool state (clicked card body/header): Pure Action Inspection Plate
	//    (full wrapped command + hairline + full wrapped output — never hijacked by Thinking!).
	if tr.tv.expanded[b.ID] {
		innerW := max(8, stageRight-1-textX)
		outLines, omitted := expandedWrappedToolOutputLines(c, innerW, maxExpandedToolOutputLines, mode)
		cmdLines, cmdOmit, isShellCmd := tr.expandedToolCommandLines(b, c, info, g, ctx.Locale, mode, th)

		railCol := th.Accent
		if isFailed {
			railCol = th.Danger
		}
		bodyBG := th.Recess
		if bodyBG.IsNone() {
			bodyBG = th.Plane
		}

		// Header bar on Plane with crisp left ┃ rail.
		widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: cardY, W: stageW, H: 1}, th.Plane, railCol)
		glyph, glyphCol := "◈ ", th.Accent
		if isFailed {
			glyph, glyphCol = "✕ ", th.Danger
		}
		buf.DrawText(spineX, cardY, 2, glyph, glyphCol, color.None, 0)
		verb, target := tr.splitToolVerbTarget(c, info, ctx.Locale)
		segs := tr.buildToolTelemetry(b, c, info, ctx.Locale, th)
		rightUsed, thinkRect := paintRightTelemetryWithHit(buf, textX+18, stageRight-1, cardY, segs, th)
		if !thinkRect.Empty() {
			tr.tv.thinkingToggleRects[b.ID] = thinkRect
		}
		availW := max(4, stageRight-1-textX)
		if rightUsed > 0 {
			availW = max(4, availW-rightUsed-3)
		}
		verbCol := th.TextSecondary
		if isFailed {
			verbCol = th.Danger
		}
		paintSwissVerbTarget(buf, textX, cardY, availW, verb, target, verbCol, th.TextPrimary, buffer.AttrBold, buffer.AttrBold, ctx.Locale, g.ProseW)

		// Recessed inspection body below header.
		bodyY := cardY + 1
		bodyH := max(0, r.Bottom()-bodyY-1) // leave 1 trailing Canvas breathing row
		if bodyH <= 0 {
			return
		}
		bodyBottom := bodyY + bodyH
		buf.FillRect(buffer.Rect{X: stageX, Y: bodyY, W: stageW, H: bodyH}, bodyBG)
		bodyRail := th.Hairline
		if isFailed {
			bodyRail = th.Danger.WithAlpha(135)
		}
		for row := bodyY; row < bodyBottom; row++ {
			buf.SetRune(stageX, row, '│', bodyRail, color.None, 0)
		}

		y := bodyY
		if len(cmdLines) > 0 && y < bodyBottom {
			for ci, cl := range cmdLines {
				if y >= bodyBottom {
					break
				}
				lineX := textX
				lineW := innerW
				if isShellCmd {
					if ci == 0 {
						buf.DrawText(textX, y, 2, "$ ", th.AccentSoft, color.None, 0)
					}
					lineX = textX + 2
					lineW = max(4, innerW-2)
				}
				if ci == len(cmdLines)-1 && cmdOmit > 0 {
					tag := formatMoreLinesShort(ctx.Locale, cmdOmit)
					tw := text.StringWidth(tag, mode)
					if tw+8 < lineW {
						buf.DrawText(stageRight-1-tw, y, tw, tag, th.TextMuted, color.None, 0)
						lineW -= tw + 2
					}
				}
				buf.DrawTextTrunc(lineX, y, lineW, cl, th.TextSecondary, color.None, 0)
				y++
			}
			if len(outLines) > 0 && y < bodyBottom {
				buf.DrawHLine(textX, y, max(4, innerW), '─', th.Hairline, color.None)
				y++
			}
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
			paintOutputRow(buf, textX, y, lineW, line, col, isFailed, th)
			y++
		}
		return
	}

	// 3. Collapsed resting state:
	outLines, omitted := tr.collapsedToolOutcomeLines(c)
	hasWell := len(outLines) > 0 && cardY+1 < r.Bottom()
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
		widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: cardY, W: stageW, H: 1}, th.Plane, hdrRail)
	}
	buf.DrawText(spineX, cardY, 2, caret, caretCol, color.None, 0)

	verb, target := tr.splitToolVerbTarget(c, info, ctx.Locale)
	segs := tr.buildToolTelemetry(b, c, info, ctx.Locale, th)
	rightUsed, thinkRect := paintRightTelemetryWithHit(buf, textX+18, stageRight-1, cardY, segs, th)
	if !thinkRect.Empty() {
		tr.tv.thinkingToggleRects[b.ID] = thinkRect
	}
	availW := max(4, stageRight-1-textX)
	if rightUsed > 0 {
		availW = max(4, availW-rightUsed-3)
	}
	paintSwissVerbTarget(buf, textX, cardY, availW, verb, target, verbCol, targetCol, verbAttr, 0, ctx.Locale, g.ProseW)

	if !hasWell {
		return
	}
	wellY := cardY + 1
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

	if tr.tv.isBlockThinkingOpen(b) && strings.TrimSpace(b.Reasoning) != "" && baseY < r.Bottom() {
		stageX := r.X + g.PadX
		stageW := max(10, g.FrameW)
		eyeH, eyeRect := paintCausalThinkingEyebrow(
			buf, stageX, baseY, stageW, spineX, textX, max(0, r.Bottom()-baseY-1),
			b.Reasoning, tr.toolReasoningLimit(), th, ctx.Locale,
		)
		if eyeH > 0 {
			tr.tv.thinkingBodyRects[b.ID] = eyeRect
			baseY += eyeH
		}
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
		if isToolFailedState(c.State) {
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
			if isToolFailedState(c.State) {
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
	if !isToolFailedState(c.State) && cat != toolrender.CatCommand {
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

// expandedWrappedToolOutputLines extracts non-empty tool output/error lines and soft-wraps
// each logical line to innerW so long single-line errors or log entries are fully readable
// inside an expanded Aperture Inspection Plate without right-edge truncation.
func expandedWrappedToolOutputLines(c ToolCall, innerW, limit int, mode text.WidthMode) ([]string, int) {
	if limit <= 0 {
		limit = maxExpandedToolOutputLines
	}
	wrapW := max(8, innerW)
	raw := strings.ReplaceAll(strings.ReplaceAll(c.Result, "\r\n", "\n"), "\r", "\n")
	var logical []string
	for _, l := range strings.Split(raw, "\n") {
		t := strings.TrimRight(strings.ReplaceAll(l, "\t", "  "), " ")
		trim := strings.TrimSpace(t)
		if trim == "" || strings.HasPrefix(trim, "@spill/") || strings.HasPrefix(trim, "[note] ") || strings.HasPrefix(trim, "[system] ") {
			continue
		}
		logical = append(logical, t)
	}
	if len(logical) == 0 {
		if len(c.OutcomeLines) > 0 {
			logical = c.OutcomeLines
		} else if strings.TrimSpace(c.Outcome) != "" {
			logical = []string{c.Outcome}
		} else {
			return nil, 0
		}
	}
	visual := make([]string, 0, min(len(logical), limit+4))
	for _, ln := range logical {
		wrapped := wrapSimple(ln, wrapW, mode)
		visual = append(visual, wrapped...)
	}
	if len(visual) <= limit {
		return visual, 0
	}
	return visual[:limit], len(visual) - limit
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
