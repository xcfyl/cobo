package widget

import (
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

const (
	vlistHitSpan     uint32 = 256
	vlistJumpPillHit uint32 = 1
	vlistFirstRowHit uint32 = 2
	vlistMaxRowHits         = int(vlistHitSpan - vlistFirstRowHit)
)

// fenwick is a 1-based Binary Indexed Tree supporting O(N) initialization,
// O(log N) point updates/appends, O(log N) prefix sums, and O(log N) binary-lifting search.
type fenwick struct {
	vals []int
	tree []int // 1-based: tree[1..len(vals)]
	sum  int
}

func (f *fenwick) init(heights []int) {
	n := len(heights)
	if cap(f.vals) < n {
		f.vals = make([]int, n)
	} else {
		f.vals = f.vals[:n]
	}
	copy(f.vals, heights)

	if cap(f.tree) < n+1 {
		f.tree = make([]int, n+1)
	} else {
		f.tree = f.tree[:n+1]
		clear(f.tree)
	}
	total := 0
	for i := 1; i <= n; i++ {
		v := heights[i-1]
		total += v
		f.tree[i] += v
		if p := i + (i & -i); p <= n {
			f.tree[p] += f.tree[i]
		}
	}
	f.sum = total
}

func (f *fenwick) len() int   { return len(f.vals) }
func (f *fenwick) total() int { return f.sum }

func (f *fenwick) at(idx int) int {
	if idx < 0 || idx >= len(f.vals) {
		return 0
	}
	return f.vals[idx]
}

func (f *fenwick) add(idx, delta int) {
	if delta == 0 || idx < 0 || idx >= len(f.vals) {
		return
	}
	f.vals[idx] += delta
	f.sum += delta
	n := len(f.vals)
	for i := idx + 1; i <= n; i += i & -i {
		f.tree[i] += delta
	}
}

func (f *fenwick) set(idx, val int) {
	if idx < 0 || idx >= len(f.vals) {
		return
	}
	f.add(idx, val-f.vals[idx])
}

func (f *fenwick) appendVal(val int) {
	n := len(f.vals) + 1
	f.vals = append(f.vals, val)
	f.sum += val
	if len(f.tree) == 0 {
		f.tree = append(f.tree, 0)
	}
	acc := val
	lb := n & -n
	for step := 1; step < lb; step <<= 1 {
		acc += f.tree[n-step]
	}
	f.tree = append(f.tree, acc)
}

// prefixSum returns the sum of vals[0..n-1] in O(log N).
func (f *fenwick) prefixSum(n int) int {
	if n <= 0 {
		return 0
	}
	if n >= len(f.vals) {
		return f.sum
	}
	s := 0
	for i := n; i > 0; i -= i & -i {
		s += f.tree[i]
	}
	return s
}

// find returns the smallest 0-based index idx such that prefixSum(idx+1) > target,
// along with prefixBefore = prefixSum(idx), in O(log N) via binary lifting.
func (f *fenwick) find(target int) (idx, prefixBefore int) {
	n := len(f.vals)
	if n == 0 || target < 0 {
		return 0, 0
	}
	if target >= f.sum {
		return n, f.sum
	}
	pos := 0
	acc := 0
	bit := 1
	for bit<<1 <= n {
		bit <<= 1
	}
	for ; bit > 0; bit >>= 1 {
		next := pos + bit
		if next <= n && acc+f.tree[next] <= target {
			pos = next
			acc += f.tree[next]
		}
	}
	return pos, acc
}

// ScrollAlign controls how ScrollToIndex / ScrollToKey positions the target item
// inside the viewport.
type ScrollAlign uint8

const (
	AlignAuto ScrollAlign = iota
	AlignTop
	AlignCenter
	AlignBottom
)

// ItemState describes per-row transient UI state passed to VirtualItemRenderer.Paint.
type ItemState struct {
	Selected bool
	Hovered  bool
	Focused  bool
	Width    int
}

// VirtualItemRenderer measures, paints, and handles clicks for variable-height
// items inside a VirtualList without allocating child ui.Nodes or per-row closures.
type VirtualItemRenderer[T any] interface {
	Measure(item T, width int, ctx *ui.MeasureCtx) int
	Paint(item T, idx int, r buffer.Rect, st ItemState, ctx *ui.PaintCtx)
	OnClick(item T, idx int, subHit uint32, ctx *ui.EventCtx)
}

// VirtualItemClickAtHandler is optionally implemented by a VirtualItemRenderer to handle
// coordinate-aware clicks (e.g. inline header toggle pills) before falling back to OnClick.
type VirtualItemClickAtHandler[T any] interface {
	OnClickAt(item T, idx int, x, y int, subHit uint32, ctx *ui.EventCtx) bool
}

// VirtualItemHorizontalWheelHandler is optionally implemented by a VirtualItemRenderer to
// handle horizontal trackpad swipes or Shift+wheel panning inside an item (e.g. DiffCard).
type VirtualItemHorizontalWheelHandler[T any] interface {
	OnHorizontalWheel(item T, idx int, delta int, ctx *ui.EventCtx) bool
}

type vlistVisSlot struct {
	idx  int
	rect buffer.Rect
}

// VirtualList is a retained, Fenwick-tree-indexed variable-height virtualized list
// supporting O(log N) single-item re-measurement, O(log N) scroll jumping, tail-sticky
// streaming with unread badge/jump pill, and zero node-per-row allocations via ui.SubHitOwner.
type VirtualList[T any, K comparable] struct {
	node     *ui.Node
	renderer VirtualItemRenderer[T]

	items    []T
	keyFn    func(T) K
	keyIndex map[K]int
	heights  fenwick

	measuredW  int
	lastWidth  int
	lastHeight int
	lastRect   buffer.Rect
	lastMCtx   ui.MeasureCtx

	tailSticky   bool
	pinnedBottom bool
	scrollY      int
	unread       int
	showBar      bool
	hideJumpPill bool
	onScroll     func()

	selected int
	hovered  int
	onSelect func(idx int, item T)

	visSlots     []vlistVisSlot
	lastWheelAt  time.Time
	lastWheelDir int
	wheelStreak  int

	// Auto-fade overlay scrollbar state (DESIGN.md §4): zero ticks when settled.
	barPulsePending bool
	lastScrollAt    time.Time
	edgeHover       bool
	lastBarAlpha    float32

	// Optional in-TUI mouse drag-to-select + auto-copy state (soft-wrap aware).
	dragCopy    bool
	dragActive  bool
	dragMoved   bool
	dragSubHit  uint32
	dragStart   buffer.Point
	dragEnd     buffer.Point

	// Optional caller-provided live animation hook (e.g. in-place breathing LEDs).
	liveNeedsTick func(time.Time) bool
	liveTick      func(time.Time) bool
}

// NewVirtualList creates a VirtualList backed by renderer.
func NewVirtualList[T any, K comparable](renderer VirtualItemRenderer[T]) *VirtualList[T, K] {
	vl := &VirtualList[T, K]{
		renderer: renderer,
		selected: -1,
		hovered:  -1,
		showBar:  true,
		lastMCtx: ui.MeasureCtx{
			Theme:     theme.Builtins[0],
			Locale:    i18n.EnUS,
			WidthMode: text.WidthUnicode2027,
		},
		visSlots: make([]vlistVisSlot, 0, 64),
	}
	vl.node = ui.NewNode(vl).
		SetDebugName("VirtualList").
		Focusable(true).
		Overflow(layout.OverflowHidden)
	return vl
}

// Node returns the retained ui.Node hosting this VirtualList.
func (vl *VirtualList[T, K]) Node() *ui.Node { return vl.node }

// HitSpan implements ui.SubHitOwner, reserving contiguous HitGrid slots for the
// jump-to-bottom pill and visible rows without allocating per-row Nodes.
func (vl *VirtualList[T, K]) HitSpan() uint32 { return vlistHitSpan }

// SetShowScrollbar toggles the subtle edge scrollbar thumb when content overflows.
func (vl *VirtualList[T, K]) SetShowScrollbar(on bool) {
	vl.showBar = on
	vl.node.MarkDirty(ui.DirtyPaint)
}

// SetDragCopy enables direct left-button mouse drag selection and auto-copy on
// release (joining soft-wrapped lines cleanly while preserving single-click & wheel).
func (vl *VirtualList[T, K]) SetDragCopy(on bool) {
	vl.dragCopy = on
	if !on {
		vl.dragActive = false
		vl.dragMoved = false
	}
}

// SetShowJumpPill toggles the in-viewport floating jump-to-bottom pill. Hosts that
// surface the scroll indicator in an external status bar can disable the overlay pill
// so it never obscures the bottom visible row.
func (vl *VirtualList[T, K]) SetShowJumpPill(on bool) {
	hide := !on
	if vl.hideJumpPill == hide {
		return
	}
	vl.hideJumpPill = hide
	vl.node.MarkDirty(ui.DirtyPaint)
}

// SetOnScroll registers a listener invoked whenever scroll position, tail-pin state,
// or unread count changes (useful for syncing an external jump-to-bottom control).
func (vl *VirtualList[T, K]) SetOnScroll(fn func()) {
	vl.onScroll = fn
}

func (vl *VirtualList[T, K]) notifyScroll() {
	if vl.onScroll != nil {
		vl.onScroll()
	}
}

// SetTailSticky enables or disables automatic bottom-following when new items append.
func (vl *VirtualList[T, K]) SetTailSticky(on bool) {
	vl.tailSticky = on
	if on {
		vl.pinnedBottom = true
		vl.scrollY = vl.maxScroll()
		vl.unread = 0
	} else {
		vl.pinnedBottom = false
		vl.unread = 0
	}
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// SetItems replaces all items and initializes the Fenwick height tree in O(N).
func (vl *VirtualList[T, K]) SetItems(items []T, keyFn func(T) K) {
	vl.items = make([]T, len(items))
	copy(vl.items, items)
	vl.keyFn = keyFn
	if keyFn != nil {
		vl.keyIndex = make(map[K]int, len(items))
		for i, it := range vl.items {
			vl.keyIndex[keyFn(it)] = i
		}
	} else {
		vl.keyIndex = nil
	}

	w := vl.measureWidth()
	vl.measuredW = w
	hs := make([]int, len(vl.items))
	for i, it := range vl.items {
		hs[i] = vl.measureOne(it, w)
	}
	vl.heights.init(hs)

	if len(vl.items) == 0 {
		vl.selected = -1
		vl.hovered = -1
		vl.scrollY = 0
		vl.unread = 0
		if vl.tailSticky {
			vl.pinnedBottom = true
		}
	} else {
		if vl.selected >= len(vl.items) {
			vl.selected = len(vl.items) - 1
		}
		if vl.hovered >= len(vl.items) {
			vl.hovered = -1
		}
		if vl.tailSticky && vl.pinnedBottom {
			vl.scrollY = vl.maxScroll()
			vl.unread = 0
		} else {
			vl.clampScroll()
		}
	}
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// UpdateItem replaces item at idx and updates its height in the Fenwick tree in O(log N).
func (vl *VirtualList[T, K]) UpdateItem(idx int, item T) {
	if idx < 0 || idx >= len(vl.items) {
		return
	}
	if vl.keyFn != nil {
		oldKey := vl.keyFn(vl.items[idx])
		newKey := vl.keyFn(item)
		if oldKey != newKey {
			if cur, ok := vl.keyIndex[oldKey]; ok && cur == idx {
				delete(vl.keyIndex, oldKey)
			}
			if vl.keyIndex == nil {
				vl.keyIndex = make(map[K]int, len(vl.items))
			}
			vl.keyIndex[newKey] = idx
		}
	}
	vl.items[idx] = item
	w := vl.measureWidth()
	if vl.measuredW == 0 {
		vl.measuredW = w
	}
	oldH := vl.heights.at(idx)
	newH := vl.measureOne(item, vl.measuredW)
	if newH != oldH {
		var beforeTop bool
		if vl.tailSticky && !vl.pinnedBottom {
			beforeTop = vl.heights.prefixSum(idx) < vl.scrollY
		}
		vl.heights.set(idx, newH)
		if vl.tailSticky && vl.pinnedBottom {
			vl.scrollY = vl.maxScroll()
		} else if beforeTop {
			vl.scrollY += newH - oldH
			vl.clampScroll()
		} else {
			vl.clampScroll()
		}
	}
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// Append adds items to the end in O(k log N). In TailSticky mode, preserves the
// exact visible scroll position when scrolled up and increments Unread().
func (vl *VirtualList[T, K]) Append(items ...T) {
	if len(items) == 0 {
		return
	}
	wasAtBottom := vl.AtBottom()
	w := vl.measureWidth()
	if vl.measuredW == 0 {
		vl.measuredW = w
	}
	for _, it := range items {
		idx := len(vl.items)
		vl.items = append(vl.items, it)
		if vl.keyFn != nil {
			if vl.keyIndex == nil {
				vl.keyIndex = make(map[K]int, len(items))
			}
			vl.keyIndex[vl.keyFn(it)] = idx
		}
		vl.heights.appendVal(vl.measureOne(it, vl.measuredW))
	}
	if vl.tailSticky {
		if wasAtBottom {
			vl.pinnedBottom = true
			vl.scrollY = vl.maxScroll()
			vl.unread = 0
		} else {
			vl.unread += len(items)
		}
	}
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// Truncate removes the suffix starting at length without remeasuring the prefix.
func (vl *VirtualList[T, K]) Truncate(length int) {
	if length < 0 || length >= len(vl.items) {
		return
	}
	if vl.keyFn != nil {
		for i, item := range vl.items[length:] {
			key := vl.keyFn(item)
			if vl.keyIndex[key] == length+i {
				delete(vl.keyIndex, key)
			}
		}
	}
	removed := len(vl.items) - length
	clear(vl.items[length:])
	vl.items = vl.items[:length]
	vl.heights.sum = vl.heights.prefixSum(length)
	vl.heights.vals = vl.heights.vals[:length]
	vl.heights.tree = vl.heights.tree[:length+1]
	if vl.selected >= length {
		vl.selected = length - 1
	}
	if vl.hovered >= length {
		vl.hovered = -1
	}
	if vl.tailSticky {
		vl.unread = max(0, vl.unread-removed)
		if vl.pinnedBottom || vl.scrollY >= vl.maxScroll() {
			vl.scrollY = vl.maxScroll()
			vl.pinnedBottom = true
			vl.unread = 0
		}
	}
	vl.clampScroll()
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// CaptureScrollAnchor snapshots the visible item key and intra-item row offset at the
// top of the viewport when scrolled above the bottom. Pair with RestoreScrollAnchor
// around structural prefix/suffix updates so scrollback never jumps under the reader.
func (vl *VirtualList[T, K]) CaptureScrollAnchor() (key K, rowOff int, ok bool) {
	if vl.keyFn == nil || len(vl.items) == 0 || vl.AtBottom() {
		var zero K
		return zero, 0, false
	}
	idx, itemTop := vl.heights.find(vl.scrollY)
	if idx < 0 || idx >= len(vl.items) {
		var zero K
		return zero, 0, false
	}
	return vl.keyFn(vl.items[idx]), max(0, vl.scrollY-itemTop), true
}

// RestoreScrollAnchor re-locks scrollY onto the previously captured (key, rowOff)
// in O(log N) after suffix folds or height mutations.
func (vl *VirtualList[T, K]) RestoreScrollAnchor(key K, rowOff int) bool {
	if vl.keyIndex == nil {
		return false
	}
	idx, ok := vl.keyIndex[key]
	if !ok || idx < 0 || idx >= len(vl.items) {
		return false
	}
	vl.scrollY = vl.heights.prefixSum(idx) + max(0, rowOff)
	vl.clampScroll()
	if vl.tailSticky {
		if vl.scrollY >= vl.maxScroll() {
			vl.pinnedBottom = true
			vl.unread = 0
		} else {
			vl.pinnedBottom = false
		}
	}
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
	return true
}

// Len returns the number of items in the list.
func (vl *VirtualList[T, K]) Len() int { return len(vl.items) }

// Item returns the item at idx and true when idx is in range.
func (vl *VirtualList[T, K]) Item(idx int) (T, bool) {
	if idx < 0 || idx >= len(vl.items) {
		var zero T
		return zero, false
	}
	return vl.items[idx], true
}

// TotalRows returns the total measured height across all items in O(1).
func (vl *VirtualList[T, K]) TotalRows() int { return vl.heights.total() }

// ItemHeight returns the measured row height of item idx in O(1).
func (vl *VirtualList[T, K]) ItemHeight(idx int) int { return vl.heights.at(idx) }

// ScrollOffset returns the current 0-based top row offset.
func (vl *VirtualList[T, K]) ScrollOffset() int { return vl.scrollY }

// AtBottom reports whether the viewport is currently pinned at the latest row.
func (vl *VirtualList[T, K]) AtBottom() bool {
	if vl.tailSticky && vl.pinnedBottom {
		return true
	}
	return vl.scrollY >= vl.maxScroll()
}

// Unread returns how many items were appended while scrolled up in TailSticky mode.
func (vl *VirtualList[T, K]) Unread() int { return vl.unread }

// ScrollProgress returns the normalized scroll position in [0, 1], or 1 when not overflowing.
func (vl *VirtualList[T, K]) ScrollProgress() float32 {
	ms := vl.maxScroll()
	if ms <= 0 {
		return 1
	}
	if vl.tailSticky && vl.pinnedBottom {
		return 1
	}
	p := float32(vl.scrollY) / float32(ms)
	if p < 0 {
		return 0
	}
	if p > 1 {
		return 1
	}
	return p
}

const (
	scrollbarHoldDur = 900 * time.Millisecond
	scrollbarFadeDur = 450 * time.Millisecond
)

func (vl *VirtualList[T, K]) scrollbarAlpha(now time.Time) float32 {
	if !vl.showBar || vl.maxScroll() <= 0 {
		return 0
	}
	resting := float32(0)
	if !vl.AtBottom() {
		resting = 0.42
	}
	if vl.edgeHover {
		return 1
	}
	if vl.barPulsePending {
		return 1
	}
	if vl.lastScrollAt.IsZero() || now.IsZero() {
		return resting
	}
	age := now.Sub(vl.lastScrollAt)
	if age <= scrollbarHoldDur {
		return 1
	}
	if age >= scrollbarHoldDur+scrollbarFadeDur {
		return resting
	}
	t := float32(age-scrollbarHoldDur) / float32(scrollbarFadeDur)
	return 1 - (1-resting)*t
}

// SetLiveTick installs optional animation hooks (e.g. breathing live-tool LEDs)
// polled by VirtualList's ui.Tickable implementation without adding idle ticks.
func (vl *VirtualList[T, K]) SetLiveTick(needs, tick func(time.Time) bool) {
	vl.liveNeedsTick = needs
	vl.liveTick = tick
}

// NeedsTick implements ui.Tickable, keeping idle CPU at 0% once the overlay scrollbar settles.
func (vl *VirtualList[T, K]) NeedsTick(now time.Time) bool {
	if vl.liveNeedsTick != nil && vl.liveNeedsTick(now) {
		return true
	}
	if !vl.showBar || vl.maxScroll() <= 0 {
		return false
	}
	if vl.barPulsePending {
		return true
	}
	if vl.lastScrollAt.IsZero() || now.IsZero() {
		return false
	}
	return now.Sub(vl.lastScrollAt) < scrollbarHoldDur+scrollbarFadeDur
}

// Tick implements ui.Tickable, repainting only while the overlay scrollbar opacity
// or an active live item animation changes.
func (vl *VirtualList[T, K]) Tick(now time.Time) bool {
	changed := false
	if vl.liveTick != nil && vl.liveTick(now) {
		vl.node.MarkDirty(ui.DirtyPaint)
		changed = true
	}
	a := vl.scrollbarAlpha(now)
	if a != vl.lastBarAlpha {
		vl.node.MarkDirty(ui.DirtyPaint)
		changed = true
	}
	return changed
}

// ScrollBy shifts the viewport vertically (delta < 0 scrolls toward older/top rows).
func (vl *VirtualList[T, K]) ScrollBy(delta int) {
	if delta == 0 {
		return
	}
	if vl.tailSticky && vl.pinnedBottom {
		vl.scrollY = vl.maxScroll()
	}
	vl.scrollY += delta
	vl.clampScroll()
	if vl.tailSticky {
		if vl.scrollY >= vl.maxScroll() {
			vl.pinnedBottom = true
			vl.unread = 0
		} else {
			vl.pinnedBottom = false
		}
	}
	vl.barPulsePending = true
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// ScrollToTop jumps to the first row.
func (vl *VirtualList[T, K]) ScrollToTop() {
	vl.scrollY = 0
	if vl.tailSticky {
		vl.pinnedBottom = vl.maxScroll() == 0
		if vl.pinnedBottom {
			vl.unread = 0
		}
	}
	vl.barPulsePending = true
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// ScrollToBottom jumps to the bottom row and clears Unread().
func (vl *VirtualList[T, K]) ScrollToBottom() {
	vl.scrollY = vl.maxScroll()
	vl.unread = 0
	if vl.tailSticky {
		vl.pinnedBottom = true
	}
	vl.barPulsePending = true
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// ScrollToIndex brings item idx into view according to align in O(log N).
func (vl *VirtualList[T, K]) ScrollToIndex(idx int, align ScrollAlign) {
	n := len(vl.items)
	if n == 0 {
		vl.scrollY = 0
		vl.unread = 0
		return
	}
	idx = max(0, min(n-1, idx))
	top := vl.heights.prefixSum(idx)
	itemH := vl.heights.at(idx)
	bottom := top + itemH
	viewH := vl.lastHeight

	switch align {
	case AlignTop:
		vl.scrollY = top
	case AlignCenter:
		if viewH > 0 {
			vl.scrollY = top - max(0, (viewH-itemH)/2)
		} else {
			vl.scrollY = top
		}
	case AlignBottom:
		if viewH > 0 {
			vl.scrollY = bottom - viewH
		} else {
			vl.scrollY = top
		}
	default: // AlignAuto
		if top < vl.scrollY {
			vl.scrollY = top
		} else if viewH > 0 && bottom > vl.scrollY+viewH {
			vl.scrollY = bottom - viewH
		}
	}
	vl.clampScroll()
	if vl.tailSticky {
		if vl.scrollY >= vl.maxScroll() {
			vl.pinnedBottom = true
			vl.unread = 0
		} else {
			vl.pinnedBottom = false
		}
	}
	vl.node.MarkDirty(ui.DirtyPaint)
	vl.notifyScroll()
}

// ScrollToKey looks up key in O(1) and calls ScrollToIndex in O(log N).
func (vl *VirtualList[T, K]) ScrollToKey(key K, align ScrollAlign) bool {
	if vl.keyIndex == nil {
		return false
	}
	idx, ok := vl.keyIndex[key]
	if !ok || idx < 0 || idx >= len(vl.items) {
		return false
	}
	vl.ScrollToIndex(idx, align)
	return true
}

// Select sets the selected item index (-1 clears selection), scrolls it into view,
// and notifies OnSelect when the selection changes to a valid index.
func (vl *VirtualList[T, K]) Select(idx int) {
	if len(vl.items) == 0 || idx < 0 {
		if vl.selected != -1 {
			vl.selected = -1
			vl.node.MarkDirty(ui.DirtyPaint)
		}
		return
	}
	idx = min(len(vl.items)-1, idx)
	changed := idx != vl.selected
	vl.selected = idx
	vl.ScrollToIndex(idx, AlignAuto)
	if changed && vl.onSelect != nil {
		vl.onSelect(idx, vl.items[idx])
	}
	vl.node.MarkDirty(ui.DirtyPaint)
}

// Selected returns the currently selected item index, or -1 if none.
func (vl *VirtualList[T, K]) Selected() int { return vl.selected }

// SetOnSelect registers a callback invoked whenever selection changes to a valid item.
func (vl *VirtualList[T, K]) SetOnSelect(fn func(idx int, item T)) {
	vl.onSelect = fn
}

func (vl *VirtualList[T, K]) measureWidth() int {
	if vl.lastWidth > 0 {
		return vl.lastWidth
	}
	if vl.measuredW > 0 {
		return vl.measuredW
	}
	return 80
}

func (vl *VirtualList[T, K]) measureOne(item T, width int) int {
	if vl.renderer == nil {
		return 1
	}
	h := vl.renderer.Measure(item, width, &vl.lastMCtx)
	if h < 0 {
		return 0
	}
	return h
}

func (vl *VirtualList[T, K]) remeasureAll(width int) {
	if width <= 0 {
		return
	}
	vl.measuredW = width
	hs := make([]int, len(vl.items))
	for i, it := range vl.items {
		hs[i] = vl.measureOne(it, width)
	}
	vl.heights.init(hs)
}

func (vl *VirtualList[T, K]) maxScroll() int {
	total := vl.heights.total()
	if vl.lastHeight <= 0 {
		return max(0, total-1)
	}
	return max(0, total-vl.lastHeight)
}

func (vl *VirtualList[T, K]) clampScroll() {
	ms := vl.maxScroll()
	if vl.scrollY < 0 {
		vl.scrollY = 0
	} else if vl.scrollY > ms {
		vl.scrollY = ms
	}
}

// Measure implements ui.Element.
func (vl *VirtualList[T, K]) Measure(ctx *ui.MeasureCtx, availW, availH int) (int, int) {
	if ctx != nil {
		vl.lastMCtx = *ctx
	}
	w := max(0, availW)
	if w > 0 && w != vl.measuredW && len(vl.items) > 0 {
		vl.remeasureAll(w)
	}
	total := vl.heights.total()
	if availH > 0 {
		return w, min(availH, max(1, total))
	}
	return w, max(1, total)
}

// Paint implements ui.Element.
func (vl *VirtualList[T, K]) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	vl.lastRect = r
	vl.visSlots = vl.visSlots[:0]
	if r.Empty() {
		return
	}
	b := ctx.Buf
	vl.lastMCtx = ui.MeasureCtx{
		Theme:     ctx.Theme,
		Locale:    ctx.Locale,
		WidthMode: b.WidthMode(),
	}
	vl.lastHeight = r.H
	if r.W != vl.lastWidth {
		vl.lastWidth = r.W
		if r.W != vl.measuredW && len(vl.items) > 0 {
			vl.remeasureAll(r.W)
		}
	}

	if vl.tailSticky && vl.pinnedBottom {
		vl.scrollY = vl.maxScroll()
		vl.unread = 0
	} else {
		vl.clampScroll()
		if vl.tailSticky && vl.scrollY >= vl.maxScroll() {
			vl.pinnedBottom = true
			vl.unread = 0
		}
	}

	base := uint32(ctx.Node.ID())
	total := vl.heights.total()
	b.PushScissor(r)
	if len(vl.items) > 0 && vl.renderer != nil {
		startIdx, curY := vl.heights.find(vl.scrollY)
		viewEnd := vl.scrollY + r.H
		for idx := startIdx; idx < len(vl.items) && curY < viewEnd; idx++ {
			h := vl.heights.at(idx)
			if h <= 0 {
				continue
			}
			itemRect := buffer.Rect{
				X: r.X,
				Y: r.Y + (curY - vl.scrollY),
				W: r.W,
				H: h,
			}
			visRect := itemRect.Intersect(r)
			if !visRect.Empty() {
				slot := len(vl.visSlots)
				if slot < vlistMaxRowHits && base != 0 {
					b.RegisterHit(visRect, base+vlistFirstRowHit+uint32(slot))
				}
				vl.visSlots = append(vl.visSlots, vlistVisSlot{idx: idx, rect: visRect})
				st := ItemState{
					Selected: idx == vl.selected,
					Hovered:  idx == vl.hovered,
					Focused:  ctx.Focused,
					Width:    r.W,
				}
				vl.renderer.Paint(vl.items[idx], idx, itemRect, st, ctx)
			}
			curY += h
		}
	}
	b.PopScissor()

	// Live drag-selection highlight tint clipped to the list viewport.
	if vl.dragCopy && vl.dragActive && vl.dragMoved {
		p0, p1 := vl.dragStart, vl.dragEnd
		if p0.Y > p1.Y || (p0.Y == p1.Y && p0.X > p1.X) {
			p0, p1 = p1, p0
		}
		for y := max(r.Y, p0.Y); y <= min(r.Bottom()-1, p1.Y); y++ {
			x0 := r.X
			if y == p0.Y {
				x0 = max(r.X, p0.X)
			}
			x1 := r.Right() - 1
			if y == p1.Y {
				x1 = min(r.Right()-1, p1.X)
			}
			if x1 >= x0 {
				b.TintBackground(buffer.Rect{X: x0, Y: y, W: x1 - x0 + 1, H: 1}, ctx.Theme.Selection)
			}
		}
	}

	// Auto-fade slender overlay scrollbar thumb ('▕') when overflowing:
	// invisible at bottom rest (zero noise), fades cleanly on scroll or right-edge hover.
	if vl.barPulsePending && !ctx.Now.IsZero() {
		vl.lastScrollAt = ctx.Now
		vl.barPulsePending = false
	}
	maxOff := vl.maxScroll()
	barAlpha := vl.scrollbarAlpha(ctx.Now)
	vl.lastBarAlpha = barAlpha
	if barAlpha > 0.01 && total > r.H && r.H >= 2 && r.W >= 2 {
		pad := 0
		if r.H >= 6 {
			pad = 1
		}
		trackY := r.Y + pad
		trackH := max(1, r.H-pad*2)
		maxThumb := max(2, trackH*60/100)
		thumbH := min(maxThumb, max(1, trackH*r.H/total))
		ratio := float32(vl.scrollY) / float32(max(1, maxOff))
		thumbY := trackY + int(ratio*float32(max(0, trackH-thumbH))+0.5)
		thumbCol := ctx.Theme.Rail
		if vl.edgeHover || barAlpha > 0.85 {
			thumbCol = ctx.Theme.TextMuted
		}
		b.PushOpacity(barAlpha)
		b.DrawVLine(r.Right()-1, thumbY, thumbH, '▕', thumbCol, color.None)
		b.PopOpacity()
	}

	// Floating jump-to-bottom pill when scrolled up in TailSticky mode.
	if !vl.hideJumpPill && vl.tailSticky && !vl.AtBottom() && r.H >= 3 && r.W >= 16 {
		var label string
		fg := ctx.Theme.TextSecondary
		if vl.unread > 0 {
			label = ctx.T(i18n.KeyNewOutput, "count", vl.unread)
			fg = ctx.Theme.AccentSoft
		} else {
			label = ctx.T(i18n.KeyScrollBottom)
		}
		pw := text.StringWidth(label, b.WidthMode())
		if pw > r.W-2 {
			pw = r.W - 2
		}
		if pw > 0 {
			px := r.Right() - pw - 1
			if vl.showBar && total > r.H && px > r.X {
				px--
			}
			py := r.Bottom() - 1
			pillRect := buffer.Rect{X: px, Y: py, W: pw, H: 1}
			b.FillRect(pillRect, ctx.Theme.Float)
			b.DrawTextTrunc(px, py, pw, label, fg, color.None, buffer.AttrBold)
			if base != 0 {
				b.RegisterHit(pillRect, base+vlistJumpPillHit)
			}
		}
	}
}

func (vl *VirtualList[T, K]) wheelStep(now time.Time, dir int) int {
	if now.IsZero() {
		return 3
	}
	if dir == vl.lastWheelDir && !vl.lastWheelAt.IsZero() && now.Sub(vl.lastWheelAt) <= 65*time.Millisecond {
		vl.wheelStreak++
	} else {
		vl.wheelStreak = 1
	}
	vl.lastWheelAt = now
	vl.lastWheelDir = dir
	switch {
	case vl.wheelStreak >= 5:
		return 8
	case vl.wheelStreak >= 3:
		return 5
	default:
		return 3
	}
}

func (vl *VirtualList[T, K]) indexForHit(subHit uint32, y int) (int, bool) {
	if subHit >= vlistFirstRowHit {
		slot := int(subHit - vlistFirstRowHit)
		if slot >= 0 && slot < len(vl.visSlots) {
			idx := vl.visSlots[slot].idx
			if idx >= 0 && idx < len(vl.items) {
				return idx, true
			}
		}
	}
	if len(vl.items) == 0 || vl.lastRect.Empty() || y < vl.lastRect.Y || y >= vl.lastRect.Bottom() {
		return -1, false
	}
	row := vl.scrollY + (y - vl.lastRect.Y)
	if row < 0 || row >= vl.heights.total() {
		return -1, false
	}
	idx, _ := vl.heights.find(row)
	if idx < 0 || idx >= len(vl.items) {
		return -1, false
	}
	return idx, true
}

// OnEvent implements ui.EventHandler.
func (vl *VirtualList[T, K]) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	switch e := ev.(type) {
	case ui.MouseLeaveEvent:
		dirty := false
		if vl.hovered != -1 {
			vl.hovered = -1
			dirty = true
		}
		if vl.edgeHover {
			vl.edgeHover = false
			dirty = true
		}
		if dirty {
			vl.node.MarkDirty(ui.DirtyPaint)
		}
	case ui.MouseEvent:
		switch e.Kind {
		case input.MouseWheelLeft:
			if h, ok := vl.renderer.(VirtualItemHorizontalWheelHandler[T]); ok {
				if idx, hit := vl.indexForHit(ctx.SubHit, e.Y); hit && h.OnHorizontalWheel(vl.items[idx], idx, -6, ctx) {
					ctx.StopPropagation()
					return
				}
			}
		case input.MouseWheelRight:
			if h, ok := vl.renderer.(VirtualItemHorizontalWheelHandler[T]); ok {
				if idx, hit := vl.indexForHit(ctx.SubHit, e.Y); hit && h.OnHorizontalWheel(vl.items[idx], idx, 6, ctx) {
					ctx.StopPropagation()
					return
				}
			}
		case input.MouseWheelUp:
			if e.Mod&input.ModShift != 0 {
				if h, ok := vl.renderer.(VirtualItemHorizontalWheelHandler[T]); ok {
					if idx, hit := vl.indexForHit(ctx.SubHit, e.Y); hit && h.OnHorizontalWheel(vl.items[idx], idx, -6, ctx) {
						ctx.StopPropagation()
						return
					}
				}
			}
			vl.ScrollBy(-vl.wheelStep(ctx.Now, -1))
			ctx.StopPropagation()
		case input.MouseWheelDown:
			if e.Mod&input.ModShift != 0 {
				if h, ok := vl.renderer.(VirtualItemHorizontalWheelHandler[T]); ok {
					if idx, hit := vl.indexForHit(ctx.SubHit, e.Y); hit && h.OnHorizontalWheel(vl.items[idx], idx, 6, ctx) {
						ctx.StopPropagation()
						return
					}
				}
			}
			vl.ScrollBy(vl.wheelStep(ctx.Now, 1))
			ctx.StopPropagation()
		case input.MouseMove:
			nearEdge := !vl.lastRect.Empty() && e.X >= vl.lastRect.Right()-2 && e.X < vl.lastRect.Right()
			if nearEdge != vl.edgeHover {
				vl.edgeHover = nearEdge
				vl.node.MarkDirty(ui.DirtyPaint)
			}
			if ctx.SubHit == vlistJumpPillHit {
				if vl.hovered != -1 {
					vl.hovered = -1
					vl.node.MarkDirty(ui.DirtyPaint)
				}
				return
			}
			idx, ok := vl.indexForHit(ctx.SubHit, e.Y)
			if !ok {
				idx = -1
			}
			if idx != vl.hovered {
				vl.hovered = idx
				vl.node.MarkDirty(ui.DirtyPaint)
			}
		case input.MousePress:
			if e.Button != input.ButtonLeft {
				return
			}
			if ctx.SubHit == vlistJumpPillHit {
				vl.ScrollToBottom()
				ctx.StopPropagation()
				return
			}
			if vl.dragCopy && vl.lastRect.Contains(e.X, e.Y) {
				vl.dragActive = true
				vl.dragMoved = false
				vl.dragSubHit = ctx.SubHit
				vl.dragStart = buffer.Point{X: e.X, Y: e.Y}
				vl.dragEnd = vl.dragStart
				ctx.CapturePointer(vl.node)
				ctx.MarkHandled()
				return
			}
			if idx, ok := vl.indexForHit(ctx.SubHit, e.Y); ok {
				if vl.selected >= 0 || vl.onSelect != nil {
					vl.Select(idx)
				}
				if vl.renderer != nil {
					if ch, ok := vl.renderer.(VirtualItemClickAtHandler[T]); !ok || !ch.OnClickAt(vl.items[idx], idx, e.X, e.Y, ctx.SubHit, ctx) {
						vl.renderer.OnClick(vl.items[idx], idx, ctx.SubHit, ctx)
					}
				}
				ctx.MarkHandled()
			}
		case input.MouseDrag:
			if vl.dragCopy && vl.dragActive {
				pt := buffer.Point{
					X: max(vl.lastRect.X, min(vl.lastRect.Right()-1, e.X)),
					Y: max(vl.lastRect.Y, min(vl.lastRect.Bottom()-1, e.Y)),
				}
				if pt != vl.dragStart {
					vl.dragMoved = true
				}
				if pt != vl.dragEnd {
					vl.dragEnd = pt
					vl.node.MarkDirty(ui.DirtyPaint)
				}
				ctx.MarkHandled()
			}
		case input.MouseRelease:
			if vl.dragCopy && vl.dragActive {
				wasDrag := vl.dragMoved
				start, end, subHit := vl.dragStart, vl.dragEnd, vl.dragSubHit
				vl.dragActive = false
				vl.dragMoved = false
				ctx.ReleasePointer()
				if wasDrag {
					vl.node.MarkDirty(ui.DirtyPaint)
					copied := ctx.ExtractSelection(start, end)
					if trimmed := trimSelection(copied); trimmed != "" {
						method := ctx.Copy(trimmed)
						if method == "" {
							method = "buffer"
						}
						if ctx.Runtime != nil {
							n := len(text.Graphemes(trimmed))
							ctx.ShowToast(ctx.Runtime.Locale().T(i18n.KeyCopiedToast, "count", n, "method", method), 1) // scene.ToastOK
						}
					}
					ctx.MarkHandled()
					return
				}
				if idx, ok := vl.indexForHit(subHit, start.Y); ok {
					if vl.selected >= 0 || vl.onSelect != nil {
						vl.Select(idx)
					}
					if vl.renderer != nil {
						if ch, ok := vl.renderer.(VirtualItemClickAtHandler[T]); !ok || !ch.OnClickAt(vl.items[idx], idx, start.X, start.Y, subHit, ctx) {
							vl.renderer.OnClick(vl.items[idx], idx, subHit, ctx)
						}
					}
					ctx.MarkHandled()
				}
			}
		}
	case ui.KeyEvent:
		page := max(1, vl.lastHeight-2)
		switch e.Code {
		case input.KeyUp:
			if vl.selected >= 0 {
				if vl.selected > 0 {
					vl.Select(vl.selected - 1)
				}
			} else if vl.onSelect != nil && len(vl.items) > 0 {
				vl.Select(len(vl.items) - 1)
			} else {
				vl.ScrollBy(-1)
			}
			ctx.StopPropagation()
		case input.KeyDown:
			if vl.selected >= 0 {
				if vl.selected+1 < len(vl.items) {
					vl.Select(vl.selected + 1)
				}
			} else if vl.onSelect != nil && len(vl.items) > 0 {
				vl.Select(0)
			} else {
				vl.ScrollBy(1)
			}
			ctx.StopPropagation()
		case input.KeyPageUp:
			if vl.selected >= 0 {
				vl.Select(max(0, vl.selected-page))
			} else {
				vl.ScrollBy(-page)
			}
			ctx.StopPropagation()
		case input.KeyPageDown:
			if vl.selected >= 0 && len(vl.items) > 0 {
				vl.Select(min(len(vl.items)-1, vl.selected+page))
			} else {
				vl.ScrollBy(page)
			}
			ctx.StopPropagation()
		case input.KeyHome:
			if vl.selected >= 0 && len(vl.items) > 0 {
				vl.Select(0)
			} else {
				vl.ScrollToTop()
			}
			ctx.StopPropagation()
		case input.KeyEnd:
			if vl.selected >= 0 && len(vl.items) > 0 {
				vl.Select(len(vl.items) - 1)
			} else {
				vl.ScrollToBottom()
			}
			ctx.StopPropagation()
		}
	}
}

func trimSelection(s string) string {
	return strings.Trim(s, "\r\n ")
}
