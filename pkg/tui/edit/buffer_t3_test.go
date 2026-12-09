package edit

import (
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/text"
)

func TestDeltaUndoMemory500KBPasteAnd200Edits(t *testing.T) {
	const pasteSize = 500 * 1024
	const maxAllowedBytes = 2 * 1024 * 1024
	payload := strings.Repeat("a", pasteSize)
	t0 := time.Unix(1_700_000_000, 0)

	// Case 1: 500KB paste + 199 non-coalesced single-char edits (paste still retained on stack).
	b := NewBuffer()
	b.Insert(payload, t0)
	for i := range 199 {
		b.Insert("x", t0.Add(time.Duration(i+1)*time.Second))
	}
	if b.UndoLen() != maxUndoEntries {
		t.Fatalf("expected UndoLen=%d, got %d", maxUndoEntries, b.UndoLen())
	}
	mem := b.UndoMemoryBytes()
	if mem >= maxAllowedBytes {
		t.Fatalf("expected UndoMemoryBytes < %d, got %d", maxAllowedBytes, mem)
	}
	if mem < pasteSize {
		t.Fatalf("expected UndoMemoryBytes to honestly include retained 500KB paste (>= %d), got %d", pasteSize, mem)
	}
	// Undo all 199 single-char edits + the 500KB paste.
	for i := range 199 {
		if !b.Undo() {
			t.Fatalf("undo %d failed", i)
		}
	}
	if b.Len() != pasteSize {
		t.Fatalf("expected len=%d after undoing 199 edits, got %d", pasteSize, b.Len())
	}
	if !b.Undo() || !b.Empty() {
		t.Fatalf("expected empty buffer after undoing paste, len=%d", b.Len())
	}
	if b.RedoLen() != maxUndoEntries {
		t.Fatalf("expected RedoLen=%d, got %d", maxUndoEntries, b.RedoLen())
	}
	// Redo all 200 entries back to exact state.
	for i := range maxUndoEntries {
		if !b.Redo() {
			t.Fatalf("redo %d failed", i)
		}
	}
	if b.Len() != pasteSize+199 || b.Slice(pasteSize, b.Len()) != strings.Repeat("x", 199) {
		t.Fatalf("unexpected buffer after full redo: len=%d", b.Len())
	}

	// Case 2: 500KB paste + 200 non-coalesced single-char edits evicts the paste entry.
	b2 := NewBuffer()
	b2.Insert(payload, t0)
	for i := range 200 {
		b2.Insert("y", t0.Add(time.Duration(i+1)*time.Second))
	}
	if b2.UndoLen() != maxUndoEntries {
		t.Fatalf("expected capped UndoLen=%d, got %d", maxUndoEntries, b2.UndoLen())
	}
	if mem2 := b2.UndoMemoryBytes(); mem2 >= 256*1024 {
		t.Fatalf("expected evicted paste stack < 256KB, got %d", mem2)
	}

	// Case 3: 500KB paste + 200 rapid coalesced single-char edits.
	b3 := NewBuffer()
	b3.Insert(payload, t0)
	for i := range 200 {
		b3.Insert("z", t0.Add(time.Second+time.Duration(i)*10*time.Millisecond))
	}
	if b3.UndoLen() != 2 {
		t.Fatalf("expected UndoLen=2 (paste + coalesced burst), got %d", b3.UndoLen())
	}
	if mem3 := b3.UndoMemoryBytes(); mem3 >= maxAllowedBytes {
		t.Fatalf("expected coalesced UndoMemoryBytes < %d, got %d", maxAllowedBytes, mem3)
	}
	if !b3.Undo() || b3.Len() != pasteSize {
		t.Fatalf("expected single undo to revert 200 coalesced chars, len=%d", b3.Len())
	}
	if !b3.Redo() || b3.Len() != pasteSize+200 {
		t.Fatalf("expected single redo to restore 200 coalesced chars, len=%d", b3.Len())
	}
}

