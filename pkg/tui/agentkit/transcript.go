package agentkit

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/markdown"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/toolrender"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// CustomBlockRenderer extends TranscriptView with domain-specific BlockCustom types.
type CustomBlockRenderer interface {
	Measure(b Block, width int, ctx *ui.MeasureCtx) int
	Paint(b Block, r buffer.Rect, ctx *ui.PaintCtx)
}

// TranscriptView renders a virtualized, incrementally updated conversation timeline
// backed by a Fenwick-tree VirtualList. Streaming updates call UpdateTail in O(log N)
// without rebuilding earlier blocks or allocating per-row paint closures.
type TranscriptView struct {
	blocks        []Block
	list          *widget.VirtualList[Block, string]
	mdCache       *markdown.BlockCache
	tools         *toolrender.Registry
	expanded      map[string]bool
	custom        map[string]CustomBlockRenderer
	showReasoning bool
	splitDiff     bool
	maxDiffLines  int
	lastPulseStep int64

	OnLoadToolLog     func(call ToolCall)
	OnInspectSubagent func(sub SubagentInfo)
}

// NewTranscriptView creates a tail-sticky TranscriptView with bounded Markdown cache.
func NewTranscriptView(tools *toolrender.Registry) *TranscriptView {
	if tools == nil {
		tools = toolrender.NewDefaultRegistry()
	}
	tv := &TranscriptView{
		mdCache:       markdown.NewBlockCache(512),
		tools:         tools,
		expanded:      make(map[string]bool, 32),
		custom:        make(map[string]CustomBlockRenderer),
		splitDiff:     true,
		maxDiffLines:  16,
		lastPulseStep: -1,
	}
	tv.mdCache.SetOptions(markdown.RenderOptions{ShowLineNumbers: true})
	tv.list = widget.NewVirtualList[Block, string](&transcriptRenderer{tv: tv})
	tv.list.SetTailSticky(true)
	tv.list.SetDragCopy(true)
	tv.list.SetLiveTick(
		func(_ time.Time) bool {
			if tv.isQuiet() {
				return false
			}
			return tv.HasLiveBlock()
		},
		func(now time.Time) bool {
			if tv.isQuiet() || !tv.HasLiveBlock() {
				tv.lastPulseStep = -1
				return false
			}
			step := widget.PulseStep(now)
			if step == tv.lastPulseStep {
				return false
			}
			tv.lastPulseStep = step
			return true
		},
	)
	tv.list.Node().SetDebugName("TranscriptView")
	return tv
}

func (tv *TranscriptView) isQuiet() bool {
	n := tv.list.Node()
	return n != nil && n.Runtime() != nil && n.Runtime().ReducedMotion()
}

// HasLiveBlock reports whether the transcript currently contains an actively
// pulsing block (streaming pulse/prose, running tool, live exploration beat, or running subagent).
func (tv *TranscriptView) HasLiveBlock() bool {
	for i := len(tv.blocks) - 1; i >= 0; i-- {
		b := tv.blocks[i]
		if b.Streaming {
			return true
		}
		switch b.Kind {
		case BlockToolGroup:
			for _, c := range b.Calls {
				if c.State == "running" || c.State == "pending" {
					return true
				}
			}
		case BlockWorkBeat:
			if b.Beat != nil {
				if b.Beat.ActiveCall != nil {
					return true
				}
				for _, st := range b.Beat.Steps {
					for _, c := range st.Calls {
						if c.State == "running" || c.State == "pending" {
							return true
						}
					}
				}
			}
		case BlockSubagentTree:
			for _, sa := range b.Subagents {
				if sa.State == "running" {
					return true
				}
			}
		}
	}
	return false
}

// Node returns the underlying retained ui.Node.
func (tv *TranscriptView) Node() *ui.Node { return tv.list.Node() }

// List returns the underlying Fenwick-tree VirtualList.
func (tv *TranscriptView) List() *widget.VirtualList[Block, string] { return tv.list }

// Tools returns the active toolrender.Registry.
func (tv *TranscriptView) Tools() *toolrender.Registry { return tv.tools }

// RegisterBlockRenderer binds a CustomBlockRenderer to customKind.
func (tv *TranscriptView) RegisterBlockRenderer(customKind string, r CustomBlockRenderer) {
	if r == nil {
		delete(tv.custom, customKind)
		return
	}
	tv.custom[customKind] = r
}

