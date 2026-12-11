package widget_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/hitgrid"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type harnessRoot struct {
	alloc     *scene.HitAlloc
	scroll    *widget.ScrollBox
	ta        *widget.TextArea
	list      *widget.SelectList
	form      *widget.Form
	mode      string // "composer" | "list" | "form"
	submitted []string
	saved     map[string]string
	helpCount int
}

func newHarnessRoot(mode string) *harnessRoot {
	alloc := scene.NewHitAlloc()
	hr := &harnessRoot{
		alloc:  alloc,
		scroll: widget.NewScrollBox(alloc, false),
		ta:     widget.NewTextArea(alloc),
		list:   widget.NewSelectList(alloc, 10),
		mode:   mode,
	}
	hr.ta.Providers = edit.ChainProvider{
		&edit.SlashProvider{Commands: func() []edit.SlashCommand {
			return []edit.SlashCommand{
				{Name: "/help", Description: "帮助"},
				{Name: "/theme", Description: "主题"},
			}
		}},
		&edit.AtFileProvider{Files: func() []string { return []string{"pkg/tui/scene/scene.go"} }},
	}
	hr.ta.OnSubmit = func(_ *scene.Context, v string) { hr.submitted = append(hr.submitted, v) }
	hr.ta.OnOpenHelp = func(_ *scene.Context) { hr.helpCount++ }

	hr.list.SetItems([]widget.ListItem{
		{ID: "a", Label: "Alpha"},
		{ID: "b", Label: "Beta"},
		{ID: "c", Label: "Gamma"},
		{ID: "d", Label: "Delta"},
	})
	hr.list.WrapAround = true

	hr.form = widget.NewForm("Settings", []*widget.FormField{
		{Name: "host", Label: "Host", Kind: widget.FieldText, Value: "127.0.0.1"},
		{Name: "token", Label: "Token", Kind: widget.FieldSecret, Value: "sec"},
		{Name: "glass", Label: "Glass", Kind: widget.FieldBool, Value: "false"},
		{Name: "mode", Label: "Mode", Kind: widget.FieldEnum, Value: "plan", Options: []string{"plan", "write", "auto"}},
	})
	hr.form.OnSave = func(_ *scene.Context, vals map[string]string) { hr.saved = vals }
	return hr
}

func (r *harnessRoot) NeedsTick(time.Time) bool { return false }
func (r *harnessRoot) Tick(*scene.Context) bool { return false }
func (r *harnessRoot) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	switch r.mode {
	case "list":
		return r.list.HandleKey(ctx, ev)
	case "form":
		return r.form.HandleKey(ctx, ev)
	default:
		return r.ta.HandleKey(ctx, ev)
	}
}
func (r *harnessRoot) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	return r.ta.HandlePaste(ctx, ev)
}
func (r *harnessRoot) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	if r.mode == "list" {
		return r.list.HandleMouse(ctx, ev, hitID)
	}
	if r.ta.HandleMouse(ctx, ev, hitID) {
		return true
	}
	return r.scroll.HandleMouse(ctx, ev, hitID)
}
func (r *harnessRoot) Paint(ctx *scene.Context, screen buffer.Rect) {
	switch r.mode {
	case "list":
		r.list.Paint(ctx, buffer.Rect{X: 0, Y: 0, W: 30, H: 2})
	case "form":
		r.form.Paint(ctx, buffer.Rect{X: 0, Y: 0, W: 50, H: 10})
	default:
		rows := []widget.ScrollRow{
			{Paint: func(c *scene.Context, x, y, w int) {
				c.Buf.DrawText(x, y, w, "copy_me_token and more", c.Theme.TextPrimary, color.None, 0)
			}},
		}
		r.scroll.PaintRows(ctx, buffer.Rect{X: 0, Y: 0, W: screen.W, H: 6}, rows)
		dockY := screen.H - 4
		if mr := r.ta.MenuRows(); mr > 0 {
			r.ta.PaintMenu(ctx, buffer.Rect{X: 0, Y: dockY - mr, W: 40, H: mr})
		}
		r.ta.Paint(ctx, buffer.Rect{X: 0, Y: dockY, W: screen.W, H: 4})
	}
}
func (r *harnessRoot) Cursor(ctx *scene.Context) render.CursorSpec {
	if r.mode == "form" {
		return r.form.Cursor(ctx)
	}
	return r.ta.Cursor(ctx)
}

