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
// WorkBeat so clicking one beat never blows the viewport off-screen. Global X-Ray
// mode (TranscriptView.ShowReasoning == true) shows up to maxXRayReasoningLines.
const (
	maxBeatReasoningLines = 12
	maxXRayReasoningLines = 64
)

// FormatWorkMetrics formats shared hot/cool micro-counters (e.g. "read 3 · search 2 · cmd 4").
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

// FormatBeatHeader formats the honest, right-budget-friendly headline + meta suffix
// for a BlockWorkBeat. Authentic Todo titles take priority; otherwise factual counts
// and up to 2 sample filenames are used without hallucinated prose.
func FormatBeatHeader(loc i18n.Bundle, beat *WorkBeatSummary) (main, meta string) {
	if beat == nil {
		return "", ""
	}
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	metrics := FormatWorkMetrics(loc, beat.Reads, beat.Searches, beat.Lists, beat.Commands, beat.Edits, beat.RecoveredErrors)
	title := strings.TrimSpace(beat.Title)
	if title == "" {
		if beat.Edits > 0 || (beat.Reads == 0 && beat.Searches == 0 && beat.Lists == 0 && beat.Commands > 0) {
			title = loc.T(i18n.KeyBeatExplore)
		} else {
			title = loc.T(i18n.KeyBeatExplore)
		}
		if len(beat.SampleFiles) > 0 {
			files := beat.SampleFiles
			if len(files) > 2 {
				files = files[:2]
			}
			title += " " + strings.Join(files, ", ")
			if len(beat.SampleFiles) > 2 {
				title += "…"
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
// streaming reasoning for the Living Workbench's single-line rolling subtitle.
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
		// Strip lightweight markdown list/quote prefixes so subtitle stays clean.
		s = strings.TrimLeft(s, "#>-*• ")
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		// If a long paragraph has multiple sentences, prefer the latest formed sentence.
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

func (tr *transcriptRenderer) beatExpanded(b Block) bool {
	if b.Beat == nil {
		return false
	}
	if tr.tv.showReasoning || tr.tv.expanded[b.ID] || b.Beat.HasUnresolvedError {
		return true
	}
	for _, st := range b.Beat.Steps {
		for _, c := range st.Calls {
			if c.State == "running" || c.State == "pending" {
				return true
			}
		}
	}
	return false
}

func (tr *transcriptRenderer) measureWorkBeat(b Block, g TapeGrid, ctx *ui.MeasureCtx) int {
	if b.Beat == nil {
		return 1
	}
	if !tr.beatExpanded(b) {
		return 2 // 1 quiet chronicle beat row + 1 Canvas breathing row
	}
	reasonLimit := maxBeatReasoningLines
	if tr.tv.showReasoning {
		reasonLimit = maxXRayReasoningLines
	}
	rows := 1 // header
	reasonW := max(10, g.ProseW-4)
	for _, st := range b.Beat.Steps {
		if rs := strings.TrimSpace(st.Reasoning); rs != "" {
			lines := wrapSimple(rs, reasonW, ctx.WidthMode)
			if len(lines) > reasonLimit {
				rows += reasonLimit + 1 // +1 fold notice
			} else {
				rows += len(lines)
			}
		}
		for _, c := range st.Calls {
			rows++
			if c.State == "running" || c.State == "pending" {
				rows += min(len(c.Preview), 3)
			} else if c.State == "failed" && strings.TrimSpace(c.Outcome) != "" {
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

	caret := "▸ "
	caretCol := th.TextMuted
	if exp {
		caret = "▾ "
		caretCol = th.Accent
	}
	if beat.HasUnresolvedError {
		caretCol = th.Danger
	}
	buf.DrawText(r.X+g.PadX+g.SpineOff, r.Y, 2, caret, caretCol, color.None, 0)

	textX := r.X + g.PadX + g.TextOff
	mainSum, metaSum := FormatBeatHeader(ctx.Locale, beat)
	failTag := ""
	if beat.HasUnresolvedError {
		failTag = "✕ " + ctx.T(i18n.KeyToolFailed)
	}
	var suffixParts []string
	if failTag != "" {
		suffixParts = append(suffixParts, failTag)
	}
	if metaSum != "" {
		suffixParts = append(suffixParts, metaSum)
	}
	headerCol := th.TextMuted
	if exp {
		headerCol = th.TextSecondary
	}
	if len(suffixParts) == 0 {
		buf.DrawTextTrunc(textX, r.Y, g.ProseW, mainSum, headerCol, color.None, 0)
	} else {
		tail := " · " + strings.Join(suffixParts, " · ")
		tw := text.StringWidth(tail, mode)
		if tw+10 < g.ProseW {
			drawn := buf.DrawTextTrunc(textX, r.Y, g.ProseW-tw, mainSum, headerCol, color.None, 0)
			mx := textX + drawn
			mx += buf.DrawText(mx, r.Y, max(0, textX+g.ProseW-mx), " · ", th.Rail, color.None, 0)
			if failTag != "" {
				mx += buf.DrawText(mx, r.Y, max(0, textX+g.ProseW-mx), failTag, th.Danger, color.None, buffer.AttrBold)
				if metaSum != "" {
					mx += buf.DrawText(mx, r.Y, max(0, textX+g.ProseW-mx), " · ", th.Rail, color.None, 0)
				}
			}
			if metaSum != "" {
				buf.DrawTextTrunc(mx, r.Y, max(0, textX+g.ProseW-mx), metaSum, th.TextMuted, color.None, 0)
			}
		} else {
			buf.DrawTextTrunc(textX, r.Y, g.ProseW, mainSum+tail, headerCol, color.None, 0)
		}
	}

	if !exp {
		return
	}

	reasonLimit := maxBeatReasoningLines
	if tr.tv.showReasoning {
		reasonLimit = maxXRayReasoningLines
	}
	reasonW := max(10, g.ProseW-4)
	y := r.Y + 1

	// Count total visible entries so the final entry uses └─ instead of ├─.
	totalItems := 0
	for _, st := range beat.Steps {
		if strings.TrimSpace(st.Reasoning) != "" {
			totalItems++
		}
		totalItems += len(st.Calls)
	}
	seen := 0

	for _, st := range beat.Steps {
		if y >= r.Bottom() {
			break
		}
		if rs := strings.TrimSpace(st.Reasoning); rs != "" {
			seen++
			lines := wrapSimple(rs, reasonW, mode)
			shown := min(len(lines), reasonLimit)
			for li := 0; li < shown && y < r.Bottom(); li++ {
				buf.SetRune(r.X+g.PadX+g.SpineOff, y, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(textX, y, g.ProseW, lines[li], th.TextMuted, color.None, buffer.AttrItalic)
				y++
			}
			if len(lines) > shown && y < r.Bottom() {
				buf.SetRune(r.X+g.PadX+g.SpineOff, y, '│', th.Rail, color.None, 0)
				more := ctx.T(i18n.KeyBeatExpandMore, "n", len(lines)-shown)
				buf.DrawTextTrunc(textX, y, g.ProseW, more, th.TextMuted, color.None, 0)
				y++
			}
		}
		for _, c := range st.Calls {
			if y >= r.Bottom() {
				break
			}
			seen++
			conn := "├─ "
			if seen == totalItems {
				conn = "└─ "
			}
			buf.DrawText(r.X+g.PadX+g.SpineOff, y, 3, conn, th.Rail, color.None, 0)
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

			info := c.ToCallInfo()
			desc := tr.describeCallCompact(c, info, ctx.Locale)
			rowW := max(0, g.ProseW-2)
			descCol := th.TextSecondary
			if c.State == "running" || c.State == "pending" {
				descCol = th.TextPrimary
			}
			if c.DurationMs > 0 {
				tail := " · " + toolrender.FormatDuration(c.DurationMs)
				tw := text.StringWidth(tail, mode)
				if tw+10 < rowW {
					drawn := buf.DrawTextTrunc(textX+2, y, rowW-tw, desc, descCol, color.None, 0)
					buf.DrawTextTrunc(textX+2+drawn, y, rowW-drawn, tail, th.TextMuted, color.None, 0)
				} else {
					buf.DrawTextTrunc(textX+2, y, rowW, desc+tail, descCol, color.None, 0)
				}
			} else {
				buf.DrawTextTrunc(textX+2, y, rowW, desc, descCol, color.None, 0)
			}
			y++

			if c.State == "failed" && strings.TrimSpace(c.Outcome) != "" && y < r.Bottom() {
				buf.DrawText(textX+2, y, 3, "⎿  ", th.Danger, color.None, 0)
				buf.DrawTextTrunc(textX+5, y, max(0, g.ProseW-5), cleanInline(c.Outcome), th.Danger, color.None, 0)
				y++
			}
		}
	}
}

func (tr *transcriptRenderer) describeCallCompact(c ToolCall, info toolrender.CallInfo, loc i18n.Bundle) string {
	if sh, ok := tr.tv.tools.ClassifyCall(info); ok && sh.CoreCmd != "" {
		switch sh.Kind {
		case toolrender.ShellVerify:
			return verifyVerbLabel(sh.Verb, loc) + " · " + sh.CoreCmd
		default:
			if strings.HasPrefix(sh.CoreCmd, "$ ") {
				return sh.CoreCmd
			}
			return "$ " + sh.CoreCmd
		}
	}
	desc := tr.tv.tools.Describe(info)
	if tr.tv.tools.Lookup(c.Name).Category() == toolrender.CatCommand && desc != "" && !strings.HasPrefix(desc, "$ ") {
		desc = "$ " + desc
	}
	return desc
}

func verifyVerbLabel(verb string, loc i18n.Bundle) string {
	switch verb {
	case "test":
		return loc.T(i18n.KeyVerifyTest)
	case "build":
		return loc.T(i18n.KeyVerifyBuild)
	case "lint":
		return loc.T(i18n.KeyVerifyLint)
	default:
		return "$"
	}
}

func shortBeatFile(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	return filepath.Base(raw)
}
