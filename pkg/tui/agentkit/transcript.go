package agentkit

import (
	"fmt"
	"strings"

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

	OnLoadToolLog     func(call ToolCall)
	OnInspectSubagent func(sub SubagentInfo)
}

// NewTranscriptView creates a tail-sticky TranscriptView with bounded Markdown cache.
func NewTranscriptView(tools *toolrender.Registry) *TranscriptView {
	if tools == nil {
		tools = toolrender.NewDefaultRegistry()
	}
	tv := &TranscriptView{
		mdCache:      markdown.NewBlockCache(512),
		tools:        tools,
		expanded:     make(map[string]bool, 32),
		custom:       make(map[string]CustomBlockRenderer),
		splitDiff:    true,
		maxDiffLines: 16,
	}
	tv.list = widget.NewVirtualList[Block, string](&transcriptRenderer{tv: tv})
	tv.list.SetTailSticky(true)
	tv.list.Node().SetDebugName("TranscriptView")
	return tv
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

// SetAllToolsExpanded expands or collapses every BlockToolGroup block.
func (tv *TranscriptView) SetAllToolsExpanded(expand bool) {
	for i, b := range tv.blocks {
		if b.Kind == BlockToolGroup {
			tv.expanded[b.ID] = expand
			tv.list.UpdateItem(i, b)
		}
	}
}

// HasAnyExpandedTools reports whether any BlockToolGroup block is currently expanded.
func (tv *TranscriptView) HasAnyExpandedTools() bool {
	for _, b := range tv.blocks {
		if b.Kind == BlockToolGroup && tv.expanded[b.ID] {
			return true
		}
	}
	return false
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
		return max(1, len(lines)) + 1 // +1 trailing breathing line
	case BlockAssistant:
		if strings.TrimSpace(b.Text) == "" {
			return 1
		}
		md := tr.tv.mdCache.RenderCached(b.ID, b.Text, g.ProseW, ctx.Theme, ctx.WidthMode, b.Streaming)
		return max(1, len(md)) + 1
	case BlockReasoning:
		exp := tr.tv.showReasoning || tr.tv.expanded[b.ID]
		if !exp {
			return 1
		}
		lines := wrapSimple(b.Text, max(10, g.ProseW-2), ctx.WidthMode)
		return 1 + min(len(lines), 64) + 1
	case BlockToolGroup:
		hasActive := false
		extra := 0
		for _, c := range b.Calls {
			if c.State == "running" || c.State == "pending" {
				hasActive = true
				extra += min(len(c.Preview), 3)
			}
		}
		if hasActive || tr.tv.expanded[b.ID] {
			return 1 + len(b.Calls) + extra + 1
		}
		return 2
	case BlockDiff:
		if b.Diff == nil {
			return 1
		}
		if tr.tv.splitDiff && g.FrameW-g.TextOff >= 60 {
			rows := b.Diff.SplitRows()
			n := min(len(rows), tr.tv.maxDiffLines)
			if len(rows) > n {
				n++
			}
			return 1 + max(1, n) + 1
		}
		rows, omitted := b.Diff.UnifiedRows(tr.tv.maxDiffLines)
		extra := 0
		if omitted > 0 {
			extra = 1
		}
		return 1 + max(1, len(rows)) + extra + 1
	case BlockSubagentTree:
		return max(1, min(len(b.Subagents), 8)) + 1
	case BlockNotice:
		return max(1, len(wrapSimple(b.Text, g.ProseW, ctx.WidthMode))) + 1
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
		bandH := min(max(1, len(lines)), r.H)
		buf.FillRect(buffer.Rect{X: r.X, Y: r.Y, W: r.W, H: bandH}, th.Plane)
		if b.Turn > 0 && g.TextOff >= 5 {
			buf.DrawText(r.X+g.PadX, r.Y, g.TextOff-1, fmt.Sprintf("%02d", b.Turn), th.TextMuted, color.None, 0)
		}
		buf.SetRune(r.X+g.PadX+g.SpineOff, r.Y, '›', th.Accent, color.None, buffer.AttrBold)
		badgeW := 0
		if b.Badge != "" {
			bw := text.StringWidth(b.Badge, mode)
			if bw+12 < g.FrameW-g.TextOff {
				badgeW = bw + 2
				buf.DrawText(r.X+g.PadX+g.FrameW-bw, r.Y, bw, b.Badge, th.TextMuted, color.None, 0)
			}
		}
		for i := 0; i < bandH && i < len(lines); i++ {
			maxW := g.ProseW
			if i == 0 && badgeW > 0 {
				maxW = min(maxW, max(8, g.FrameW-g.TextOff-badgeW))
			}
			buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, r.Y+i, maxW, lines[i], th.TextPrimary, color.None, buffer.AttrBold)
		}

	case BlockAssistant:
		md := tr.tv.mdCache.RenderCached(b.ID, b.Text, g.ProseW, th, mode, b.Streaming)
		for i := 0; i < len(md) && i < r.H; i++ {
			markdown.PaintLine(buf, r.X+g.PadX+g.TextOff, r.Y+i, g.ProseW, md[i])
			buf.SetRowWrapped(r.Y+i, md[i].Wrapped)
		}

	case BlockReasoning:
		exp := tr.tv.showReasoning || tr.tv.expanded[b.ID]
		caret := "▸ "
		summary := b.Title
		if exp {
			caret = "▾ "
			if summary == "" {
				summary = ctx.T(i18n.KeyReasoningOpen)
			}
		} else if summary == "" {
			summary = ctx.T(i18n.KeyReasoningFold)
		}
		preview := ""
		if !exp {
			preview = " · " + cleanInline(b.Text)
		}
		buf.DrawText(r.X+g.PadX+g.SpineOff, r.Y, 2, caret, th.TextMuted, color.None, 0)
		// Align with the shared TextOff axis and skip italics (CJK has no true italic
		// face, so synthesized slant hurts legibility). Muted tone + rail mark the aside.
		buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, r.Y, max(8, g.FrameW-g.TextOff), summary+preview, th.TextMuted, color.None, 0)
		if exp {
			lines := wrapSimple(b.Text, max(10, g.ProseW-2), mode)
			for i := 0; i < len(lines) && i < 64 && i+1 < r.H; i++ {
				buf.SetRune(r.X+g.PadX+g.TextOff, r.Y+1+i, '│', th.Rail, color.None, 0)
				buf.DrawTextTrunc(r.X+g.PadX+g.TextOff+2, r.Y+1+i, max(0, g.ProseW-2), lines[i], th.TextSecondary, color.None, 0)
			}
		}

	case BlockToolGroup:
		infos := make([]toolrender.CallInfo, len(b.Calls))
		hasActive := false
		anyFail := false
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
		caret := "▸ "
		if exp {
			caret = "▾ "
		}
		// The caret is structure, not status: running state is already signalled by the
		// pulsing ● on the active child row, so only failures tint the caret.
		dotCol := th.TextMuted
		if anyFail {
			dotCol = th.Danger
		}
		buf.DrawText(r.X+g.PadX+g.SpineOff, r.Y, 2, caret, dotCol, color.None, 0)
		// Expanded: child rows already spell out every call, so the header only counts.
		// Collapsed: the header is all you see, so it carries the full narrative.
		var sum string
		if exp {
			sum = tr.tv.tools.OverviewSummary(infos)
		} else {
			sum = tr.tv.tools.NarrativeSummary(infos, false)
		}
		buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, r.Y, g.ProseW, sum, th.TextSecondary, color.None, 0)
		if exp {
			y := r.Y + 1
			for i, c := range b.Calls {
				if y >= r.Bottom() {
					break
				}
				conn := "├─ "
				if i == len(b.Calls)-1 {
					conn = "└─ "
				}
				buf.DrawText(r.X+g.PadX+g.SpineOff, y, 3, conn, th.Rail, color.None, 0)
				stGlyph, stCol := "✓", th.Success
				switch c.State {
				case "failed":
					stGlyph, stCol = "✕", th.Danger
				case "running", "pending":
					stGlyph, stCol = "●", widget.PulseColor(ctx.Now, th.Accent, th.TextMuted)
				}
				buf.DrawText(r.X+g.PadX+g.TextOff, y, 2, stGlyph+" ", stCol, color.None, 0)
				line := tr.tv.tools.Describe(infos[i])
				if badge := tr.tv.tools.Badge(infos[i]); badge != "" {
					line += " · " + badge
				}
				if c.DurationMs > 0 {
					line += " · " + toolrender.FormatDuration(c.DurationMs)
				}
				buf.DrawTextTrunc(r.X+g.PadX+g.TextOff+2, y, max(0, g.ProseW-2), line, th.TextSecondary, color.None, 0)
				y++
				if c.State == "running" || c.State == "pending" {
					shownPrev := min(len(c.Preview), 3)
					for pi := range shownPrev {
						if y >= r.Bottom() {
							break
						}
						buf.SetRune(r.X+g.PadX+g.TextOff, y, '│', th.Hairline, color.None, 0)
						buf.DrawTextTrunc(r.X+g.PadX+g.TextOff+2, y, max(0, g.ProseW-2), c.Preview[pi], th.TextMuted, color.None, 0)
						y++
					}
				}
			}
		}

	case BlockDiff:
		if b.Diff == nil {
			return
		}
		dx := r.X + g.PadX + g.TextOff
		dw := max(12, g.FrameW-g.TextOff)
		hdr := fmt.Sprintf("%s  +%d -%d", b.Diff.Path, b.Diff.Added, b.Diff.Removed)
		buf.DrawTextTrunc(dx, r.Y, dw, hdr, th.TextSecondary, color.None, buffer.AttrBold)
		if tr.tv.splitDiff && dw >= 60 {
			rows := b.Diff.SplitRows()
			shown := min(len(rows), tr.tv.maxDiffLines)
			for i := 0; i < shown && i+1 < r.H; i++ {
				diffview.PaintSplitRow(buf, dx, r.Y+1+i, dw, rows[i], th)
			}
			if len(rows) > shown && shown+1 < r.H {
				buf.DrawTextTrunc(dx, r.Y+1+shown, dw, fmt.Sprintf("··· %d more rows ···", len(rows)-shown), th.TextMuted, color.None, 0)
			}
		} else {
			rows, omitted := b.Diff.UnifiedRows(tr.tv.maxDiffLines)
			for i := 0; i < len(rows) && i+1 < r.H; i++ {
				diffview.PaintUnifiedRow(buf, dx, r.Y+1+i, dw, rows[i], th)
			}
			if omitted > 0 && len(rows)+1 < r.H {
				buf.DrawTextTrunc(dx, r.Y+1+len(rows), dw, fmt.Sprintf("··· %d more rows ···", omitted), th.TextMuted, color.None, 0)
			}
		}

	case BlockSubagentTree:
		paintSubagentLines(buf, r.X+g.PadX+g.SpineOff, r.Y, max(12, g.FrameW-g.SpineOff), r.H, b.Subagents, th, ctx.Now)

	case BlockNotice:
		col := noticeColor(b.Tone, th)
		lines := wrapSimple(b.Text, g.ProseW, mode)
		for i := 0; i < len(lines) && i < r.H; i++ {
			buf.SetRune(r.X+g.PadX+g.SpineOff, r.Y+i, '▎', col, color.None, 0)
			buf.DrawTextTrunc(r.X+g.PadX+g.TextOff, r.Y+i, g.ProseW, lines[i], col, color.None, 0)
		}

	case BlockCustom:
		if cr, ok := tr.tv.custom[b.CustomKind]; ok {
			cr.Paint(b, buffer.Rect{X: r.X + g.PadX, Y: r.Y, W: g.FrameW, H: r.H}, ctx)
		}
	}
}

func (tr *transcriptRenderer) OnClick(b Block, idx int, _ uint32, ctx *ui.EventCtx) {
	switch b.Kind {
	case BlockReasoning, BlockToolGroup:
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

func wrapSimple(s string, maxW int, mode text.WidthMode) []string {
	if maxW <= 0 {
		return nil
	}
	if s == "" {
		return []string{""}
	}
	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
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
