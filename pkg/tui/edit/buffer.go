package edit

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"cobo.local/agent/pkg/tui/text"
)

const (
	maxUndoEntries   = 200
	coalesceInterval = 450 * time.Millisecond
)

type snapshot struct {
	text   string
	cursor int
	anchor int
	kind   editKind
	at     time.Time
}

type editKind uint8

const (
	kindOther editKind = iota
	kindInsertChar
	kindDeleteBack
	kindDeleteFwd
)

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
}

// VisualLayout holds memoized wrapped rows for a Buffer at (innerW, mode).
type VisualLayout struct {
	Rows      []VisualRow
	CursorRow int
	CursorCol int
}

// Buffer is a grapheme-cluster gap buffer supporting O(1) amortized local edits,
// sticky-column vertical motion, CJK-aware word navigation, selection ranges,
// coalesced Undo/Redo history, and memoized visual wrapping.
type Buffer struct {
	left    []string // graphemes before cursor (normal order)
	right   []string // graphemes after cursor (reversed: top is right[len-1])
	anchor  int      // selection anchor (-1 = no active selection)
	goalCol int      // sticky column for vertical motion (-1 = unset)

	undo []snapshot
	redo []snapshot

	version    uint64
	cacheVer   uint64
	cacheW     int
	cacheMode  text.WidthMode
	cacheCur   int
	cacheAnc   int
	cacheValue VisualLayout
}

// NewBuffer creates an empty EditBuffer.
func NewBuffer() *Buffer {
	return &Buffer{anchor: -1, goalCol: -1}
}

// Len returns the total number of grapheme clusters.
func (b *Buffer) Len() int { return len(b.left) + len(b.right) }

// Empty reports whether the buffer has zero graphemes.
func (b *Buffer) Empty() bool { return b.Len() == 0 }

// Cursor returns the 0-based grapheme index of the insertion point.
func (b *Buffer) Cursor() int { return len(b.left) }

// Version monotonically increments on text mutations.
func (b *Buffer) Version() uint64 { return b.version }

// Text returns the full UTF-8 string contents.
func (b *Buffer) Text() string {
	var sb strings.Builder
	for _, g := range b.left {
		sb.WriteString(g)
	}
	for i := len(b.right) - 1; i >= 0; i-- {
		sb.WriteString(b.right[i])
	}
	return sb.String()
}

// At returns the grapheme at index i.
func (b *Buffer) At(i int) string {
	if i < 0 || i >= b.Len() {
		return ""
	}
	if i < len(b.left) {
		return b.left[i]
	}
	return b.right[len(b.right)-1-(i-len(b.left))]
}

// Slice returns the UTF-8 substring over grapheme range [start, end).
func (b *Buffer) Slice(start, end int) string {
	start = max(0, min(b.Len(), start))
	end = max(start, min(b.Len(), end))
	var sb strings.Builder
	for i := start; i < end; i++ {
		sb.WriteString(b.At(i))
	}
	return sb.String()
}

// SetText replaces the entire buffer contents and places the cursor at the end.
func (b *Buffer) SetText(s string) {
	b.pushUndo(kindOther, time.Now())
	b.setRaw(s, -1)
}

// Clear resets the buffer to empty (recording an undo point if non-empty).
func (b *Buffer) Clear() {
	if b.Empty() {
		return
	}
	b.SetText("")
}

func (b *Buffer) setRaw(s string, cursor int) {
	norm := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	gs := text.Graphemes(norm)
	if cursor < 0 || cursor > len(gs) {
		cursor = len(gs)
	}
	b.left = append(b.left[:0], gs[:cursor]...)
	b.right = b.right[:0]
	for i := len(gs) - 1; i >= cursor; i-- {
		b.right = append(b.right, gs[i])
	}
	b.anchor = -1
	b.goalCol = -1
	b.version++
}