func TestDeltaUndoRedoCoalescingAndRoundtrip(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	b := NewBuffer()

	// Contiguous inserts within 450ms coalesce.
	b.Insert("h", t0)
	b.Insert("e", t0.Add(100*time.Millisecond))
	b.Insert("l", t0.Add(200*time.Millisecond))
	b.Insert("l", t0.Add(300*time.Millisecond))
	b.Insert("o", t0.Add(400*time.Millisecond))
	if b.UndoLen() != 1 {
		t.Fatalf("expected 1 coalesced insert op, got %d", b.UndoLen())
	}

	// Non-contiguous insert within 10ms MUST NOT coalesce.
	b.SetCursor(0, false)
	b.Insert("X", t0.Add(410*time.Millisecond))
	if b.UndoLen() != 2 || b.Text() != "Xhello" {
		t.Fatalf("expected 2 ops and %q, got ops=%d text=%q", "Xhello", b.UndoLen(), b.Text())
	}

	// Burst after >450ms starts a new op.
	b.Insert("Y", t0.Add(2*time.Second))
	if b.UndoLen() != 3 || b.Text() != "XYhello" {
		t.Fatalf("expected 3 ops and %q, got ops=%d text=%q", "XYhello", b.UndoLen(), b.Text())
	}

	// Contiguous backward deletes coalesce.
	b.SetCursor(b.Len(), false)
	tDel := t0.Add(4 * time.Second)
	b.Backspace(tDel)
	b.Backspace(tDel.Add(100 * time.Millisecond))
	b.Backspace(tDel.Add(200 * time.Millisecond))
	if b.Text() != "XYhe" || b.UndoLen() != 4 {
		t.Fatalf("expected coalesced backspace to %q with 4 ops, got %q ops=%d", "XYhe", b.Text(), b.UndoLen())
	}
	if !b.Undo() || b.Text() != "XYhello" || b.Cursor() != 7 {
		t.Fatalf("undo coalesced backspace: text=%q cur=%d", b.Text(), b.Cursor())
	}
	if !b.Redo() || b.Text() != "XYhe" || b.Cursor() != 4 {
		t.Fatalf("redo coalesced backspace: text=%q cur=%d", b.Text(), b.Cursor())
	}

	// Contiguous forward deletes coalesce.
	b.SetCursor(0, false)
	tFwd := t0.Add(6 * time.Second)
	b.Delete(tFwd)
	b.Delete(tFwd.Add(100 * time.Millisecond))
	if b.Text() != "he" || b.UndoLen() != 5 {
		t.Fatalf("expected coalesced forward delete to %q with 5 ops, got %q ops=%d", "he", b.Text(), b.UndoLen())
	}
	// Non-contiguous forward delete breaks coalescing.
	b.SetCursor(1, false)
	b.Delete(tFwd.Add(150 * time.Millisecond))
	if b.Text() != "h" || b.UndoLen() != 6 {
		t.Fatalf("expected 6 ops and %q, got %q ops=%d", "h", b.Text(), b.UndoLen())
	}
	if !b.Undo() || b.Text() != "he" || b.Cursor() != 1 {
		t.Fatalf("undo second fwd delete: text=%q cur=%d", b.Text(), b.Cursor())
	}
	if !b.Undo() || b.Text() != "XYhe" || b.Cursor() != 0 {
		t.Fatalf("undo coalesced fwd delete: text=%q cur=%d", b.Text(), b.Cursor())
	}

	// New edit after Undo clears Redo and does not merge into prior undo op.
	b.Insert("!", tFwd.Add(200*time.Millisecond))
	if b.RedoLen() != 0 {
		t.Fatalf("expected RedoLen=0 after edit, got %d", b.RedoLen())
	}

	// Selection replace undo restores selection range.
	b.SetCursor(1, false)
	b.SetCursor(3, true) // select "XY"
	if b.SelectedText() != "XY" {
		t.Fatalf("expected selected %q, got %q", "XY", b.SelectedText())
	}
	b.Insert("ok", tFwd.Add(time.Second))
	if b.Text() != "!okhe" || b.HasSelection() {
		t.Fatalf("unexpected after sel replace: %q sel=%v", b.Text(), b.HasSelection())
	}
	if !b.Undo() || b.Text() != "!XYhe" || !b.HasSelection() || b.SelectedText() != "XY" {
		t.Fatalf("expected selection restored on undo: text=%q sel=%q", b.Text(), b.SelectedText())
	}
}

