package diffview

import (
	"strings"
	"testing"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/text"
	"cobo.local/agent/pkg/tui/theme"
)

func TestComputeLCSAndInlineSpan(t *testing.T) {
	oldSrc := "line1\n\tKittyKeys: true,\nline3\nline4\nline5\nline6\nline7\nline8\noldTail\n"
	newSrc := "line1\n\tKittyKeys: false,\nline3\nline4\nline5\nline6\nline7\nline8\nnewTail\n"
	d := Compute("term.go", oldSrc, newSrc, false)
	if d.Added != 2 || d.Removed != 2 {
		t.Fatalf("expected +2 -2, got +%d -%d", d.Added, d.Removed)
	}
	if len(d.Hunks) != 2 {
		t.Fatalf("expected 2 separated hunks, got %d", len(d.Hunks))
	}
	var delLine, addLine Line
	for _, ln := range d.Hunks[0].Lines {
		if ln.Kind == LineDel {
			delLine = ln
		} else if ln.Kind == LineAdd {
			addLine = ln
		}
	}
	delGs := text.Graphemes(delLine.Text)
	addGs := text.Graphemes(addLine.Text)
	if got := strings.Join(delGs[delLine.Changed.Start:delLine.Changed.End], ""); got != "tru" {
		t.Fatalf("unexpected del inline span %+v -> %q", delLine.Changed, got)
	}
	if got := strings.Join(addGs[addLine.Changed.Start:addLine.Changed.End], ""); got != "fals" {
		t.Fatalf("unexpected add inline span %+v -> %q", addLine.Changed, got)
	}
}

func TestComputeCreate(t *testing.T) {
	d := Compute("new.go", "ignored", "package main\nfunc main() {}\n", true)
	if d.Added != 2 || d.Removed != 0 {
		t.Fatalf("got +%d -%d", d.Added, d.Removed)
	}
	if len(d.Hunks) != 1 || len(d.Hunks[0].Lines) != 2 {
		t.Fatalf("unexpected hunks: %+v", d.Hunks)
	}
}

func TestParseUnified(t *testing.T) {
	raw := `--- a/foo.go
+++ b/foo.go
@@ -10,3 +10,4 @@
 keep
-oldVal
+newVal
+extra
`
	ds := ParseUnified(raw)
	if len(ds) != 1 {
		t.Fatalf("expected 1 parsed diff, got %d", len(ds))
	}
	d := ds[0]
	if d.Path != "foo.go" || d.Added != 2 || d.Removed != 1 {
		t.Fatalf("got path=%q +%d -%d", d.Path, d.Added, d.Removed)
	}
	if len(d.Hunks) != 1 {
		t.Fatalf("expected 1 hunk, got %d", len(d.Hunks))
	}
}

func TestUnifiedCapAndSplitPaintClipping(t *testing.T) {
	oldSrc := "a\nb\nc\nd\ne\nf\ng\n"
	newSrc := "a\nb\nC_very_long_changed_identifier_line\nd\ne\nf\nG_changed\n"
	d := Compute("x.go", oldSrc, newSrc, false)

	urows, omitted := d.UnifiedRows(3)
	if len(urows) != 3 || omitted <= 0 {
		t.Fatalf("expected capped 3 rows with omitted>0, got len=%d omitted=%d", len(urows), omitted)
	}

	srows := d.SplitRows()
	if len(srows) == 0 {
		t.Fatal("expected split rows")
	}

	pool := text.NewGraphemePool()
	buf := buffer.New(40, len(srows)+2, pool)
	th := theme.Default(false)
	for i, sr := range srows {
		PaintSplitRow(buf, 0, i, 40, sr, th)
	}
	// Very narrow width must not panic.
	PaintSplitRow(buf, 0, 0, 8, srows[0], th)
	PaintUnifiedRow(buf, 0, 0, 0, urows[0], th)

	// Verify tab-indented inline span highlights bold cells on PaintUnifiedRow.
	td := Compute("t.go", "\tfoo := 1\n", "\tfoo := 2\n", false)
	trows, _ := td.UnifiedRows(0)
	tbuf := buffer.New(40, 4, pool)
	for i, ur := range trows {
		PaintUnifiedRow(tbuf, 0, i, 40, ur, th)
	}
	foundBold := false
	for x := 0; x < 40; x++ {
		if tbuf.CellAt(x, 0).Attr&buffer.AttrBold != 0 {
			foundBold = true
			break
		}
	}
	if !foundBold {
		t.Fatal("expected inline changed span to highlight bold on tab-indented line")
	}
}