// SetShowReasoning controls whether BlockReasoning defaults to expanded.
func (tv *TranscriptView) SetShowReasoning(on bool) {
	if tv.showReasoning == on {
		return
	}
	tv.showReasoning = on
	tv.SetBlocks(tv.blocks)
}

// ShowReasoning reports whether BlockReasoning defaults to expanded.
func (tv *TranscriptView) ShowReasoning() bool { return tv.showReasoning }

// SetAllToolsExpanded expands or collapses every BlockToolGroup and BlockWorkBeat block.
func (tv *TranscriptView) SetAllToolsExpanded(expand bool) {
	for i, b := range tv.blocks {
		if b.Kind == BlockToolGroup || b.Kind == BlockWorkBeat {
			tv.expanded[b.ID] = expand
			tv.list.UpdateItem(i, b)
		}
	}
}

// HasAnyExpandedTools reports whether any BlockToolGroup or BlockWorkBeat block is currently expanded.
func (tv *TranscriptView) HasAnyExpandedTools() bool {
	for _, b := range tv.blocks {
		if (b.Kind == BlockToolGroup || b.Kind == BlockWorkBeat) && tv.expanded[b.ID] {
			return true
		}
	}
	return false
}

// SetExpanded explicitly sets expand/collapse state for blockID (used for Attention Lock).
func (tv *TranscriptView) SetExpanded(blockID string, on bool) {
	if blockID == "" || tv.expanded[blockID] == on {
		return
	}
	tv.expanded[blockID] = on
	for i, b := range tv.blocks {
		if b.ID == blockID {
			tv.list.UpdateItem(i, b)
			break
		}
	}
}

// SetSplitDiff toggles side-by-side vs unified inline diff blocks.
func (tv *TranscriptView) SetSplitDiff(on bool) {
	if tv.splitDiff == on {
		return
	}
	tv.splitDiff = on
	tv.SetBlocks(tv.blocks)
}

// ToggleExpand flips expand/collapse state for a block ID in O(log N).
func (tv *TranscriptView) ToggleExpand(blockID string) bool {
	next := !tv.expanded[blockID]
	tv.expanded[blockID] = next
	for i, b := range tv.blocks {
		if b.ID == blockID {
			tv.list.UpdateItem(i, b)
			break
		}
	}
	return next
}

// IsExpanded reports whether blockID is explicitly expanded.
func (tv *TranscriptView) IsExpanded(blockID string) bool { return tv.expanded[blockID] }

// SetBlocks replaces the full block slice (also syncs tool registry locale lazily on paint).
func (tv *TranscriptView) SetBlocks(blocks []Block) {
	tv.blocks = append(tv.blocks[:0], blocks...)
	tv.list.SetItems(tv.blocks, func(b Block) string { return b.ID })
}

// AppendBlock appends one or more new blocks preserving TailSticky anchor lock.
func (tv *TranscriptView) AppendBlock(blocks ...Block) {
	if len(blocks) == 0 {
		return
	}
	tv.blocks = append(tv.blocks, blocks...)
	tv.list.Append(blocks...)
}

// UpdateTail updates the last block in place in O(log N) when its ID matches (or appends
// otherwise). Ideal for high-frequency streaming token deltas.
func (tv *TranscriptView) UpdateTail(b Block) {
	if n := len(tv.blocks); n > 0 && tv.blocks[n-1].ID == b.ID {
		tv.UpdateBlock(n-1, b)
		return
	}
	tv.AppendBlock(b)
}

// UpdateBlock replaces an existing block and remeasures only that block.
func (tv *TranscriptView) UpdateBlock(index int, block Block) {
	if index >= 0 && index < len(tv.blocks) {
		tv.blocks[index] = block
		tv.list.UpdateItem(index, block)
	}
}

// ReplaceTail replaces blocks from start onwards while retaining the measured prefix.
func (tv *TranscriptView) ReplaceTail(start int, blocks ...Block) {
	if start < 0 || start > len(tv.blocks) {
		return
	}
	common := min(len(tv.blocks)-start, len(blocks))
	for i, block := range blocks[:common] {
		tv.UpdateBlock(start+i, block)
	}
	end := start + common
	if end < len(tv.blocks) {
		clear(tv.blocks[end:])
		tv.blocks = tv.blocks[:end]
		tv.list.Truncate(end)
	}
	tv.AppendBlock(blocks[common:]...)
}

// Len returns the number of blocks currently loaded.
func (tv *TranscriptView) Len() int { return len(tv.blocks) }

