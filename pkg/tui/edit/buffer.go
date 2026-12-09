package edit

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/xcfyl/cobo/pkg/tui/text"
)

const (
	maxUndoEntries   = 200
	coalesceInterval = 450 * time.Millisecond

	// pillSentinelPrefix combines a private-use code point with NUL. Because UAX #29
	// always breaks before Control (U+0000), text.Graphemes never emits a single cluster
	// containing this prefix, making pill tokens collision-free with any user input.
	pillSentinelPrefix = "\U000F0000\x00"

	deltaOpBaseBytes   = 240
	editPatchBaseBytes = 152
	pillRefBaseBytes   = 32
	stringHeaderBytes  = 16
	pillEntryBaseBytes = 64
)

var asciiGraphemes [128]string

func init() {
	const table = "\x00\x01\x02\x03\x04\x05\x06\x07\x08\x09\x0a\x0b\x0c\x0d\x0e\x0f" +
		"\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f" +
		" !\"#$%&'()*+,-./0123456789:;<=>?" +
		"@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_" +
		"`abcdefghijklmnopqrstuvwxyz{|}~\x7f"
	for i := range 128 {
		asciiGraphemes[i] = table[i : i+1]
	}
}

type editKind uint8

const (
	kindOther editKind = iota
	kindInsertChar
	kindDeleteBack
	kindDeleteFwd
)

// Pill represents an atomic inline chip embedded in a Buffer as a single grapheme slot.
type Pill struct {
	ID      string
	Kind    string
	Label   string
	Payload string
}

// PillSpan describes the rendered column span of a Pill within a VisualRow.
type PillSpan struct {
	Pill     Pill
	Index    int // grapheme index in Buffer
	StartCol int // inclusive visible column
	EndCol   int // exclusive visible column
}

// Range is a half-open [Start, End) span of grapheme indices inside a Buffer.
type Range struct {
	Start int
	End   int
}

type pillRef struct {
	slot    int    // 0-based slot index within rawChunk
	byteOff int    // byte offset in rawChunk.text
	token   string // key in Buffer.pills
}

// rawChunk stores a sequence of gap-buffer slots compactly as a single UTF-8 string
// (plus sparse pill references when pills are present), avoiding per-grapheme []string
// header overhead for large pastes while remaining lossless for split combining marks.
type rawChunk struct {
	text  string
	count int
	pills []pillRef
	slots []string // fallback only when adjacent non-pill slots merge under UAX #29
}

type editPatch struct {
	pos      int
	deleted  rawChunk
	inserted rawChunk
}

type deltaOp struct {
	editPatch
	extra     []editPatch // additional ascending-pos patches for compound edits (ReplaceAll)
	curBefore int
	ancBefore int
	curAfter  int
	ancAfter  int
	kind      editKind
	at        time.Time
}

// VisualRow describes one wrapped screen row produced from a Buffer.
type VisualRow struct {
	Text        string
	Start       int  // inclusive grapheme index
	End         int  // exclusive grapheme index
	Width       int  // visible column width
	Wrapped     bool // true when broken by width rather than '\n'
	HasCursor   bool
	CursorCol   int
	HasSel      bool
	SelStartCol int
	SelEndCol   int // exclusive column
	Pills       []PillSpan
}

// VisualLayout holds memoized wrapped rows for a Buffer at (innerW, mode).
type VisualLayout struct {
	Rows      []VisualRow
	CursorRow int
	CursorCol int
}

// Buffer is a grapheme-cluster gap buffer supporting O(1) amortized local edits,
// sticky-column vertical motion, CJK-aware word navigation, selection ranges,
// coalesced delta Undo/Redo history, atomic inline pills, ghost-text previews,
// search/replace, bracket matching, and memoized visual wrapping.
type Buffer struct {
	left    []string // graphemes before cursor (normal order)
	right   []string // graphemes after cursor (reversed: top is right[len-1])
	anchor  int      // selection anchor (-1 = no active selection)
	goalCol int      // sticky column for vertical motion (-1 = unset)

	undo []deltaOp
	redo []deltaOp

	pills   map[string]Pill
	pillSeq uint64

	ghost string

	version    uint64
	cacheVer   uint64
	cacheW     int
	cacheMode  text.WidthMode
	cacheCur   int
	cacheAnc   int
	cacheValue VisualLayout
}

// NewBuffer creates an empty Buffer.
func NewBuffer() *Buffer {
	return &Buffer{anchor: -1, goalCol: -1}
}

// Len returns the total number of grapheme clusters (each Pill counts as 1).
func (b *Buffer) Len() int { return len(b.left) + len(b.right) }

// Empty reports whether the buffer has zero graphemes.
func (b *Buffer) Empty() bool { return b.Len() == 0 }

// Cursor returns the 0-based grapheme index of the insertion point.
func (b *Buffer) Cursor() int { return len(b.left) }

// Version monotonically increments on text mutations.
func (b *Buffer) Version() uint64 { return b.version }

// UndoLen returns the number of entries currently on the undo stack.
func (b *Buffer) UndoLen() int { return len(b.undo) }

// RedoLen returns the number of entries currently on the redo stack.
func (b *Buffer) RedoLen() int { return len(b.redo) }

// UndoMemoryBytes returns the approximate bytes retained by the undo and redo stacks.
func (b *Buffer) UndoMemoryBytes() int {
	total := 0
	var seenPills map[string]struct{}
	addPills := func(c rawChunk) {
		if len(b.pills) == 0 || (len(c.pills) == 0 && len(c.slots) == 0) {
			return
		}
		c.forEachPillToken(func(tok string) {
			if seenPills == nil {
				seenPills = make(map[string]struct{})
			}
			if _, ok := seenPills[tok]; ok {
				return
			}
			seenPills[tok] = struct{}{}
			if p, ok := b.pills[tok]; ok {
				total += pillEntryBaseBytes + len(tok) + len(p.ID) + len(p.Kind) + len(p.Label) + len(p.Payload)
			}
		})
	}
	for i := range b.undo {
		op := &b.undo[i]
		total += op.memBytes()
		addPills(op.deleted)
		addPills(op.inserted)
		for j := range op.extra {
			addPills(op.extra[j].deleted)
			addPills(op.extra[j].inserted)
		}
	}
	for i := range b.redo {
		op := &b.redo[i]
		total += op.memBytes()
		addPills(op.deleted)
		addPills(op.inserted)
		for j := range op.extra {
			addPills(op.extra[j].deleted)
			addPills(op.extra[j].inserted)
		}
	}
	return total
}