func TestDeltaUndoSplitCombiningMarks(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	b := NewBuffer()
	// Insert base 'e' and combining acute separately within coalesce window.
	b.Insert("e", t0)
	b.Insert("\u0301", t0.Add(50*time.Millisecond))
	if b.Len() != 2 {
		t.Fatalf("expected 2 separate slots, got %d", b.Len())
	}
	if !b.Undo() || !b.Empty() {
		t.Fatalf("expected empty after undo, len=%d text=%q", b.Len(), b.Text())
	}
	if !b.Redo() || b.Len() != 2 || b.At(0) != "e" || b.At(1) != "\u0301" {
		t.Fatalf("expected exact 2 slots after redo, len=%d at0=%q at1=%q", b.Len(), b.At(0), b.At(1))
	}
	// Delete both via SelectAll + Backspace and verify Undo restores both slots.
	b.SelectAll()
	b.Backspace(t0.Add(time.Second))
	if !b.Empty() {
		t.Fatalf("expected empty after delete, len=%d", b.Len())
	}
	if !b.Undo() || b.Len() != 2 || b.At(0) != "e" || b.At(1) != "\u0301" {
		t.Fatalf("expected exact 2 slots restored after selection undo, len=%d", b.Len())
	}
}

func TestAtomicPillsLifecycleAndLayout(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	b := NewBuffer()
	filePill := Pill{
		ID:      "f1",
		Kind:    "file",
		Label:   "[@main.go]",
		Payload: "/abs/path/to/main.go",
	}
	labelOnlyPill := Pill{
		ID:    "t1",
		Kind:  "tag",
		Label: "[#urgent]",
	}

	b.Insert("see ", t0)
	b.InsertPill(filePill, t0.Add(100*time.Millisecond))
	b.Insert(" ", t0.Add(200*time.Millisecond))
	b.InsertPill(labelOnlyPill, t0.Add(300*time.Millisecond))
	b.Insert("!", t0.Add(400*time.Millisecond))

	// "see "(4) + pill(1) + " "(1) + pill(1) + "!"(1) = 8 slots.
	if b.Len() != 8 || b.Cursor() != 8 {
		t.Fatalf("expected len=8 cur=8, got len=%d cur=%d", b.Len(), b.Cursor())
	}
	if got := b.Text(); got != "see [@main.go] [#urgent]!" {
		t.Fatalf("Text() = %q", got)
	}
	if got := b.Expand(); got != "see /abs/path/to/main.go [#urgent]!" {
		t.Fatalf("Expand() = %q", got)
	}
	if got := b.At(4); got != "[@main.go]" {
		t.Fatalf("At(4) = %q", got)
	}
	p, ok := b.PillAt(4)
	if !ok || p != filePill {
		t.Fatalf("PillAt(4) = %+v, %v", p, ok)
	}
	if _, ok := b.PillAt(0); ok {
		t.Fatal("expected PillAt(0) == false")
	}
	if _, ok := b.PillAt(99); ok {
		t.Fatal("expected out-of-bounds PillAt == false")
	}
	pills := b.Pills()
	if len(pills) != 2 || pills[0] != filePill || pills[1] != labelOnlyPill {
		t.Fatalf("unexpected Pills(): %+v", pills)
	}

	// Single MoveLeft jumps across '!', then across labelOnlyPill in 1 step.
	b.MoveLeft(false) // before '!' (index 7, right after labelOnlyPill)
	if b.Cursor() != 7 {
		t.Fatalf("expected cur=7, got %d", b.Cursor())
	}
	lay := b.Layout(40, text.WidthUnicode2027)
	// "see "(4) + "[@main.go]"(10) + " "(1) + "[#urgent]"(9) = 24
	if lay.CursorRow != 0 || lay.CursorCol != 24 {
		t.Fatalf("expected Cursor=(0,24) right after second pill, got (%d,%d)", lay.CursorRow, lay.CursorCol)
	}
	if len(lay.Rows) != 1 || lay.Rows[0].Text != "see [@main.go] [#urgent]!" || lay.Rows[0].Width != 25 {
		t.Fatalf("unexpected row: %+v", lay.Rows[0])
	}
	if len(lay.Rows[0].Pills) != 2 ||
		lay.Rows[0].Pills[0].StartCol != 4 || lay.Rows[0].Pills[0].EndCol != 14 ||
		lay.Rows[0].Pills[1].StartCol != 15 || lay.Rows[0].Pills[1].EndCol != 24 {
		t.Fatalf("unexpected PillSpans: %+v", lay.Rows[0].Pills)
	}

	// Single Backspace deletes entire labelOnlyPill atomically.
	if !b.Backspace(t0.Add(500 * time.Millisecond)) {
		t.Fatal("expected Backspace to delete pill")
	}
	if b.Len() != 7 || b.Text() != "see [@main.go] !" || len(b.Pills()) != 1 {
		t.Fatalf("after pill backspace: len=%d text=%q pills=%+v", b.Len(), b.Text(), b.Pills())
	}
	// Undo restores the pill intact.
	if !b.Undo() {
		t.Fatal("expected Undo to restore pill")
	}
	if b.Len() != 8 || b.Text() != "see [@main.go] [#urgent]!" || b.Expand() != "see /abs/path/to/main.go [#urgent]!" {
		t.Fatalf("after undo: len=%d text=%q expand=%q", b.Len(), b.Text(), b.Expand())
	}
	if p2, ok := b.PillAt(6); !ok || p2 != labelOnlyPill {
		t.Fatalf("expected restored pill at 6, got %+v %v", p2, ok)
	}

	// Forward Delete on filePill + Undo.
	b.SetCursor(4, false)
	if !b.Delete(t0.Add(time.Second)) || b.Text() != "see  [#urgent]!" {
		t.Fatalf("after forward delete on pill: %q", b.Text())
	}
	if !b.Undo() || b.Text() != "see [@main.go] [#urgent]!" {
		t.Fatalf("after undo forward delete on pill: %q", b.Text())
	}

	// Word movement treats adjacent pills as distinct atomic units.
	bw := NewBuffer()
	bw.InsertPill(filePill, t0)
	bw.InsertPill(labelOnlyPill, t0.Add(time.Second))
	bw.MoveWordLeft(false)
	if bw.Cursor() != 1 {
		t.Fatalf("expected MoveWordLeft to stop between adjacent pills at 1, got %d", bw.Cursor())
	}
	bw.MoveWordLeft(false)
	if bw.Cursor() != 0 {
		t.Fatalf("expected MoveWordLeft to reach 0, got %d", bw.Cursor())
	}
	bw.MoveWordRight(false)
	if bw.Cursor() != 1 {
		t.Fatalf("expected MoveWordRight to stop at 1, got %d", bw.Cursor())
	}

	// CJK pill width alignment in Layout and wrapping.
	bc := NewBuffer()
	cjkPill := Pill{ID: "c1", Kind: "file", Label: "[文件.go]", Payload: "file.go"}
	bc.Insert("ab", t0)
	bc.InsertPill(cjkPill, t0.Add(time.Second))
	// "ab"(2) + "["(1) + "文"(2) + "件"(2) + ".go]"(4) = 11 cols
	lc := bc.Layout(30, text.WidthUnicode2027)
	if lc.CursorCol != 11 || lc.Rows[0].Width != 11 {
		t.Fatalf("expected CJK pill CursorCol=11 Width=11, got col=%d w=%d", lc.CursorCol, lc.Rows[0].Width)
	}
	// Tight wrap width (11 => safeW-1 = 10 < 2+9) wraps whole atomic pill onto row 1.
	lw := bc.Layout(11, text.WidthUnicode2027)
	if len(lw.Rows) != 2 || lw.Rows[0].Text != "ab" || lw.Rows[1].Text != "[文件.go]" || lw.CursorRow != 1 || lw.CursorCol != 9 {
		t.Fatalf("unexpected wrapped pill layout: %+v", lw)
	}

	// Pill pruning cleans unreachable entries without harming live pills.
	bp := NewBuffer()
	bp.InsertPill(filePill, t0)
	bp.Undo()
	bp.Insert("fresh", t0.Add(time.Second)) // clears redo containing undone InsertPill
	if len(bp.pills) != 0 {
		t.Fatalf("expected undone+discarded pill pruned from map, got %d entries", len(bp.pills))
	}
	// Literal sentinel-like user text is never mistaken for a Pill.
	bp.SetText(pillSentinelPrefix + "1")
	if len(bp.Pills()) != 0 {
		t.Fatalf("raw user text must not spoof a pill: %+v", bp.Pills())
	}
}