func TestTextAreaAutocompletePasteUndoAndIME(t *testing.T) {
	root := newHarnessRoot("composer")
	h := testkit.New(80, 20, root, theme.Default(false), nil)

	// '?' on empty composer invokes OnOpenHelp.
	h.Type("?")
	if root.helpCount != 1 {
		t.Fatalf("expected helpCount=1, got %d", root.helpCount)
	}

	// '/' triggers SlashProvider menu; Enter submits "/theme".
	h.Type("/th")
	if !strings.Contains(h.PlainText(), "/theme") {
		t.Fatalf("expected /theme popup:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if len(root.submitted) != 1 || root.submitted[0] != "/theme" {
		t.Fatalf("expected submitted [/theme], got %v", root.submitted)
	}

	// Bracketed paste inserts multi-line text atomically without submitting.
	h.Paste("中文\n第二行")
	if len(root.submitted) != 1 || root.ta.Buf.Text() != "中文\n第二行" {
		t.Fatalf("paste failed: submitted=%v text=%q", root.submitted, root.ta.Buf.Text())
	}
	cur := h.Cursor()
	if !cur.Visible || cur.Style != render.CursorBar || cur.X != 4+6 {
		t.Fatalf("unexpected CJK IME cursor spec: %+v", cur)
	}

	// Ctrl+Z / Ctrl+Y undo/redo.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "z", Mod: input.ModCtrl})
	if root.ta.Buf.Text() != "" {
		t.Fatalf("expected undo empty, got %q", root.ta.Buf.Text())
	}
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "y", Mod: input.ModCtrl})
	if root.ta.Buf.Text() != "中文\n第二行" {
		t.Fatalf("expected redo restored, got %q", root.ta.Buf.Text())
	}
}

func TestSelectListWrapWindowAndClick(t *testing.T) {
	root := newHarnessRoot("list")
	var confirmed string
	root.list.OnConfirm = func(_ *scene.Context, _ int, it widget.ListItem) { confirmed = it.ID }
	h := testkit.New(40, 10, root, theme.Default(false), nil)

	// Wrap backwards from 0 -> 3 ("d")
	h.Press(input.KeyEvent{Code: input.KeyUp})
	if root.list.Selected != 3 {
		t.Fatalf("expected wrap to 3, got %d", root.list.Selected)
	}
	// Click visible row 0 of scrolled window (index 2 = "c")
	h.Click(2, 0)
	if confirmed != "c" {
		t.Fatalf("expected click confirm %q, got %q", "c", confirmed)
	}
}

func TestOverlaysPaletteThemePickerAndHelp(t *testing.T) {
	root := newHarnessRoot("composer")
	orig := theme.Builtins[0]
	h := testkit.New(80, 24, root, orig, nil)

	// CommandPalette fuzzy filter + run.
	ran := false
	cp := widget.NewCommandPalette(root.alloc, []widget.PaletteAction{
		{ID: "one", Name: "打开日志", Description: "logs"},
		{ID: "two", Name: "切换双栏", Description: "split", Run: func(*scene.Context) { ran = true }},
	})
	h.App.OpenOverlay(cp, h.Now)
	h.Advance(250 * time.Millisecond)
	h.Type("split")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if !ran || h.App.HasOverlay() {
		t.Fatalf("expected palette action run & overlay closed: ran=%v has=%v", ran, h.App.HasOverlay())
	}

	// ThemePicker live preview + 'g' glass toggle + Esc revert.
	tp := widget.NewThemePicker(root.alloc, orig, theme.Builtins, nil)
	h.App.OpenOverlay(tp, h.Now)
	h.Advance(250 * time.Millisecond)
	h.Press(input.KeyEvent{Code: input.KeyDown})
	if h.App.Theme().ID != theme.Builtins[1].ID {
		t.Fatalf("expected live preview %q, got %q", theme.Builtins[1].ID, h.App.Theme().ID)
	}
	h.Render()
	pickerText := h.PlainText()
	// The originally active theme stays marked while another one is previewed, the
	// backdrop state is spelled out, and the highlighted theme's description is shown
	// in full (wrapped) instead of being truncated per row.
	for _, want := range []string{"● current", "Backdrop · Solid", "g backdrop", "architectural warm draft", "copper ink"} {
		if !strings.Contains(pickerText, want) {
			t.Fatalf("theme picker missing %q:\n%s", want, pickerText)
		}
	}
	h.Type("g")
	if !h.App.Theme().Transparent {
		t.Fatal("expected transparent glass preview after pressing g")
	}
	h.Render()
	if !strings.Contains(h.PlainText(), "Backdrop · Glass") {
		t.Fatalf("expected backdrop state to flip to Glass:\n%s", h.PlainText())
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})
	if h.App.Theme().ID != orig.ID || h.App.Theme().Transparent {
		t.Fatalf("expected Esc revert to %q opaque, got %q trans=%v", orig.ID, h.App.Theme().ID, h.App.Theme().Transparent)
	}

	// ThemePicker in ZhCN renders localized descriptions and status tags.
	tpZh := widget.NewThemePicker(root.alloc, orig, theme.Builtins, nil)
	tpZh.Locale = i18n.ZhCN
	h.App.OpenOverlay(tpZh, h.Now)
	h.Advance(250 * time.Millisecond)
	h.Press(input.KeyEvent{Code: input.KeyDown})
	h.Render()
	zhText := h.PlainText()
	for _, want := range []string{"● 当前", "背景 · 实色", "g 切换背景", "建筑暖调草图纸配赤铜墨"} {
		if !strings.Contains(zhText, want) {
			t.Fatalf("zh theme picker missing %q:\n%s", want, zhText)
		}
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})

	// HelpModal 'm' toggles terminal mouse tracking.
	hm := widget.NewHelpModal(root.alloc, "Help", []widget.Hint{{Key: "?", Desc: "help"}}, nil)
	h.App.OpenOverlay(hm, h.Now)
	h.Advance(250 * time.Millisecond)
	if !h.App.MouseOn() {
		t.Fatal("expected mouse initially on")
	}
	h.Type("m")
	if h.App.MouseOn() {
		t.Fatal("expected mouse off after pressing m")
	}
	// Clicking outside modal (scrim) dismisses HelpModal.
	h.Click(0, 0)
	if h.App.HasOverlay() {
		t.Fatal("expected scrim click to close HelpModal")
	}
}