func (b *Buffer) rawAt(i int) string {
	if i < 0 || i >= b.Len() {
		return ""
	}
	if i < len(b.left) {
		return b.left[i]
	}
	return b.right[len(b.right)-1-(i-len(b.left))]
}

func (b *Buffer) isPillToken(g string) bool {
	if len(b.pills) == 0 || !strings.HasPrefix(g, pillSentinelPrefix) {
		return false
	}
	_, ok := b.pills[g]
	return ok
}

func (b *Buffer) lookupPill(g string) (Pill, bool) {
	if len(b.pills) == 0 || !strings.HasPrefix(g, pillSentinelPrefix) {
		return Pill{}, false
	}
	p, ok := b.pills[g]
	return p, ok
}

func (b *Buffer) allocPill(p Pill) string {
	b.pillSeq++
	tok := pillSentinelPrefix + strconv.FormatUint(b.pillSeq, 36)
	if b.pills == nil {
		b.pills = make(map[string]Pill)
	}
	b.pills[tok] = p
	return tok
}

// Text returns the full visible UTF-8 string contents, rendering each Pill as its Label.
func (b *Buffer) Text() string {
	var sb strings.Builder
	for _, g := range b.left {
		if p, ok := b.lookupPill(g); ok {
			sb.WriteString(p.Label)
		} else {
			sb.WriteString(g)
		}
	}
	for i := len(b.right) - 1; i >= 0; i-- {
		g := b.right[i]
		if p, ok := b.lookupPill(g); ok {
			sb.WriteString(p.Label)
		} else {
			sb.WriteString(g)
		}
	}
	return sb.String()
}

// Expand returns the full UTF-8 string with each Pill replaced by Payload if non-empty, else Label.
func (b *Buffer) Expand() string {
	var sb strings.Builder
	writeSlot := func(g string) {
		if p, ok := b.lookupPill(g); ok {
			if p.Payload != "" {
				sb.WriteString(p.Payload)
			} else {
				sb.WriteString(p.Label)
			}
		} else {
			sb.WriteString(g)
		}
	}
	for _, g := range b.left {
		writeSlot(g)
	}
	for i := len(b.right) - 1; i >= 0; i-- {
		writeSlot(b.right[i])
	}
	return sb.String()
}

// At returns the visible grapheme (or Pill Label) at index i.
func (b *Buffer) At(i int) string {
	g := b.rawAt(i)
	if p, ok := b.lookupPill(g); ok {
		return p.Label
	}
	return g
}

// Slice returns the visible UTF-8 substring over grapheme range [start, end).
func (b *Buffer) Slice(start, end int) string {
	start = max(0, min(b.Len(), start))
	end = max(start, min(b.Len(), end))
	var sb strings.Builder
	for i := start; i < end; i++ {
		sb.WriteString(b.At(i))
	}
	return sb.String()
}

// InsertPill inserts an atomic Pill chip at the cursor (replacing any active selection).
func (b *Buffer) InsertPill(p Pill, now time.Time) {
	curBefore := b.Cursor()
	ancBefore := b.anchor
	tok := b.allocPill(p)

	var pos int
	var deleted rawChunk
	if b.HasSelection() {
		sIdx, eIdx := b.SelectionRange()
		pos = sIdx
		deleted = b.readRawRange(sIdx, eIdx)
		b.spliceRaw(sIdx, eIdx-sIdx, []string{tok})
	} else {
		pos = curBefore
		b.left = append(b.left, tok)
	}
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: editPatch{
			pos:      pos,
			deleted:  deleted,
			inserted: pillChunk(tok),
		},
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  pos + 1,
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
}

// Pills returns all Pills currently embedded in the buffer in left-to-right order.
func (b *Buffer) Pills() []Pill {
	if len(b.pills) == 0 {
		return nil
	}
	var out []Pill
	for _, g := range b.left {
		if p, ok := b.lookupPill(g); ok {
			out = append(out, p)
		}
	}
	for i := len(b.right) - 1; i >= 0; i-- {
		if p, ok := b.lookupPill(b.right[i]); ok {
			out = append(out, p)
		}
	}
	return out
}

// PillAt reports whether grapheme slot pos holds a Pill and returns it.
func (b *Buffer) PillAt(pos int) (Pill, bool) {
	return b.lookupPill(b.rawAt(pos))
}

// SetGhost sets the virtual ghost-text preview shown at the cursor without mutating text.
func (b *Buffer) SetGhost(s string) {
	b.ghost = normalizeNewlines(s)
}

// Ghost returns the current virtual ghost-text preview.
func (b *Buffer) Ghost() string { return b.ghost }

// ClearGhost clears the current virtual ghost-text preview.
func (b *Buffer) ClearGhost() { b.ghost = "" }

// AcceptGhost inserts the entire ghost text at the cursor and clears the preview.
func (b *Buffer) AcceptGhost(now time.Time) bool {
	if b.ghost == "" {
		return false
	}
	g := b.ghost
	b.ghost = ""
	b.Insert(g, now)
	return true
}

// AcceptGhostWord inserts the leading word of the ghost text at the cursor and keeps
// the remainder as the active ghost-text preview.
func (b *Buffer) AcceptGhostWord(now time.Time) bool {
	if b.ghost == "" {
		return false
	}
	gs := splitGraphemes(b.ghost)
	if len(gs) == 0 {
		b.ghost = ""
		return false
	}
	i := 0
	for i < len(gs) && classify(gs[i]) == clsSpace && gs[i] != "\n" {
		i++
	}
	if i < len(gs) {
		if gs[i] == "\n" {
			if i == 0 {
				i = 1
			}
		} else {
			cls := classify(gs[i])
			for i < len(gs) && classify(gs[i]) == cls {
				i++
			}
		}
	}
	byteSplit := 0
	for k := range i {
		byteSplit += len(gs[k])
	}
	prefix := b.ghost[:byteSplit]
	rest := b.ghost[byteSplit:]
	b.ghost = ""
	b.Insert(prefix, now)
	b.ghost = rest
	return true
}