func TestGhostTextPreviewAndAutoClear(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	b := NewBuffer()
	b.Insert("git", t0)
	b.SetGhost(" commit -m fix")

	if b.Ghost() != " commit -m fix" {
		t.Fatalf("unexpected Ghost(): %q", b.Ghost())
	}
	if b.Text() != "git" || b.Len() != 3 || b.Expand() != "git" {
		t.Fatalf("ghost must not mutate buffer: text=%q len=%d", b.Text(), b.Len())
	}

	// AcceptGhostWord consumes leading horizontal space + next word token.
	if !b.AcceptGhostWord(t0.Add(time.Second)) {
		t.Fatal("expected AcceptGhostWord true")
	}
	if b.Text() != "git commit" || b.Ghost() != " -m fix" {
		t.Fatalf("after 1st AcceptGhostWord: text=%q ghost=%q", b.Text(), b.Ghost())
	}

	// AcceptGhost inserts remaining preview and clears it.
	if !b.AcceptGhost(t0.Add(2 * time.Second)) {
		t.Fatal("expected AcceptGhost true")
	}
	if b.Text() != "git commit -m fix" || b.Ghost() != "" {
		t.Fatalf("after AcceptGhost: text=%q ghost=%q", b.Text(), b.Ghost())
	}
	if b.AcceptGhost(t0.Add(3*time.Second)) || b.AcceptGhostWord(t0.Add(3*time.Second)) {
		t.Fatal("expected false when ghost is empty")
	}

	// AcceptGhostWord on whitespace-only and leading-newline ghost always progresses.
	b2 := NewBuffer()
	b2.SetGhost("   ")
	if !b2.AcceptGhostWord(t0) || b2.Text() != "   " || b2.Ghost() != "" {
		t.Fatalf("whitespace ghost: text=%q ghost=%q", b2.Text(), b2.Ghost())
	}
	b2.SetGhost("\nnext")
	if !b2.AcceptGhostWord(t0.Add(time.Second)) || b2.Text() != "   \n" || b2.Ghost() != "next" {
		t.Fatalf("newline ghost: text=%q ghost=%q", b2.Text(), b2.Ghost())
	}

	// Auto-clear on mutations.
	assertClears := func(name string, fn func()) {
		t.Helper()
		b.SetGhost("suggestion")
		fn()
		if b.Ghost() != "" {
			t.Fatalf("%s did not clear ghost text (got %q)", name, b.Ghost())
		}
	}
	assertClears("Insert", func() { b.Insert("!", t0.Add(4*time.Second)) })
	assertClears("Backspace", func() { b.Backspace(t0.Add(5 * time.Second)) })
	b.MoveLeft(false)
	assertClears("Delete", func() { b.Delete(t0.Add(6 * time.Second)) })
	assertClears("Undo", func() { b.Undo() })
	assertClears("Redo", func() { b.Redo() })
	assertClears("SetText", func() { b.SetText("alpha beta") })
	assertClears("ReplaceRange", func() { b.ReplaceRange(0, 5, "gamma", t0.Add(7*time.Second)) })
	assertClears("ReplaceAll", func() { b.ReplaceAll("gamma", "delta", true, t0.Add(8*time.Second)) })
	assertClears("InsertPill", func() { b.InsertPill(Pill{Label: "[p]"}, t0.Add(9*time.Second)) })
	assertClears("Clear", func() { b.Clear() })
	assertClears("ClearEmpty", func() { b.Clear() })

	// ClearGhost clears manually.
	b.SetGhost("abc")
	b.ClearGhost()
	if b.Ghost() != "" {
		t.Fatalf("ClearGhost failed: %q", b.Ghost())
	}
}

