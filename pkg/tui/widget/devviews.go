package widget

import (
	"fmt"
	stdimage "image"
	"regexp"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	tuiimg "github.com/xcfyl/cobo/pkg/tui/image"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/markdown"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/syntax"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

// MarkdownView renders Markdown using an incremental BlockCache with optional
// streaming mode, line numbers, custom block renderers, and code-block copy clicks.
type MarkdownView struct {
	id        string
	src       string
	streaming bool
	opts      markdown.RenderOptions
	cache     *markdown.BlockCache
	lines     []markdown.Line
	lastW     int
	lastTheme string
	dirty     bool
	node      *ui.Node

	OnCopyCode func(code string)
}

// NewMarkdownView constructs a retained MarkdownView node.
func NewMarkdownView(src string, opts ...markdown.RenderOptions) *MarkdownView {
	mv := &MarkdownView{
		id:    "md",
		src:   src,
		cache: markdown.NewBlockCache(128),
		dirty: true,
	}
	if len(opts) > 0 {
		mv.opts = opts[0]
	}
	mv.node = ui.NewNode(mv).SetDebugName("MarkdownView")
	return mv
}

// Node returns the underlying ui.Node.
func (mv *MarkdownView) Node() *ui.Node { return mv.node }

// SetSource updates the Markdown source text and triggers incremental layout/paint.
func (mv *MarkdownView) SetSource(src string, streaming bool) {
	if mv.src == src && mv.streaming == streaming {
		return
	}
	mv.src = src
	mv.streaming = streaming
	mv.dirty = true
	mv.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// Bind connects mv reactively to a string Signal/Computed (auto-disposed on unmount).
func (mv *MarkdownView) Bind(sig state.Readonly[string], streaming bool) *MarkdownView {
	mv.node.Effect(func(_ *ui.Node) func() {
		mv.SetSource(sig.Get(), streaming)
		return nil
	})
	return mv
}

func (mv *MarkdownView) ensureLines(w int, ctxTheme string, paint func() []markdown.Line) []markdown.Line {
	if !mv.dirty && mv.lastW == w && mv.lastTheme == ctxTheme {
		return mv.lines
	}
	mv.lines = paint()
	mv.lastW = w
	mv.lastTheme = ctxTheme
	mv.dirty = false
	return mv.lines
}

func (mv *MarkdownView) Measure(ctx *ui.MeasureCtx, availW, _ int) (int, int) {
	if availW <= 0 {
		return 0, 0
	}
	lines := mv.ensureLines(availW, ctx.Theme.ID, func() []markdown.Line {
		if mv.opts.ShowLineNumbers || len(mv.opts.BlockRenderers) > 0 {
			return markdown.RenderWithOptions(mv.src, availW, ctx.Theme, ctx.WidthMode, mv.opts)
		}
		return mv.cache.RenderCached(mv.id, mv.src, availW, ctx.Theme, ctx.WidthMode, mv.streaming)
	})
	return availW, len(lines)
}

func (mv *MarkdownView) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	lines := mv.ensureLines(r.W, ctx.Theme.ID, func() []markdown.Line {
		if mv.opts.ShowLineNumbers || len(mv.opts.BlockRenderers) > 0 {
			return markdown.RenderWithOptions(mv.src, r.W, ctx.Theme, ctx.Buf.WidthMode(), mv.opts)
		}
		return mv.cache.RenderCached(mv.id, mv.src, r.W, ctx.Theme, ctx.Buf.WidthMode(), mv.streaming)
	})
	for i := 0; i < len(lines) && i < r.H; i++ {
		markdown.PaintLine(ctx.Buf, r.X, r.Y+i, r.W, lines[i])
		ctx.Buf.SetRowWrapped(r.Y+i, lines[i].Wrapped)
		if mv.OnCopyCode != nil && lines[i].CopyText != "" && r.W >= 12 {
			lbl := "[copy]"
			ctx.Buf.DrawText(r.Right()-len(lbl)-1, r.Y+i, len(lbl), lbl, ctx.Theme.TextMuted, color.None, 0)
		}
	}
}

func (mv *MarkdownView) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	me, ok := ev.(ui.MouseEvent)
	if !ok || me.Kind != input.MousePress || me.Button != input.ButtonLeft || mv.OnCopyCode == nil {
		return
	}
	r := mv.node.ContentRect()
	row := me.Y - r.Y
	if row >= 0 && row < len(mv.lines) && mv.lines[row].CopyText != "" && me.X >= r.Right()-8 {
		mv.OnCopyCode(mv.lines[row].CopyText)
		ctx.StopPropagation()
	}
}