// Blocks returns the current backing block slice (read-only by convention).
func (tv *TranscriptView) Blocks() []Block { return tv.blocks }

// AtBottom reports whether the virtualized viewport is currently tail-locked at the bottom.
func (tv *TranscriptView) AtBottom() bool { return tv.list.AtBottom() }

// ScrollToTop jumps to the first row and releases tail-sticky tracking.
func (tv *TranscriptView) ScrollToTop() { tv.list.ScrollToTop() }

// ScrollToBottom jumps to the last row and resumes tail-sticky tracking.
func (tv *TranscriptView) ScrollToBottom() { tv.list.ScrollToBottom() }

// ScrollBy scrolls vertically by delta rows (positive scrolls down).
func (tv *TranscriptView) ScrollBy(delta int) { tv.list.ScrollBy(delta) }

// PageUp scrolls up by roughly one viewport page.
func (tv *TranscriptView) PageUp() {
	h := max(1, tv.list.Node().ContentRect().H-2)
	tv.list.ScrollBy(-h)
}

// PageDown scrolls down by roughly one viewport page.
func (tv *TranscriptView) PageDown() {
	h := max(1, tv.list.Node().ContentRect().H-2)
	tv.list.ScrollBy(h)
}

// ScrollToBlock brings the block with id into view.
func (tv *TranscriptView) ScrollToBlock(id string) bool {
	return tv.list.ScrollToKey(id, widget.AlignTop)
}

// JumpPrevTurn scrolls to the previous BlockUserTurn above the current top row.
func (tv *TranscriptView) JumpPrevTurn() bool {
	curTop := tv.list.ScrollOffset()
	row := 0
	prevIdx := -1
	for i, b := range tv.blocks {
		if b.Kind == BlockUserTurn && row < curTop {
			prevIdx = i
		}
		row += tv.list.ItemHeight(i)
	}
	if prevIdx < 0 {
		return false
	}
	tv.list.ScrollToIndex(prevIdx, widget.AlignTop)
	return true
}

// JumpNextTurn scrolls to the next BlockUserTurn below the current top row.
func (tv *TranscriptView) JumpNextTurn() bool {
	curTop := tv.list.ScrollOffset()
	row := 0
	for i, b := range tv.blocks {
		if b.Kind == BlockUserTurn && row > curTop {
			tv.list.ScrollToIndex(i, widget.AlignTop)
			return true
		}
		row += tv.list.ItemHeight(i)
	}
	return false
}

type transcriptRenderer struct {
	tv *TranscriptView
}

func (tr *transcriptRenderer) Measure(b Block, width int, ctx *ui.MeasureCtx) int {
	if width <= 0 {
		return 1
	}
	g := ComputeTapeGrid(width)
	switch b.Kind {
	case BlockUserTurn:
		lines := wrapSimple(b.Text, g.ProseW, ctx.WidthMode)
		bandH := max(1, len(lines))
		if g.TextOff >= 5 {
			bandH += 2 // 1 top + 1 bottom breathing pad echoing the Composer Cockpit
		}
		return bandH + 1 // +1 trailing Canvas breathing line
	case BlockAssistant:
		extra := 0
		if tr.tv.showReasoning && strings.TrimSpace(b.Reasoning) != "" {
			lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), ctx.WidthMode)
			extra = 1 + min(len(lines), maxXRayReasoningLines) + 1
		}
		if strings.TrimSpace(b.Text) == "" {
			return max(1, extra)
		}
		md := tr.tv.mdCache.RenderCached(b.ID, b.Text, g.ProseW, ctx.Theme, ctx.WidthMode, b.Streaming)
		return extra + max(1, len(md)) + 1
	case BlockReasoning:
		exp := (tr.tv.showReasoning || tr.tv.expanded[b.ID]) && strings.TrimSpace(b.Text) != ""
		if !exp {
			// Streaming tail pulse keeps +1 Canvas breathing row so it never touches the Composer;
			// settled ◇ Thought stays 1 tight optical eyebrow directly bonded to ◇/◆ prose below.
			if b.Streaming {
				return 2
			}
			return 1
		}
		lines := wrapSimple(b.Text, max(10, g.ProseW-2), ctx.WidthMode)
		shown := min(len(lines), maxXRayReasoningLines)
		extra := 0
		if len(lines) > shown {
			extra = 1
		}
		return 1 + shown + extra + 1
	case BlockWorkBeat:
		return tr.measureWorkBeat(b, g, ctx)
	case BlockToolGroup:
		return tr.measureToolGroup(b, g, ctx)
	case BlockDiff:
		if b.Diff == nil {
			return 1
		}
		reasonExtra := 0
		if tr.tv.showReasoning && strings.TrimSpace(b.Reasoning) != "" {
			lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), ctx.WidthMode)
			reasonExtra = 1 + min(len(lines), maxXRayReasoningLines) + 1
		}
		limit := tr.tv.maxDiffLines
		if tr.tv.expanded[b.ID] {
			limit = 80
		}
		if tr.tv.splitDiff && g.DiffW >= 64 && !isPureCreateDiff(b.Diff) {
			rows := b.Diff.SplitRows()
			n := min(len(rows), limit)
			if len(rows) > n {
				n++
			}
			return reasonExtra + 1 + max(1, n) + 1
		}
		rows, omitted := b.Diff.UnifiedRows(limit)
		extra := 0
		if omitted > 0 {
			extra = 1
		}
		return reasonExtra + 1 + max(1, len(rows)) + extra + 1
	case BlockSubagentTree:
		return max(1, min(len(b.Subagents), 8)) + 1
	case BlockNotice:
		noticeW := g.ProseW
		if b.Tone != widget.ToneNeutral {
			noticeW = max(10, g.FrameW-g.TextOff-2)
		}
		return max(1, len(wrapSimple(b.Text, noticeW, ctx.WidthMode))) + 1
	case BlockCustom:
		if cr, ok := tr.tv.custom[b.CustomKind]; ok {
			return max(1, cr.Measure(b, g.FrameW, ctx))
		}
		return 1
	default:
		return 1
	}
}