func TestFindAllAndReplaceAllSingleUndo(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	b := NewBuffer()
	p := Pill{ID: "p1", Kind: "file", Label: "foo", Payload: "/dir/foo"}

	b.Insert("Foo ", t0)
	b.InsertPill(p, t0.Add(time.Second))
	b.Insert(" FOO foo", t0.Add(2*time.Second))
	// Slots: F(0) o(1) o(2) ' '(3) pill(4) ' '(5) F(6) O(7) O(8) ' '(9) f(10) o(11) o(12)

	if got := b.FindAll("", true); len(got) != 0 {
		t.Fatalf("empty query should return nil, got %+v", got)
	}
	cs := b.FindAll("foo", true)
	if len(cs) != 1 || cs[0] != (Range{Start: 10, End: 13}) {
		t.Fatalf("case-sensitive FindAll = %+v", cs)
	}
	ci := b.FindAll("foo", false)
	wantCI := []Range{{0, 3}, {6, 9}, {10, 13}}
	if len(ci) != len(wantCI) {
		t.Fatalf("case-insensitive FindAll = %+v, want %+v", ci, wantCI)
	}
	for i := range wantCI {
		if ci[i] != wantCI[i] {
			t.Fatalf("match %d = %+v, want %+v", i, ci[i], wantCI[i])
		}
	}

	// Non-matching ReplaceAll pushes no undo entry.
	undoBefore := b.UndoLen()
	if n := b.ReplaceAll("absent", "bar", false, t0.Add(3*time.Second)); n != 0 || b.UndoLen() != undoBefore {
		t.Fatalf("expected no-op ReplaceAll, n=%d undo=%d/%d", n, b.UndoLen(), undoBefore)
	}

	// Case-insensitive ReplaceAll skips pill and records ONE undo operation.
	count := b.ReplaceAll("foo", "hello", false, t0.Add(4*time.Second))
	if count != 3 {
		t.Fatalf("expected 3 replacements, got %d", count)
	}
	if b.UndoLen() != undoBefore+1 {
		t.Fatalf("expected single undo entry for ReplaceAll, got %d (was %d)", b.UndoLen(), undoBefore)
	}
	if b.Text() != "hello foo hello hello" || b.Expand() != "hello /dir/foo hello hello" {
		t.Fatalf("after ReplaceAll: text=%q expand=%q", b.Text(), b.Expand())
	}

	// Single Undo restores original mixed casing AND keeps pill intact.
	if !b.Undo() {
		t.Fatal("expected Undo to revert ReplaceAll")
	}
	if b.Text() != "Foo foo FOO foo" || b.Expand() != "Foo /dir/foo FOO foo" {
		t.Fatalf("after Undo ReplaceAll: text=%q expand=%q", b.Text(), b.Expand())
	}
	// Single Redo re-applies all 3 replacements.
	if !b.Redo() || b.Text() != "hello foo hello hello" {
		t.Fatalf("after Redo ReplaceAll: text=%q", b.Text())
	}

	// Non-overlapping expansion ("aa" -> "aaa" on "aaaa" => "aaaaaa").
	bo := NewBuffer()
	bo.SetText("aaaa")
	if got := bo.FindAll("aa", true); len(got) != 2 || got[0] != (Range{0, 2}) || got[1] != (Range{2, 4}) {
		t.Fatalf("expected non-overlapping matches, got %+v", got)
	}
	if n := bo.ReplaceAll("aa", "aaa", true, t0); n != 2 || bo.Text() != "aaaaaa" {
		t.Fatalf("expected 2 replacements -> aaaaaa, got n=%d text=%q", n, bo.Text())
	}
	if !bo.Undo() || bo.Text() != "aaaa" {
		t.Fatalf("expected undo -> aaaa, got %q", bo.Text())
	}

	// Unicode case folding (Kelvin sign U+212A matches 'k', accented Latin, ZWJ grapheme offset).
	bu := NewBuffer()
	bu.SetText("👨‍👩‍👧Café \u212A")
	mCafe := bu.FindAll("café", false)
	if len(mCafe) != 1 || mCafe[0] != (Range{Start: 1, End: 5}) {
		t.Fatalf("expected grapheme range {1,5} for Café after ZWJ emoji, got %+v", mCafe)
	}
	mKelvin := bu.FindAll("k", false)
	if len(mKelvin) != 1 || mKelvin[0] != (Range{Start: 6, End: 7}) {
		t.Fatalf("expected Kelvin sign to fold to k at {6,7}, got %+v", mKelvin)
	}
}