// SetText replaces the entire buffer contents and places the cursor at the end.
func (b *Buffer) SetText(s string) {
	curBefore := b.Cursor()
	ancBefore := b.anchor
	deleted := b.readRawRange(0, b.Len())

	norm := normalizeNewlines(s)
	gs := splitGraphemes(norm)
	clear(b.left)
	b.left = append(b.left[:0], gs...)
	clear(b.right)
	b.right = b.right[:0]
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: editPatch{
			pos:      0,
			deleted:  deleted,
			inserted: textChunk(norm, len(gs)),
		},
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  len(gs),
		ancAfter:  -1,
		kind:      kindOther,
		at:        time.Now(),
	})
}

// Clear resets the buffer to empty (recording an undo point if non-empty) and clears ghost text.
func (b *Buffer) Clear() {
	b.ghost = ""
	if b.Empty() {
		return
	}
	b.SetText("")
}

func (b *Buffer) moveGap(pos int) {
	pos = max(0, min(b.Len(), pos))
	for len(b.left) > pos {
		topIdx := len(b.left) - 1
		top := b.left[topIdx]
		b.left[topIdx] = ""
		b.left = b.left[:topIdx]
		b.right = append(b.right, top)
	}
	for len(b.left) < pos {
		topIdx := len(b.right) - 1
		top := b.right[topIdx]
		b.right[topIdx] = ""
		b.right = b.right[:topIdx]
		b.left = append(b.left, top)
	}
}

func (b *Buffer) spliceRaw(pos, delCount int, ins []string) {
	b.moveGap(pos)
	if delCount > 0 {
		newLen := len(b.right) - delCount
		clear(b.right[newLen:])
		b.right = b.right[:newLen]
	}
	if len(ins) > 0 {
		b.left = append(b.left, ins...)
	}
}

// SetCursor moves the insertion point to grapheme index pos (extending selection when keepSel is true).
func (b *Buffer) SetCursor(pos int, keepSel bool) {
	if keepSel {
		if b.anchor < 0 {
			b.anchor = b.Cursor()
		}
	} else {
		b.anchor = -1
	}
	b.moveGap(pos)
	if keepSel && b.anchor == b.Cursor() {
		b.anchor = -1
	}
	b.goalCol = -1
}

// HasSelection reports whether a non-empty selection range is active.
func (b *Buffer) HasSelection() bool {
	return b.anchor >= 0 && b.anchor != b.Cursor()
}

// SelectionRange returns ordered [start, end) grapheme indices.
func (b *Buffer) SelectionRange() (int, int) {
	if !b.HasSelection() {
		c := b.Cursor()
		return c, c
	}
	c := b.Cursor()
	if b.anchor < c {
		return b.anchor, c
	}
	return c, b.anchor
}

// SelectedText returns the currently selected UTF-8 text.
func (b *Buffer) SelectedText() string {
	if !b.HasSelection() {
		return ""
	}
	s, e := b.SelectionRange()
	return b.Slice(s, e)
}

// SelectAll selects the entire buffer.
func (b *Buffer) SelectAll() {
	if b.Empty() {
		return
	}
	b.anchor = 0
	b.moveGap(b.Len())
	b.goalCol = -1
}

// ClearSelection clears the active selection without moving the cursor.
func (b *Buffer) ClearSelection() { b.anchor = -1 }

func canCoalesceTime(prev, now time.Time) bool {
	d := now.Sub(prev)
	return d >= 0 && d <= coalesceInterval
}

func (b *Buffer) clearRedo() {
	if len(b.redo) == 0 {
		return
	}
	if len(b.pills) > 0 {
		for i := range b.redo {
			b.pruneInsertedPills(&b.redo[i])
		}
	}
	clear(b.redo)
	b.redo = b.redo[:0]
}

func (b *Buffer) pushOp(op deltaOp) {
	b.clearRedo()
	b.undo = append(b.undo, op)
	if len(b.undo) > maxUndoEntries {
		if len(b.pills) > 0 {
			b.pruneDeletedPills(&b.undo[0])
		}
		copy(b.undo, b.undo[1:])
		b.undo[maxUndoEntries] = deltaOp{}
		b.undo = b.undo[:maxUndoEntries]
	}
}

func (b *Buffer) pruneDeletedPills(op *deltaOp) {
	op.deleted.forEachPillToken(func(tok string) { delete(b.pills, tok) })
	for i := range op.extra {
		op.extra[i].deleted.forEachPillToken(func(tok string) { delete(b.pills, tok) })
	}
}

func (b *Buffer) pruneInsertedPills(op *deltaOp) {
	op.inserted.forEachPillToken(func(tok string) { delete(b.pills, tok) })
	for i := range op.extra {
		op.extra[i].inserted.forEachPillToken(func(tok string) { delete(b.pills, tok) })
	}
}

// Undo restores the previous coalesced editing state.
func (b *Buffer) Undo() bool {
	if len(b.undo) == 0 {
		return false
	}
	top := len(b.undo) - 1
	op := b.undo[top]
	b.undo[top] = deltaOp{}
	b.undo = b.undo[:top]
	if len(b.undo) > 0 {
		b.undo[len(b.undo)-1].kind = kindOther
	}

	for i := len(op.extra) - 1; i >= 0; i-- {
		ep := &op.extra[i]
		b.spliceRaw(ep.pos, ep.inserted.count, ep.deleted.unpack())
	}
	b.spliceRaw(op.pos, op.inserted.count, op.deleted.unpack())
	b.moveGap(op.curBefore)
	b.anchor = op.ancBefore
	b.goalCol = -1
	b.ghost = ""
	b.version++

	op.kind = kindOther
	b.redo = append(b.redo, op)
	return true
}

