package widget_test

import (
	"fmt"
	stdimage "image"
	stdcolor "image/color"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type varItem struct {
	id   int
	text string
	h    int
}

type varRenderer struct{}

func (varRenderer) Measure(it varItem, _ int, _ *ui.MeasureCtx) int { return max(1, it.h) }
func (varRenderer) Paint(it varItem, _ int, r buffer.Rect, st widget.ItemState, ctx *ui.PaintCtx) {
	fg := ctx.Theme.TextPrimary
	if st.Selected {
		ctx.Buf.FillRect(r, ctx.Theme.Selected)
		fg = ctx.Theme.Accent
	}
	ctx.Buf.DrawTextTrunc(r.X, r.Y, r.W, it.text, fg, color.None, 0)
}
func (varRenderer) OnClick(_ varItem, _ int, _ uint32, _ *ui.EventCtx) {}

func TestFuzzyMatchScoringAndRanking(t *testing.T) {
	s1, pos1, ok1 := widget.FuzzyMatch("cp", "CommandPalette")
	s2, _, ok2 := widget.FuzzyMatch("cp", "accent_padding")
	if !ok1 || !ok2 || len(pos1) != 2 {
		t.Fatalf("expected both matches: ok1=%v pos1=%v ok2=%v", ok1, pos1, ok2)
	}
	if s1 <= s2 {
		t.Fatalf("expected camelCase initial match CommandPalette (%d) > mid-word match (%d)", s1, s2)
	}
	if _, _, ok := widget.FuzzyMatch("xyz", "CommandPalette"); ok {
		t.Fatal("unexpected match for non-subsequence")
	}
}

func TestVirtualListVariableHeightsUpdateAndTailSticky(t *testing.T) {
	vl := widget.NewVirtualList[varItem, int](varRenderer{})
	vl.SetTailSticky(true)
	items := make([]varItem, 20)
	for i := range items {
		items[i] = varItem{id: i, text: fmt.Sprintf("item-%02d", i), h: 1 + (i % 3)}
	}
	vl.SetItems(items, func(it varItem) int { return it.id })

	rt := ui.NewRuntime(ui.VStack(vl.Node().Flex(1)), theme.Builtins[0])
	h := testkit.New(40, 8, rt, theme.Builtins[0], nil)
	if !vl.AtBottom() {
		t.Fatal("expected TailSticky list anchored at bottom initially")
	}
	origTotal := vl.TotalRows()
	vl.UpdateItem(19, varItem{id: 19, text: "item-19-grown", h: 5})
	if vl.TotalRows() != origTotal+(5-(1+19%3)) {
		t.Fatalf("UpdateItem failed Fenwick total update: got %d orig %d", vl.TotalRows(), origTotal)
	}

	// Scroll up and append -> increments Unread and displays jump pill.
	vl.ScrollBy(-6)
	vl.Append(varItem{id: 20, text: "item-20", h: 2}, varItem{id: 21, text: "item-21", h: 1})
	h.Render()
	if vl.AtBottom() || vl.Unread() == 0 {
		t.Fatalf("expected scrolled-up unread count > 0, atBottom=%v unread=%d", vl.AtBottom(), vl.Unread())
	}
	if !strings.Contains(h.PlainText(), "New +") {
		t.Fatalf("expected localized jump pill in output:\n%s", h.PlainText())
	}
	if !vl.ScrollToKey(5, widget.AlignTop) {
		t.Fatal("ScrollToKey(5) failed")
	}
}

func BenchmarkVirtualList100K(b *testing.B) {
	const n = 100_000
	items := make([]varItem, n)
	for i := range n {
		items[i] = varItem{id: i, text: "line", h: 1 + (i & 3)}
	}
	vl := widget.NewVirtualList[varItem, int](varRenderer{})
	vl.SetItems(items, func(it varItem) int { return it.id })
	rt := ui.NewRuntime(ui.VStack(vl.Node().Flex(1)), theme.Builtins[0])
	_ = testkit.New(80, 30, rt, theme.Builtins[0], nil)

	b.ResetTimer()
	for i := range b.N {
		idx := (i * 7919) % n
		vl.UpdateItem(idx, varItem{id: idx, text: "line", h: 1 + ((i + 1) & 3)})
		vl.ScrollToIndex(idx, widget.AlignCenter)
	}
}

func TestSplitPaneInputsTableTreeAndDevViews(t *testing.T) {
	// SplitPane pointer drag resize.
	sp := widget.NewSplitPane(false, widget.Text("Left").Node(), widget.Text("Right").Node(), 0.5)
	rtSP := ui.NewRuntime(sp.Node(), theme.Builtins[0])
	hSP := testkit.New(40, 6, rtSP, theme.Builtins[0], nil)
	hb := sp.Handle().Bounds()
	hSP.Drag(hb.X, hb.Y, 10, hb.Y)
	if sp.Ratio() >= 0.45 {
		t.Fatalf("expected SplitPane ratio shrunk after dragging left, got %v", sp.Ratio())
	}

	// Button, TextInput, Checkbox, Switch, RadioGroup.
	clicked := 0
	btn := widget.Button("Run", func() { clicked++ }).Primary().Node()
	ti := widget.NewTextInput()
	ti.Secret = true
	ti.SetError("required")
	chk := state.New(false)
	sw := state.New(false)
	rad := state.New("a")
	form := widget.VStack(
		btn,
		ti.Node(),
		widget.Checkbox("Agree", chk),
		widget.Switch("Glass", sw),
		widget.RadioGroup([]widget.RadioOption[string]{{Value: "a", Label: "Alpha"}, {Value: "b", Label: "Beta"}}, rad),
	)
	rtIn := ui.NewRuntime(form, theme.Builtins[0])
	hIn := testkit.New(40, 14, rtIn, theme.Builtins[0], nil)
	hIn.Click(btn.Bounds().X+1, btn.Bounds().Y)
	if clicked != 1 {
		t.Fatalf("expected Button click count 1, got %d", clicked)
	}
	rtIn.Focus().Focus(ti.Node(), hIn.Now)
	hIn.Type("sk-123")
	if ti.Value() != "sk-123" || strings.Contains(hIn.PlainText(), "sk-123") {
		t.Fatalf("secret TextInput should mask value: val=%q", ti.Value())
	}
	if !hIn.Cursor().Visible {
		t.Fatal("expected visible IME cursor on focused TextInput")
	}

	// Table sorting.
	type row struct {
		name string
		val  int
	}
	tb := widget.NewTable([]widget.TableColumn[row]{
		{Title: "Name", Flex: 1, Cell: func(r row) string { return r.name }},
		{Title: "Val", Width: 8, Align: layout.AlignEnd, Cell: func(r row) string { return fmt.Sprintf("%d", r.val) }, SortLess: func(a, b row) bool { return a.val < b.val }},
	})
	tb.SetRows([]row{{"b", 20}, {"a", 5}, {"c", 12}}, func(r row) string { return r.name })
	tb.SortBy(1)
	if tb.Rows()[0].val != 5 || tb.Rows()[2].val != 20 {
		t.Fatalf("ascending Table sort failed: %+v", tb.Rows())
	}
	tb.SortBy(1)
	if tb.Rows()[0].val != 20 {
		t.Fatalf("descending Table sort failed: %+v", tb.Rows())
	}

	// Tree expand/collapse via keyboard.
	tr := widget.NewTree[string]()
	rootNode := &widget.TreeNode[string]{
		ID: "pkg", Label: "pkg",
		Children: []*widget.TreeNode[string]{{ID: "ui", Label: "ui"}},
	}
	tr.SetRoots([]*widget.TreeNode[string]{rootNode})
	rtTr := ui.NewRuntime(tr.Node(), theme.Builtins[0])
	hTr := testkit.New(30, 6, rtTr, theme.Builtins[0], nil)
	rtTr.Focus().Focus(tr.Node(), hTr.Now)
	if tr.VisibleCount() != 1 {
		t.Fatalf("expected 1 collapsed row, got %d", tr.VisibleCount())
	}
	hTr.Press(input.KeyEvent{Code: input.KeyRight})
	if tr.VisibleCount() != 2 {
		t.Fatalf("expected 2 expanded rows after Right, got %d", tr.VisibleCount())
	}

	// CodeView LSP curly underline diagnostics.
	cv := widget.NewCodeView("func bad() { x := 1 }", "go")
	cv.SetDiagnostics([]widget.Diagnostic{{Line: 1, Col: 5, EndCol: 8, Severity: widget.ToneDanger, Message: "err"}})
	rtCV := ui.NewRuntime(cv.Node(), theme.Builtins[0])
	hCV := testkit.New(40, 4, rtCV, theme.Builtins[0], nil)
	// Gutter for 1 line is "1  " (width 3), so col 5 is screen X=8.
	cell := hCV.Cell(8, 0)
	if cell.Attr&buffer.AttrCurlUnderline == 0 || cell.ULColor != theme.Builtins[0].Danger {
		t.Fatalf("expected curly underline + Danger ULColor on diagnostic cell, got %+v", cell)
	}

	// DiffView hunk navigation.
	oldSrc := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n"
	newSrc := "1x\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12y\n"
	dv := widget.NewDiffView(diffview.Compute("a.go", oldSrc, newSrc, false), false)
	if !dv.NextHunk() || dv.ScrollOffset() == 0 {
		t.Fatalf("expected NextHunk jump, off=%d", dv.ScrollOffset())
	}

	// LogViewer regex search.
	lv := widget.NewLogViewer(false)
	lv.SetLines([]string{"info start", "\x1b[31mERR-404\x1b[0m missing", "ok done", "ERR-500 boom"})
	if err := lv.Search(`ERR-\d+`, true); err != nil {
		t.Fatal(err)
	}
	if lv.MatchCount() != 2 || lv.CurrentMatch() != 1 || lv.NextMatch() != 3 {
		t.Fatalf("LogViewer regex search mismatch: count=%d cur=%d", lv.MatchCount(), lv.CurrentMatch())
	}

	// MarkdownView & ImageView render cleanly.
	mv := widget.NewMarkdownView("> [!TIP]\n> Fast TUI\n")
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, 4, 2))
	img.SetNRGBA(0, 0, stdcolor.NRGBA{R: 20, G: 220, B: 140, A: 255})
	iv := widget.NewImageView(img)
	rtDev := ui.NewRuntime(widget.VStack(mv.Node().Height(layout.Px(4)), iv.Node().Height(layout.Px(2))), theme.Builtins[0])
	hDev := testkit.New(40, 8, rtDev, theme.Builtins[0], nil)
	if !strings.Contains(hDev.PlainText(), "TIP") {
		t.Fatalf("MarkdownView missing callout TIP:\n%s", hDev.PlainText())
	}

	// OpenConfirmDialog & OpenListDialog.
	rtOv := ui.NewRuntime(widget.Text("base").Node(), theme.Builtins[0])
	rtOv.SetLocale(i18n.EnUS)
	hOv := testkit.New(70, 20, rtOv, theme.Builtins[0], nil)
	picked := ""
	widget.OpenListDialog(rtOv, "Pick Provider", []string{"Anthropic", "DeepSeek", "OpenAI"}, func(s string) string { return s }, func(s string) { picked = s })
	hOv.Render()
	hOv.Type("dsk")
	hOv.Press(input.KeyEvent{Code: input.KeyEnter})
	if picked != "DeepSeek" {
		t.Fatalf("expected fuzzy pick DeepSeek, got %q", picked)
	}
	cancelled := false
	widget.OpenConfirmDialog(rtOv, "Delete?", "Are you sure?", nil, func() { cancelled = true })
	hOv.Render()
	hOv.Press(input.KeyEvent{Code: input.KeyEscape})
	if !cancelled {
		t.Fatal("expected Esc to cancel OpenConfirmDialog")
	}
}