// Diagnostic marks a 1-based line and 0-based column range with an LSP-style curly underline.
type Diagnostic struct {
	Line     int // 1-based line number
	Col      int // 0-based inclusive start column
	EndCol   int // 0-based exclusive end column
	Severity Tone
	Message  string
}

// CodeView displays stateful syntax-highlighted source code with line numbers,
// active-line tinting, and curly-underline LSP diagnostic squiggles (SGR 4:3 + 58:2).
type CodeView struct {
	lines       []string
	lang        string
	tokens      [][]syntax.Token
	showNumbers bool
	activeLine  int // 1-based; 0 disables
	diags       []Diagnostic
	scrollY     int
	node        *ui.Node
}

// NewCodeView constructs a syntax-highlighted CodeView.
func NewCodeView(src, lang string) *CodeView {
	cv := &CodeView{
		lang:        lang,
		showNumbers: true,
	}
	cv.node = ui.NewNode(cv).SetDebugName("CodeView").Focusable(true)
	cv.SetCode(src, lang)
	return cv
}

// Node returns the underlying ui.Node.
func (cv *CodeView) Node() *ui.Node { return cv.node }

// SetCode updates source text and language, recomputing stateful cross-line tokens.
func (cv *CodeView) SetCode(src, lang string) {
	cv.lang = lang
	if src == "" {
		cv.lines = nil
		cv.tokens = nil
	} else {
		cv.lines = strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
		cv.tokens = syntax.TokenizeLines(cv.lines, lang)
	}
	cv.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// SetDiagnostics sets LSP diagnostics painted as colored curly underlines.
func (cv *CodeView) SetDiagnostics(diags []Diagnostic) {
	cv.diags = append(cv.diags[:0], diags...)
	cv.node.MarkDirty(ui.DirtyPaint)
}

// SetShowLineNumbers toggles the right-aligned line-number gutter.
func (cv *CodeView) SetShowLineNumbers(on bool) {
	cv.showNumbers = on
	cv.node.MarkDirty(ui.DirtyPaint)
}

// SetActiveLine highlights a 1-based source line (0 disables).
func (cv *CodeView) SetActiveLine(line int) {
	cv.activeLine = line
	cv.node.MarkDirty(ui.DirtyPaint)
}

func (cv *CodeView) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return availW, max(1, len(cv.lines))
}

func (cv *CodeView) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	ctx.Buf.FillRect(r, ctx.Theme.Plane)
	gutterW := 0
	if cv.showNumbers {
		digits := len(fmt.Sprintf("%d", max(1, len(cv.lines))))
		gutterW = digits + 2
		if gutterW >= r.W-2 {
			gutterW = 0
		}
	}
	maxOff := max(0, len(cv.lines)-r.H)
	if cv.scrollY > maxOff {
		cv.scrollY = maxOff
	}
	for row := 0; row < r.H && cv.scrollY+row < len(cv.lines); row++ {
		li := cv.scrollY + row
		lineNo := li + 1
		y := r.Y + row
		if cv.activeLine == lineNo {
			ctx.Buf.FillRect(buffer.Rect{X: r.X, Y: y, W: r.W, H: 1}, ctx.Theme.Hover)
		}
		codeX := r.X + gutterW
		codeW := r.W - gutterW
		if gutterW > 0 {
			numStr := fmt.Sprintf("%*d ", gutterW-1, lineNo)
			ctx.Buf.DrawText(r.X, y, gutterW, numStr, ctx.Theme.TextMuted, color.None, 0)
		}
		cx := codeX
		rem := codeW
		for _, tok := range cv.tokens[li] {
			if rem <= 0 {
				break
			}
			fg, bg := syntax.ColorFor(tok.Kind, ctx.Theme)
			txt := strings.ReplaceAll(tok.Text, "\t", "    ")
			n := ctx.Buf.DrawText(cx, y, rem, txt, fg, bg, 0)
			cx += n
			rem -= n
		}
		// Apply LSP curly underline diagnostics on matching cells.
		for _, d := range cv.diags {
			if d.Line != lineNo {
				continue
			}
			c0 := max(0, d.Col)
			c1 := max(c0+1, d.EndCol)
			ulCol := toneColor(d.Severity, ctx.Theme)
			for col := c0; col < c1 && col < codeW; col++ {
				sx := codeX + col
				snap := ctx.Buf.CellAt(sx, y)
				if snap.Width == 0 {
					continue
				}
				g := ctx.Buf.Pool().Intern(snap.Text)
				ctx.Buf.SetCell(sx, y, g, snap.Width, snap.Uncertain, snap.FG, color.None, snap.Attr|buffer.AttrCurlUnderline, 0)
				if g.IsPooled() {
					ctx.Buf.Pool().Release(g)
				}
				ctx.Buf.SetUnderlineColor(sx, y, ulCol)
			}
		}
	}
}