// Redo re-applies an undone editing state.
func (b *Buffer) Redo() bool {
	if len(b.redo) == 0 {
		return false
	}
	top := len(b.redo) - 1
	op := b.redo[top]
	b.redo[top] = deltaOp{}
	b.redo = b.redo[:top]

	b.spliceRaw(op.pos, op.deleted.count, op.inserted.unpack())
	for i := range op.extra {
		ep := &op.extra[i]
		b.spliceRaw(ep.pos, ep.deleted.count, ep.inserted.unpack())
	}
	b.moveGap(op.curAfter)
	b.anchor = op.ancAfter
	b.goalCol = -1
	b.ghost = ""
	b.version++

	op.kind = kindOther
	b.undo = append(b.undo, op)
	if len(b.undo) > maxUndoEntries {
		if len(b.pills) > 0 {
			b.pruneDeletedPills(&b.undo[0])
		}
		copy(b.undo, b.undo[1:])
		b.undo[maxUndoEntries] = deltaOp{}
		b.undo = b.undo[:maxUndoEntries]
	}
	return true
}

func (b *Buffer) deleteSelection(now time.Time) bool {
	if !b.HasSelection() {
		b.anchor = -1
		return false
	}
	curBefore := b.Cursor()
	ancBefore := b.anchor
	s, e := b.SelectionRange()
	deleted := b.readRawRange(s, e)
	b.spliceRaw(s, e-s, nil)
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: editPatch{pos: s, deleted: deleted},
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  s,
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
	return true
}

// Insert inserts UTF-8 text at the cursor (replacing any active selection).
// Contiguous single-grapheme non-newline/non-space inserts coalesce for smooth Undo.
func (b *Buffer) Insert(s string, now time.Time) {
	if s == "" {
		return
	}
	norm := normalizeNewlines(s)
	gs := splitGraphemes(norm)
	if len(gs) == 0 {
		return
	}
	curBefore := b.Cursor()
	ancBefore := b.anchor
	hasSel := b.HasSelection()
	kind := kindOther
	if len(gs) == 1 && gs[0] != "\n" && gs[0] != " " && !hasSel {
		kind = kindInsertChar
	}

	var pos int
	var deleted rawChunk
	if hasSel {
		sIdx, eIdx := b.SelectionRange()
		pos = sIdx
		deleted = b.readRawRange(sIdx, eIdx)
		b.spliceRaw(sIdx, eIdx-sIdx, gs)
	} else {
		pos = curBefore
		b.left = append(b.left, gs...)
	}
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.clearRedo()
	if kind == kindInsertChar && len(b.undo) > 0 {
		last := &b.undo[len(b.undo)-1]
		if last.kind == kindInsertChar &&
			len(last.extra) == 0 &&
			last.deleted.count == 0 &&
			last.pos+last.inserted.count == pos &&
			last.curAfter == pos &&
			last.ancAfter == -1 &&
			canCoalesceTime(last.at, now) {
			last.inserted.appendSlot(cloneSmall(gs[0]))
			last.curAfter = pos + 1
			last.at = now
			return
		}
	}

	insChunk := textChunk(norm, len(gs))
	if len(gs) == 1 {
		insChunk.text = cloneSmall(gs[0])
	}
	b.pushOp(deltaOp{
		editPatch: editPatch{pos: pos, deleted: deleted, inserted: insChunk},
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  pos + len(gs),
		ancAfter:  -1,
		kind:      kind,
		at:        now,
	})
}