func (tr *transcriptRenderer) Paint(b Block, _ int, r buffer.Rect, _ widget.ItemState, ctx *ui.PaintCtx) {
	if r.Empty() {
		return
	}
	if tr.tv.tools.Locale().ID != ctx.Locale.ID && ctx.Locale.ID != "" {
		tr.tv.tools.SetLocale(ctx.Locale)
	}
	g := ComputeTapeGrid(r.W)
	th := ctx.Theme
	buf := ctx.Buf
	mode := buf.WidthMode()

	switch b.Kind {
	case BlockUserTurn:
		lines := wrapSimple(b.Text, g.ProseW, mode)
		padY := 0
		if g.TextOff >= 5 && r.H >= len(lines)+2 {
			padY = 1
		}
		bandH := min(max(1, len(lines))+padY*2, r.H)
		bandRect := buffer.Rect{X: r.X + g.PadX, Y: r.Y, W: max(8, g.FrameW), H: bandH}
		widget.DrawRailSurface(buf, bandRect, th.Plane, th.Accent.WithAlpha(200))
		textY := r.Y + padY
		if g.TextOff >= 5 {
			if b.Turn > 0 {
				buf.DrawText(bandRect.X+2, textY, 3, fmt.Sprintf("%02d", b.Turn), th.TextMuted, color.None, 0)
			} else {
				buf.SetRune(r.X+g.PadX+g.SpineOff, textY, '›', th.Accent, color.None, buffer.AttrBold)
			}
		} else {
			buf.SetRune(r.X+g.PadX+g.SpineOff, textY, '›', th.Accent, color.None, buffer.AttrBold)
		}
		badgeW := 0
		if b.Badge != "" {
			bw := text.StringWidth(b.Badge, mode)
			if bw+12 < g.FrameW-g.TextOff {
				badgeW = bw + 2
				buf.DrawText(r.X+g.PadX+g.FrameW-bw-2, textY, bw, b.Badge, th.TextMuted, color.None, 0)
			}
		}
		for i := 0; i < len(lines) && textY+i < bandRect.Bottom(); i++ {
			maxW := g.ProseW
			if i == 0 && badgeW > 0 {
				maxW = min(maxW, max(8, g.FrameW-g.TextOff-badgeW-2))
			}
			buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, textY+i, maxW, lines[i], th.TextPrimary, color.None, buffer.AttrBold)
		}

	case BlockAssistant:
		yOff := 0
		if tr.tv.showReasoning && strings.TrimSpace(b.Reasoning) != "" && r.H > 0 {
			buf.DrawText(r.X+g.PadX+g.SpineOff, r.Y, 2, "◈ ", th.TextMuted, color.None, 0)
			buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, r.Y, g.ProseW, ctx.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, 0)
			lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), mode)
			shown := min(len(lines), maxXRayReasoningLines)
			for i := 0; i < shown && 1+i < r.H; i++ {
				buf.SetRune(r.X+g.PadX+g.TextOff, r.Y+1+i, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(r.X+g.PadX+g.TextOff+2, r.Y+1+i, max(0, g.ProseW-2), lines[i], th.TextSecondary, color.None, 0)
			}
			yOff = 1 + shown + 1
		}
		md := tr.tv.mdCache.RenderCached(b.ID, b.Text, g.ProseW, th, mode, b.Streaming)
		anchorCol := th.BrandMid
		if anchorCol.IsNone() {
			anchorCol = th.Accent
		}
		if len(md) > 0 && yOff < r.H {
			buf.SetRune(r.X+g.PadX+g.SpineOff, r.Y+yOff, '◆', anchorCol, color.None, 0)
		}
		for i := 0; i < len(md) && yOff+i < r.H; i++ {
			markdown.PaintLine(buf, r.X+g.PadX+g.TextOff, r.Y+yOff+i, g.ProseW, md[i])
			buf.SetRowWrapped(r.Y+yOff+i, md[i].Wrapped)
		}

	case BlockReasoning:
		exp := (tr.tv.showReasoning || tr.tv.expanded[b.ID]) && strings.TrimSpace(b.Text) != ""
		caret := "◇ "
		caretCol := th.TextMuted
		labelCol := th.TextMuted
		var summary string
		if b.Streaming {
			caret = "● "
			if ctx.ReducedMotion() {
				caretCol = th.Accent
			} else {
				caretCol = widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
			}
			summary = strings.TrimSpace(b.Title)
			if summary == "" {
				summary = ctx.T(i18n.KeyRequestingToken)
			}
		} else {
			if exp {
				caret = "◈ "
				caretCol = th.Accent
				labelCol = th.TextSecondary
			}
			summary = strings.TrimSpace(b.Title)
			if summary == "" {
				if b.DurationMs >= 500 {
					summary = ctx.T(i18n.KeyThoughtDur, "dur", toolrender.FormatDuration(b.DurationMs))
				} else {
					summary = ctx.T(i18n.KeyThought)
				}
			}
		}
		buf.DrawText(r.X+g.PadX+g.SpineOff, r.Y, 2, caret, caretCol, color.None, 0)
		// Never leak raw CoT fragments onto the collapsed 1-line anchor; click or Ctrl+R unfolds in-place.
		buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, r.Y, g.ProseW, summary, labelCol, color.None, 0)
		if exp {
			lines := wrapSimple(b.Text, max(10, g.ProseW-2), mode)
			shown := min(len(lines), maxXRayReasoningLines)
			for i := 0; i < shown && i+1 < r.H; i++ {
				buf.SetRune(r.X+g.PadX+g.TextOff, r.Y+1+i, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(r.X+g.PadX+g.TextOff+2, r.Y+1+i, max(0, g.ProseW-2), lines[i], th.TextSecondary, color.None, 0)
			}
			if len(lines) > shown && shown+1 < r.H {
				buf.SetRune(r.X+g.PadX+g.TextOff, r.Y+1+shown, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(r.X+g.PadX+g.TextOff+2, r.Y+1+shown, max(0, g.ProseW-2), ctx.T(i18n.KeyMoreLines, "n", len(lines)-shown), th.TextMuted, color.None, 0)
			}
		}

	case BlockWorkBeat:
		tr.paintWorkBeat(b, r, g, ctx)

	case BlockToolGroup:
		tr.paintToolGroup(b, r, g, ctx)

	case BlockDiff:
		if b.Diff == nil {
			return
		}
		baseY := r.Y
		if tr.tv.showReasoning && strings.TrimSpace(b.Reasoning) != "" && baseY < r.Bottom() {
			buf.DrawText(r.X+g.PadX+g.SpineOff, baseY, 2, "◈ ", th.TextMuted, color.None, 0)
			buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, baseY, g.ProseW, ctx.T(i18n.KeyReasoningOpen), th.TextMuted, color.None, 0)
			lines := wrapSimple(b.Reasoning, max(10, g.ProseW-2), mode)
			shown := min(len(lines), maxXRayReasoningLines)
			for i := 0; i < shown && baseY+1+i < r.Bottom(); i++ {
				buf.SetRune(r.X+g.PadX+g.TextOff, baseY+1+i, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(r.X+g.PadX+g.TextOff+2, baseY+1+i, max(0, g.ProseW-2), lines[i], th.TextSecondary, color.None, 0)
			}
			baseY += 1 + shown + 1
		}
		if baseY >= r.Bottom() {
			return
		}

		// Unified architectural Diff Card:
		//   Header strip (th.Plane + left ┃ AccentSoft rail): ▪ Edit path  ...  +N -M · 22ms
		//   Body surface (th.Recess + left │ Hairline rail): Split Diff (wide) or Unified Diff (create/narrow)
		dx := r.X + g.DiffX
		dw := max(16, g.DiffW)
		pureCreate := isPureCreateDiff(b.Diff)
		railCol := th.AccentSoft
		if pureCreate {
			railCol = th.Success
		}
		if railCol.IsNone() {
			railCol = th.Accent
		}

		// Compute body row count first so we paint one cohesive recessed plate.
		limit := tr.tv.maxDiffLines
		if tr.tv.expanded[b.ID] {
			limit = 80
		}
		useSplit := tr.tv.splitDiff && dw >= 64 && !pureCreate
		var splitRows []diffview.SplitRow
		var uniRows []diffview.UnifiedRow
		var shownRows, omittedRows int
		if useSplit {
			splitRows = b.Diff.SplitRows()
			shownRows = min(len(splitRows), limit)
			omittedRows = max(0, len(splitRows)-shownRows)
		} else {
			uniRows, omittedRows = b.Diff.UnifiedRows(limit)
			shownRows = len(uniRows)
		}
		bodyRows := max(1, shownRows)
		if omittedRows > 0 {
			bodyRows++
		}
		bodyH := min(bodyRows, max(0, r.Bottom()-baseY-1))

		// Paint header bar on th.Plane with crisp left ┃ rail.
		widget.DrawRailSurface(buf, buffer.Rect{X: dx, Y: baseY, W: dw, H: 1}, th.Plane, railCol)
		// Build right-aligned telemetry cluster: +N -M · 22ms.
		addStr := fmt.Sprintf("+%d", b.Diff.Added)
		delStr := ""
		if b.Diff.Removed > 0 {
			delStr = fmt.Sprintf(" -%d", b.Diff.Removed)
		}
		durStr := ""
		if b.DurationMs > 0 {
			durStr = " · " + toolrender.FormatDuration(b.DurationMs)
		}
		rightW := len(addStr) + len(delStr) + len(durStr)
		rx := dx + dw - 1 - rightW
		labelX := dx + 2
		labelMax := max(4, rx-labelX-2)

		// Header left: ▪ + clean localized verb/path (never duplicating path or stats!).
		buf.DrawText(labelX, baseY, 2, "▪ ", railCol, color.None, 0)
		titleX := labelX + 2
		titleMax := max(4, labelMax-2)
		titleText := b.Diff.Path
		if len(b.Calls) == 1 {
			if desc := tr.tv.tools.Describe(b.Calls[0].ToCallInfo()); desc != "" {
				titleText = desc
			}
		}
		buf.DrawTextTrunc(titleX, baseY, titleMax, titleText, th.TextPrimary, color.None, buffer.AttrBold)
		if rx > titleX+6 {
			sx := rx
			sx += buf.DrawText(sx, baseY, max(0, dx+dw-1-sx), addStr, th.Success, color.None, buffer.AttrBold)
			if delStr != "" {
				sx += buf.DrawText(sx, baseY, max(0, dx+dw-1-sx), delStr, th.Danger, color.None, buffer.AttrBold)
			}
			if durStr != "" {
				buf.DrawText(sx, baseY, max(0, dx+dw-1-sx), durStr, th.TextMuted, color.None, 0)
			}
		}

		// Paint recessed body plate + subtle left hairline rail + inset diff rows.
		if bodyH > 0 {
			bodyY := baseY + 1
			bodyBG := th.Recess
			if bodyBG.IsNone() {
				bodyBG = th.Plane
			}
			buf.FillRect(buffer.Rect{X: dx, Y: bodyY, W: dw, H: bodyH}, bodyBG)
			for i := range bodyH {
				buf.SetRune(dx, bodyY+i, '│', th.Hairline, color.None, 0)
			}
			innerX := dx + 2
			innerW := max(10, dw-3)
			if useSplit {
				for i := 0; i < shownRows && i < bodyH; i++ {
					diffview.PaintSplitRow(buf, innerX, bodyY+i, innerW, splitRows[i], th)
				}
			} else {
				for i := 0; i < shownRows && i < bodyH; i++ {
					diffview.PaintUnifiedRow(buf, innerX, bodyY+i, innerW, uniRows[i], th)
				}
			}
			if omittedRows > 0 && shownRows < bodyH {
				buf.DrawTextTrunc(innerX, bodyY+shownRows, innerW, ctx.T(i18n.KeyMoreLines, "n", omittedRows), th.TextMuted, color.None, 0)
			}
		}

	case BlockSubagentTree:
		paintSubagentLines(buf, r.X+g.PadX+g.SpineOff, r.Y, max(12, g.FrameW-g.SpineOff), r.H, b.Subagents, th, ctx.Now)

	case BlockNotice:
		col := noticeColor(b.Tone, th)
		if b.Tone == widget.ToneNeutral {
			// Quiet Chronicle milestone seam (e.g. context compaction boundary).
			lines := wrapSimple(b.Text, g.ProseW, mode)
			tx := r.X + g.PadX + g.TextOff
			for i := 0; i < len(lines) && i < r.H; i++ {
				if i == 0 {
					lbl := " ◇ " + lines[i] + " "
					lw := text.StringWidth(lbl, mode)
					if g.ProseW > lw+6 {
						buf.DrawHLine(tx, r.Y, 2, '─', th.Hairline, color.None)
						buf.DrawText(tx+2, r.Y, 3, " ◇ ", th.Rail, color.None, 0)
						drawn := buf.DrawTextTrunc(tx+5, r.Y, max(4, g.ProseW-7), lines[i], th.TextMuted, color.None, 0)
						trailX := tx + 5 + drawn + 1
						if trailW := tx + g.ProseW - trailX; trailW > 0 {
							buf.DrawHLine(trailX, r.Y, trailW, '─', th.Hairline, color.None)
						}
					} else {
						buf.DrawTextTrunc(tx, r.Y, g.ProseW, "◇ "+lines[i], th.TextMuted, color.None, 0)
					}
				} else {
					buf.DrawTextTrunc(tx+5, r.Y+i, max(4, g.ProseW-5), lines[i], th.TextMuted, color.None, 0)
				}
			}
			break
		}
		// Semantic alert micro-card aligned to StageGrid: tinted Plane + left ┃ rail + crisp TextPrimary.
		stageX := r.X + g.PadX
		stageW := max(10, g.FrameW)
		spineX := max(stageX+2, stageX+g.SpineOff)
		textX := max(spineX+2, stageX+g.TextOff)
		textW := max(8, stageX+stageW-2-textX)
		lines := wrapSimple(b.Text, textW, mode)
		cardH := min(max(1, len(lines)), r.H)
		base := th.Plane
		if base.IsNone() {
			base = th.Canvas
		}
		tintBG := col.WithAlpha(18).Over(base)
		widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: r.Y, W: stageW, H: cardH}, tintBG, col)
		buf.DrawText(spineX, r.Y, 2, noticeIcon(b.Tone), col, color.None, buffer.AttrBold)
		for i := 0; i < cardH && i < len(lines); i++ {
			if i == 0 {
				if lead, rest, ok := splitNoticeLead(lines[i]); ok {
					lw := buf.DrawTextTrunc(textX, r.Y, textW, lead, col, color.None, buffer.AttrBold)
					if rem := textW - lw; rem > 0 {
						buf.DrawTextTrunc(textX+lw, r.Y, rem, rest, th.TextPrimary, color.None, 0)
					}
					continue
				}
			}
			buf.DrawTextTrunc(textX, r.Y+i, textW, lines[i], th.TextPrimary, color.None, 0)
		}

	case BlockCustom:
		if cr, ok := tr.tv.custom[b.CustomKind]; ok {
			cr.Paint(b, buffer.Rect{X: r.X + g.PadX, Y: r.Y, W: g.FrameW, H: r.H}, ctx)
		}
	}
}