func (cv *CodeView) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	switch e := ev.(type) {
	case ui.MouseEvent:
		if e.Kind == input.MouseWheelUp {
			cv.scrollY = max(0, cv.scrollY-3)
			cv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		} else if e.Kind == input.MouseWheelDown {
			cv.scrollY = min(max(0, len(cv.lines)-cv.node.ContentRect().H), cv.scrollY+3)
			cv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	case ui.KeyEvent:
		switch e.Code {
		case input.KeyDown:
			cv.scrollY = min(max(0, len(cv.lines)-cv.node.ContentRect().H), cv.scrollY+1)
			cv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyUp:
			cv.scrollY = max(0, cv.scrollY-1)
			cv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	}
}

// DiffView renders a structured Myers/Patience syntax-tinted diff in unified or
// side-by-side split mode with hunk navigation (NextHunk / PrevHunk, keys 'n'/'p', 's' toggle)
// and smooth sticky-gutter horizontal panning (trackpad swipe, Shift+wheel, ←/→, h/l, 0).
type DiffView struct {
	diff        diffview.Diff
	cache       *DiffCache
	split       bool
	unifiedRows []diffview.UnifiedRow
	splitRows   []diffview.SplitRow
	hunkRows    []int
	scrollY     int
	scrollX     int
	maxScrollX  int
	lastW       int
	node        *ui.Node
}

// NewDiffView constructs a focusable DiffView widget.
func NewDiffView(d diffview.Diff, split bool) *DiffView {
	dv := &DiffView{split: split}
	dv.node = ui.NewNode(dv).SetDebugName("DiffView").Focusable(true)
	dv.SetDiff(d)
	return dv
}

// Node returns the underlying ui.Node.
func (dv *DiffView) Node() *ui.Node { return dv.node }

// SetDiff replaces the displayed diff and refreshes cached rows and hunk indices.
func (dv *DiffView) SetDiff(d diffview.Diff) {
	dv.diff = d
	dv.cache = NewDiffCache(d, text.WidthUnicode2027)
	dv.unifiedRows = dv.cache.UnifiedRows
	dv.splitRows = dv.cache.SplitRows
	dv.rebuildHunks()
	dv.scrollY = 0
	dv.scrollX = 0
	dv.maxScrollX = 0
	dv.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// SetSplit toggles between side-by-side split (true) and unified (false) presentation.
func (dv *DiffView) SetSplit(split bool) {
	if dv.split == split {
		return
	}
	dv.split = split
	dv.scrollX = 0
	dv.rebuildHunks()
	dv.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

// IsSplit reports whether side-by-side split mode is active.
func (dv *DiffView) IsSplit() bool { return dv.split }

// ScrollOffset returns the first visible diff row index.
func (dv *DiffView) ScrollOffset() int { return dv.scrollY }

// ScrollX returns the current horizontal pan offset in columns.
func (dv *DiffView) ScrollX() int { return dv.scrollX }

// MaxScrollX returns the maximum horizontal pan offset for the most recent viewport width.
func (dv *DiffView) MaxScrollX() int { return dv.maxScrollX }

// PanBy shifts horizontal scroll by delta columns, clamped cleanly to content bounds.
func (dv *DiffView) PanBy(delta int) bool {
	if dv.cache == nil {
		return false
	}
	w := dv.lastW
	if w <= 0 {
		w = dv.node.ContentRect().W
	}
	if w > 0 {
		useSplit := dv.split && w >= 60 && !dv.cache.PureCreate
		_, dv.maxScrollX = ClampDiffScrollX(dv.diff, dv.cache, useSplit, w, dv.scrollX, dv.cache.widthMode)
	}
	if dv.maxScrollX <= 0 {
		return false
	}
	next := max(0, min(dv.maxScrollX, dv.scrollX+delta))
	if next == dv.scrollX {
		return false
	}
	dv.scrollX = next
	dv.node.MarkDirty(ui.DirtyPaint)
	return true
}

// ResetPan resets horizontal scroll back to column 0.
func (dv *DiffView) ResetPan() bool {
	if dv.scrollX == 0 {
		return false
	}
	dv.scrollX = 0
	dv.node.MarkDirty(ui.DirtyPaint)
	return true
}

// NextHunk jumps to the next diff hunk header below the current scroll offset.
func (dv *DiffView) NextHunk() bool {
	for _, hr := range dv.hunkRows {
		if hr > dv.scrollY {
			dv.scrollY = hr
			dv.node.MarkDirty(ui.DirtyPaint)
			return true
		}
	}
	return false
}

// PrevHunk jumps to the nearest diff hunk header above the current scroll offset.
func (dv *DiffView) PrevHunk() bool {
	for i := len(dv.hunkRows) - 1; i >= 0; i-- {
		if dv.hunkRows[i] < dv.scrollY {
			dv.scrollY = dv.hunkRows[i]
			dv.node.MarkDirty(ui.DirtyPaint)
			return true
		}
	}
	return false
}

func (dv *DiffView) rebuildHunks() {
	if dv.split {
		dv.hunkRows = diffview.FindSplitHunkRows(dv.splitRows)
	} else {
		dv.hunkRows = diffview.FindHunkRows(dv.unifiedRows)
	}
}

func (dv *DiffView) totalRows() int {
	if dv.split {
		return len(dv.splitRows)
	}
	return len(dv.unifiedRows)
}

func (dv *DiffView) Measure(_ *ui.MeasureCtx, availW, _ int) (int, int) {
	return availW, max(1, dv.totalRows())
}

func (dv *DiffView) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if r.Empty() {
		return
	}
	wm := ctx.Buf.WidthMode()
	if dv.cache == nil || dv.cache.widthMode != wm {
		dv.cache = NewDiffCache(dv.diff, wm)
		dv.unifiedRows = dv.cache.UnifiedRows
		dv.splitRows = dv.cache.SplitRows
	}
	dv.lastW = r.W
	useSplit := dv.split && r.W >= 60 && !dv.cache.PureCreate
	dv.scrollX, dv.maxScrollX = ClampDiffScrollX(dv.diff, dv.cache, useSplit, r.W, dv.scrollX, wm)

	total := len(dv.unifiedRows)
	if useSplit {
		total = len(dv.splitRows)
	}
	maxOff := max(0, total-r.H)
	if dv.scrollY > maxOff {
		dv.scrollY = maxOff
	}
	for i := 0; i < r.H && dv.scrollY+i < total; i++ {
		if useSplit {
			diffview.PaintSplitRowAt(ctx.Buf, r.X, r.Y+i, r.W, dv.splitRows[dv.scrollY+i], ctx.Theme, dv.scrollX)
		} else {
			diffview.PaintUnifiedRowAt(ctx.Buf, r.X, r.Y+i, r.W, dv.unifiedRows[dv.scrollY+i], ctx.Theme, dv.scrollX)
		}
	}
}

func (dv *DiffView) OnEvent(ctx *ui.EventCtx, ev ui.Event) {
	maxOff := max(0, dv.totalRows()-dv.node.ContentRect().H)
	switch e := ev.(type) {
	case ui.MouseEvent:
		switch e.Kind {
		case input.MouseWheelLeft:
			if dv.PanBy(-6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelRight:
			if dv.PanBy(6) {
				ctx.StopPropagation()
			}
		case input.MouseWheelUp:
			if e.Mod&input.ModShift != 0 {
				if dv.PanBy(-6) {
					ctx.StopPropagation()
				}
				return
			}
			dv.scrollY = max(0, dv.scrollY-3)
			dv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.MouseWheelDown:
			if e.Mod&input.ModShift != 0 {
				if dv.PanBy(6) {
					ctx.StopPropagation()
				}
				return
			}
			dv.scrollY = min(maxOff, dv.scrollY+3)
			dv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	case ui.KeyEvent:
		if e.Code == input.KeyText && e.Mod == 0 {
			switch e.Text {
			case "s":
				dv.SetSplit(!dv.split)
				ctx.StopPropagation()
			case "n", "]":
				dv.NextHunk()
				ctx.StopPropagation()
			case "p", "[":
				dv.PrevHunk()
				ctx.StopPropagation()
			case "h":
				if dv.PanBy(-4) {
					ctx.StopPropagation()
				}
			case "l":
				if dv.PanBy(4) {
					ctx.StopPropagation()
				}
			case "0":
				if dv.ResetPan() {
					ctx.StopPropagation()
				}
			}
			return
		}
		switch e.Code {
		case input.KeyLeft:
			if dv.PanBy(-4) {
				ctx.StopPropagation()
			}
		case input.KeyRight:
			if dv.PanBy(4) {
				ctx.StopPropagation()
			}
		case input.KeyDown:
			dv.scrollY = min(maxOff, dv.scrollY+1)
			dv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyUp:
			dv.scrollY = max(0, dv.scrollY-1)
			dv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyPageDown:
			dv.scrollY = min(maxOff, dv.scrollY+max(1, dv.node.ContentRect().H-2))
			dv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		case input.KeyPageUp:
			dv.scrollY = max(0, dv.scrollY-max(1, dv.node.ContentRect().H-2))
			dv.node.MarkDirty(ui.DirtyPaint)
			ctx.StopPropagation()
		}
	}
}

type logEntry struct {
	id    int
	raw   string
	plain string
}

// LogViewer is a virtualized ANSI-aware streaming log pager with substring and regex search.
type LogViewer struct {
	entries  []logEntry
	nextID   int
	list     *VirtualList[logEntry, int]
	query    string
	re       *regexp.Regexp
	matches  []int // entry indices matching query
	matchCur int
}

// NewLogViewer creates a tail-sticky virtualized LogViewer.
func NewLogViewer(tailSticky bool) *LogViewer {
	lv := &LogViewer{matchCur: -1}
	lv.list = NewVirtualList[logEntry, int](&logRowRenderer{lv: lv})
	lv.list.SetTailSticky(tailSticky)
	lv.list.Node().SetDebugName("LogViewer")
	return lv
}

// Node returns the underlying ui.Node.
func (lv *LogViewer) Node() *ui.Node { return lv.list.Node() }

// List returns the underlying VirtualList.
func (lv *LogViewer) List() *VirtualList[logEntry, int] { return lv.list }

// SetLines replaces all log lines.
func (lv *LogViewer) SetLines(lines []string) {
	lv.entries = lv.entries[:0]
	lv.nextID = 0
	for _, ln := range lines {
		lv.nextID++
		lv.entries = append(lv.entries, logEntry{id: lv.nextID, raw: ln, plain: text.StripANSI(ln)})
	}
	lv.list.SetItems(lv.entries, func(e logEntry) int { return e.id })
	lv.recomputeMatches()
}

// AppendLines appends new streaming log lines.
func (lv *LogViewer) AppendLines(lines ...string) {
	if len(lines) == 0 {
		return
	}
	added := make([]logEntry, 0, len(lines))
	for _, ln := range lines {
		lv.nextID++
		e := logEntry{id: lv.nextID, raw: ln, plain: text.StripANSI(ln)}
		lv.entries = append(lv.entries, e)
		added = append(added, e)
	}
	lv.list.Append(added...)
	if lv.query != "" {
		lv.recomputeMatches()
	}
}

// Search compiles pattern (plain case-insensitive substring or regexp) and jumps to match 0.
func (lv *LogViewer) Search(pattern string, isRegex bool) error {
	lv.query = pattern
	lv.re = nil
	if pattern != "" && isRegex {
		re, err := regexp.Compile(pattern)
		if err != nil {
			lv.matches = nil
			lv.matchCur = -1
			return err
		}
		lv.re = re
	}
	lv.recomputeMatches()
	if len(lv.matches) > 0 {
		lv.matchCur = 0
		lv.list.ScrollToIndex(lv.matches[0], AlignCenter)
	}
	lv.list.Node().MarkDirty(ui.DirtyPaint)
	return nil
}

// MatchCount returns the total number of lines matching the active search query.
func (lv *LogViewer) MatchCount() int { return len(lv.matches) }

// CurrentMatch returns the 0-based line index of the active match, or -1.
func (lv *LogViewer) CurrentMatch() int {
	if lv.matchCur < 0 || lv.matchCur >= len(lv.matches) {
		return -1
	}
	return lv.matches[lv.matchCur]
}

// NextMatch advances to the next matching log line (wrapping).
func (lv *LogViewer) NextMatch() int {
	if len(lv.matches) == 0 {
		return -1
	}
	lv.matchCur = (lv.matchCur + 1) % len(lv.matches)
	row := lv.matches[lv.matchCur]
	lv.list.ScrollToIndex(row, AlignCenter)
	lv.list.Node().MarkDirty(ui.DirtyPaint)
	return row
}

// PrevMatch moves to the previous matching log line (wrapping).
func (lv *LogViewer) PrevMatch() int {
	if len(lv.matches) == 0 {
		return -1
	}
	lv.matchCur = (lv.matchCur - 1 + len(lv.matches)) % len(lv.matches)
	row := lv.matches[lv.matchCur]
	lv.list.ScrollToIndex(row, AlignCenter)
	lv.list.Node().MarkDirty(ui.DirtyPaint)
	return row
}

func (lv *LogViewer) recomputeMatches() {
	lv.matches = lv.matches[:0]
	lv.matchCur = -1
	if lv.query == "" {
		return
	}
	lowQ := strings.ToLower(lv.query)
	for i, e := range lv.entries {
		matched := false
		if lv.re != nil {
			matched = lv.re.MatchString(e.plain)
		} else {
			matched = strings.Contains(strings.ToLower(e.plain), lowQ)
		}
		if matched {
			lv.matches = append(lv.matches, i)
		}
	}
}

type logRowRenderer struct {
	lv *LogViewer
}

func (rr *logRowRenderer) Measure(_ logEntry, _ int, _ *ui.MeasureCtx) int { return 1 }

func (rr *logRowRenderer) Paint(e logEntry, idx int, r buffer.Rect, _ ItemState, ctx *ui.PaintCtx) {
	isCurrent := rr.lv.CurrentMatch() == idx
	if isCurrent {
		ctx.Buf.FillRect(r, ctx.Theme.Selected)
	}
	spans := text.ParseANSI(e.raw, ctx.Theme.TextPrimary, color.None)
	cx := r.X
	rem := r.W
	for _, sp := range spans {
		if rem <= 0 {
			break
		}
		n := ctx.Buf.DrawLinkedText(cx, r.Y, rem, sp.Text, sp.FG, sp.BG, sp.Attr, sp.Link)
		cx += n
		rem -= n
	}
	if rr.lv.query != "" {
		var loc []int
		if rr.lv.re != nil {
			loc = rr.lv.re.FindStringIndex(e.plain)
		} else if p := strings.Index(strings.ToLower(e.plain), strings.ToLower(rr.lv.query)); p >= 0 {
			loc = []int{p, p + len(rr.lv.query)}
		}
		if len(loc) == 2 {
			startCol := text.StringWidth(e.plain[:loc[0]], ctx.Buf.WidthMode())
			matchW := text.StringWidth(e.plain[loc[0]:loc[1]], ctx.Buf.WidthMode())
			tint := ctx.Theme.Warning.WithAlpha(90)
			if isCurrent {
				tint = ctx.Theme.Accent.WithAlpha(120)
			}
			ctx.Buf.TintBackground(buffer.Rect{X: r.X + startCol, Y: r.Y, W: matchW, H: 1}.Intersect(r), tint)
		}
	}
}

func (rr *logRowRenderer) OnClick(_ logEntry, idx int, _ uint32, ctx *ui.EventCtx) {
	rr.lv.list.Select(idx)
	ctx.MarkHandled()
}

// ImageView paints a Go image.Image inside a retained ui.Node using truecolor
// Unicode half-block glyphs ('▀') compatible with every terminal emulator.
type ImageView struct {
	img  stdimage.Image
	fit  tuiimg.FitMode
	node *ui.Node
}

// NewImageView creates an ImageView displaying img with FitContain by default.
func NewImageView(img stdimage.Image, fit ...tuiimg.FitMode) *ImageView {
	f := tuiimg.FitContain
	if len(fit) > 0 {
		f = fit[0]
	}
	iv := &ImageView{img: img, fit: f}
	iv.node = ui.NewNode(iv).SetDebugName("ImageView")
	return iv
}

// Node returns the underlying ui.Node.
func (iv *ImageView) Node() *ui.Node { return iv.node }

// SetImage replaces the displayed image.
func (iv *ImageView) SetImage(img stdimage.Image) {
	iv.img = img
	iv.node.MarkDirty(ui.DirtyLayout | ui.DirtyPaint)
}

func (iv *ImageView) Measure(_ *ui.MeasureCtx, availW, availH int) (int, int) {
	if iv.img == nil {
		return 0, 0
	}
	b := iv.img.Bounds()
	w := min(availW, max(1, b.Dx()))
	h := min(availH, max(1, (b.Dy()+1)/2))
	return w, h
}

func (iv *ImageView) Paint(ctx *ui.PaintCtx, r buffer.Rect) {
	if iv.img == nil || r.Empty() {
		return
	}
	tuiimg.PaintHalfblock(ctx.Buf, r, iv.img, iv.fit)
}