// ReplaceRange replaces graphemes [start, end) with replacement and places cursor after it.
func (b *Buffer) ReplaceRange(start, end int, replacement string, now time.Time) {
	start = max(0, min(b.Len(), start))
	end = max(start, min(b.Len(), end))
	curBefore := b.Cursor()
	ancBefore := b.anchor
	deleted := b.readRawRange(start, end)

	norm := normalizeNewlines(replacement)
	gs := splitGraphemes(norm)
	b.spliceRaw(start, end-start, gs)
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	insChunk := textChunk(norm, len(gs))
	if len(gs) == 1 {
		insChunk.text = cloneSmall(gs[0])
	}
	b.pushOp(deltaOp{
		editPatch: editPatch{pos: start, deleted: deleted, inserted: insChunk},
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  start + len(gs),
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
}

// Backspace deletes the selection or the grapheme immediately before the cursor.
func (b *Buffer) Backspace(now time.Time) bool {
	if b.HasSelection() {
		return b.deleteSelection(now)
	}
	if len(b.left) == 0 {
		return false
	}
	curBefore := len(b.left)
	ancBefore := b.anchor
	pos := curBefore - 1
	g := b.left[pos]
	b.left[pos] = ""
	b.left = b.left[:pos]
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	if b.isPillToken(g) {
		b.pushOp(deltaOp{
			editPatch: editPatch{pos: pos, deleted: pillChunk(g)},
			curBefore: curBefore,
			ancBefore: ancBefore,
			curAfter:  pos,
			ancAfter:  -1,
			kind:      kindOther,
			at:        now,
		})
		return true
	}

	kind := kindDeleteBack
	if g == "\n" {
		kind = kindOther
	}
	b.clearRedo()
	if kind == kindDeleteBack && len(b.undo) > 0 {
		last := &b.undo[len(b.undo)-1]
		if last.kind == kindDeleteBack &&
			len(last.extra) == 0 &&
			last.inserted.count == 0 &&
			pos+1 == last.pos &&
			last.curAfter == pos+1 &&
			last.ancAfter == -1 &&
			canCoalesceTime(last.at, now) {
			last.deleted.prependSlot(cloneSmall(g))
			last.pos = pos
			last.curAfter = pos
			last.at = now
			return true
		}
	}
	b.pushOp(deltaOp{
		editPatch: editPatch{pos: pos, deleted: rawChunk{text: cloneSmall(g), count: 1}},
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  pos,
		ancAfter:  -1,
		kind:      kind,
		at:        now,
	})
	return true
}

// Delete deletes the selection or the grapheme at the cursor.
func (b *Buffer) Delete(now time.Time) bool {
	if b.HasSelection() {
		return b.deleteSelection(now)
	}
	if len(b.right) == 0 {
		return false
	}
	curBefore := len(b.left)
	ancBefore := b.anchor
	pos := curBefore
	topIdx := len(b.right) - 1
	g := b.right[topIdx]
	b.right[topIdx] = ""
	b.right = b.right[:topIdx]
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	if b.isPillToken(g) {
		b.pushOp(deltaOp{
			editPatch: editPatch{pos: pos, deleted: pillChunk(g)},
			curBefore: curBefore,
			ancBefore: ancBefore,
			curAfter:  pos,
			ancAfter:  -1,
			kind:      kindOther,
			at:        now,
		})
		return true
	}

	b.clearRedo()
	if len(b.undo) > 0 {
		last := &b.undo[len(b.undo)-1]
		if last.kind == kindDeleteFwd &&
			len(last.extra) == 0 &&
			last.inserted.count == 0 &&
			pos == last.pos &&
			last.curAfter == pos &&
			last.ancAfter == -1 &&
			canCoalesceTime(last.at, now) {
			last.deleted.appendSlot(cloneSmall(g))
			last.at = now
			return true
		}
	}
	b.pushOp(deltaOp{
		editPatch: editPatch{pos: pos, deleted: rawChunk{text: cloneSmall(g), count: 1}},
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  pos,
		ancAfter:  -1,
		kind:      kindDeleteFwd,
		at:        now,
	})
	return true
}

// DeleteWordLeft deletes the previous word (CJK-aware) or active selection.
func (b *Buffer) DeleteWordLeft(now time.Time) bool {
	if b.HasSelection() {
		return b.Backspace(now)
	}
	cur := b.Cursor()
	target := b.wordLeftPos(cur)
	if target == cur {
		return false
	}
	ancBefore := b.anchor
	deleted := b.readRawRange(target, cur)
	clear(b.left[target:cur])
	b.left = b.left[:target]
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: editPatch{pos: target, deleted: deleted},
		curBefore: cur,
		ancBefore: ancBefore,
		curAfter:  target,
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
	return true
}

// DeleteWordRight deletes the next word (CJK-aware) or active selection.
func (b *Buffer) DeleteWordRight(now time.Time) bool {
	if b.HasSelection() {
		return b.Delete(now)
	}
	cur := b.Cursor()
	target := b.wordRightPos(cur)
	if target == cur {
		return false
	}
	ancBefore := b.anchor
	deleted := b.readRawRange(cur, target)
	drop := target - cur
	newLen := len(b.right) - drop
	clear(b.right[newLen:])
	b.right = b.right[:newLen]
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: editPatch{pos: cur, deleted: deleted},
		curBefore: cur,
		ancBefore: ancBefore,
		curAfter:  cur,
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
	return true
}

// KillToLineStart deletes from the start of the current logical line to the cursor.
func (b *Buffer) KillToLineStart(now time.Time) bool {
	cur := b.Cursor()
	start := b.lineStartPos(cur)
	if start == cur {
		return false
	}
	ancBefore := b.anchor
	deleted := b.readRawRange(start, cur)
	clear(b.left[start:cur])
	b.left = b.left[:start]
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: editPatch{pos: start, deleted: deleted},
		curBefore: cur,
		ancBefore: ancBefore,
		curAfter:  start,
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
	return true
}

// KillToLineEnd deletes from the cursor to the end of the current logical line.
func (b *Buffer) KillToLineEnd(now time.Time) bool {
	cur := b.Cursor()
	end := b.lineEndPos(cur)
	if end == cur {
		return false
	}
	ancBefore := b.anchor
	deleted := b.readRawRange(cur, end)
	drop := end - cur
	newLen := len(b.right) - drop
	clear(b.right[newLen:])
	b.right = b.right[:newLen]
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: editPatch{pos: cur, deleted: deleted},
		curBefore: cur,
		ancBefore: ancBefore,
		curAfter:  cur,
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
	return true
}

// FindAll returns all non-overlapping grapheme ranges matching query from left to right.
// Atomic Pill slots act as boundaries and are never matched.
func (b *Buffer) FindAll(query string, caseSensitive bool) []Range {
	if query == "" {
		return nil
	}
	norm := normalizeNewlines(query)
	pat := splitGraphemes(norm)
	m := len(pat)
	n := b.Len()
	if m == 0 || m > n {
		return nil
	}
	if !caseSensitive {
		for i := range pat {
			pat[i] = foldGrapheme(pat[i])
		}
	}

	// Build KMP longest proper prefix-suffix table for O(n+m) search.
	lps := make([]int, m)
	for i, l := 1, 0; i < m; {
		if pat[i] == pat[l] {
			l++
			lps[i] = l
			i++
		} else if l > 0 {
			l = lps[l-1]
		} else {
			i++
		}
	}

	var out []Range
	j := 0
	for i := range n {
		raw := b.rawAt(i)
		if b.isPillToken(raw) {
			j = 0
			continue
		}
		g := raw
		if !caseSensitive {
			g = foldGrapheme(raw)
		}
		for j > 0 && g != pat[j] {
			j = lps[j-1]
		}
		if g == pat[j] {
			j++
			if j == m {
				out = append(out, Range{Start: i - m + 1, End: i + 1})
				j = 0
			}
		}
	}
	return out
}

// ReplaceAll replaces all non-overlapping matches of query with replacement as a single
// undoable operation and returns the number of replacements performed.
func (b *Buffer) ReplaceAll(query, replacement string, caseSensitive bool, now time.Time) int {
	matches := b.FindAll(query, caseSensitive)
	if len(matches) == 0 {
		return 0
	}
	curBefore := b.Cursor()
	ancBefore := b.anchor
	normRep := normalizeNewlines(replacement)
	repGs := splitGraphemes(normRep)
	repChunk := textChunk(normRep, len(repGs))
	if len(repGs) == 1 {
		repChunk.text = cloneSmall(repGs[0])
	}

	normQuery := normalizeNewlines(query)
	var sharedDel rawChunk
	if caseSensitive {
		qLen := matches[0].End - matches[0].Start
		sharedDel = textChunk(normQuery, qLen)
		if qLen == 1 {
			sharedDel.text = cloneSmall(normQuery)
		}
	}

	curAfter := curBefore
	shift := 0
	var firstPatch editPatch
	var extra []editPatch
	if len(matches) > 1 {
		extra = make([]editPatch, 0, len(matches)-1)
	}

	for idx, mr := range matches {
		matchLen := mr.End - mr.Start
		adjPos := mr.Start + shift
		var del rawChunk
		if caseSensitive {
			del = sharedDel
		} else {
			del = b.readRawRange(adjPos, adjPos+matchLen)
		}
		b.spliceRaw(adjPos, matchLen, repGs)
		delta := len(repGs) - matchLen
		if curBefore > mr.End {
			curAfter += delta
		} else if curBefore > mr.Start {
			curAfter = adjPos + len(repGs)
		}
		shift += delta

		ep := editPatch{pos: adjPos, deleted: del, inserted: repChunk}
		if idx == 0 {
			firstPatch = ep
		} else {
			extra = append(extra, ep)
		}
	}

	curAfter = max(0, min(b.Len(), curAfter))
	b.moveGap(curAfter)
	b.anchor = -1
	b.goalCol = -1
	b.ghost = ""
	b.version++

	b.pushOp(deltaOp{
		editPatch: firstPatch,
		extra:     extra,
		curBefore: curBefore,
		ancBefore: ancBefore,
		curAfter:  curAfter,
		ancAfter:  -1,
		kind:      kindOther,
		at:        now,
	})
	return len(matches)
}

func bracketInfo(g string) (ch byte, isOpen, isBracket bool) {
	if len(g) != 1 {
		return 0, false, false
	}
	switch g[0] {
	case '(', '[', '{':
		return g[0], true, true
	case ')', ']', '}':
		return g[0], false, true
	default:
		return 0, false, false
	}
}

func matchingBracket(b byte) byte {
	switch b {
	case '(':
		return ')'
	case ')':
		return '('
	case '[':
		return ']'
	case ']':
		return '['
	case '{':
		return '}'
	case '}':
		return '{'
	default:
		return 0
	}
}

// MatchBracket finds the matching (), [], or {} pair for a bracket at the cursor or
// immediately before the cursor, validating proper nesting across bracket kinds.
// When matched, openPos < closePos and ok is true.
func (b *Buffer) MatchBracket() (openPos, closePos int, ok bool) {
	n := b.Len()
	if n == 0 {
		return 0, 0, false
	}
	cur := b.Cursor()
	pos := -1
	var startCh byte
	var isOpen bool

	if cur < n {
		if ch, open, found := bracketInfo(b.rawAt(cur)); found {
			pos = cur
			startCh = ch
			isOpen = open
		}
	}
	if pos < 0 && cur > 0 {
		if ch, open, found := bracketInfo(b.rawAt(cur - 1)); found {
			pos = cur - 1
			startCh = ch
			isOpen = open
		}
	}
	if pos < 0 {
		return 0, 0, false
	}

	stack := []byte{startCh}
	if isOpen {
		for i := pos + 1; i < n; i++ {
			ch, open, found := bracketInfo(b.rawAt(i))
			if !found {
				continue
			}
			if open {
				stack = append(stack, ch)
				continue
			}
			if matchingBracket(stack[len(stack)-1]) != ch {
				return 0, 0, false
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return pos, i, true
			}
		}
		return 0, 0, false
	}

	for i := pos - 1; i >= 0; i-- {
		ch, open, found := bracketInfo(b.rawAt(i))
		if !found {
			continue
		}
		if !open {
			stack = append(stack, ch)
			continue
		}
		if matchingBracket(stack[len(stack)-1]) != ch {
			return 0, 0, false
		}
		stack = stack[:len(stack)-1]
		if len(stack) == 0 {
			return i, pos, true
		}
	}
	return 0, 0, false
}

// Movement operations.

func (b *Buffer) MoveLeft(keepSel bool)  { b.SetCursor(b.Cursor()-1, keepSel) }
func (b *Buffer) MoveRight(keepSel bool) { b.SetCursor(b.Cursor()+1, keepSel) }
func (b *Buffer) MoveWordLeft(keepSel bool) {
	b.SetCursor(b.wordLeftPos(b.Cursor()), keepSel)
}
func (b *Buffer) MoveWordRight(keepSel bool) {
	b.SetCursor(b.wordRightPos(b.Cursor()), keepSel)
}
func (b *Buffer) MoveLineStart(keepSel bool) {
	b.SetCursor(b.lineStartPos(b.Cursor()), keepSel)
}
func (b *Buffer) MoveLineEnd(keepSel bool) {
	b.SetCursor(b.lineEndPos(b.Cursor()), keepSel)
}

// MoveVertical moves one visual row up (delta=-1) or down (delta=+1) while
// remembering the sticky goalCol across shorter intermediate lines.
// Returns false when already on the boundary visual row (letting callers scroll/history).
func (b *Buffer) MoveVertical(delta, innerW int, mode text.WidthMode, keepSel bool) bool {
	lay := b.Layout(innerW, mode)
	nextRow := lay.CursorRow + delta
	if nextRow < 0 || nextRow >= len(lay.Rows) {
		return false
	}
	goal := b.goalCol
	if goal < 0 {
		goal = lay.CursorCol
	}
	row := lay.Rows[nextRow]
	pos := row.Start
	col := 0
	for pos < row.End {
		raw := b.rawAt(pos)
		if raw == "\n" {
			break
		}
		gw := b.slotDisplayWidth(raw, mode)
		if col+gw > goal {
			if goal-col >= col+gw-goal {
				pos++
			}
			break
		}
		col += gw
		pos++
	}
	b.SetCursor(pos, keepSel)
	b.goalCol = goal
	return true
}

func (b *Buffer) lineStartPos(pos int) int {
	for pos > 0 && b.rawAt(pos-1) != "\n" {
		pos--
	}
	return pos
}

func (b *Buffer) lineEndPos(pos int) int {
	n := b.Len()
	for pos < n && b.rawAt(pos) != "\n" {
		pos++
	}
	return pos
}

type charClass uint8

const (
	clsSpace charClass = iota
	clsWord
	clsCJK
	clsPunct
)

func classify(g string) charClass {
	if g == "" || g == "\n" || g == "\t" || g == " " {
		return clsSpace
	}
	r, _ := utf8.DecodeRuneInString(g)
	if unicode.IsSpace(r) {
		return clsSpace
	}
	if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
		return clsCJK
	}
	if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
		return clsWord
	}
	return clsPunct
}