func (tr *transcriptRenderer) OnClick(b Block, idx int, _ uint32, ctx *ui.EventCtx) {
	switch b.Kind {
	case BlockReasoning, BlockToolGroup, BlockWorkBeat, BlockDiff:
		tr.tv.ToggleExpand(b.ID)
		ctx.MarkHandled()
	case BlockSubagentTree:
		if len(b.Subagents) > 0 && tr.tv.OnInspectSubagent != nil {
			tr.tv.OnInspectSubagent(b.Subagents[0])
			ctx.MarkHandled()
		}
	}
	_ = idx
}

func outcomeLooksPositive(s string, loc i18n.Bundle) bool {
	trimmed := strings.TrimSpace(s)
	low := strings.ToLower(trimmed)
	if strings.Contains(low, "passed") || strings.HasPrefix(low, "ok ") || low == "pass" {
		return true
	}
	if pkgSuffix := strings.TrimSpace(loc.T(i18n.KeyOutcomePkgsPassed, "n", "")); pkgSuffix != "" && strings.Contains(trimmed, pkgSuffix) {
		return true
	}
	for _, k := range []i18n.Key{i18n.KeyOutcomePkgPassed, i18n.KeyOutcomeTestsPassed, i18n.KeyOutcomeBuildPassed, i18n.KeyOutcomeCheckPassed} {
		if v := strings.TrimSpace(loc.T(k)); v != "" && strings.Contains(trimmed, v) {
			return true
		}
	}
	return false
}

