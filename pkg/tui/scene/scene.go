package scene

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/anim"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/hitgrid"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

// HitID reserved sentinel for overlay backdrop scrim clicks.
const HitScrim uint32 = 0xfffffff0

const (
	defaultMinFrameInterval = 16 * time.Millisecond
	maxPostBatch            = 2048
	maxPostDuration         = 8 * time.Millisecond
)

// HitAlloc allocates non-overlapping HitGrid ID ranges for reusable widgets
// so components never collide on hardcoded numeric constants.
type HitAlloc struct {
	next uint32
}

// NewHitAlloc creates an allocator starting above 0.
func NewHitAlloc() *HitAlloc { return &HitAlloc{next: 1} }

// One allocates a single unique HitGrid ID.
func (h *HitAlloc) One() uint32 {
	id := h.next
	h.next++
	return id
}

// Range allocates n contiguous HitGrid IDs and returns the base ID.
func (h *HitAlloc) Range(n uint32) uint32 {
	if n == 0 {
		return 0
	}
	base := h.next
	h.next += n
	return base
}

// ToastTone selects the left semantic indicator color of a floating Toast.
type ToastTone uint8

const (
	ToastInfo ToastTone = iota
	ToastOK
	ToastWarn
	ToastError
)

type toastEntry struct {
	key      string
	text     string
	tone     ToastTone
	born     time.Time
	expires  time.Time
	lastFade float32
}

func toastFade(ts toastEntry, now time.Time) float32 {
	if !now.Before(ts.expires) {
		return 0
	}
	return 1
}

// Widget paints itself onto ctx.Buf within r.
type Widget interface {
	Paint(ctx *Context, r buffer.Rect)
}

// Interactive handles decoded keyboard and mouse events.
type Interactive interface {
	HandleKey(ctx *Context, ev input.KeyEvent) bool
	HandleMouse(ctx *Context, ev input.MouseEvent, hitID uint32) bool
}

// PasteHandler optionally receives atomic Bracketed Paste payloads.
type PasteHandler interface {
	HandlePaste(ctx *Context, ev input.PasteEvent) bool
}

// CursorOwner optionally declares the exact hardware terminal cursor position
// so native OS CJK IME candidate windows track focus precisely.
type CursorOwner interface {
	Cursor(ctx *Context) render.CursorSpec
}

// InterruptHandler optionally intercepts Ctrl+C on Root when no overlay is open
// so apps can implement layered copy/clear-draft/double-press-to-quit ergonomics.
type InterruptHandler interface {
	HandleInterrupt(ctx *Context) bool
}

// ThemeChangeHandler optionally receives reactive host terminal dark/light mode
// transitions emitted via DEC mode 2031.
type ThemeChangeHandler interface {
	HandleThemeChange(ctx *Context, light bool) bool
}

// Root is the top-level application view hosted by App.
type Root interface {
	Widget
	Interactive
	Tick(ctx *Context) bool
	NeedsTick(now time.Time) bool
}

// DamagedPainter is optionally implemented by retained roots (such as ui.Runtime)
// to perform O(changed) 2-frame double-buffered partial repainting with RenderSwap.
type DamagedPainter interface {
	PaintDamagedFrame(ctx *Context, prevDamage *buffer.Damage) render.CursorSpec
	MarkAllDamage()
}

// Overlay floats above Root inside App's OverlayStack, exclusively owning focus,
// keyboard/wheel routing, and hardware cursor until dismissed.
type Overlay interface {
	Widget
	Interactive
	OnClose(ctx *Context, cancelled bool)
}

// Context carries per-frame rendering resources and state callbacks into widgets.
type Context struct {
	Buf      *buffer.Buffer
	Hits     *hitgrid.Grid
	Theme    theme.Theme
	Timeline *anim.Timeline
	Caps     term.Capabilities
	Keymap   *input.Keymap
	Now      time.Time
	Stats    render.FrameStats
	Width   int
	Height  int
	MouseOn bool
	Focused bool

	app *App
}

