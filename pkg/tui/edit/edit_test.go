package edit

import (
	"testing"
	"time"

	"cobo.local/agent/pkg/tui/text"
)

func TestGapBufferCJKAndZWJEmoji(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	b := NewBuffer()
	b.Insert("你好👨‍👩‍👧world", now)
	// "你"(1) + "好"(1) + "👨‍👩‍👧"(1) + "world"(5) = 8 graphemes
	if b.Len() != 8 || b.Cursor() != 8 {
		t.Fatalf("expected 8 graphemes, got len=%d cur=%d", b.Len(), b.Cursor())
	}
	b.SetCursor(3, false)
	if !b.Backspace(now.Add(time.Second)) {
		t.Fatal("expected backspace to delete whole ZWJ family emoji")
	}
	if got := b.Text(); got != "你好world" {
		t.Fatalf("expected %q, got %q", "你好world", got)
	}
	b.ReplaceRange(0, 2, "Hi ", now.Add(2*time.Second))
	if got := b.Text(); got != "Hi world" {
		t.Fatalf("expected %q, got %q", "Hi world", got)
	}
}

func TestStickyGoalColVerticalMotion(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	b := NewBuffer()
	b.Insert("abcdefg\nhi\n12345678", now)
	// Place cursor at col 5 on row 0 ("abcde|fg")
	b.SetCursor(5, false)
	if !b.MoveVertical(1, 20, text.WidthUnicode2027, false) {
		t.Fatal("expected move down to short line")
	}
	// On "hi", cursor clamps to end (index 10 = after 'i')
	if got := b.Slice(8, b.Cursor()); got != "hi" {
		t.Fatalf("expected end of short line, got %q", got)
	}
	// Move down again: sticky goalCol=5 should land after "12345"
	if !b.MoveVertical(1, 20, text.WidthUnicode2027, false) {
		t.Fatal("expected move down to row 2")
	}
	if got := b.Slice(11, b.Cursor()); got != "12345" {
		t.Fatalf("expected sticky col 5 -> %q, got %q", "12345", got)
	}
}

func TestCJKWordNavSelectionAndCoalescedUndoRedo(t *testing.T) {
	t0 := time.Unix(1_700_000_000, 0)
	b := NewBuffer()
	// Rapid single-char inserts coalesce into one undo snapshot (within 450ms).
	b.Insert("a", t0)
	b.Insert("b", t0.Add(50*time.Millisecond))
	b.Insert("c", t0.Add(100*time.Millisecond))
	// Separate burst after >450ms creates a second snapshot.
	b.Insert(" ", t0.Add(time.Second))
	b.Insert("中", t0.Add(1050*time.Millisecond))
	b.Insert("文", t0.Add(1100*time.Millisecond))

	if got := b.Text(); got != "abc 中文" {
		t.Fatalf("got %q", got)
	}
	if !b.Undo() {
		t.Fatal("expected first undo")
	}
	if got := b.Text(); got != "abc " {
		t.Fatalf("expected coalesced word undo to %q, got %q", "abc ", got)
	}
	if !b.Redo() || b.Text() != "abc 中文" {
		t.Fatalf("expected redo back to %q, got %q", "abc 中文", b.Text())
	}

	// Word left deletes CJK run as a single word unit.
	b.DeleteWordLeft(t0.Add(2 * time.Second))
	if got := b.Text(); got != "abc " {
		t.Fatalf("after DeleteWordLeft got %q", got)
	}

	// Selection replace.
	b.SelectAll()
	if !b.HasSelection() || b.SelectedText() != "abc " {
		t.Fatalf("unexpected selection %q", b.SelectedText())
	}
	b.Insert("ok", t0.Add(3*time.Second))
	if got := b.Text(); got != "ok" || b.HasSelection() {
		t.Fatalf("expected %q without selection, got %q sel=%v", "ok", got, b.HasSelection())
	}
}

func TestLayoutMemoization(t *testing.T) {
	b := NewBuffer()
	b.SetText("alpha beta gamma")
	l1 := b.Layout(8, text.WidthUnicode2027)
	l2 := b.Layout(8, text.WidthUnicode2027)
	if len(l1.Rows) < 2 || len(l1.Rows) != len(l2.Rows) {
		t.Fatalf("expected wrapped cached rows, got %d / %d", len(l1.Rows), len(l2.Rows))
	}
	if &l1.Rows[0] != &l2.Rows[0] {
		t.Fatal("expected memoized Layout slice reuse on unchanged state")
	}
}

func TestSlashAndAtFileProviders(t *testing.T) {
	cmds := []SlashCommand{
		{Name: "/help", Description: "帮助"},
		{Name: "/theme", Description: "主题"},
		{Name: "/settings", Description: "设置"},
	}
	sp := &SlashProvider{Commands: func() []SlashCommand { return cmds }}
	fp := &AtFileProvider{Files: func() []string {
		return []string{"pkg/tui/render/diff.go", "pkg/tui/diffview/diffview.go", "README.md"}
	}, Limit: 5}
	chain := ChainProvider{sp, fp}

	b := NewBuffer()
	// Prefix match
	b.SetText("/th")
	m, p := chain.Match(b)
	if m == nil || p != sp || m.Items[0].Label != "/theme" {
		t.Fatalf("expected /theme prefix match, got %+v", m)
	}
	// Substring fallback when no prefix matches
	b.SetText("/eme")
	m, _ = chain.Match(b)
	if m == nil || m.Items[0].Label != "/theme" {
		t.Fatalf("expected /theme substring fallback, got %+v", m)
	}
	// Reject file path containing another slash
	b.SetText("/usr/bin")
	if m, _ := chain.Match(b); m != nil {
		t.Fatalf("expected nil for path /usr/bin, got %+v", m)
	}
	// Tab replaces in place; Enter returns Submit
	b.SetText("/se")
	m, _ = chain.Match(b)
	res := sp.Apply(b, m, m.Items[0], ApplyTab)
	if !res.Handled || res.Submit != "" || b.Text() != "/settings" {
		t.Fatalf("unexpected Tab apply: res=%+v text=%q", res, b.Text())
	}
	m, _ = chain.Match(b)
	res = sp.Apply(b, m, m.Items[0], ApplyEnter)
	if res.Submit != "/settings" {
		t.Fatalf("expected Submit=/settings, got %+v", res)
	}

	// @file ignores email addresses
	b.SetText("mail foo@bar.com")
	if m, _ := chain.Match(b); m != nil {
		t.Fatalf("expected email to be ignored, got %+v", m)
	}
	// @file ranks basename matches and appends trailing space on Apply
	b.SetText("check @diff")
	m, p = chain.Match(b)
	if m == nil || p != fp || len(m.Items) < 2 {
		t.Fatalf("expected >=2 @file matches, got %+v", m)
	}
	if m.Items[0].Label != "@pkg/tui/render/diff.go" {
		t.Fatalf("expected basename-first @pkg/tui/render/diff.go, got %q", m.Items[0].Label)
	}
	fp.Apply(b, m, m.Items[0], ApplyTab)
	if got := b.Text(); got != "check @pkg/tui/render/diff.go " {
		t.Fatalf("expected trailing space after @file apply, got %q", got)
	}
}