func (b *Buffer) wordLeftPos(pos int) int {
	if pos <= 0 {
		return 0
	}
	for pos > 0 {
		raw := b.rawAt(pos - 1)
		if b.isPillToken(raw) || classify(raw) != clsSpace {
			break
		}
		pos--
	}
	if pos == 0 {
		return 0
	}
	if b.isPillToken(b.rawAt(pos - 1)) {
		return pos - 1
	}
	cls := classify(b.rawAt(pos - 1))
	for pos > 0 {
		raw := b.rawAt(pos - 1)
		if b.isPillToken(raw) || classify(raw) != cls {
			break
		}
		pos--
	}
	return pos
}

func (b *Buffer) wordRightPos(pos int) int {
	n := b.Len()
	if pos >= n {
		return n
	}
	if b.isPillToken(b.rawAt(pos)) {
		pos++
	} else {
		cls := classify(b.rawAt(pos))
		for pos < n {
			raw := b.rawAt(pos)
			if b.isPillToken(raw) || classify(raw) != cls {
				break
			}
			pos++
		}
	}
	for pos < n {
		raw := b.rawAt(pos)
		if b.isPillToken(raw) || classify(raw) != clsSpace {
			break
		}
		pos++
	}
	return pos
}

func graphemeDisplayWidth(g string, mode text.WidthMode) int {
	if g == "\t" {
		return 2
	}
	return text.MeasureGrapheme(g, mode).Width
}