// Invalidate marks the UI dirty so the next frame repaints.
func (c *Context) Invalidate() {
	if c.app != nil {
		c.app.dirty = true
	}
}

// ForceFull requests a full-screen repaint (e.g. after toggling transparent mode).
func (c *Context) ForceFull() {
	if c.app != nil {
		c.app.renderer.ForceFull()
		if dp, ok := c.app.root.(DamagedPainter); ok {
			dp.MarkAllDamage()
		}
		c.app.dirty = true
	}
}

// SetTheme swaps the active theme and requests repaint.
func (c *Context) SetTheme(t theme.Theme) {
	c.Theme = t
	if c.app != nil {
		c.app.curTheme = t
		if dp, ok := c.app.root.(DamagedPainter); ok {
			dp.MarkAllDamage()
		}
		c.app.dirty = true
	}
}

// SetMouse dynamically toggles terminal SGR mouse tracking.
func (c *Context) SetMouse(enabled bool) {
	c.MouseOn = enabled
	if c.app != nil {
		c.app.mouseOn = enabled
		_ = c.app.backend.SetMouse(enabled, false)
		c.app.dirty = true
	}
}

// Copy writes text via dual-channel clipboard (pbcopy on local macOS + OSC 52).
func (c *Context) Copy(s string) string {
	if c.app == nil || s == "" {
		return ""
	}
	method, _ := term.CopyClipboard(c.app.backend, s, c.Caps)
	return method
}

// RenderedBuffer returns the latest on-screen framebuffer (safe under RenderSwap)
// for accurate in-TUI drag-selection text extraction.
func (c *Context) RenderedBuffer() *buffer.Buffer {
	if c.app != nil {
		return c.app.Buffer()
	}
	return c.Buf
}

// SetTitle updates the terminal window/tab title via OSC 2 when the title changes.
// The OSC 2 sequence is queued into DiffRenderer and emitted atomically inside the
// next synchronized (?2026) frame write so zero out-of-band PTY writes occur.
func (c *Context) SetTitle(title string) {
	if c.app == nil || title == c.app.lastTitle {
		return
	}
	c.app.lastTitle = title
	c.app.titleSet = true
	c.app.renderer.QueueControl(term.FormatOSC2Title(title, c.app.caps.InTmux))
	c.app.dirty = true
}

// Notify emits a native terminal notification (OSC 9 / OSC 777 / BEL).
func (c *Context) Notify(title, body string) {
	if c.app == nil {
		return
	}
	term.WriteNotification(c.app.backend, title, body, c.Caps)
}

// ShowToast displays a non-blocking top-right toast, refreshing in-place if an
// identical message is already active so burst triggers never stack duplicates.
func (c *Context) ShowToast(msg string, tone ToastTone) {
	c.ShowToastKey("", msg, tone)
}

// ShowToastKey displays or updates a keyed top-right toast in-place. Async workflows
// (e.g. "reload", "probe", "oauth") pass a stable key so "Reloading…" smoothly
// transitions into "Reloaded: …" inside one single card instead of stacking two bars.
func (c *Context) ShowToastKey(key, msg string, tone ToastTone) {
	if c.app == nil || msg == "" {
		return
	}
	now := c.Now
	if now.IsZero() {
		now = time.Now()
	}
	expires := now.Add(3200 * time.Millisecond)
	for i := range c.app.toasts {
		ts := &c.app.toasts[i]
		if !now.Before(ts.expires) {
			continue
		}
		if (key != "" && ts.key == key) || (key == "" && ts.key == "" && ts.text == msg) {
			ts.text = msg
			ts.tone = tone
			ts.born = now
			ts.expires = expires
			ts.lastFade = -1
			c.app.dirty = true
			return
		}
	}
	c.app.toasts = append(c.app.toasts, toastEntry{
		key:      key,
		text:     msg,
		tone:     tone,
		born:     now,
		expires:  expires,
		lastFade: -1,
	})
	if len(c.app.toasts) > 3 {
		c.app.toasts = c.app.toasts[len(c.app.toasts)-3:]
	}
	c.app.dirty = true
}

