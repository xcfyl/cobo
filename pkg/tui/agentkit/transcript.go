package agentkit

import (
	"fmt"
	"reflect"
	"slices"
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
type diffCacheEntry struct {
	src   *diffview.Diff
	cache *widget.DiffCache
}

type TranscriptView struct {
	blocks              []Block
	list                *widget.VirtualList[Block, string]
	mdCache             *markdown.BlockCache
	tools               *toolrender.Registry
	expanded            map[string]bool
	thinkingExpanded    map[string]bool
	thinkingToggleRects map[string]buffer.Rect
	thinkingBodyRects   map[string]buffer.Rect
	diffModes           map[string]widget.DiffMode
	diffScrollX         map[string]int
	diffCaches          map[string]diffCacheEntry
	diffLayouts         map[string]widget.DiffCardLayout
	previewHighWater    map[string]int
	custom              map[string]CustomBlockRenderer
	showReasoning       bool
	splitDiff           bool
	maxDiffLines        int
	lastPulseStep       int64

	OnLoadToolLog     func(call ToolCall)
	OnInspectSubagent func(sub SubagentInfo)
}

// NewTranscriptView creates a tail-sticky TranscriptView with bounded Markdown cache.
func NewTranscriptView(tools *toolrender.Registry) *TranscriptView {
	if tools == nil {
		tools = toolrender.NewDefaultRegistry()
	}
	tv := &TranscriptView{
		mdCache:             markdown.NewBlockCache(512),
		tools:               tools,
		expanded:            make(map[string]bool, 32),
		thinkingExpanded:    make(map[string]bool, 16),
		thinkingToggleRects: make(map[string]buffer.Rect, 32),
		thinkingBodyRects:   make(map[string]buffer.Rect, 16),
		diffModes:           make(map[string]widget.DiffMode, 16),
		diffScrollX:         make(map[string]int, 16),
		diffCaches:          make(map[string]diffCacheEntry, 16),
		diffLayouts:         make(map[string]widget.DiffCardLayout, 16),
		previewHighWater:    make(map[string]int, 4),
		custom:              make(map[string]CustomBlockRenderer),
		splitDiff:           true,
		maxDiffLines:        16,
		lastPulseStep:       -1,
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
// pulsing block (streaming tail heartbeat or streaming assistant prose).
// Running shell commands and subagents use calm steady Accent indicators so
// strictly ONE focal ● pulse breathes on screen at any time.
func (tv *TranscriptView) HasLiveBlock() bool {
	for i := len(tv.blocks) - 1; i >= 0; i-- {
		if tv.blocks[i].Streaming {
			return true
		}
	}
	return false
}

// livePreviewHeight returns a monotonically non-decreasing preview row height
// (0..3) for an actively running tool call so carriage-return/progress updates
// never shrink a live preview box 3->1->3 mid-execution.
func (tv *TranscriptView) livePreviewHeight(c ToolCall) int {
	cur := min(len(c.Preview), 3)
	if c.ID == "" {
		return cur
	}
	if tv.previewHighWater == nil {
		tv.previewHighWater = make(map[string]int, 4)
	}
	if hw := tv.previewHighWater[c.ID]; cur > hw {
		tv.previewHighWater[c.ID] = cur
		return cur
	} else {
		return hw
	}
}

func (tv *TranscriptView) prunePreviewHighWater(blocks []Block) {
	if len(tv.previewHighWater) == 0 {
		return
	}
	var active map[string]struct{}
	for _, b := range blocks {
		if b.Kind != BlockToolGroup {
			continue
		}
		for _, c := range b.Calls {
			if (c.State == "running" || c.State == "pending") && c.ID != "" {
				if active == nil {
					active = make(map[string]struct{}, 2)
				}
				active[c.ID] = struct{}{}
			}
		}
	}
	for id := range tv.previewHighWater {
		if _, ok := active[id]; !ok {
			delete(tv.previewHighWater, id)
		}
	}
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

// SetSplitDiff sets whether inline diff blocks use adaptive Auto mode (true:
// short lines Split, long lines Unified + 1-click toggle) or Unified-only default (false).
func (tv *TranscriptView) SetSplitDiff(on bool) {
	if tv.splitDiff == on {
		return
	}
	tv.splitDiff = on
	clear(tv.diffModes)
	clear(tv.diffScrollX)
	tv.SetBlocks(tv.blocks)
}

func (tv *TranscriptView) diffModeFor(id string) widget.DiffMode {
	if m, ok := tv.diffModes[id]; ok {
		return m
	}
	if !tv.splitDiff {
		return widget.DiffModeUnified
	}
	return widget.DiffModeAuto
}

func (tv *TranscriptView) diffCacheFor(id string, d *diffview.Diff, wm text.WidthMode) *widget.DiffCache {
	if d == nil {
		return nil
	}
	if ent, ok := tv.diffCaches[id]; ok && ent.src == d && ent.cache != nil {
		return ent.cache
	}
	c := widget.NewDiffCache(*d, wm)
	tv.diffCaches[id] = diffCacheEntry{src: d, cache: c}
	return c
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

// ToggleThinking flips the independent Causal Thinking Eyebrow for blockID in O(log N)
// without expanding or collapsing the tool output/diff body underneath it.
func (tv *TranscriptView) ToggleThinking(blockID string) bool {
	if blockID == "" {
		return false
	}
	if tv.thinkingExpanded == nil {
		tv.thinkingExpanded = make(map[string]bool, 16)
	}
	next := !tv.thinkingExpanded[blockID]
	tv.thinkingExpanded[blockID] = next
	for i, b := range tv.blocks {
		if b.ID == blockID {
			tv.list.UpdateItem(i, b)
			break
		}
	}
	return next
}

// SetThinkingExpanded explicitly opens or closes blockID's Causal Thinking Eyebrow.
func (tv *TranscriptView) SetThinkingExpanded(blockID string, on bool) {
	if blockID == "" || tv.thinkingExpanded[blockID] == on {
		return
	}
	if tv.thinkingExpanded == nil {
		tv.thinkingExpanded = make(map[string]bool, 16)
	}
	tv.thinkingExpanded[blockID] = on
	for i, b := range tv.blocks {
		if b.ID == blockID {
			tv.list.UpdateItem(i, b)
			break
		}
	}
}

// IsThinkingExpanded reports whether blockID's Causal Thinking Eyebrow is explicitly open.
func (tv *TranscriptView) IsThinkingExpanded(blockID string) bool { return tv.thinkingExpanded[blockID] }

func (tv *TranscriptView) isBlockThinkingOpen(b Block) bool {
	return tv.showReasoning || tv.thinkingExpanded[b.ID]
}

// SetBlocks replaces the full block slice (also syncs tool registry locale lazily on paint).
func (tv *TranscriptView) SetBlocks(blocks []Block) {
	if len(blocks) == 0 {
		clear(tv.previewHighWater)
	} else {
		tv.prunePreviewHighWater(blocks)
	}
	tv.blocks = append(tv.blocks[:0], blocks...)
	tv.list.SetItems(tv.blocks, func(b Block) string { return b.ID })
}

// SyncBlocks reconciles the transcript against next in O(changed log N) by skipping
// the unchanged prefix, applying sparse in-place updates when length matches, appending
// tail additions directly, and locking the reader's visible scrollback anchor around
// structural folds — eliminating full SetItems rebuilds, hover drops, and scroll jumps.
func (tv *TranscriptView) SyncBlocks(next []Block) {
	tv.prunePreviewHighWater(next)
	oldLen := len(tv.blocks)
	newLen := len(next)
	if oldLen == 0 || newLen == 0 {
		tv.SetBlocks(next)
		return
	}

	// 1. Skip longest identical prefix with zero re-measure or dirty work.
	p := 0
	limit := min(oldLen, newLen)
	for p < limit && blockEqual(tv.blocks[p], next[p]) {
		p++
	}
	if p == oldLen && p == newLen {
		return // exact no-op
	}

	// 2. Pure tail append fast path: O(k log N), preserves scrollback & unread tally.
	if p == oldLen && newLen > oldLen {
		tv.AppendBlock(next[p:]...)
		return
	}

	// 3. Same-length sparse in-place update: O(changed log N), preserves hover & anchor.
	if oldLen == newLen {
		anchorKey, anchorOff, anchored := tv.list.CaptureScrollAnchor()
		keyShifted := false
		for i := p; i < newLen; i++ {
			if !blockEqual(tv.blocks[i], next[i]) {
				if tv.blocks[i].ID != next[i].ID {
					keyShifted = true
				}
				tv.UpdateBlock(i, next[i])
			}
		}
		if anchored && keyShifted {
			tv.list.RestoreScrollAnchor(anchorKey, anchorOff)
		}
		return
	}

	// 4. General suffix reconciliation with viewport scrollback anchor lock.
	anchorKey, anchorOff, anchored := tv.list.CaptureScrollAnchor()
	common := min(oldLen, newLen)
	for i := p; i < common; i++ {
		if !blockEqual(tv.blocks[i], next[i]) {
			tv.UpdateBlock(i, next[i])
		}
	}
	if newLen < oldLen {
		clear(tv.blocks[newLen:])
		tv.blocks = tv.blocks[:newLen]
		tv.list.Truncate(newLen)
	} else if newLen > oldLen {
		tv.AppendBlock(next[oldLen:]...)
	}
	if anchored {
		tv.list.RestoreScrollAnchor(anchorKey, anchorOff)
	}
}

func blockEqual(a, b Block) bool {
	if a.ID != b.ID || a.Kind != b.Kind || a.CustomKind != b.CustomKind ||
		a.Turn != b.Turn || a.Badge != b.Badge || a.Title != b.Title ||
		a.Text != b.Text || a.Reasoning != b.Reasoning ||
		a.DurationMs != b.DurationMs || a.Streaming != b.Streaming ||
		a.Tone != b.Tone {
		return false
	}
	if !toolCallsEqual(a.Calls, b.Calls) {
		return false
	}
	if !workBeatEqual(a.Beat, b.Beat) {
		return false
	}
	if !diffEqual(a.Diff, b.Diff) {
		return false
	}
	if !slices.Equal(a.Subagents, b.Subagents) {
		return false
	}
	if a.Data == nil && b.Data == nil {
		return true
	}
	if a.Data == nil || b.Data == nil {
		return false
	}
	return reflect.DeepEqual(a.Data, b.Data)
}

func toolCallsEqual(a, b []ToolCall) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !toolCallEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func toolCallEqual(a, b ToolCall) bool {
	if a.ID != b.ID || a.Name != b.Name || a.State != b.State ||
		a.DurationMs != b.DurationMs || a.Result != b.Result ||
		a.Outcome != b.Outcome || a.OmittedLines != b.OmittedLines ||
		a.SpillRef != b.SpillRef {
		return false
	}
	if !slices.Equal(a.OutcomeLines, b.OutcomeLines) || !slices.Equal(a.Preview, b.Preview) {
		return false
	}
	return argsMapEqual(a.Args, b.Args)
}

func argsMapEqual(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || !anyArgEqual(av, bv) {
			return false
		}
	}
	return true
}

func anyArgEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	switch x := a.(type) {
	case string:
		y, ok := b.(string)
		return ok && x == y
	case bool:
		y, ok := b.(bool)
		return ok && x == y
	case float64:
		y, ok := b.(float64)
		return ok && x == y
	case int:
		y, ok := b.(int)
		return ok && x == y
	case int64:
		y, ok := b.(int64)
		return ok && x == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !anyArgEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		return ok && argsMapEqual(x, y)
	default:
		return reflect.DeepEqual(a, b)
	}
}

func workBeatEqual(a, b *WorkBeatSummary) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Kind != b.Kind || a.Title != b.Title ||
		a.Reads != b.Reads || a.Searches != b.Searches || a.Lists != b.Lists ||
		a.Commands != b.Commands || a.Edits != b.Edits || a.Subagents != b.Subagents ||
		a.Other != b.Other || a.RecoveredErrors != b.RecoveredErrors ||
		a.HasUnresolvedError != b.HasUnresolvedError || a.TotalMs != b.TotalMs {
		return false
	}
	if (a.ActiveCall == nil) != (b.ActiveCall == nil) {
		return false
	}
	if a.ActiveCall != nil && !toolCallEqual(*a.ActiveCall, *b.ActiveCall) {
		return false
	}
	if !slices.Equal(a.SampleFiles, b.SampleFiles) || len(a.Steps) != len(b.Steps) {
		return false
	}
	for i := range a.Steps {
		if a.Steps[i].Reasoning != b.Steps[i].Reasoning ||
			a.Steps[i].DurationMs != b.Steps[i].DurationMs ||
			!toolCallsEqual(a.Steps[i].Calls, b.Steps[i].Calls) {
			return false
		}
	}
	return true
}

func diffEqual(a, b *diffview.Diff) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Path != b.Path || a.Added != b.Added || a.Removed != b.Removed || len(a.Hunks) != len(b.Hunks) {
		return false
	}
	for i := range a.Hunks {
		ha, hb := a.Hunks[i], b.Hunks[i]
		if ha.Header != hb.Header || len(ha.Lines) != len(hb.Lines) {
			return false
		}
		for j := range ha.Lines {
			la, lb := ha.Lines[j], hb.Lines[j]
			if la.Kind != lb.Kind || la.Text != lb.Text ||
				la.OldLine != lb.OldLine || la.NewLine != lb.NewLine ||
				la.Changed != lb.Changed || !slices.Equal(la.Spans, lb.Spans) {
				return false
			}
		}
	}
	return true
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
			// settled ◇ Thought stays 1 tight optical eyebrow directly bonded to prose below.
			if b.Streaming {
				return 2
			}
			return 1
		}
		lines := wrapSimple(b.Text, max(10, g.ProseW-2), ctx.WidthMode)
		shown := min(len(lines), maxXRayReasoningLines)
		return 1 + shown + 1
	case BlockWorkBeat:
		return tr.measureWorkBeat(b, g, ctx)
	case BlockToolGroup:
		return tr.measureToolGroup(b, g, ctx)
	case BlockDiff:
		if b.Diff == nil {
			return 1
		}
		props := tr.diffCardProps(b, g, ctx.WidthMode, tr.tv.tools.Locale())
		return widget.MeasureDiffCard(props, max(16, g.DiffW), ctx.WidthMode) + 1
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
		stageX := r.X + g.PadX
		stageW := max(10, g.FrameW)
		stageRight := stageX + stageW
		spineX := stageX + g.SpineOff
		textX := stageX + g.TextOff

		if exp {
			widget.DrawRailSurface(buf, buffer.Rect{X: stageX, Y: r.Y, W: stageW, H: 1}, th.Plane, th.Accent.WithAlpha(185))
		}
		caret := "◇ "
		caretCol := th.TextMuted
		labelCol := th.TextMuted
		var labelAttr buffer.Attr
		var summary string
		var durStr string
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
				labelCol = th.TextPrimary
				labelAttr = buffer.AttrBold
			}
			summary = strings.TrimSpace(b.Title)
			if summary == "" {
				summary = ctx.T(i18n.KeyThought)
			}
			if b.DurationMs >= 500 {
				durStr = toolrender.FormatDuration(b.DurationMs)
			}
		}
		buf.DrawText(spineX, r.Y, 2, caret, caretCol, color.None, 0)
		rightUsed := 0
		if durStr != "" {
			rightUsed = paintRightTelemetry(buf, textX+12, stageRight-1, r.Y, []telemetrySeg{{
				text: durStr,
				fg:   th.TextMuted,
			}}, th)
		}
		availW := max(4, stageRight-1-textX)
		if rightUsed > 0 {
			availW = max(4, availW-rightUsed-2)
		}
		buf.DrawTextTrunc(textX, r.Y, availW, summary, labelCol, color.None, labelAttr)

		if exp {
			bodyH := max(0, r.H-2)
			if bodyH <= 0 {
				return
			}
			bodyY := r.Y + 1
			bodyBG := th.Recess
			if bodyBG.IsNone() {
				bodyBG = th.Plane
			}
			buf.FillRect(buffer.Rect{X: stageX, Y: bodyY, W: stageW, H: bodyH}, bodyBG)
			for i := range bodyH {
				buf.SetRune(stageX, bodyY+i, '│', th.Hairline, color.None, 0)
			}
			innerW := max(10, stageRight-1-textX)
			lines := wrapSimple(b.Text, innerW, mode)
			shown := min(len(lines), min(maxXRayReasoningLines, bodyH))
			rOmit := max(0, len(lines)-shown)
			for i := range shown {
				lineW := innerW
				if i == shown-1 && rOmit > 0 {
					tag := formatMoreLinesShort(ctx.Locale, rOmit)
					tw := text.StringWidth(tag, mode)
					if tw+10 < innerW {
						buf.DrawText(stageRight-1-tw, bodyY+i, tw, tag, th.TextMuted, color.None, 0)
						lineW = innerW - tw - 2
					}
				}
				buf.DrawTextTrunc(textX, bodyY+i, lineW, lines[i], th.TextSecondary, color.None, 0)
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
		dx := r.X + g.DiffX
		dw := max(16, g.DiffW)
		cardH := max(1, r.H-1) // keep 1 trailing Canvas breathing row
		props := tr.diffCardProps(b, g, mode, ctx.Locale)
		lay := widget.PaintDiffCard(buf, buffer.Rect{X: dx, Y: r.Y, W: dw, H: cardH}, props, th, ctx.Locale)
		tr.tv.diffLayouts[b.ID] = lay
		tr.tv.diffScrollX[b.ID] = lay.ScrollX

	case BlockSubagentTree:
		paintSubagentPlate(buf, r.X+g.PadX, r.Y, max(12, g.FrameW), max(1, r.H-1), g.SpineOff, g.TextOff, b.Subagents, th, ctx.Now, ctx.Locale)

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
		base := th.Float
		if base.IsNone() {
			base = th.Plane
		}
		if base.IsNone() {
			base = th.Canvas
		}
		var tintAlpha uint8 = 36
		if th.Light {
			tintAlpha = 26
		}
		tintBG := col.WithAlpha(tintAlpha).Over(base)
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

func (tr *transcriptRenderer) diffCardProps(b Block, g TapeGrid, wm text.WidthMode, loc i18n.Bundle) widget.DiffCardProps {
	dw := max(16, g.DiffW)
	var rLines []string
	var rOmit int
	hasThinking := strings.TrimSpace(b.Reasoning) != ""
	thinkingActive := hasThinking && tr.tv.isBlockThinkingOpen(b)
	if thinkingActive {
		eyeW := max(10, dw-1-g.TextOff)
		wrapped := wrapSimple(b.Reasoning, eyeW, wm)
		shown := min(len(wrapped), tr.toolReasoningLimit())
		rLines = wrapped[:shown]
		rOmit = max(0, len(wrapped)-shown)
	}
	limit := tr.tv.maxDiffLines
	if tr.tv.expanded[b.ID] {
		limit = 80
	}
	dur := ""
	if b.DurationMs > 0 {
		dur = toolrender.FormatDuration(b.DurationMs)
	}
	return widget.DiffCardProps{
		Diff:           *b.Diff,
		Cache:          tr.tv.diffCacheFor(b.ID, b.Diff, wm),
		Mode:           tr.tv.diffModeFor(b.ID),
		ScrollX:        tr.tv.diffScrollX[b.ID],
		MaxLines:       limit,
		SpineOff:       g.SpineOff,
		TextOff:        g.TextOff,
		VerbColWidth:   swissVerbColumnWidth(loc, g.ProseW),
		Duration:       dur,
		HasThinking:    hasThinking,
		ThinkingActive: thinkingActive,
		ThinkingLines:  rLines,
		ThinkingOmit:   rOmit,
		ShowModePill:   true,
	}
}

func (tr *transcriptRenderer) OnClickAt(b Block, idx int, x, y int, _ uint32, ctx *ui.EventCtx) bool {
	switch b.Kind {
	case BlockDiff:
		if b.Diff == nil {
			return false
		}
		lay, ok := tr.tv.diffLayouts[b.ID]
		if !ok {
			return false
		}
		if !lay.ModeToggleRect.Empty() && lay.ModeToggleRect.Contains(x, y) {
			tr.tv.diffModes[b.ID] = widget.NextDiffMode(lay.UseSplit)
			tr.tv.diffScrollX[b.ID] = 0
			tr.tv.list.UpdateItem(idx, b)
			ctx.MarkHandled()
			return true
		}
		if !lay.ResetPanRect.Empty() && lay.ResetPanRect.Contains(x, y) {
			tr.tv.diffScrollX[b.ID] = 0
			tr.tv.list.UpdateItem(idx, b)
			ctx.MarkHandled()
			return true
		}
		if (!lay.ThinkingToggleRect.Empty() && lay.ThinkingToggleRect.Contains(x, y)) ||
			(!lay.ThinkingBodyRect.Empty() && lay.ThinkingBodyRect.Contains(x, y)) {
			tr.tv.ToggleThinking(b.ID)
			ctx.MarkHandled()
			return true
		}
	case BlockToolGroup, BlockWorkBeat:
		if rect, ok := tr.tv.thinkingToggleRects[b.ID]; ok && !rect.Empty() && rect.Contains(x, y) {
			tr.tv.ToggleThinking(b.ID)
			ctx.MarkHandled()
			return true
		}
		if rect, ok := tr.tv.thinkingBodyRects[b.ID]; ok && !rect.Empty() && rect.Contains(x, y) {
			tr.tv.ToggleThinking(b.ID)
			ctx.MarkHandled()
			return true
		}
	}
	return false
}

func (tr *transcriptRenderer) OnHorizontalWheel(b Block, idx int, delta int, ctx *ui.EventCtx) bool {
	if b.Kind != BlockDiff || b.Diff == nil {
		return false
	}
	lay, ok := tr.tv.diffLayouts[b.ID]
	if !ok || lay.MaxScrollX <= 0 {
		return false
	}
	cur := tr.tv.diffScrollX[b.ID]
	next := max(0, min(lay.MaxScrollX, cur+delta))
	if next == cur {
		return true // absorb swipe at boundary so vertical transcript never jitters
	}
	tr.tv.diffScrollX[b.ID] = next
	tr.tv.list.UpdateItem(idx, b)
	ctx.MarkHandled()
	return true
}

func (tr *transcriptRenderer) OnClick(b Block, idx int, _ uint32, ctx *ui.EventCtx) {
	switch b.Kind {
	case BlockReasoning, BlockWorkBeat, BlockDiff:
		tr.tv.ToggleExpand(b.ID)
		ctx.MarkHandled()
	case BlockToolGroup:
		if len(b.Calls) == 1 && !tr.tv.expanded[b.ID] && !tr.toolHasExpandableDetail(b) && strings.TrimSpace(b.Reasoning) != "" {
			tr.tv.ToggleThinking(b.ID)
		} else {
			tr.tv.ToggleExpand(b.ID)
		}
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
	if isToolFailedState(c.State) {
		return true
	}
	return tr.tv.tools.Lookup(c.Name).Category() == toolrender.CatCommand
}

func (tr *transcriptRenderer) showOutcomeLine(_ Block, c ToolCall) bool {
	if isToolFailedState(c.State) {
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
	case outcomeLooksNegative(trim), strings.Contains(low, "error:"):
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