func pillDisplayText(label string) string {
	if !strings.ContainsRune(label, '\t') {
		return label
	}
	return strings.ReplaceAll(label, "\t", "  ")
}

func (b *Buffer) slotDisplayWidth(raw string, mode text.WidthMode) int {
	if p, ok := b.lookupPill(raw); ok {
		return text.StringWidth(pillDisplayText(p.Label), mode)
	}
	return graphemeDisplayWidth(raw, mode)
}

// Layout returns cached visual rows wrapped to innerW display columns.
func (b *Buffer) Layout(innerW int, mode text.WidthMode) VisualLayout {
	safeW := max(2, innerW)
	cur := b.Cursor()
	if b.cacheVer == b.version && b.cacheW == safeW && b.cacheMode == mode &&
		b.cacheCur == cur && b.cacheAnc == b.anchor && len(b.cacheValue.Rows) > 0 {
		return b.cacheValue
	}

	n := b.Len()
	hasSel := b.HasSelection()
	selS, selE := b.SelectionRange()

	var rows []VisualRow
	var sb strings.Builder
	var rowPills []PillSpan
	rowStart := 0
	col := 0
	hasCur := false
	curCol := 0
	rowHasSel := false
	rowSelS := 0
	rowSelE := 0
	cursorRow := 0
	cursorCol := 0

	flush := func(end int, wrapped bool) {
		if hasCur {
			cursorRow = len(rows)
			cursorCol = curCol
		}
		rows = append(rows, VisualRow{
			Text:        sb.String(),
			Start:       rowStart,
			End:         end,
			Width:       col,
			Wrapped:     wrapped,
			HasCursor:   hasCur,
			CursorCol:   curCol,
			HasSel:      rowHasSel,
			SelStartCol: rowSelS,
			SelEndCol:   rowSelE,
			Pills:       rowPills,
		})
		sb.Reset()
		rowPills = nil
		col = 0
		hasCur = false
		curCol = 0
		rowHasSel = false
		rowSelS = 0
		rowSelE = 0
	}

	for i := range n {
		raw := b.rawAt(i)
		if raw == "\n" {
			if i == cur {
				hasCur = true
				curCol = col
			}
			flush(i, false)
			rowStart = i + 1
			continue
		}
		pill, isPill := b.lookupPill(raw)
		var disp string
		var gw int
		if isPill {
			disp = pillDisplayText(pill.Label)
			gw = text.StringWidth(disp, mode)
		} else {
			gw = graphemeDisplayWidth(raw, mode)
			if raw == "\t" {
				disp = "  "
			} else {
				disp = raw
			}
		}
		if col > 0 && col+gw > safeW-1 {
			flush(i, true)
			rowStart = i
		}
		if i == cur {
			hasCur = true
			curCol = col
		}
		if hasSel && i >= selS && i < selE {
			if !rowHasSel {
				rowHasSel = true
				rowSelS = col
			}
			rowSelE = col + gw
		}
		if isPill {
			rowPills = append(rowPills, PillSpan{
				Pill:     pill,
				Index:    i,
				StartCol: col,
				EndCol:   col + gw,
			})
		}
		sb.WriteString(disp)
		col += gw
	}
	if cur == n {
		hasCur = true
		curCol = col
	}
	flush(n, false)

	res := VisualLayout{Rows: rows, CursorRow: cursorRow, CursorCol: cursorCol}
	b.cacheVer = b.version
	b.cacheW = safeW
	b.cacheMode = mode
	b.cacheCur = cur
	b.cacheAnc = b.anchor
	b.cacheValue = res
	return res
}

// Internal chunk, Unicode, and string helpers.

func normalizeNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func isPureASCIIWithoutCR(s string) bool {
	for i := range len(s) {
		c := s[i]
		if c >= 0x80 || c == '\r' {
			return false
		}
	}
	return true
}

func splitGraphemes(norm string) []string {
	if norm == "" {
		return nil
	}
	if isPureASCIIWithoutCR(norm) {
		out := make([]string, len(norm))
		for i := range len(norm) {
			out[i] = asciiGraphemes[norm[i]]
		}
		return out
	}
	return text.Graphemes(norm)
}

func cloneSmall(g string) string {
	if len(g) == 1 && g[0] < 0x80 {
		return asciiGraphemes[g[0]]
	}
	return strings.Clone(g)
}

func textChunk(norm string, count int) rawChunk {
	if count == 0 {
		return rawChunk{}
	}
	return rawChunk{text: norm, count: count}
}

func pillChunk(tok string) rawChunk {
	return rawChunk{
		count: 1,
		pills: []pillRef{{slot: 0, byteOff: 0, token: tok}},
	}
}