// PushOverlay pushes ov onto the focus/z-index stack instantaneously in one crisp
// frame (avoiding 60fps full-screen alpha-scrim PTY floods).
func (c *Context) PushOverlay(ov Overlay) {
	if c.app == nil || ov == nil {
		return
	}
	c.app.overlays = append(c.app.overlays, ov)
	c.app.dirty = true
}

// PopOverlay dismisses the top overlay and invokes its OnClose hook.
func (c *Context) PopOverlay(cancelled bool) {
	if c.app == nil || len(c.app.overlays) == 0 {
		return
	}
	top := c.app.overlays[len(c.app.overlays)-1]
	c.app.overlays = c.app.overlays[:len(c.app.overlays)-1]
	top.OnClose(c, cancelled)
	c.app.dirty = true
}

// HasOverlay reports whether at least one modal overlay is active.
func (c *Context) HasOverlay() bool {
	return c.app != nil && len(c.app.overlays) > 0
}

// Quit stops the main event loop cleanly.
func (c *Context) Quit() {
	if c.app != nil {
		c.app.quit = true
	}
}

// Post schedules a thread-safe callback onto the UI loop goroutine (e.g. from SSE streams).
func (c *Context) Post(fn func(*Context)) {
	if c.app != nil && fn != nil {
		c.app.Post(fn)
	}
}

// App drives the retained scene loop with 0% CPU idle blocking, 16ms frame/resize
// coalescing, OverlayStack focus ownership, Toast rendering, and crash-safe Restore.
type App struct {
	backend  term.Backend
	caps     term.Capabilities
	pool     *text.GraphemePool
	buf      *buffer.Buffer
	hits     *hitgrid.Grid
	renderer *render.DiffRenderer
	parser   *input.Parser
	keymap   *input.Keymap
	tl       *anim.Timeline
	curTheme theme.Theme

	root     Root
	overlays []Overlay
	toasts   []toastEntry

	postMu      sync.Mutex
	postPending []func(*Context)
	postDrain   []func(*Context)
	postWake    chan struct{}

	minFrameInterval time.Duration
	onAction         func(ctx *Context, action string)
	onThemeChange    func(ctx *Context, light bool)

	cols, rows         int
	mouseOn            bool
	focused            bool
	dirty              bool
	quit               bool
	lastTitle          string
	titleSet           bool
	hadChromeLastFrame bool
	seenInBandResize   bool
	lastStats          render.FrameStats
	lastCursor         render.CursorSpec
}

// NewApp constructs an App bound to backend and root view.
func NewApp(backend term.Backend, root Root, initialTheme theme.Theme, km *input.Keymap) (*App, error) {
	sz, err := backend.Size()
	if err != nil {
		sz = term.Size{Cols: 80, Rows: 24}
	}
	caps := backend.Capabilities()
	pool := text.NewGraphemePool()
	buf := buffer.New(sz.Cols, sz.Rows, pool)
	if caps.Grapheme2027 {
		buf.SetWidthMode(text.WidthUnicode2027)
	} else {
		buf.SetWidthMode(text.WidthLegacy)
	}
	hits := hitgrid.New(sz.Cols, sz.Rows)
	buf.AttachHitGrid(hits)
	if km == nil {
		km = input.NewKeymap("", 0)
	}
	tl := anim.NewTimeline()
	// Terminals without DEC ?2026 synchronized output (e.g. Apple Terminal.app,
	// legacy SSH/tmux) auto-enable reduced motion so timer-driven pulses and
	// springs never cause mid-frame cursor dimming or tearing.
	if !caps.SyncOutput2026 && (caps.TermProgram != "" || caps.InSSH || caps.InTmux) {
		tl.SetReducedMotion(true)
	}
	return &App{
		backend:          backend,
		caps:             caps,
		pool:             pool,
		buf:              buf,
		hits:             hits,
		renderer:         render.New(caps),
		parser:           input.NewParser(),
		keymap:           km,
		tl:               tl,
		curTheme:         initialTheme,
		root:             root,
		postWake:         make(chan struct{}, 1),
		minFrameInterval: defaultMinFrameInterval,
		cols:             sz.Cols,
		rows:     sz.Rows,
		mouseOn:  true,
		focused:  true,
		dirty:    true,
	}, nil
}