func (tr *transcriptRenderer) hasCollapsedOutcome(b Block) bool {
	if len(b.Calls) != 1 {
		return false
	}
	c := b.Calls[0]
	if strings.TrimSpace(c.Outcome) == "" {
		return false
	}
	if c.State == "failed" {
		return true
	}
	return tr.tv.tools.Lookup(c.Name).Category() == toolrender.CatCommand
}

func (tr *transcriptRenderer) showOutcomeLine(_ Block, c ToolCall) bool {
	if c.State == "failed" {
		return true
	}
	return tr.tv.tools.Lookup(c.Name).Category() == toolrender.CatCommand
}

func (tr *transcriptRenderer) collapsedToolSummary(b Block, infos []toolrender.CallInfo, _ i18n.Bundle) (main, meta string) {
	if len(b.Calls) == 1 {
		c := b.Calls[0]
		if lbl, _ := tr.tv.tools.ShellHeadline(infos[0]); lbl != "" {
			if c.DurationMs > 0 {
				meta = toolrender.FormatDuration(c.DurationMs)
			}
			return lbl, meta
		}
	}
	return tr.tv.tools.SplitNarrativeSummary(infos, false)
}

func noticeColor(tone widget.Tone, th theme.Theme) color.RGBA {
	switch tone {
	case widget.ToneAccent:
		return th.Accent
	case widget.ToneSuccess:
		return th.Success
	case widget.ToneWarning:
		return th.Warning
	case widget.ToneDanger:
		return th.Danger
	default:
		return th.TextSecondary
	}
}