func (b *Buffer) readRawRange(start, end int) rawChunk {
	if start >= end {
		return rawChunk{}
	}
	count := end - start
	totalBytes := 0
	pillCount := 0
	checkJoin := false
	prevNonPill := ""
	for i := start; i < end; i++ {
		g := b.rawAt(i)
		if b.isPillToken(g) {
			pillCount++
			prevNonPill = ""
			continue
		}
		totalBytes += len(g)
		if prevNonPill != "" && mayJoinBoundary(prevNonPill, g) {
			checkJoin = true
		}
		prevNonPill = g
	}

	var sb strings.Builder
	if totalBytes > 0 {
		sb.Grow(totalBytes)
	}
	var pills []pillRef
	if pillCount > 0 {
		pills = make([]pillRef, 0, pillCount)
	}
	for i := start; i < end; i++ {
		g := b.rawAt(i)
		if b.isPillToken(g) {
			pills = append(pills, pillRef{slot: i - start, byteOff: sb.Len(), token: g})
			continue
		}
		sb.WriteString(g)
	}

	c := rawChunk{text: sb.String(), count: count, pills: pills}
	if checkJoin && !c.matchesBufferRange(b, start, end) {
		slots := make([]string, count)
		for i := range count {
			g := b.rawAt(start + i)
			if b.isPillToken(g) {
				slots[i] = g
			} else {
				slots[i] = cloneSmall(g)
			}
		}
		c = rawChunk{count: count, slots: slots}
	}
	return c
}

func (c rawChunk) matchesBufferRange(b *Buffer, start, end int) bool {
	gs := c.unpack()
	if len(gs) != end-start {
		return false
	}
	for i, g := range gs {
		if g != b.rawAt(start+i) {
			return false
		}
	}
	return true
}

func (c rawChunk) unpack() []string {
	if c.count == 0 {
		return nil
	}
	if c.slots != nil {
		out := make([]string, len(c.slots))
		copy(out, c.slots)
		return out
	}
	if len(c.pills) == 0 {
		return splitGraphemes(c.text)
	}
	out := make([]string, 0, c.count)
	prevOff := 0
	for _, pr := range c.pills {
		if pr.byteOff > prevOff {
			out = append(out, splitGraphemes(c.text[prevOff:pr.byteOff])...)
		}
		out = append(out, pr.token)
		prevOff = pr.byteOff
	}
	if prevOff < len(c.text) {
		out = append(out, splitGraphemes(c.text[prevOff:])...)
	}
	return out
}

func (c *rawChunk) appendSlot(g string) {
	if c.slots != nil {
		c.slots = append(c.slots, g)
		c.count++
		return
	}
	if c.count == 0 {
		c.text = g
		c.count = 1
		return
	}
	if mayJoinBoundary(c.text, g) {
		candidate := c.text + g
		if gs := splitGraphemes(candidate); len(gs) != c.count+1 {
			slots := c.unpack()
			c.slots = append(slots, g)
			c.text = ""
			c.pills = nil
			c.count++
			return
		}
		c.text = candidate
		c.count++
		return
	}
	c.text += g
	c.count++
}

func (c *rawChunk) prependSlot(g string) {
	if c.slots != nil {
		slots := make([]string, 0, len(c.slots)+1)
		slots = append(slots, g)
		slots = append(slots, c.slots...)
		c.slots = slots
		c.count++
		return
	}
	if c.count == 0 {
		c.text = g
		c.count = 1
		return
	}
	if mayJoinBoundary(g, c.text) {
		candidate := g + c.text
		if gs := splitGraphemes(candidate); len(gs) != c.count+1 {
			prev := c.unpack()
			slots := make([]string, 0, len(prev)+1)
			slots = append(slots, g)
			slots = append(slots, prev...)
			c.slots = slots
			c.text = ""
			c.pills = nil
			c.count++
			return
		}
		c.text = candidate
		c.count++
		return
	}
	c.text = g + c.text
	c.count++
}

func (c rawChunk) forEachPillToken(fn func(tok string)) {
	if c.slots != nil {
		for _, g := range c.slots {
			if strings.HasPrefix(g, pillSentinelPrefix) {
				fn(g)
			}
		}
		return
	}
	for _, pr := range c.pills {
		fn(pr.token)
	}
}

func (c rawChunk) memBytes() int {
	n := len(c.text)
	for _, pr := range c.pills {
		n += pillRefBaseBytes + len(pr.token)
	}
	for _, s := range c.slots {
		n += stringHeaderBytes + len(s)
	}
	return n
}

func (p editPatch) memBytes() int {
	return p.deleted.memBytes() + p.inserted.memBytes()
}

func (op *deltaOp) memBytes() int {
	n := deltaOpBaseBytes + op.editPatch.memBytes()
	for i := range op.extra {
		n += editPatchBaseBytes + op.extra[i].memBytes()
	}
	return n
}

// mayJoinBoundary conservatively reports whether concatenating left + right could fuse
// the adjacent grapheme boundary under UAX #29.
func mayJoinBoundary(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	lb := left[len(left)-1]
	rb := right[0]
	if lb < 0x80 && rb < 0x80 {
		return lb == '\r' && rb == '\n'
	}
	lr, _ := utf8.DecodeLastRuneInString(left)
	if lr >= 0x80 && (lr == 0x200D || unicode.In(lr, unicode.Cf, unicode.Mn, unicode.Mc)) {
		return true
	}
	if rb < 0x80 {
		return false
	}
	rr, _ := utf8.DecodeRuneInString(right)
	if unicode.In(rr, unicode.Mn, unicode.Mc, unicode.Me, unicode.Cf) {
		return true
	}
	if (rr >= 0x1F1E6 && rr <= 0x1F1FF) || (rr >= 0x1F3FB && rr <= 0x1F3FF) {
		return true
	}
	if (rr >= 0x1100 && rr <= 0x11FF) || (rr >= 0xA960 && rr <= 0xA97F) ||
		(rr >= 0xD7B0 && rr <= 0xD7FF) || (rr >= 0xAC00 && rr <= 0xD7A3) {
		return true
	}
	return false
}

func foldRune(r rune) rune {
	if r < 0x80 {
		if r >= 'a' && r <= 'z' {
			return r - ('a' - 'A')
		}
		return r
	}
	minR := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < minR {
			minR = f
		}
	}
	return minR
}

func foldGrapheme(g string) string {
	if len(g) == 1 {
		c := g[0]
		if c >= 'a' && c <= 'z' {
			return asciiGraphemes[c-('a'-'A')]
		}
		return g
	}
	var sb strings.Builder
	changed := false
	for i, r := range g {
		fr := foldRune(r)
		if fr != r && !changed {
			sb.Grow(len(g))
			sb.WriteString(g[:i])
			changed = true
		}
		if changed {
			sb.WriteRune(fr)
		}
	}
	if !changed {
		return g
	}
	return sb.String()
}