// OnAction installs a handler invoked when Keymap resolves a direct or <leader> chord action.
func (a *App) OnAction(fn func(ctx *Context, action string)) {
	a.onAction = fn
}

// OnThemeChange installs a callback invoked when the host terminal emits a DEC 2031
// dark/light color scheme transition.
func (a *App) OnThemeChange(fn func(ctx *Context, light bool)) {
	a.onThemeChange = fn
}

// SetMinFrameInterval sets the coalescing window applied to burst background Post
// callbacks (default 16ms / ~60 FPS; 0 disables coalescing). Interactive input
// events always flush immediately with zero added latency.
func (a *App) SetMinFrameInterval(d time.Duration) {
	if d < 0 {
		d = 0
	}
	a.minFrameInterval = d
}

// Buffer returns the latest rendered framebuffer (front buffer after RenderSwap,
// or back buffer before the initial frame) for tests, drag selection, and SVG dumps.
func (a *App) Buffer() *buffer.Buffer {
	if front := a.renderer.Front(); front != nil && front.Width() == a.cols && front.Height() == a.rows {
		return front
	}
	return a.buf
}

// LastStats returns profiling stats from the most recent non-empty frame.
func (a *App) LastStats() render.FrameStats { return a.lastStats }

// LastCursor returns the hardware cursor spec emitted on the latest frame.
func (a *App) LastCursor() render.CursorSpec { return a.lastCursor }

// Quitting reports whether Quit() or an unhandled exit trigger has requested termination.
func (a *App) Quitting() bool { return a.quit }

// Parser exposes the input Parser (e.g. to configure Esc timeout in tests).
func (a *App) Parser() *input.Parser { return a.parser }

// OpenOverlay pushes an overlay directly onto the stack (useful for tests and --dump previews).
func (a *App) OpenOverlay(ov Overlay, now time.Time) {
	if ov == nil {
		return
	}
	a.makeCtx(now).PushOverlay(ov)
}

// Theme returns the currently active theme.
func (a *App) Theme() theme.Theme { return a.curTheme }

// HasOverlay reports whether at least one modal overlay is active.
func (a *App) HasOverlay() bool { return len(a.overlays) > 0 }

// MouseOn reports whether terminal mouse tracking is currently active.
func (a *App) MouseOn() bool { return a.mouseOn }

// Post enqueues a closure to execute safely on the UI loop thread.
// It never blocks and never drops callbacks under burst producer load.
func (a *App) Post(fn func(*Context)) {
	if a == nil || fn == nil {
		return
	}
	a.postMu.Lock()
	wasEmpty := len(a.postPending) == 0
	a.postPending = append(a.postPending, fn)
	a.postMu.Unlock()
	if wasEmpty {
		select {
		case a.postWake <- struct{}{}:
		default:
		}
	}
}

func (a *App) signalPostWake() {
	select {
	case a.postWake <- struct{}{}:
	default:
	}
}

func (a *App) drainPostBatch(now time.Time, maxItems int, maxDur time.Duration) int {
	a.postMu.Lock()
	n := len(a.postPending)
	if n == 0 {
		a.postMu.Unlock()
		return 0
	}
	hasMore := false
	var batch []func(*Context)
	if maxItems > 0 && n > maxItems {
		batch = append(a.postDrain[:0], a.postPending[:maxItems]...)
		rem := n - maxItems
		copy(a.postPending, a.postPending[maxItems:])
		clear(a.postPending[rem:])
		a.postPending = a.postPending[:rem]
		a.postDrain = batch
		hasMore = true
	} else {
		a.postDrain, a.postPending = a.postPending, a.postDrain[:0]
		batch = a.postDrain
	}
	a.postMu.Unlock()

	ctx := a.makeCtx(now)
	var start time.Time
	if maxDur > 0 {
		start = time.Now()
	}
	ran := 0
	for i, fn := range batch {
		batch[i] = nil
		if fn != nil {
			fn(ctx)
			ran++
		}
		if a.quit {
			clear(batch[i+1:])
			break
		}
		if maxDur > 0 && i+1 < len(batch) && (i+1)&63 == 0 && time.Since(start) >= maxDur {
			left := batch[i+1:]
			a.postMu.Lock()
			merged := make([]func(*Context), len(left)+len(a.postPending))
			copy(merged, left)
			copy(merged[len(left):], a.postPending)
			a.postPending = merged
			a.postMu.Unlock()
			clear(left)
			hasMore = true
			break
		}
	}
	a.postDrain = batch[:0]
	if ran > 0 {
		a.dirty = true
	}
	if hasMore && !a.quit {
		a.signalPostWake()
	}
	return ran
}

