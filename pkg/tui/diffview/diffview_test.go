package diffview

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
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
	if len(delLine.Spans) != 1 || delLine.Spans[0] != delLine.Changed {
		t.Fatalf("expected single del span matching Changed, got %+v vs %+v", delLine.Spans, delLine.Changed)
	}
	if len(addLine.Spans) != 1 || addLine.Spans[0] != addLine.Changed {
		t.Fatalf("expected single add span matching Changed, got %+v vs %+v", addLine.Spans, addLine.Changed)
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

func TestMyersMatchesExactDPLCS(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	dpEditDist := func(a, b []uint32) int {
		n, m := len(a), len(b)
		dp := make([]int, m+1)
		for i := n - 1; i >= 0; i-- {
			prev := 0
			for j := m - 1; j >= 0; j-- {
				cur := dp[j]
				if a[i] == b[j] {
					dp[j] = prev + 1
				} else if dp[j+1] > dp[j] {
					dp[j] = dp[j+1]
				}
				prev = cur
			}
		}
		return (n - dp[0]) + (m - dp[0])
	}

	for trial := range 1500 {
		alpha := 2 + trial%5
		n := rng.Intn(28)
		m := rng.Intn(28)
		a := make([]uint32, n)
		b := make([]uint32, m)
		for i := range a {
			a[i] = uint32(rng.Intn(alpha))
		}
		for j := range b {
			b[j] = uint32(rng.Intn(alpha))
		}

		var recA, recB []uint32
		edits := 0
		var sc myersScratch
		myersCompare(a, b, 0, 0, &sc, func(kind LineKind, oi, ni int) {
			switch kind {
			case LineContext:
				if a[oi] != b[ni] {
					t.Fatalf("trial %d: mismatched context a[%d]=%d b[%d]=%d", trial, oi, a[oi], ni, b[ni])
				}
				recA = append(recA, a[oi])
				recB = append(recB, b[ni])
			case LineDel:
				recA = append(recA, a[oi])
				edits++
			case LineAdd:
				recB = append(recB, b[ni])
				edits++
			}
		})
		if len(recA) != len(a) || len(recB) != len(b) {
			t.Fatalf("trial %d: reconstructed lengths mismatch (%d!=%d, %d!=%d)", trial, len(recA), len(a), len(recB), len(b))
		}
		for i := range a {
			if recA[i] != a[i] {
				t.Fatalf("trial %d: recA[%d]=%d != %d", trial, i, recA[i], a[i])
			}
		}
		for j := range b {
			if recB[j] != b[j] {
				t.Fatalf("trial %d: recB[%d]=%d != %d", trial, j, recB[j], b[j])
			}
		}
		want := dpEditDist(a, b)
		if edits != want {
			t.Fatalf("trial %d (n=%d m=%d alpha=%d): edits=%d want=%d a=%v b=%v", trial, n, m, alpha, edits, want, a, b)
		}
	}
}

func make10KLineFixture(numLines, numEdits int, repeated bool) (string, string) {
	oldLines := make([]string, numLines)
	newLines := make([]string, 0, numLines+numEdits/2)
	for i := range numLines {
		if repeated {
			oldLines[i] = fmt.Sprintf("\tvalue := compute(item_%d, %d)", i%17, i%29)
		} else {
			oldLines[i] = fmt.Sprintf("func handler_%05d(ctx context.Context) error { return run(%d) }", i, i)
		}
	}
	step := max(1, numLines/numEdits)
	for i := range numLines {
		if i > 0 && i%step == 0 && i/step <= numEdits {
			switch (i / step) % 3 {
			case 0: // modify line
				newLines = append(newLines, oldLines[i]+" // updated")
			case 1: // delete line
				continue
			case 2: // insert extra line after keeping original
				newLines = append(newLines, oldLines[i])
				newLines = append(newLines, fmt.Sprintf("\t// inserted marker %d", i))
			}
		} else {
			newLines = append(newLines, oldLines[i])
		}
	}
	return strings.Join(oldLines, "\n") + "\n", strings.Join(newLines, "\n") + "\n"
}

func TestLarge10KLineDiffAccuracy(t *testing.T) {
	// Unique-line 10,000-line file with 210 edits (70 modify, 70 delete, 70 insert).
	oldSrc, newSrc := make10KLineFixture(10_000, 210, false)
	d := Compute("big.go", oldSrc, newSrc, false)
	// Exact edits: 70 modifies (+70/-70) + 70 deletes (-70) + 70 inserts (+70) = +140 -140.
	if d.Added != 140 || d.Removed != 140 {
		t.Fatalf("10K unique diff degenerated or inaccurate: got +%d -%d (want +140 -140)", d.Added, d.Removed)
	}
	if len(d.Hunks) != 210 {
		t.Fatalf("expected 210 compact hunks, got %d", len(d.Hunks))
	}

	// Verify full reconstruction using diffOps directly.
	ops := diffOps(splitLines(oldSrc), splitLines(newSrc))
	var gotOld, gotNew []string
	for _, op := range ops {
		if op.Kind == LineContext || op.Kind == LineDel {
			gotOld = append(gotOld, op.Text)
		}
		if op.Kind == LineContext || op.Kind == LineAdd {
			gotNew = append(gotNew, op.Text)
		}
	}
	if strings.Join(gotOld, "\n")+"\n" != oldSrc {
		t.Fatal("10K diff old reconstruction mismatch")
	}
	if strings.Join(gotNew, "\n")+"\n" != newSrc {
		t.Fatal("10K diff new reconstruction mismatch")
	}

	// Repeated-line 10,000-line file (zero globally unique lines!) with 150 edits.
	oldRep, newRep := make10KLineFixture(10_000, 150, true)
	dr := Compute("rep.go", oldRep, newRep, false)
	// Must NOT collapse into full-file delete+add (+10000 -10000).
	if dr.Added != 100 || dr.Removed != 100 {
		t.Fatalf("10K repeated diff inaccurate: got +%d -%d (want +100 -100)", dr.Added, dr.Removed)
	}
}

func TestMultiSpanInlineHighlights(t *testing.T) {
	oldSrc := "call(oldFirst, sharedMiddle, oldSecond)\n"
	newSrc := "call(newFirst, sharedMiddle, newSecond)\n"
	d := Compute("multi.go", oldSrc, newSrc, false)
	if len(d.Hunks) != 1 || len(d.Hunks[0].Lines) != 2 {
		t.Fatalf("unexpected hunks: %+v", d.Hunks)
	}
	delLn := d.Hunks[0].Lines[0]
	addLn := d.Hunks[0].Lines[1]
	if len(delLn.Spans) != 2 || len(addLn.Spans) != 2 {
		t.Fatalf("expected 2 disjoint inline spans per line, got del=%+v add=%+v", delLn.Spans, addLn.Spans)
	}

	extract := func(s string, spans []Span) []string {
		gs := text.Graphemes(s)
		out := make([]string, len(spans))
		for i, sp := range spans {
			out[i] = strings.Join(gs[sp.Start:sp.End], "")
		}
		return out
	}
	delTexts := extract(delLn.Text, delLn.Spans)
	addTexts := extract(addLn.Text, addLn.Spans)
	if delTexts[0] != "old" || delTexts[1] != "old" {
		t.Fatalf("unexpected del multi-spans: %v (%+v)", delTexts, delLn.Spans)
	}
	if addTexts[0] != "new" || addTexts[1] != "new" {
		t.Fatalf("unexpected add multi-spans: %v (%+v)", addTexts, addLn.Spans)
	}
	// Enclosing Changed span covers both disjoint edits.
	if delLn.Changed.Start != delLn.Spans[0].Start || delLn.Changed.End != delLn.Spans[1].End {
		t.Fatalf("expected enclosing Changed %+v to match %+v", delLn.Changed, delLn.Spans)
	}

	// Unrelated lines remain calm (no spurious full-line highlight).
	unrel := Compute("u.txt", "alpha beta gamma\n", "12345 67890 zzzzz\n", false)
	if len(unrel.Hunks[0].Lines[0].Spans) != 0 || unrel.Hunks[0].Lines[0].Changed != (Span{}) {
		t.Fatalf("expected no spans for unrelated lines, got %+v", unrel.Hunks[0].Lines[0])
	}
}

func TestSyntaxTintedDiffPainting(t *testing.T) {
	oldSrc := "func count() int {\n\treturn 42 // old\n}\n"
	newSrc := "func count() int {\n\treturn 99 // new\n}\n"
	d := Compute("pkg/math.go", oldSrc, newSrc, false)

	urows, _ := d.UnifiedRows(0)
	if len(urows) == 0 || urows[0].Lang != "pkg/math.go" {
		t.Fatalf("expected UnifiedRow.Lang auto-populated from d.Path, got %+v", urows)
	}

	srows := d.SplitRows()
	if len(srows) == 0 || srows[0].Lang != "pkg/math.go" {
		t.Fatalf("expected SplitRow.Lang auto-populated from d.Path, got %+v", srows)
	}

	pool := text.NewGraphemePool()
	th := theme.Default(false)

	// Paint unified rows and verify:
	// 1. Deleted/added syntax tokens produce distinct foreground colors (not monolithic DiffAddFG/DiffDelFG).
	// 2. Changed numeric inline span gets intensified background + AttrBold.
	ubuf := buffer.New(60, len(urows), pool)
	delRowIdx, addRowIdx := -1, -1
	for i, ur := range urows {
		PaintUnifiedRow(ubuf, 0, i, 60, ur, th)
		if ur.Line.Kind == LineDel {
			delRowIdx = i
		} else if ur.Line.Kind == LineAdd {
			addRowIdx = i
		}
	}
	if delRowIdx < 0 || addRowIdx < 0 {
		t.Fatalf("missing del/add rows: del=%d add=%d", delRowIdx, addRowIdx)
	}

	distinctFG := func(y int, startX int) map[color.RGBA]bool {
		m := make(map[color.RGBA]bool)
		for x := startX; x < 50; x++ {
			c := ubuf.CellAt(x, y)
			if !c.FG.IsNone() && c.Text != " " && c.Text != "" {
				m[c.FG] = true
			}
		}
		return m
	}
	// Gutter(1) + space(1) + "+ "(2) = 4.
	if fgs := distinctFG(addRowIdx, 4); len(fgs) < 3 {
		t.Fatalf("expected syntax-tinted added row to have >=3 distinct token fg colors (keyword, number, comment), got %d: %+v", len(fgs), fgs)
	}
	if fgs := distinctFG(delRowIdx, 4); len(fgs) < 3 {
		t.Fatalf("expected syntax-tinted deleted row to have >=3 distinct token fg colors, got %d: %+v", len(fgs), fgs)
	}

	// Verify intensified inline span background differs from row DiffAddBG.
	foundIntensified := false
	for x := 4; x < 50; x++ {
		c := ubuf.CellAt(x, addRowIdx)
		if c.Attr&buffer.AttrBold != 0 && c.BG != th.DiffAddBG && !c.BG.IsNone() {
			foundIntensified = true
			break
		}
	}
	if !foundIntensified {
		t.Fatal("expected inline changed span to have intensified background distinct from DiffAddBG")
	}

	// Split row painting forwards Lang and renders distinct syntax colors on both panes.
	sbuf := buffer.New(100, len(srows), pool)
	for i, sr := range srows {
		PaintSplitRow(sbuf, 0, i, 100, sr, th)
	}
	leftFGs := make(map[color.RGBA]bool)
	rightFGs := make(map[color.RGBA]bool)
	half := (100 - 3) / 2
	for x := 4; x < half; x++ {
		c := sbuf.CellAt(x, 1)
		if !c.FG.IsNone() && c.Text != " " && c.Text != "" {
			leftFGs[c.FG] = true
		}
	}
	for x := half + 3 + 4; x < 100; x++ {
		c := sbuf.CellAt(x, 1)
		if !c.FG.IsNone() && c.Text != " " && c.Text != "" {
			rightFGs[c.FG] = true
		}
	}
	if len(leftFGs) < 3 || len(rightFGs) < 3 {
		t.Fatalf("expected syntax-tinted split panes >=3 colors each, got left=%d right=%d", len(leftFGs), len(rightFGs))
	}
}

func TestFindHunkRows(t *testing.T) {
	oldSrc := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n13\n14\n15\n"
	newSrc := "1\nTWO\n3\n4\n5\n6\n7\n8\nNINE\n10\n11\n12\n13\n14\nFIFTEEN\n"
	d := Compute("nums.txt", oldSrc, newSrc, false)
	if len(d.Hunks) != 3 {
		t.Fatalf("expected 3 hunks, got %d", len(d.Hunks))
	}

	urows, _ := d.UnifiedRows(0)
	uIdx := FindHunkRows(urows)
	if len(uIdx) != 3 {
		t.Fatalf("expected 3 unified hunk start indices, got %v", uIdx)
	}
	if uIdx[0] != 0 {
		t.Fatalf("expected first hunk at row 0, got %d", uIdx[0])
	}
	for k := 1; k < len(uIdx); k++ {
		if !urows[uIdx[k]-1].Sep || urows[uIdx[k]].Sep {
			t.Fatalf("expected hunk %d index %d immediately after separator", k, uIdx[k])
		}
	}

	srows := d.SplitRows()
	sIdx := FindSplitHunkRows(srows)
	if len(sIdx) != 3 {
		t.Fatalf("expected 3 split hunk start indices, got %v", sIdx)
	}
	for k := 1; k < len(sIdx); k++ {
		if !srows[sIdx[k]-1].Sep || srows[sIdx[k]].Sep {
			t.Fatalf("expected split hunk %d index %d immediately after separator", k, sIdx[k])
		}
	}

	// Unchanged diff has no changed hunks to jump to.
	same := Compute("same.go", "a\nb\nc\n", "a\nb\nc\n", false)
	sameU, _ := same.UnifiedRows(0)
	if got := FindHunkRows(sameU); len(got) != 0 {
		t.Fatalf("expected empty hunk indices for unchanged diff, got %v", got)
	}
	if got := FindSplitHunkRows(same.SplitRows()); len(got) != 0 {
		t.Fatalf("expected empty split hunk indices for unchanged diff, got %v", got)
	}
}

func TestPaintSplitRowMonotonicOldAndNewLineNumbers(t *testing.T) {
	oldSrc := "ctx1\nctx2\ndel3\nctx4\n"
	newSrc := "ins1\nins2\nctx1\nctx2\nadd5\nctx4\n"
	d := Compute("sample.go", oldSrc, newSrc, false)
	srows := d.SplitRows()
	pool := text.NewGraphemePool()
	buf := buffer.New(80, len(srows)+2, pool)
	th := theme.Default(false)
	for i, sr := range srows {
		PaintSplitRow(buf, 0, i, 80, sr, th)
	}
	lines := buf.PlainLines()
	// After 2 inserted lines on the right, ctx1 is OldLine=1 on the left and NewLine=3 on the right!
	foundCtx1 := false
	for _, line := range lines {
		if strings.Contains(line, "ctx1") {
			foundCtx1 = true
			if !strings.HasPrefix(strings.TrimSpace(line), "1") {
				t.Fatalf("expected left pane of ctx1 to show OldLine 1 (not NewLine 3): %q", line)
			}
			// Right pane after │ must show NewLine 3.
			parts := strings.Split(line, "│")
			if len(parts) < 2 || !strings.HasPrefix(strings.TrimSpace(parts[1]), "3") {
				t.Fatalf("expected right pane of ctx1 to show NewLine 3: %q", line)
			}
		}
	}
	if !foundCtx1 {
		t.Fatalf("expected ctx1 row in split diff:\n%s", strings.Join(lines, "\n"))
	}
}

func TestAntiConfettiGuardSuppressesRewrittenCommentsButKeepsSurgicalEdits(t *testing.T) {
	// Exact rewritten comment case: shares leading indent + "//" + stray stop-words.
	oldComment := strings.Join([]string{
		"    // InputSummary is the first-arg visible in the tool header.",
		`    // (e.g. "HelloWorld.java" for a Write call). Pulled from`,
		"    // JSON input by the upstream sink — the TUI never parses",
		"    InputSummary string",
	}, "\n") + "\n"
	newComment := strings.Join([]string{
		"    // InputSummary seeds the tool header's Input slot. The",
		"    // leaves it empty today — the input JSON hasn't streamed",
		"    // at tool_use start — so the header is backfilled later",
		"    // ToolSummaryMsg. Kept on the type so callers (and tests)",
		"    // already know a label can still seed it directly.",
		"    InputSummary string",
	}, "\n") + "\n"

	d := Compute("internal/tui/model.go", oldComment, newComment, false)
	for _, h := range d.Hunks {
		for _, ln := range h.Lines {
			if ln.Kind == LineContext {
				continue
			}
			if len(ln.Spans) > 0 {
				t.Fatalf("expected rewritten comment line %q to suppress confetti spans, got %+v", ln.Text, ln.Spans)
			}
		}
	}

	// Surgical edit on indented code MUST still highlight precisely.
	surg := Compute("internal/tui/model_test.go",
		"\tassert.Equal(t, \"internal/tui/model.go\", parts[0].Input)\n",
		"\tassert.Equal(t, \"internal/tui/model.go\", parts[1].Input)\n", false)
	if len(surg.Hunks[0].Lines[0].Spans) != 1 || len(surg.Hunks[0].Lines[1].Spans) != 1 {
		t.Fatalf("expected surgical index edit to retain 1 precise span, got del=%+v add=%+v",
			surg.Hunks[0].Lines[0].Spans, surg.Hunks[0].Lines[1].Spans)
	}
}

func TestStickyGutterHorizontalScrollAndChevrons(t *testing.T) {
	longLine := "    return fmt.Sprintf(\"prefix_%s_middle_%d_suffix_TAIL_END\", a, b)"
	d := Compute("pan.go", "    return old\n", longLine+"\n", false)
	if d.MaxChangedLineWidth(text.WidthUnicode2027) < 65 {
		t.Fatalf("expected MaxChangedLineWidth >= 65, got %d", d.MaxChangedLineWidth(text.WidthUnicode2027))
	}

	urows, _ := d.UnifiedRows(0)
	var addRow UnifiedRow
	for _, ur := range urows {
		if ur.Line.Kind == LineAdd {
			addRow = ur
			break
		}
	}

	pool := text.NewGraphemePool()
	th := theme.Default(false)

	// At scrollX=0 inside 32-col width: gutter "1 + ", right overflow ▸, no left ◂.
	buf0 := buffer.New(32, 1, pool)
	oL0, oR0 := PaintUnifiedRowAt(buf0, 0, 0, 32, addRow, th, 0)
	if oL0 || !oR0 {
		t.Fatalf("expected scrollX=0 overflowLeft=false overflowRight=true, got %v %v", oL0, oR0)
	}
	line0 := buf0.PlainLines()[0]
	if !strings.HasPrefix(line0, "1 + ") || !strings.HasSuffix(strings.TrimRight(line0, " "), "▸") {
		t.Fatalf("expected sticky gutter + right chevron at scrollX=0, got %q", line0)
	}

	// At scrollX=40: sticky gutter stays "1 +◂", tail "TAIL_END" becomes visible, no right ▸.
	buf40 := buffer.New(36, 1, pool)
	oL40, oR40 := PaintUnifiedRowAt(buf40, 0, 0, 36, addRow, th, 40)
	if !oL40 || oR40 {
		t.Fatalf("expected scrollX=40 overflowLeft=true overflowRight=false, got %v %v", oL40, oR40)
	}
	line40 := buf40.PlainLines()[0]
	if !strings.HasPrefix(line40, "1 + ◂") || !strings.Contains(line40, "TAIL_END") {
		t.Fatalf("expected sticky gutter with ◂ and revealed TAIL_END, got %q", line40)
	}

	// Wide CJK straddling scrollX boundary does not panic or corrupt columns.
	cjk := Compute("cjk.go", "a\n", "// 中文注释测试边界对齐OK\n", false)
	crows, _ := cjk.UnifiedRows(0)
	cbuf := buffer.New(20, 1, pool)
	PaintUnifiedRowAt(cbuf, 0, 0, 20, crows[1], th, 4) // splits a 2-col CJK glyph
}

func BenchmarkDiff10KLines(b *testing.B) {
	oldUnique, newUnique := make10KLineFixture(10_000, 210, false)
	oldRepeat, newRepeat := make10KLineFixture(10_000, 150, true)

	b.Run("Unique210Edits", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			d := Compute("bench.go", oldUnique, newUnique, false)
			if d.Added != 140 || d.Removed != 140 {
				b.Fatalf("unexpected diff +%d -%d", d.Added, d.Removed)
			}
		}
	})

	b.Run("Repeated150Edits", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			d := Compute("bench_rep.go", oldRepeat, newRepeat, false)
			if d.Added != 100 || d.Removed != 100 {
				b.Fatalf("unexpected diff +%d -%d", d.Added, d.Removed)
			}
		}
	})
}