func TestBrandMarkAndAutoFadeScrollbar(t *testing.T) {
	w, h := widget.MeasureBrandMark("COBO")
	if h != 3 || w != 22 {
		t.Fatalf("expected 22x3 BrandMark for COBO, got %dx%d", w, h)
	}
	bm := widget.BrandMark("COBO")
	vl := widget.NewVirtualList[varItem, int](varRenderer{})
	vl.SetTailSticky(true)
	rows := make([]varItem, 60)
	for i := range rows {
		rows[i] = varItem{id: i, text: fmt.Sprintf("line %02d", i), h: 1}
	}
	vl.SetItems(rows, func(it varItem) int { return it.id })

	root := widget.VStack(bm, vl.Node().Flex(1))
	rt := ui.NewRuntime(root, theme.Builtins[0])
	th := testkit.New(60, 16, rt, theme.Builtins[0], nil)
	th.Render()

	if !strings.Contains(th.PlainText(), "▄▀▀▀") {
		t.Fatalf("expected geometric BrandMark output:\n%s", th.PlainText())
	}
	// At rest at bottom, VirtualList auto-fade scrollbar must incur zero idle ticks.
	if vl.NeedsTick(th.Now) {
		t.Fatal("expected VirtualList NeedsTick=false when idle at bottom")
	}
	// Scrolling up wakes the auto-fade scrollbar and reports ScrollProgress < 1.
	vl.ScrollBy(-15)
	th.Render()
	prog := vl.ScrollProgress()
	if prog < 0 || prog >= 1 {
		t.Fatalf("unexpected ScrollProgress while scrolled up: %v", prog)
	}
	if !strings.Contains(th.PlainText(), "▕") {
		t.Fatalf("expected slender '▕' scrollbar thumb while scrolled:\n%s", th.PlainText())
	}
}