// DrainPosts executes all currently queued Post callbacks synchronously (including
// callbacks posted re-entrantly during draining). Primarily used by deterministic
// headless tests running outside App.Run.
func (a *App) DrainPosts(now time.Time) int {
	total := 0
	for !a.quit {
		ran := a.drainPostBatch(now, 0, 0)
		if ran == 0 {
			break
		}
		total += ran
	}
	return total
}

func (a *App) makeCtx(now time.Time) *Context {
	return &Context{
		Buf:      a.buf,
		Hits:     a.hits,
		Theme:    a.curTheme,
		Timeline: a.tl,
		Caps:     a.caps,
		Keymap:   a.keymap,
		Now:      now,
		Stats:    a.lastStats,
		Width:    a.cols,
		Height:   a.rows,
		MouseOn:  a.mouseOn,
		Focused:  a.focused,
		app:      a,
	}
}

// Dispatch processes a single decoded input event deterministically.
func (a *App) Dispatch(ev input.Event, now time.Time) {
	ctx := a.makeCtx(now)
	switch e := ev.(type) {
	case input.ResizeEvent:
		if e.Cols > 0 && e.Rows > 0 && (e.Cols != a.cols || e.Rows != a.rows) {
			a.cols, a.rows = e.Cols, e.Rows
			a.buf.Resize(a.cols, a.rows)
			a.renderer.ForceFull()
			if dp, ok := a.root.(DamagedPainter); ok {
				dp.MarkAllDamage()
			}
			a.dirty = true
		}

	case input.PasteEvent:
		if len(a.overlays) > 0 {
			if ph, ok := a.overlays[len(a.overlays)-1].(PasteHandler); ok {
				if ph.HandlePaste(ctx, e) {
					a.dirty = true
				}
			}
			return
		}
		if ph, ok := a.root.(PasteHandler); ok {
			if ph.HandlePaste(ctx, e) {
				a.dirty = true
			}
		}

	case input.FocusEvent:
		a.focused = e.Focused

	case input.ThemeChangeEvent:
		a.caps.LightTheme = e.Light
		ctx.Caps.LightTheme = e.Light
		if a.onThemeChange != nil {
			a.onThemeChange(ctx, e.Light)
			a.dirty = true
		}
		if th, ok := a.root.(ThemeChangeHandler); ok {
			if th.HandleThemeChange(ctx, e.Light) {
				a.dirty = true
			}
		}

	case input.KeyEvent:
		if e.String() == "ctrl+c" {
			if len(a.overlays) > 0 {
				ctx.PopOverlay(true)
				a.dirty = true
				return
			}
			if ih, ok := a.root.(InterruptHandler); ok {
				if ih.HandleInterrupt(ctx) {
					a.dirty = true
					return
				}
			}
			a.quit = true
			return
		}
		if len(a.overlays) > 0 {
			top := a.overlays[len(a.overlays)-1]
			if top.HandleKey(ctx, e) {
				a.dirty = true
			}
			return
		}
		if a.onAction != nil {
			if act, consumed := a.keymap.Match(e, now); consumed {
				if act != "" {
					a.onAction(ctx, act)
				}
				a.dirty = true
				return
			}
		}
		if a.root.HandleKey(ctx, e) {
			a.dirty = true
		}

	case input.MouseEvent:
		hitID := a.hits.At(e.X, e.Y)
		if len(a.overlays) > 0 {
			if e.Kind == input.MousePress && e.Button == input.ButtonLeft && hitID == HitScrim {
				ctx.PopOverlay(true)
				return
			}
			top := a.overlays[len(a.overlays)-1]
			if top.HandleMouse(ctx, e, hitID) {
				a.dirty = true
			}
			return
		}
		if a.root.HandleMouse(ctx, e, hitID) {
			a.dirty = true
		}
	}
}