func TestFormFieldsSecretMaskAndSave(t *testing.T) {
	root := newHarnessRoot("form")
	h := testkit.New(60, 14, root, theme.Default(false), nil)

	// Secret value must be masked as •••, never plaintext "sec".
	if strings.Contains(h.PlainText(), "sec") || !strings.Contains(h.PlainText(), "•••") {
		t.Fatalf("secret field not masked:\n%s", h.PlainText())
	}
	// Move to bool field "glass" (index 2) and toggle with Space.
	h.Press(input.KeyEvent{Code: input.KeyDown})
	h.Press(input.KeyEvent{Code: input.KeyDown})
	h.Type(" ")
	// Move to enum field "mode" (index 3) and cycle right -> "write".
	h.Press(input.KeyEvent{Code: input.KeyDown})
	h.Press(input.KeyEvent{Code: input.KeyRight})
	// Save with Ctrl+S.
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "s", Mod: input.ModCtrl})
	if root.saved["glass"] != "true" || root.saved["mode"] != "write" || root.saved["token"] != "sec" {
		t.Fatalf("unexpected saved values: %+v", root.saved)
	}
}

func TestScrollBoxDragSelectionCopiesAndToasts(t *testing.T) {
	root := newHarnessRoot("composer")
	h := testkit.New(60, 12, root, theme.Default(false), nil)

	h.Drag(0, 0, 12, 0)
	h.Advance(200 * time.Millisecond)
	if !root.scroll.Sel.Active {
		t.Fatal("expected active selection after drag")
	}
	if !strings.Contains(h.PlainText(), "Copied") {
		t.Fatalf("expected English copy toast after drag selection:\n%s", h.PlainText())
	}
	if !strings.Contains(string(h.Term.Written()), "\x1b]52;c;") {
		t.Fatal("expected OSC 52 clipboard escape sequence emitted to MemoryTerminal")
	}

	// Verify ZhCN localization override.
	root.scroll.Locale = i18n.ZhCN
	h.Drag(0, 0, 12, 0)
	h.Advance(200 * time.Millisecond)
	if !strings.Contains(h.PlainText(), "已复制") {
		t.Fatalf("expected ZhCN copy toast after setting Locale:\n%s", h.PlainText())
	}
}