func TestDiffCardAdaptiveModeToggleAndHorizontalPan(t *testing.T) {
	// Long lines (>44 cols) auto-select Unified inside a 102-col Swiss frame (Scheme A).
	longOld := "    // InputSummary is the first-arg visible in the tool header before backfill.\n    InputSummary string\n"
	longNew := "    // InputSummary seeds the tool header's Input slot and supports ultra_long_identifier_for_horizontal_panning_TAIL.\n    InputSummary string\n"
	dLong := diffview.Compute("internal/tui/model.go", longOld, longNew, false)

	dc := widget.NewDiffCard(dLong)
	rt := ui.NewRuntime(widget.VStack(dc.Node()), theme.Builtins[0])
	rt.SetLocale(i18n.EnUS)
	h := testkit.New(102, 12, rt, theme.Builtins[0], nil)
	h.Render()
	plain := h.PlainText()
	if !strings.Contains(plain, "Edit") || !strings.Contains(plain, "internal/tui/model.go") {
		t.Fatalf("expected DiffCard header with Edit + path:\n%s", plain)
	}
	if !strings.Contains(plain, " unified ") {
		t.Fatalf("expected long-line DiffCard in Auto mode to pick unified chip:\n%s", plain)
	}
	if !strings.Contains(plain, "▸") {
		t.Fatalf("expected overflowing line to show crisp right chevron ▸:\n%s", plain)
	}

	// Horizontal trackpad swipe pans right, reveals TAIL, shows reset pill and Vernier bar.
	for range 4 {
		h.App.Dispatch(input.MouseEvent{Kind: input.MouseWheelRight, X: 20, Y: 2}, h.Now)
	}
	h.Render()
	if dc.ScrollX() == 0 {
		t.Fatal("expected horizontal wheel swipe to advance DiffCard ScrollX")
	}
	panned := h.PlainText()
	if !strings.Contains(panned, "TAIL") || !strings.Contains(panned, "◂") {
		t.Fatalf("expected panned DiffCard to reveal TAIL and ◂ indicator:\n%s", panned)
	}

	// Clicking the header " unified " pill flips into Split mode and resets pan cleanly.
	headerLine := h.Lines()[0]
	pillX := strings.Index(headerLine, " unified ")
	if pillX < 0 {
		t.Fatalf("could not locate unified toggle pill in header %q", headerLine)
	}
	h.Click(pillX+2, 0)
	if dc.Mode() != widget.DiffModeSplit || !strings.Contains(h.Lines()[0], " split ") {
		t.Fatalf("expected clicking unified pill to toggle DiffModeSplit, mode=%v hdr=%q", dc.Mode(), h.Lines()[0])
	}

	// Short lines (<=40 cols) auto-select Split side-by-side inside a 102-col frame.
	shortDiff := diffview.Compute("calc.go", "return a - b\n", "return a + b\n", false)
	dcShort := widget.NewDiffCard(shortDiff)
	rtShort := ui.NewRuntime(widget.VStack(dcShort.Node()), theme.Builtins[0])
	rtShort.SetLocale(i18n.EnUS)
	hShort := testkit.New(102, 8, rtShort, theme.Builtins[0], nil)
	hShort.Render()
	if !strings.Contains(hShort.PlainText(), " split ") {
		t.Fatalf("expected short-line DiffCard in Auto mode to pick split:\n%s", hShort.PlainText())
	}

	// DiffView horizontal panning via Shift+wheel and ResetPan.
	dv := widget.NewDiffView(dLong, true)
	rtDV := ui.NewRuntime(dv.Node(), theme.Builtins[0])
	hDV := testkit.New(90, 6, rtDV, theme.Builtins[0], nil)
	hDV.Render()
	hDV.App.Dispatch(input.MouseEvent{Kind: input.MouseWheelDown, Mod: input.ModShift, X: 10, Y: 1}, hDV.Now)
	if dv.ScrollX() == 0 {
		t.Fatal("expected Shift+wheel on DiffView to pan horizontally")
	}
	if !dv.ResetPan() || dv.ScrollX() != 0 {
		t.Fatalf("expected ResetPan to snap ScrollX back to 0, got %d", dv.ScrollX())
	}
}