// StepFrame advances animations/toasts to now and repaints if dirty (or force is true).
func (a *App) StepFrame(now time.Time, force bool) (render.FrameStats, error) {
	ctx := a.makeCtx(now)
	if a.tl.Tick(now) {
		a.dirty = true
	}
	if a.root.Tick(ctx) {
		a.dirty = true
	}
	if a.toastNeedsRepaint(now) {
		a.dirty = true
	}
	if !a.dirty && !force && !a.renderer.HasPendingControl() {
		return render.FrameStats{}, nil
	}

	screen := a.buf.Bounds()
	dp, hasDP := a.root.(DamagedPainter)
	hasChrome := len(a.overlays) > 0 || len(a.toasts) > 0

	var (
		cursor render.CursorSpec
		stats  render.FrameStats
		err    error
	)

	if hasDP && !hasChrome && !a.hadChromeLastFrame && !force {
		// Steady-state O(changed) double-buffered partial repaint + O(1) buffer pointer swap.
		cursor = dp.PaintDamagedFrame(ctx, nil)
		_, stats, err = a.renderer.RenderSwap(a.backend, &a.buf, cursor)
	} else {
		if hasDP {
			dp.MarkAllDamage()
		}
		a.buf.Clear(a.curTheme.Canvas)
		a.root.Paint(ctx, screen)

		if len(a.overlays) == 0 {
			if co, ok := a.root.(CursorOwner); ok {
				cursor = co.Cursor(ctx)
			}
		} else {
			for i, ov := range a.overlays {
				isTop := i == len(a.overlays)-1
				a.buf.Scrim(screen, a.curTheme.Scrim)
				a.buf.RegisterHit(screen, HitScrim)
				ov.Paint(ctx, screen)
				if isTop {
					if co, ok := ov.(CursorOwner); ok {
						cursor = co.Cursor(ctx)
					}
				}
			}
		}

		a.paintToasts(screen, now)
		// Render (sync-copy) keeps front and back identical so returning to RenderSwap
		// on the next frame starts with both buffers cleanly converged.
		stats, err = a.renderer.Render(a.backend, a.buf, cursor)
	}
	if err != nil {
		return render.FrameStats{}, err
	}
	a.hadChromeLastFrame = hasChrome
	if stats.Bytes > 0 || stats.Full {
		a.lastStats = stats
	}
	a.lastCursor = cursor
	a.dirty = false
	return stats, nil
}

