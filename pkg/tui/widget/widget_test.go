package widget_test

import (
	"strings"
	"testing"
	"time"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/edit"
	"cobo.local/agent/pkg/tui/input"
	"cobo.local/agent/pkg/tui/render"
	"cobo.local/agent/pkg/tui/scene"
	"cobo.local/agent/pkg/tui/testkit"
	"cobo.local/agent/pkg/tui/theme"
	"cobo.local/agent/pkg/tui/widget"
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
	h.Type("g")
	if !h.App.Theme().Transparent {
		t.Fatal("expected transparent glass preview after pressing g")
	}
	h.Press(input.KeyEvent{Code: input.KeyEscape})
	if h.App.Theme().ID != orig.ID || h.App.Theme().Transparent {
		t.Fatalf("expected Esc revert to %q opaque, got %q trans=%v", orig.ID, h.App.Theme().ID, h.App.Theme().Transparent)
	}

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
	if !strings.Contains(h.PlainText(), "已复制") {
		t.Fatalf("expected copy toast after drag selection:\n%s", h.PlainText())
	}
	if !strings.Contains(string(h.Term.Written()), "\x1b]52;c;") {
		t.Fatal("expected OSC 52 clipboard escape sequence emitted to MemoryTerminal")
	}
}