func (b *Buffer) moveGap(pos int) {
	pos = max(0, min(b.Len(), pos))
	for len(b.left) > pos {
		top := b.left[len(b.left)-1]
		b.left = b.left[:len(b.left)-1]
		b.right = append(b.right, top)
	}
	for len(b.left) < pos {
		top := b.right[len(b.right)-1]
		b.right = b.right[:len(b.right)-1]
		b.left = append(b.left, top)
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

func (b *Buffer) pushUndo(kind editKind, now time.Time) {
	b.redo = b.redo[:0]
	if kind != kindOther && len(b.undo) > 0 {
		last := &b.undo[len(b.undo)-1]
		if last.kind == kind && now.Sub(last.at) <= coalesceInterval {
			last.at = now
			return
		}
	}
	b.undo = append(b.undo, snapshot{
		text:   b.Text(),
		cursor: b.Cursor(),
		anchor: b.anchor,
		kind:   kind,
		at:     now,
	})
	if len(b.undo) > maxUndoEntries {
		copy(b.undo, b.undo[1:])
		b.undo = b.undo[:maxUndoEntries]
	}
}

// Undo restores the previous coalesced editing state.
func (b *Buffer) Undo() bool {
	if len(b.undo) == 0 {
		return false
	}
	b.redo = append(b.redo, snapshot{text: b.Text(), cursor: b.Cursor(), anchor: b.anchor})
	snap := b.undo[len(b.undo)-1]
	b.undo = b.undo[:len(b.undo)-1]
	b.setRaw(snap.text, snap.cursor)
	b.anchor = snap.anchor
	return true
}

// Redo re-applies an undone editing state.
func (b *Buffer) Redo() bool {
	if len(b.redo) == 0 {
		return false
	}
	b.undo = append(b.undo, snapshot{text: b.Text(), cursor: b.Cursor(), anchor: b.anchor, kind: kindOther})
	snap := b.redo[len(b.redo)-1]
	b.redo = b.redo[:len(b.redo)-1]
	b.setRaw(snap.text, snap.cursor)
	b.anchor = snap.anchor
	return true
}

func (b *Buffer) deleteSelectionRaw() bool {
	if !b.HasSelection() {
		b.anchor = -1
		return false
	}
	s, e := b.SelectionRange()
	b.moveGap(s)
	drop := e - s
	b.right = b.right[:len(b.right)-drop]
	b.anchor = -1
	b.version++
	return true
}

// Insert inserts UTF-8 text at the cursor (replacing any active selection).
// Single-grapheme non-newline inserts coalesce for smooth Undo.
func (b *Buffer) Insert(s string, now time.Time) {
	if s == "" {
		return
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	gs := text.Graphemes(norm)
	if len(gs) == 0 {
		return
	}
	kind := kindOther
	if len(gs) == 1 && gs[0] != "\n" && gs[0] != " " && !b.HasSelection() {
		kind = kindInsertChar
	}
	b.pushUndo(kind, now)
	b.deleteSelectionRaw()
	b.left = append(b.left, gs...)
	b.goalCol = -1
	b.version++
}

// ReplaceRange replaces graphemes [start, end) with replacement and places cursor after it.
func (b *Buffer) ReplaceRange(start, end int, replacement string, now time.Time) {
	start = max(0, min(b.Len(), start))
	end = max(start, min(b.Len(), end))
	b.pushUndo(kindOther, now)
	b.anchor = -1
	b.moveGap(start)
	b.right = b.right[:len(b.right)-(end-start)]
	norm := strings.ReplaceAll(strings.ReplaceAll(replacement, "\r\n", "\n"), "\r", "\n")
	b.left = append(b.left, text.Graphemes(norm)...)
	b.goalCol = -1
	b.version++
}

// Backspace deletes the selection or the grapheme immediately before the cursor.
func (b *Buffer) Backspace(now time.Time) bool {
	if b.HasSelection() {
		b.pushUndo(kindOther, now)
		b.deleteSelectionRaw()
		b.goalCol = -1
		return true
	}
	if len(b.left) == 0 {
		return false
	}
	kind := kindDeleteBack
	if b.left[len(b.left)-1] == "\n" {
		kind = kindOther
	}
	b.pushUndo(kind, now)
	b.left = b.left[:len(b.left)-1]
	b.goalCol = -1
	b.version++
	return true
}

// Delete deletes the selection or the grapheme at the cursor.
func (b *Buffer) Delete(now time.Time) bool {
	if b.HasSelection() {
		b.pushUndo(kindOther, now)
		b.deleteSelectionRaw()
		b.goalCol = -1
		return true
	}
	if len(b.right) == 0 {
		return false
	}
	b.pushUndo(kindDeleteFwd, now)
	b.right = b.right[:len(b.right)-1]
	b.goalCol = -1
	b.version++
	return true
}

// DeleteWordLeft deletes the previous word (CJK-aware) or active selection.
func (b *Buffer) DeleteWordLeft(now time.Time) bool {
	if b.HasSelection() {
		return b.Backspace(now)
	}
	target := b.wordLeftPos(b.Cursor())
	if target == b.Cursor() {
		return false
	}
	b.pushUndo(kindOther, now)
	b.left = b.left[:target]
	b.goalCol = -1
	b.version++
	return true
}

// DeleteWordRight deletes the next word (CJK-aware) or active selection.
func (b *Buffer) DeleteWordRight(now time.Time) bool {
	if b.HasSelection() {
		return b.Delete(now)
	}
	target := b.wordRightPos(b.Cursor())
	if target == b.Cursor() {
		return false
	}
	b.pushUndo(kindOther, now)
	drop := target - b.Cursor()
	b.right = b.right[:len(b.right)-drop]
	b.goalCol = -1
	b.version++
	return true
}

// KillToLineStart deletes from the start of the current logical line to the cursor.
func (b *Buffer) KillToLineStart(now time.Time) bool {
	start := b.lineStartPos(b.Cursor())
	if start == b.Cursor() {
		return false
	}
	b.pushUndo(kindOther, now)
	b.anchor = -1
	b.left = b.left[:start]
	b.goalCol = -1
	b.version++
	return true
}

// KillToLineEnd deletes from the cursor to the end of the current logical line.
func (b *Buffer) KillToLineEnd(now time.Time) bool {
	end := b.lineEndPos(b.Cursor())
	if end == b.Cursor() {
		return false
	}
	b.pushUndo(kindOther, now)
	b.anchor = -1
	drop := end - b.Cursor()
	b.right = b.right[:len(b.right)-drop]
	b.goalCol = -1
	b.version++
	return true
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
		g := b.At(pos)
		if g == "\n" {
			break
		}
		gw := graphemeDisplayWidth(g, mode)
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
	for pos > 0 && b.At(pos-1) != "\n" {
		pos--
	}
	return pos
}

func (b *Buffer) lineEndPos(pos int) int {
	n := b.Len()
	for pos < n && b.At(pos) != "\n" {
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
	for pos > 0 && classify(b.At(pos-1)) == clsSpace {
		pos--
	}
	if pos == 0 {
		return 0
	}
	cls := classify(b.At(pos - 1))
	for pos > 0 && classify(b.At(pos-1)) == cls {
		pos--
	}
	return pos
}

func (b *Buffer) wordRightPos(pos int) int {
	n := b.Len()
	if pos >= n {
		return n
	}
	cls := classify(b.At(pos))
	for pos < n && classify(b.At(pos)) == cls {
		pos++
	}
	for pos < n && classify(b.At(pos)) == clsSpace {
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
		})
		sb.Reset()
		col = 0
		hasCur = false
		curCol = 0
		rowHasSel = false
		rowSelS = 0
		rowSelE = 0
	}

	for i := range n {
		g := b.At(i)
		if g == "\n" {
			if i == cur {
				hasCur = true
				curCol = col
			}
			flush(i, false)
			rowStart = i + 1
			continue
		}
		gw := graphemeDisplayWidth(g, mode)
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
		if g == "\t" {
			sb.WriteString("  ")
		} else {
			sb.WriteString(g)
		}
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