func TestTextAreaHistoryPasteFoldingAndUniversalNewlines(t *testing.T) {
	root := newHarnessRoot("composer")
	var submitted []string
	root.ta.OnSubmit = func(_ *scene.Context, val string) {
		submitted = append(submitted, val)
	}
	h := testkit.New(70, 12, root, theme.Default(false), nil)

	// Submit two entries; second repeats twice to verify consecutive dedup.
	h.Type("first prompt")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Type("second prompt")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Type("second prompt")
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	if got := root.ta.History(); len(got) != 2 || got[0] != "first prompt" || got[1] != "second prompt" {
		t.Fatalf("unexpected deduplicated history: %+v", got)
	}

	// Start typing an unsent draft, press Up twice, then Down twice to restore draft!
	h.Type("wip draft")
	h.Press(input.KeyEvent{Code: input.KeyUp})
	if root.ta.Buf.Text() != "second prompt" {
		t.Fatalf("Up #1 got %q", root.ta.Buf.Text())
	}
	h.Press(input.KeyEvent{Code: input.KeyUp})
	if root.ta.Buf.Text() != "first prompt" {
		t.Fatalf("Up #2 got %q", root.ta.Buf.Text())
	}
	h.Press(input.KeyEvent{Code: input.KeyDown})
	if root.ta.Buf.Text() != "second prompt" {
		t.Fatalf("Down #1 got %q", root.ta.Buf.Text())
	}
	h.Press(input.KeyEvent{Code: input.KeyDown})
	if root.ta.Buf.Text() != "wip draft" {
		t.Fatalf("Down #2 failed to restore unsent draft, got %q", root.ta.Buf.Text())
	}
	root.ta.Clear()

	// Universal Ctrl+J and trailing backslash+Enter newlines.
	h.Type("line1")
	h.Press(input.KeyEvent{Code: input.KeyText, Text: "j", Mod: input.ModCtrl})
	h.Type(`line2\`)
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	h.Type("line3")
	if root.ta.Buf.Text() != "line1\nline2\nline3" {
		t.Fatalf("unexpected multiline buffer: %q", root.ta.Buf.Text())
	}
	root.ta.Clear()

	// Multi-line paste (>= 6 lines) folds into pill and expands verbatim on submit!
	big := "L1\nL2\nL3\nL4\nL5\nL6\nL7\nL8"
	h.Type("check ")
	h.Paste(big)
	if !strings.Contains(root.ta.Buf.Text(), "[Pasted #1 · 8 lines]") {
		t.Fatalf("expected folded paste placeholder, got %q", root.ta.Buf.Text())
	}
	h.Press(input.KeyEvent{Code: input.KeyEnter})
	last := submitted[len(submitted)-1]
	if last != "check "+big {
		t.Fatalf("expected verbatim expanded submit, got %q", last)
	}
}

func TestScrollBoxAnchorsViewportOnStreamAndShowsJumpPill(t *testing.T) {
	alloc := scene.NewHitAlloc()
	sb := widget.NewScrollBox(alloc, true)
	sb.JumpPillHitID = alloc.One()
	total := 30
	makeRows := func(n int) []widget.ScrollRow {
		rows := make([]widget.ScrollRow, n)
		for i := range n {
			idx := i
			rows[i] = widget.ScrollRow{Paint: func(c *scene.Context, x, y, w int) {
				c.Buf.DrawTextTrunc(x, y, w, "row_"+string(rune('A'+(idx%26))), c.Theme.TextPrimary, color.None, 0)
			}}
		}
		return rows
	}

	b := buffer.New(50, 8, text.NewGraphemePool())
	ctx := &scene.Context{Buf: b, Theme: theme.Default(false), Width: 50, Height: 8}
	r := buffer.Rect{X: 0, Y: 0, W: 50, H: 8}

	sb.PaintRows(ctx, r, makeRows(total))
	if !sb.AtBottom() || sb.UnreadRows() != 0 {
		t.Fatalf("expected initially pinned to bottom")
	}

	// Scroll up 10 lines -> now reading lines [12..19].
	sb.ScrollBy(-10)
	if sb.ScrollOff != 10 {
		t.Fatalf("expected ScrollOff=10, got %d", sb.ScrollOff)
	}

	// 5 new streaming lines arrive -> ScrollOff must advance to 15 so visible lines stay LOCKED!
	b.Clear(ctx.Theme.Canvas)
	sb.PaintRows(ctx, r, makeRows(total+5))
	if sb.ScrollOff != 15 || sb.UnreadRows() != 5 {
		t.Fatalf("expected anchored ScrollOff=15 unread=5, got off=%d unread=%d", sb.ScrollOff, sb.UnreadRows())
	}
	rendered := b.ExtractText(r, buffer.Point{X: 0, Y: 0}, buffer.Point{X: 49, Y: 7})
	if !strings.Contains(rendered, "New +5") {
		t.Fatalf("expected English floating unread jump pill:\n%s", rendered)
	}

	// Verify ZhCN localization override on jump pill.
	sb.Locale = i18n.ZhCN
	b.Clear(ctx.Theme.Canvas)
	sb.PaintRows(ctx, r, makeRows(total+5))
	renderedZh := b.ExtractText(r, buffer.Point{X: 0, Y: 0}, buffer.Point{X: 49, Y: 7})
	if !strings.Contains(renderedZh, "新输出 +5") {
		t.Fatalf("expected ZhCN floating unread jump pill:\n%s", renderedZh)
	}

	// Clicking the jump pill snaps back to bottom and clears unread counter.
	sb.HandleMouse(ctx, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft}, sb.JumpPillHitID)
	if !sb.AtBottom() || sb.UnreadRows() != 0 {
		t.Fatalf("expected jump pill click to snap to bottom, off=%d unread=%d", sb.ScrollOff, sb.UnreadRows())
	}
}

func TestCommandPaletteFitsWideAndShowsDetailStripWhenNarrow(t *testing.T) {
	alloc := scene.NewHitAlloc()
	actions := []widget.PaletteAction{
		{ID: "/mode", Name: "Execution mode (/mode)", Description: "Choose read-only, workspace-write, or full-access", Shortcut: "Ctrl+X m"},
		{ID: "/help", Name: "Help", Description: "Short help", Shortcut: "?"},
		{ID: "toggle_reasoning", Name: "Toggle thinking & details", Description: "Expand or fold all thinking chains and exploration steps", Shortcut: "Ctrl+R"},
	}
	cp := widget.NewCommandPalette(alloc, actions)
	cp.Locale = i18n.EnUS

	boxSpan := func(b *buffer.Buffer) (topY, botY int) {
		topY, botY = -1, -1
		for y, line := range b.PlainLines() {
			if strings.Contains(line, "╭") && topY < 0 {
				topY = y
			}
			if strings.Contains(line, "╰") {
				botY = y
			}
		}
		return topY, botY
	}

	listBody := func(b *buffer.Buffer) string {
		top, bot := boxSpan(b)
		lines := b.PlainLines()
		if top < 0 || bot <= top+3 {
			return ""
		}
		return strings.Join(lines[top+3:bot-1], "\n")
	}

	// 1) Wide screen (120 cols): expands to fit so full descriptions render on 1 line with zero ellipsis!
	bWide := buffer.New(120, 24, text.NewGraphemePool())
	ctxWide := &scene.Context{Buf: bWide, Theme: theme.Default(false), Width: 120, Height: 24}
	cp.Paint(ctxWide, buffer.Rect{W: 120, H: 24})
	wideOut := listBody(bWide)
	if !strings.Contains(wideOut, "full-access") || !strings.Contains(wideOut, "exploration steps") {
		t.Fatalf("wide CommandPalette should show full descriptions without truncation:\n%s", wideOut)
	}
	if strings.Contains(wideOut, "…") {
		t.Fatalf("wide CommandPalette list rows must not contain ellipsis:\n%s", wideOut)
	}

	// 2) Narrow screen (68 cols): EVERY row wraps cleanly without ellipsis AND dialog height never jumps on ↑/↓!
	bNarrow := buffer.New(68, 24, text.NewGraphemePool())
	ctxNarrow := &scene.Context{Buf: bNarrow, Theme: theme.Default(false), Width: 68, Height: 24}
	cp.Paint(ctxNarrow, buffer.Rect{W: 68, H: 24})
	top0, bot0 := boxSpan(bNarrow)
	narrowOut := listBody(bNarrow)
	if !strings.Contains(narrowOut, "full-access") || !strings.Contains(narrowOut, "exploration") || !strings.Contains(narrowOut, "steps") {
		t.Fatalf("narrow CommandPalette must wrap and show complete descriptions for ALL items:\n%s", narrowOut)
	}
	if strings.Contains(narrowOut, "…") {
		t.Fatalf("narrow CommandPalette list rows must not truncate items with ellipsis:\n%s", narrowOut)
	}
	// Navigate down to short item ("Help") and verify dialog top/bottom Y never jump.
	cp.HandleKey(ctxNarrow, input.KeyEvent{Code: input.KeyDown})
	bNarrow.Clear(ctxNarrow.Theme.Canvas)
	cp.Paint(ctxNarrow, buffer.Rect{W: 68, H: 24})
	top1, bot1 := boxSpan(bNarrow)
	if top0 != top1 || bot0 != bot1 {
		t.Fatalf("CommandPalette height jumped on selection change: before=(%d..%d) after=(%d..%d)", top0, bot0, top1, bot1)
	}
}

func TestSelectListWrapsCJKItemsCleanlyAndClickWrappedRow(t *testing.T) {
	alloc := scene.NewHitAlloc()
	sl := widget.NewSelectList(alloc, 16)
	sl.Locale = i18n.ZhCN
	sl.ShowCount = false
	sl.LabelWidth = 18 // intentionally wider than widest label (13 cols) to verify no wasted blank gap
	sl.SetItems([]widget.ListItem{
		{ID: "write", Label: "Write 沙箱", Description: "默认 · 工作区与 /tmp 免审批，越界由沙箱拦截", Tag: "● 当前"},
		{ID: "plan", Label: "Plan 只读", Description: "只读分析与规划方案，禁止修改文件与沙箱外写入"},
		{ID: "full", Label: "Full 完全访问", Description: "关闭系统沙箱，允许完整本机访问与网络"},
	})
	var picked string
	sl.OnConfirm = func(_ *scene.Context, _ int, it widget.ListItem) { picked = it.ID }

	// 1) IdealWidth fits all 3 rows on 1 line with zero ellipsis.
	idealW, _ := sl.IdealWidth(text.WidthUnicode2027)
	bWide := buffer.New(idealW, 6, text.NewGraphemePool())
	ctxWide := &scene.Context{Buf: bWide, Theme: theme.Default(false), Width: idealW, Height: 6}
	sl.Paint(ctxWide, buffer.Rect{W: idealW, H: 6})
	wideOut := strings.Join(bWide.PlainLines(), "\n")
	if !strings.Contains(wideOut, "越界由沙箱拦截") || !strings.Contains(wideOut, "沙箱外写入") || !strings.Contains(wideOut, "访问与网络") {
		t.Fatalf("SelectList at IdealWidth=%d should fit all descriptions in full:\n%s", idealW, wideOut)
	}
	if strings.Contains(wideOut, "…") {
		t.Fatalf("SelectList at IdealWidth=%d should have zero ellipsis:\n%s", idealW, wideOut)
	}
	if gotH := sl.TotalHeight(idealW, text.WidthUnicode2027); gotH != 3 {
		t.Fatalf("expected 3 single-line rows at IdealWidth=%d, got %d", idealW, gotH)
	}

	// 2) Narrow width (54 cols): stacks/wraps cleanly with ZERO ellipsis and clicking line 2 still confirms item!
	narrowW := 54
	totalH := sl.TotalHeight(narrowW, text.WidthUnicode2027)
	if totalH < 6 {
		t.Fatalf("expected stacked multi-line height >= 6 at narrowW=%d, got %d", narrowW, totalH)
	}
	bNarrow := buffer.New(narrowW, totalH, text.NewGraphemePool())
	hg := hitgrid.New(narrowW, totalH)
	bNarrow.AttachHitGrid(hg)
	ctxNarrow := &scene.Context{Buf: bNarrow, Theme: theme.Default(false), Width: narrowW, Height: totalH}
	sl.Paint(ctxNarrow, buffer.Rect{W: narrowW, H: totalH})
	narrowOut := strings.Join(bNarrow.PlainLines(), "\n")
	if !strings.Contains(narrowOut, "越界由沙箱拦截") || !strings.Contains(narrowOut, "沙箱外写入") || !strings.Contains(narrowOut, "访问与网络") {
		t.Fatalf("narrow SelectList must render all descriptions in full:\n%s", narrowOut)
	}
	if strings.Contains(narrowOut, "…") {
		t.Fatalf("narrow SelectList must not truncate with ellipsis:\n%s", narrowOut)
	}
	// Hit testing on row 3 (description line of second item "plan") selects & confirms "plan".
	hitID := hg.At(4, 3)
	if !sl.HandleMouse(ctxNarrow, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: 4, Y: 3}, hitID) || picked != "plan" {
		t.Fatalf("expected clicking wrapped description line of second item to confirm 'plan', got picked=%q hitID=%d", picked, hitID)
	}
}

func TestHelpModalAndThemePickerZeroTruncation(t *testing.T) {
	alloc := scene.NewHitAlloc()
	hm := widget.NewHelpModal(alloc, "快捷键", []widget.Hint{
		{Key: "Ctrl+X m", Desc: "快速切换只读规划、工作区沙箱写入与完全访问三种权限模式"},
	}, []widget.Hint{
		{Key: "Ctrl+P", Desc: "打开命令面板并模糊搜索全部内置命令与扩展操作"},
	})
	hm.Locale = i18n.ZhCN
	b := buffer.New(52, 16, text.NewGraphemePool())
	ctx := &scene.Context{Buf: b, Theme: theme.Default(false), Width: 52, Height: 16}
	hm.Paint(ctx, buffer.Rect{W: 52, H: 16})
	out := strings.Join(b.PlainLines(), "\n")
	if !strings.Contains(out, "三种权限模式") || !strings.Contains(out, "扩展操作") {
		t.Fatalf("narrow HelpModal should wrap descriptions instead of truncating:\n%s", out)
	}

	// ThemePicker keeps a fixed box height across all theme selections.
	tp := widget.NewThemePicker(alloc, theme.Builtins[0], theme.Builtins, nil)
	tp.Locale = i18n.ZhCN
	bT := buffer.New(50, 22, text.NewGraphemePool())
	ctxT := &scene.Context{Buf: bT, Theme: theme.Default(false), Width: 50, Height: 22}
	tp.Paint(ctxT, buffer.Rect{W: 50, H: 22})
	findBounds := func() (int, int) {
		top, bot := -1, -1
		for y, ln := range bT.PlainLines() {
			if strings.Contains(ln, "╭") && top < 0 {
				top = y
			}
			if strings.Contains(ln, "╰") {
				bot = y
			}
		}
		return top, bot
	}
	t0, b0 := findBounds()
	for range len(theme.Builtins) {
		tp.HandleKey(ctxT, input.KeyEvent{Code: input.KeyDown})
		bT.Clear(ctxT.Theme.Canvas)
		tp.Paint(ctxT, buffer.Rect{W: 50, H: 22})
		ti, bi := findBounds()
		if ti != t0 || bi != b0 {
			t.Fatalf("ThemePicker height jumped: (%d..%d) -> (%d..%d)", t0, b0, ti, bi)
		}
	}
}

func TestFormScrollsLongTextInputsAndWrapsLongErrors(t *testing.T) {
	fm := widget.NewForm("Provider Setup", []*widget.FormField{
		{Name: "url", Label: "Base URL", Kind: widget.FieldText, Value: "https://api.example-enterprise-gateway.internal/v1/chat/completions"},
	})
	fm.Subtitle = "Enter the full OpenAI-compatible base endpoint URL and API credentials below."
	fm.Error = "connection failed: dial tcp 192.0.2.10:443: connect: connection refused while probing provider endpoint"
	b := buffer.New(56, 12, text.NewGraphemePool())
	ctx := &scene.Context{Buf: b, Theme: theme.Default(false), Width: 56, Height: 12}
	fm.Paint(ctx, buffer.Rect{W: 56, H: 12})
	out := b.ExtractText(b.Bounds(), buffer.Point{}, buffer.Point{X: 55, Y: 11})
	if !strings.Contains(out, "completions") {
		t.Fatalf("Form cursor-following input should show end of long URL:\n%s", out)
	}
	if !strings.Contains(out, "probing provider endpoint") {
		t.Fatalf("Form should wrap long error message across multiple lines:\n%s", out)
	}
}

func TestTabsHorizontalScrollingAndClicks(t *testing.T) {
	alloc := scene.NewHitAlloc()
	labels := []string{
		"progress.md",
		"ci.yml",
		"FEATURE-PARITY-STATUS.json",
		"command-palette.png",
		"app.spec.ts",
		"package.json",
		"prepare.mjs",
		"verify.mjs",
		"main.ts",
		"preload.ts",
		"renderer.tsx",
		"ipc.ts",
		"store.ts",
		"README.md",
	}
	tabs := widget.NewTabs(alloc, 32)
	tabs.SetLabels(labels, 0)
	selected := -1
	tabs.OnSelect = func(_ *scene.Context, idx int) { selected = idx }

	paintAt := func(w int) (*buffer.Buffer, *hitgrid.Grid, *scene.Context, []string) {
		b := buffer.New(w, 2, text.NewGraphemePool())
		hg := hitgrid.New(w, 2)
		b.AttachHitGrid(hg)
		ctx := &scene.Context{Buf: b, Theme: theme.Default(false), Width: w, Height: 2}
		tabs.Paint(ctx, buffer.Rect{W: w, H: 2})
		return b, hg, ctx, b.PlainLines()
	}

	// 1. At 80 cols, initial window starts at 0, shows right cue ▸, no left cue ◂,
	// and never clips a filename mid-word.
	_, hg, ctx, lines := paintAt(80)
	first, last := tabs.VisibleRange()
	if first != 0 || last >= len(labels)-1 {
		t.Fatalf("expected initial clipped window starting at 0, got [%d..%d]", first, last)
	}
	if strings.Contains(lines[0], "◂") || !strings.HasSuffix(lines[0], "▸") {
		t.Fatalf("expected right cue only on initial frame, got %q", lines[0])
	}
	if !strings.Contains(lines[0], labels[0]) || !strings.Contains(lines[0], labels[last]) {
		t.Fatalf("expected first and last visible labels in full, got %q", lines[0])
	}
	if strings.Contains(lines[0], labels[last+1]) {
		t.Fatalf("offscreen tab %q should not leak into row %q", labels[last+1], lines[0])
	}

	// 2. Advancing Active across every single tab (0..13) keeps the active label
	// completely visible with an underline, scrolling left/right as needed.
	for i := range labels {
		tabs.Active = i
		_, _, _, lines = paintAt(80)
		f, l := tabs.VisibleRange()
		if i < f || i > l {
			t.Fatalf("active tab %d (%s) out of visible range [%d..%d]", i, labels[i], f, l)
		}
		if !strings.Contains(lines[0], labels[i]) {
			t.Fatalf("active tab %d (%s) not rendered in row %q", i, labels[i], lines[0])
		}
		if !strings.Contains(lines[1], "─") {
			t.Fatalf("expected active underline for tab %d (%s), row1=%q", i, labels[i], lines[1])
		}
		if f > 0 && !strings.HasPrefix(lines[0], "◂") {
			t.Fatalf("expected left cue ◂ when first=%d, got %q", f, lines[0])
		}
		if f == 0 && strings.HasPrefix(lines[0], "◂") {
			t.Fatalf("unexpected left cue ◂ when first=0, got %q", lines[0])
		}
		if l < len(labels)-1 && !strings.HasSuffix(lines[0], "▸") {
			t.Fatalf("expected right cue ▸ when last=%d, got %q", l, lines[0])
		}
		if l == len(labels)-1 && strings.HasSuffix(lines[0], "▸") {
			t.Fatalf("unexpected right cue ▸ when last=%d, got %q", l, lines[0])
		}
	}

	// 3. Wrapping back to 0 snaps cleanly to the start.
	tabs.Active = 0
	_, hg, ctx, lines = paintAt(80)
	f0, l0 := tabs.VisibleRange()
	if f0 != 0 || strings.HasPrefix(lines[0], "◂") || !strings.HasSuffix(lines[0], "▸") {
		t.Fatalf("expected wrap to 0 to reset window, range=[%d..%d] row=%q", f0, l0, lines[0])
	}

	// 4. Clicking ▸ selects l0+1 and scrolls right; clicking ◂ scrolls left.
	rightHit := hg.At(79, 0)
	if !tabs.HandleMouse(ctx, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: 79, Y: 0}, rightHit) {
		t.Fatalf("expected clicking ▸ (hit=%d) to be handled", rightHit)
	}
	if selected != l0+1 || tabs.Active != l0+1 {
		t.Fatalf("clicking ▸ selected %d (active=%d), want %d", selected, tabs.Active, l0+1)
	}
	_, hg, ctx, lines = paintAt(80)
	f1, l1 := tabs.VisibleRange()
	if f1 == 0 || tabs.Active < f1 || tabs.Active > l1 {
		t.Fatalf("expected viewport to scroll right after clicking ▸, active=%d range=[%d..%d]", tabs.Active, f1, l1)
	}
	leftHit := hg.At(0, 0)
	if !tabs.HandleMouse(ctx, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: 0, Y: 0}, leftHit) {
		t.Fatalf("expected clicking ◂ (hit=%d) to be handled", leftHit)
	}
	if selected != f1-1 || tabs.Active != f1-1 {
		t.Fatalf("clicking ◂ selected %d (active=%d), want %d", selected, tabs.Active, f1-1)
	}

	// 5. Clicking a scrolled-in tab past index 32 (verifies no 32-tab cap).
	many := make([]string, 45)
	for i := range many {
		many[i] = strings.Repeat("f", 2) + string(rune('a'+(i%26))) + "_" + strings.Repeat("x", 4)
	}
	many[40] = "target_40.go"
	tabs.SetLabels(many, 40)
	_, hg, ctx, lines = paintAt(80)
	col := strings.Index(lines[0], "target_40.go")
	if col < 0 {
		t.Fatalf("expected target_40.go visible when active=40, got %q", lines[0])
	}
	selected = -1
	tabHit := hg.At(col+1, 0)
	if !tabs.HandleMouse(ctx, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: col + 1, Y: 0}, tabHit) || selected != 40 {
		t.Fatalf("clicking scrolled-in tab 40 failed: hit=%d selected=%d", tabHit, selected)
	}

	// 6. Widening the viewport pulls scrollOff back to fill slack and hides arrows when all fit.
	tabs.SetLabels(labels, len(labels)-1)
	_, _, _, _ = paintAt(80)
	_, _, _, wideLines := paintAt(300)
	fw, lw := tabs.VisibleRange()
	if fw != 0 || lw != len(labels)-1 {
		t.Fatalf("expected widened viewport to show all tabs [0..%d], got [%d..%d]", len(labels)-1, fw, lw)
	}
	if strings.Contains(wideLines[0], "◂") || strings.Contains(wideLines[0], "▸") {
		t.Fatalf("expected no overflow cues when all tabs fit, got %q", wideLines[0])
	}

	// 7. Single tab wider than viewport truncates gracefully without colliding with cues.
	tabs.SetLabels([]string{"a.go", "extremely-long-file-name-that-exceeds-viewport.tsx", "z.go"}, 1)
	_, _, _, narrowLines := paintAt(24)
	if !strings.HasPrefix(narrowLines[0], "◂") || !strings.HasSuffix(narrowLines[0], "▸") || !strings.Contains(narrowLines[0], "…") {
		t.Fatalf("expected single overflowing middle tab to truncate with cues, got %q", narrowLines[0])
	}
}