func (a *App) paintToasts(screen buffer.Rect, now time.Time) {
	kept := a.toasts[:0]
	for _, ts := range a.toasts {
		if now.Before(ts.expires) {
			kept = append(kept, ts)
		}
	}
	a.toasts = kept
	if len(a.toasts) == 0 {
		return
	}
	t := a.curTheme
	y := 1
	// Align top-right toasts to the 102-col editorial Swiss stage right edge.
	stageRight := screen.Right() - 3
	if screen.W > 108 {
		stageRight = screen.Right() - (screen.W-102)/2
	} else if screen.W < 64 {
		stageRight = screen.Right() - 1
	}
	shadowCol := t.Shadow
	if t.Light && !shadowCol.IsNone() {
		shadowCol = shadowCol.ScaleAlpha(0.50)
	}
	for i := range a.toasts {
		ts := &a.toasts[i]
		if y >= screen.H-2 {
			break
		}
		fade := toastFade(*ts, now)
		ts.lastFade = fade
		bar, icon := toastStyle(ts.tone, t)
		// Wrap long toast notifications up to 3 lines inside one elevated card so error
		// messages never slice off their root cause (DESIGN.md Law 7).
		maxToastW := min(74, max(16, screen.W-4))
		innerMax := max(8, maxToastW-5)
		wrapped := text.Wrap(ts.text, innerMax, a.buf.WidthMode())
		if len(wrapped) == 0 {
			continue
		}
		if len(wrapped) > 3 {
			wrapped = wrapped[:3]
			wrapped[2].Text = text.Truncate(wrapped[2].Text, innerMax, "…", a.buf.WidthMode())
			wrapped[2].Width = text.StringWidth(wrapped[2].Text, a.buf.WidthMode())
		}
		maxLineW := 0
		for _, wl := range wrapped {
			if wl.Width > maxLineW {
				maxLineW = wl.Width
			}
		}
		// Layout: "┃ <icon> <text> " -> 1 rail + 1 space + 2 icon + text + 1 right pad = maxLineW + 5.
		tw := min(maxToastW, maxLineW+6)
		th := len(wrapped)
		if tw <= 6 || y+th > screen.H-1 {
			continue
		}
		tx := max(1, stageRight-tw)
		r := buffer.Rect{X: tx, Y: y, W: tw, H: th}
		baseBG := t.Float
		if baseBG.IsNone() {
			baseBG = t.Plane
		}
		var tintAlpha uint8 = 36
		if t.Light {
			tintAlpha = 24
		}
		bg := bar.WithAlpha(tintAlpha).Over(baseBG)
		a.buf.PushOpacity(fade)
		if !shadowCol.IsNone() {
			a.buf.DrawDropShadow(r, shadowCol)
		}
		a.buf.FillRect(r, bg)
		for row := 0; row < th; row++ {
			a.buf.SetRune(r.X, r.Y+row, '┃', bar, color.None, 0)
			if row == 0 {
				a.buf.DrawText(r.X+2, r.Y, 2, icon, bar, color.None, buffer.AttrBold)
			}
			a.buf.DrawTextTrunc(r.X+4, r.Y+row, tw-5, wrapped[row].Text, t.TextPrimary, color.None, 0)
		}
		a.buf.PopOpacity()
		y += th + 1
	}
}

func toastStyle(tone ToastTone, t theme.Theme) (color.RGBA, string) {
	switch tone {
	case ToastOK:
		return t.Success, "✓ "
	case ToastWarn:
		return t.Warning, "▲ "
	case ToastError:
		return t.Danger, "✕ "
	default:
		return t.InfoColor(), "◇ "
	}
}

func (a *App) toastAnimating(now time.Time) bool {
	for _, ts := range a.toasts {
		if !now.Before(ts.expires) {
			return true
		}
	}
	return false
}

func (a *App) toastNeedsRepaint(now time.Time) bool {
	for _, ts := range a.toasts {
		if !now.Before(ts.expires) {
			return true
		}
		if toastFade(ts, now) != ts.lastFade {
			return true
		}
	}
	return false
}

func (a *App) tickInterval(now time.Time) time.Duration {
	if a.tl.Active() || a.toastAnimating(now) {
		return 16 * time.Millisecond
	}
	if a.keymap.LeaderArmed(now) || a.root.NeedsTick(now) || len(a.toasts) > 0 {
		return 80 * time.Millisecond
	}
	return 0
}

func (a *App) needsTick(now time.Time) bool {
	return a.tickInterval(now) > 0
}