func noticeIcon(tone widget.Tone) string {
	switch tone {
	case widget.ToneSuccess:
		return "✓"
	case widget.ToneWarning:
		return "▲"
	case widget.ToneDanger:
		return "✕"
	default:
		return "ℹ"
	}
}

// splitNoticeLead splits a short structured prefix ending in "：" or ": " so
// alert cards highlight the error/status label while keeping body prose crisp.
func splitNoticeLead(s string) (lead, rest string, ok bool) {
	for _, sep := range []string{"\uff1a", ": "} {
		if idx := strings.Index(s, sep); idx > 0 && idx <= 28 {
			end := idx + len(sep)
			if end < len(s) {
				return s[:end], s[end:], true
			}
		}
	}
	return "", "", false
}

func previewLineColor(line string, th theme.Theme) color.RGBA {
	trim := strings.TrimSpace(line)
	low := strings.ToLower(trim)
	switch {
	case strings.HasPrefix(trim, "--- FAIL"), strings.HasPrefix(trim, "FAIL"),
		strings.Contains(low, "error:"), strings.Contains(low, "panic:"):
		return th.Danger
	case strings.HasPrefix(trim, "--- PASS"), strings.HasPrefix(trim, "PASS"),
		strings.HasPrefix(trim, "ok  "), strings.HasPrefix(trim, "ok\t"):
		return th.Success
	default:
		return th.TextMuted
	}
}

func wrapSimple(s string, maxW int, mode text.WidthMode) []string {
	if maxW <= 0 {
		return nil
	}
	if s == "" {
		return []string{""}
	}
	var out []string
	if strings.IndexByte(s, '\r') >= 0 {
		s = strings.ReplaceAll(s, "\r\n", "\n")
	}
	for _, para := range strings.Split(s, "\n") {
		if para == "" {
			out = append(out, "")
			continue
		}
		lines := text.Wrap(para, maxW, mode)
		if len(lines) == 0 {
			out = append(out, "")
		} else {
			for _, wl := range lines {
				out = append(out, wl.Text)
			}
		}
	}
	return out
}
