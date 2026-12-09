package testkit

import (
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

// Harness drives a scene.App headlessly over a deterministic MemoryTerminal
// with a controllable virtual clock for reproducible interaction & golden tests.
type Harness struct {
	Term *term.MemoryTerminal
	App  *scene.App
	Now  time.Time
}

// New creates a headless Harness of size (cols, rows) using full modern terminal caps.
func New(cols, rows int, root scene.Root, th theme.Theme, km *input.Keymap) *Harness {
	caps := term.Capabilities{
		SyncOutput2026:   true,
		Grapheme2027:     true,
		InBandResize2048: true,
		TrueColor:        true,
		InSSH:            true, // keep headless tests from touching host pbcopy clipboard
	}
	mt := term.NewMemory(cols, rows, caps)
	_, _ = mt.Enter(term.DefaultOptions())
	app, _ := scene.NewApp(mt, root, th, km)
	h := &Harness{
		Term: mt,
		App:  app,
		Now:  time.Unix(1_700_000_000, 0),
	}
	h.Render()
	return h
}

// Render paints the current frame if dirty and returns FrameStats.
func (h *Harness) Render() render.FrameStats {
	st, _ := h.App.StepFrame(h.Now, false)
	return st
}

// Advance steps the virtual clock forward by d and paints.
func (h *Harness) Advance(d time.Duration) render.FrameStats {
	h.Now = h.Now.Add(d)
	return h.Render()
}

// Press dispatches a KeyEvent and renders.
func (h *Harness) Press(ev input.KeyEvent) {
	h.App.Dispatch(ev, h.Now)
	h.Render()
}

// Type sends each rune in s as a KeyText event and renders.
func (h *Harness) Type(s string) {
	for _, r := range s {
		h.App.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(r)}, h.Now)
	}
	h.Render()
}

// Paste dispatches an atomic PasteEvent and renders.
func (h *Harness) Paste(s string) {
	h.App.Dispatch(input.PasteEvent{Text: s}, h.Now)
	h.Render()
}

// Click simulates a left mouse click at 0-based (x, y).
func (h *Harness) Click(x, y int) {
	h.App.Dispatch(input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: x, Y: y, ClickCount: 1}, h.Now)
	h.App.Dispatch(input.MouseEvent{Kind: input.MouseRelease, Button: input.ButtonLeft, X: x, Y: y}, h.Now)
	h.Render()
}

// Drag simulates a left mouse drag from (x0, y0) to (x1, y1).
func (h *Harness) Drag(x0, y0, x1, y1 int) {
	h.App.Dispatch(input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: x0, Y: y0, ClickCount: 1}, h.Now)
	h.App.Dispatch(input.MouseEvent{Kind: input.MouseDrag, Button: input.ButtonLeft, X: x1, Y: y1}, h.Now)
	h.App.Dispatch(input.MouseEvent{Kind: input.MouseRelease, Button: input.ButtonLeft, X: x1, Y: y1}, h.Now)
	h.Render()
}

// Resize sends an in-band ResizeEvent and renders.
func (h *Harness) Resize(cols, rows int) {
	h.App.Dispatch(input.ResizeEvent{Cols: cols, Rows: rows}, h.Now)
	h.Render()
}

// Lines returns the plain UTF-8 lines of the rendered framebuffer.
func (h *Harness) Lines() []string { return h.App.Buffer().PlainLines() }

// PlainText joins all rendered lines with '\n'.
func (h *Harness) PlainText() string { return strings.Join(h.Lines(), "\n") }

// Cell inspects a single rendered cell snapshot.
func (h *Harness) Cell(x, y int) buffer.CellSnapshot { return h.App.Buffer().CellAt(x, y) }

// Cursor returns the hardware cursor emitted on the latest frame.
func (h *Harness) Cursor() render.CursorSpec { return h.App.LastCursor() }