// Run starts the blocking event loop until Quit(), Ctrl+C, EOF, or SIGINT/SIGTERM.
func (a *App) Run() error {
	inCh := make(chan []byte, 32)
	errCh := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := a.backend.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				inCh <- cp
			}
			if err != nil {
				errCh <- err
				return
			}
		}
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	var frameTicker *time.Ticker
	var frameCh <-chan time.Time
	var frameInterval time.Duration
	var escTimer *time.Timer
	var escCh <-chan time.Time
	var coalesceTimer *time.Timer
	var coalesceCh <-chan time.Time
	var lastRender time.Time
	urgent := true

	stopCoalesce := func() {
		if coalesceTimer != nil {
			coalesceTimer.Stop()
			coalesceTimer = nil
			coalesceCh = nil
		}
	}

	syncTimers := func(now time.Time) {
		want := a.tickInterval(now)
		if want > 0 {
			if frameTicker == nil {
				frameTicker = time.NewTicker(want)
				frameCh = frameTicker.C
				frameInterval = want
			} else if frameInterval != want {
				frameTicker.Reset(want)
				frameInterval = want
			}
		} else if frameTicker != nil {
			frameTicker.Stop()
			frameTicker = nil
			frameCh = nil
			frameInterval = 0
		}
		if a.parser.HasPending() {
			if escTimer == nil {
				escTimer = time.NewTimer(26 * time.Millisecond)
				escCh = escTimer.C
			}
		} else if escTimer != nil {
			escTimer.Stop()
			escTimer = nil
			escCh = nil
		}
	}
	defer func() {
		if frameTicker != nil {
			frameTicker.Stop()
		}
		if escTimer != nil {
			escTimer.Stop()
		}
		stopCoalesce()
		if a.titleSet {
			term.WriteTitle(a.backend, "", a.caps)
		}
	}()

	for !a.quit {
		now := time.Now()
		canRender := urgent || a.minFrameInterval <= 0 || lastRender.IsZero() || now.Sub(lastRender) >= a.minFrameInterval
		if canRender {
			stopCoalesce()
			if _, err := a.StepFrame(now, false); err != nil {
				return err
			}
			lastRender = now
			urgent = false
		} else if a.dirty && coalesceTimer == nil {
			wait := a.minFrameInterval - now.Sub(lastRender)
			coalesceTimer = time.NewTimer(wait)
			coalesceCh = coalesceTimer.C
		}
		syncTimers(now)

		select {
		case <-sigCh:
			a.quit = true
		case <-errCh:
			a.quit = true
		case <-a.postWake:
			a.drainPostBatch(time.Now(), maxPostBatch, maxPostDuration)
		case <-coalesceCh:
			coalesceTimer = nil
			coalesceCh = nil
			a.drainPostBatch(time.Now(), maxPostBatch, maxPostDuration)
			urgent = true
		case sz := <-a.backend.ResizeCh():
			// Coalesce burst SIGWINCH resizes to the latest dimensions.
			for {
				select {
				case next := <-a.backend.ResizeCh():
					sz = next
				default:
					goto applyResize
				}
			}
		applyResize:
			// Once DEC 2048 in-band resize is confirmed active, suppress redundant
			// asynchronous SIGWINCH events to eliminate drag-resize double-frame jitter.
			if !a.seenInBandResize {
				a.Dispatch(input.ResizeEvent{Cols: sz.Cols, Rows: sz.Rows}, time.Now())
				urgent = true
			}
		case chunk := <-inCh:
			tNow := time.Now()
			needUrgent := false
			for _, ev := range a.parser.Feed(chunk, tNow) {
				if re, ok := ev.(input.ResizeEvent); ok && (re.WidthPx > 0 || re.HeightPx > 0) {
					a.seenInBandResize = true
				}
				a.Dispatch(ev, tNow)
				switch e := ev.(type) {
				case input.MouseEvent:
					// Coalesce burst trackpad wheel/drag events inside minFrameInterval
					// (16ms / 60fps ceiling) while keeping clicks instantaneous.
					if e.Kind == input.MousePress || e.Kind == input.MouseRelease {
						needUrgent = true
					}
				default:
					needUrgent = true
				}
			}
			if needUrgent {
				urgent = true
			}
		case tNow := <-escCh:
			escTimer = nil
			escCh = nil
			for _, ev := range a.parser.FlushExpired(tNow) {
				a.Dispatch(ev, tNow)
			}
			urgent = true
		case tNow := <-frameCh:
			stopCoalesce()
			if _, err := a.StepFrame(tNow, false); err != nil {
				return err
			}
			lastRender = tNow
		}
	}
	return nil
}