func TestMatchBracketNestedAndEdgeCases(t *testing.T) {
	b := NewBuffer()
	if _, _, ok := b.MatchBracket(); ok {
		t.Fatal("empty buffer should not match")
	}

	b.SetText("fn({a: [1, (2 + 3)]})")
	// Indices:
	// f(0) n(1) ((2) {(3) a(4) :(5) ' '(6) [(7) 1(8) ,(9) ' '(10) ((11) 2(12) ' '(13) +(14) ' '(15) 3(16) )(17) ](18) }(19) )(20)
	cases := []struct {
		name  string
		cur   int
		open  int
		close int
		ok    bool
	}{
		{"at outer (", 2, 2, 20, true},
		{"after outer )", 21, 2, 20, true},
		{"at outer )", 20, 2, 20, true},
		{"at {", 3, 3, 19, true},
		{"at }", 19, 3, 19, true},
		{"at [", 7, 7, 18, true},
		{"after [", 8, 7, 18, true},
		{"at inner (", 11, 11, 17, true},
		{"after inner )", 18, 7, 18, true}, // cur=18 is ']' so prioritizes bracket AT cursor
		{"non-bracket middle", 14, 0, 0, false},
		{"start non-bracket", 0, 0, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b.SetCursor(tc.cur, false)
			o, c, ok := b.MatchBracket()
			if ok != tc.ok || (ok && (o != tc.open || c != tc.close)) {
				t.Fatalf("cur=%d: got (%d, %d, %v), want (%d, %d, %v)", tc.cur, o, c, ok, tc.open, tc.close, tc.ok)
			}
		})
	}

	// Interleaved / mismatched brackets must safely report ok=false.
	for _, bad := range []string{"([)]", "([)", "(abc", "abc)", "{[}]"} {
		bm := NewBuffer()
		bm.SetText(bad)
		for pos := 0; pos <= bm.Len(); pos++ {
			bm.SetCursor(pos, false)
			if o, c, ok := bm.MatchBracket(); ok {
				t.Fatalf("expected no match in malformed %q at pos=%d, got (%d,%d)", bad, pos, o, c)
			}
		}
	}

	// Pill whose label looks like a bracket must not interfere with MatchBracket.
	bp := NewBuffer()
	t0 := time.Unix(1_700_000_000, 0)
	bp.Insert("(", t0)
	bp.InsertPill(Pill{Label: ")"}, t0.Add(time.Second))
	bp.Insert(")", t0.Add(2*time.Second))
	bp.SetCursor(0, false)
	o, c, ok := bp.MatchBracket()
	if !ok || o != 0 || c != 2 {
		t.Fatalf("expected pill with ')' label to be skipped -> (0,2,true), got (%d,%d,%v)", o, c, ok)
	}
	bp.SetCursor(1, false) // cursor ON pill: falls back to cur-1 which is '(' -> (0, 2)
	o, c, ok = bp.MatchBracket()
	if !ok || o != 0 || c != 2 {
		t.Fatalf("expected fallback to '(' at 0 -> (0,2,true), got (%d,%d,%v)", o, c, ok)
	}
}
