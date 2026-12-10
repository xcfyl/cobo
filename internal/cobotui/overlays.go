package cobotui

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/markdown"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// listDialog is a reusable floating single-select picker overlay used by /mode, /model,
// /sessions, /undo, /mcp, and /extensions.
type listDialog struct {
	title    string
	subtitle string
	footer   string
	list     *widget.SelectList
	hitID    uint32
	onKey    func(ctx *scene.Context, ev input.KeyEvent) bool
	onClose  func(ctx *scene.Context, cancelled bool)
}

func newListDialog(alloc *scene.HitAlloc, title, footer string, capItems uint32) *listDialog {
	l := widget.NewSelectList(alloc, max(8, capItems))
	l.Locale = i18n.ZhCN
	l.LabelWidth = 22
	l.ShowCount = false
	return &listDialog{
		title:  title,
		footer: footer,
		list:   l,
		hitID:  alloc.One(),
	}
}

func (d *listDialog) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if ev.Code == input.KeyEscape {
		ctx.PopOverlay(true)
		return true
	}
	if d.onKey != nil && d.onKey(ctx, ev) {
		return true
	}
	d.list.HandleKey(ctx, ev)
	return true
}

func (d *listDialog) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	return d.list.HandleMouse(ctx, ev, hitID)
}

func (d *listDialog) OnClose(ctx *scene.Context, cancelled bool) {
	if d.onClose != nil {
		d.onClose(ctx, cancelled)
	}
}

func (d *listDialog) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	w := min(78, max(38, screen.W-6))
	wantH := min(max(8, len(d.list.Items)+5), max(8, screen.H-4))
	if d.subtitle != "" {
		wantH = min(wantH+1, max(8, screen.H-4))
	}
	box := layout.Center(screen, w, wantH)
	widget.PaintDialogFrame(ctx, box, d.hitID, t.Accent)

	rightHdr := "Esc 关闭"
	if len(d.list.Items) > 0 && len(d.list.Items) > max(1, wantH-5) {
		sel := max(0, min(len(d.list.Items)-1, d.list.Selected))
		rightHdr = fmt.Sprintf("%d/%d · Esc 关闭", sel+1, len(d.list.Items))
	}
	rw := text.StringWidth(rightHdr, b.WidthMode())
	b.DrawTextTrunc(box.X+3, box.Y+1, max(0, box.W-rw-7), d.title, t.TextPrimary, color.None, buffer.AttrBold)
	b.DrawText(box.Right()-rw-3, box.Y+1, rw, rightHdr, t.TextMuted, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	ly := box.Y + 3
	if d.subtitle != "" {
		b.DrawTextTrunc(box.X+3, ly, max(0, box.W-6), d.subtitle, t.TextMuted, color.None, 0)
		ly++
	}
	listR := buffer.Rect{X: box.X + 1, Y: ly, W: max(0, box.W-2), H: max(1, box.Bottom()-1-ly)}
	d.list.Paint(ctx, listR)
	if d.footer != "" {
		b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), " "+d.footer+" ", t.TextMuted, t.Float, 0)
	}
}

// formDialog wraps widget.Form inside a floating optical dialog frame.
type formDialog struct {
	form   *widget.Form
	footer string
	hitID  uint32
	onKey  func(ctx *scene.Context, ev input.KeyEvent) bool
}

func (fd *formDialog) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if fd.form != nil && fd.form.Locale.ID == "" {
		fd.form.Locale = i18n.ZhCN
	}
	if fd.onKey != nil && fd.onKey(ctx, ev) {
		return true
	}
	return fd.form.HandleKey(ctx, ev)
}
func (fd *formDialog) HandleMouse(_ *scene.Context, _ input.MouseEvent, _ uint32) bool { return false }
func (fd *formDialog) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	return fd.form.HandlePaste(ctx, ev)
}
func (fd *formDialog) OnClose(_ *scene.Context, _ bool) {}
func (fd *formDialog) Cursor(ctx *scene.Context) render.CursorSpec                     { return fd.form.Cursor(ctx) }
func (fd *formDialog) Paint(ctx *scene.Context, screen buffer.Rect) {
	if fd.form != nil && fd.form.Locale.ID == "" {
		fd.form.Locale = i18n.ZhCN
	}
	t := ctx.Theme
	b := ctx.Buf
	w := min(70, max(40, screen.W-6))
	h := min(len(fd.form.Fields)+8, max(10, screen.H-4))
	box := layout.Center(screen, w, h)
	widget.PaintDialogFrame(ctx, box, fd.hitID, t.Accent)
	b.DrawTextTrunc(box.X+3, box.Y+1, max(0, box.W-15), fd.form.Title, t.TextPrimary, color.None, buffer.AttrBold)
	b.DrawText(box.Right()-11, box.Y+1, 8, "Esc 关闭", t.TextMuted, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)
	inner := buffer.Rect{X: box.X + 2, Y: box.Y + 3, W: max(0, box.W-4), H: max(1, box.H-4)}
	fd.form.Paint(ctx, inner)
	if fd.footer != "" {
		b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), " "+fd.footer+" ", t.TextMuted, t.Float, 0)
	}
}

// diffInspectorOverlay renders multi-file git/edit diffs with Split/Unified toggle
// and scrollbar tucked cleanly on box.Right()-1 so code ellipsis never overlaps.
type diffInspectorOverlay struct {
	diffs   []diffview.Diff
	active  int
	split   bool
	loading bool
	errMsg  string
	scroll  *widget.ScrollBox
	tabs    *widget.Tabs
	hitID   uint32
	onSplit func(split bool)
}

func newDiffInspectorOverlay(alloc *scene.HitAlloc, diffs []diffview.Diff, active int, split bool, onSplit func(bool)) *diffInspectorOverlay {
	sb := widget.NewScrollBox(alloc, false)
	sb.Locale = i18n.ZhCN
	do := &diffInspectorOverlay{
		split:   split,
		scroll:  sb,
		tabs:    &widget.Tabs{HitBase: alloc.Range(32)},
		hitID:   alloc.One(),
		onSplit: onSplit,
	}
	do.setDiffs(diffs, active)
	return do
}

func (do *diffInspectorOverlay) setDiffs(diffs []diffview.Diff, active int) {
	do.diffs = diffs
	if len(diffs) == 0 {
		do.active = 0
		do.tabs.Labels = nil
		return
	}
	do.active = max(0, min(len(diffs)-1, active))
	labels := make([]string, min(len(diffs), 32))
	for i := range labels {
		p := diffs[i].Path
		if p == "" {
			p = fmt.Sprintf("file-%d", i+1)
		}
		labels[i] = filepath.Base(p)
	}
	do.tabs.Labels = labels
	do.tabs.Active = do.active
	do.scroll.ScrollOff = 0
}

func (do *diffInspectorOverlay) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	switch ev.Code {
	case input.KeyEscape:
		ctx.PopOverlay(false)
		return true
	case input.KeyUp:
		do.scroll.ScrollBy(-1)
		return true
	case input.KeyDown:
		do.scroll.ScrollBy(1)
		return true
	case input.KeyPageUp:
		do.scroll.ScrollBy(-max(4, do.scroll.LastRect().H-2))
		return true
	case input.KeyPageDown:
		do.scroll.ScrollBy(max(4, do.scroll.LastRect().H-2))
		return true
	case input.KeyTab:
		if len(do.diffs) > 1 {
			do.active = (do.active + 1) % len(do.diffs)
			do.tabs.Active = do.active
			do.scroll.ScrollOff = 0
		}
		return true
	case input.KeyText:
		if ev.Mod == 0 && ev.Text == "s" {
			do.split = !do.split
			if do.onSplit != nil {
				do.onSplit(do.split)
			}
			return true
		}
	}
	return true
}

func (do *diffInspectorOverlay) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft && len(do.tabs.Labels) > 0 {
		if hitID >= do.tabs.HitBase && hitID < do.tabs.HitBase+uint32(len(do.tabs.Labels)) {
			do.active = int(hitID - do.tabs.HitBase)
			do.tabs.Active = do.active
			do.scroll.ScrollOff = 0
			return true
		}
	}
	return do.scroll.HandleMouse(ctx, ev, hitID)
}

func (do *diffInspectorOverlay) OnClose(_ *scene.Context, _ bool) {}

func (do *diffInspectorOverlay) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	w := min(124, max(44, screen.W-4))
	h := min(32, max(10, screen.H-4))
	box := layout.Center(screen, w, h)
	widget.PaintDialogFrame(ctx, box, do.hitID, t.Accent)

	if do.loading {
		b.DrawText(box.X+3, box.Y+1, box.W-6, "Git Diff", t.TextPrimary, color.None, buffer.AttrBold)
		b.DrawText(box.X+3, box.Y+3, box.W-6, widget.SpinnerFrame(ctx.Now)+" 正在读取工作区变更…", t.TextSecondary, color.None, 0)
		return
	}
	if do.errMsg != "" {
		b.DrawText(box.X+3, box.Y+1, box.W-6, "Git Diff", t.TextPrimary, color.None, buffer.AttrBold)
		b.DrawTextTrunc(box.X+3, box.Y+3, box.W-6, "✕ "+do.errMsg, t.Danger, color.None, 0)
		return
	}
	if len(do.diffs) == 0 {
		b.DrawText(box.X+3, box.Y+1, box.W-6, "Git Diff", t.TextPrimary, color.None, buffer.AttrBold)
		b.DrawText(box.X+3, box.Y+3, box.W-6, "当前工作区干净，无未提交改动。", t.TextMuted, color.None, 0)
		b.DrawText(box.X+3, box.Bottom()-1, max(0, box.W-6), " Esc 关闭 ", t.TextMuted, t.Float, 0)
		return
	}

	cur := do.diffs[do.active]
	modeTag := "s: 统一 ○"
	if do.split && box.W >= 84 {
		modeTag = "s: 双栏 ●"
	}
	hdr := fmt.Sprintf("Diff (%d/%d) · %s  +%d -%d", do.active+1, len(do.diffs), CleanText(cur.Path), cur.Added, cur.Removed)
	b.DrawTextTrunc(box.X+3, box.Y+1, max(0, box.W-18), hdr, t.TextPrimary, color.None, buffer.AttrBold)
	mw := text.StringWidth(modeTag, b.WidthMode())
	b.DrawText(box.Right()-mw-2, box.Y+1, mw, modeTag, t.Accent, color.None, 0)

	do.tabs.Paint(ctx, buffer.Rect{X: box.X + 2, Y: box.Y + 2, W: max(0, box.W-4), H: 2})
	body := buffer.Rect{X: box.X + 2, Y: box.Y + 4, W: max(0, box.W-4), H: max(1, box.H-5)}

	var rows []widget.ScrollRow
	if do.split && body.W >= 78 {
		for _, sr := range cur.SplitRows() {
			srow := sr
			rows = append(rows, widget.ScrollRow{
				Paint: func(c *scene.Context, x, y, rw int) {
					diffview.PaintSplitRow(c.Buf, x, y, rw, srow, t)
				},
			})
		}
	} else {
		urows, _ := cur.UnifiedRows(0)
		for _, ur := range urows {
			urow := ur
			rows = append(rows, widget.ScrollRow{
				Paint: func(c *scene.Context, x, y, rw int) {
					diffview.PaintUnifiedRow(c.Buf, x, y, rw, urow, t)
				},
			})
		}
	}
	// Keep scrollbar tucked on outer dialog edge so code truncation ellipsis stays clean.
	do.scroll.BarX = box.Right() - 1
	do.scroll.PaintRows(ctx, body, rows)
	b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), " Tab 切换文件 · s 双栏/统一 · ↑↓/PgUp/PgDn 滚动 · Esc 关闭 ", t.TextMuted, t.Float, 0)
}

// textViewerOverlay displays scrollable ANSI-cleaned text (tool logs, !shell output).
type textViewerOverlay struct {
	title   string
	meta    string
	loading bool
	lines   []string
	scroll  *widget.ScrollBox
	hitID   uint32
}

func newTextViewerOverlay(alloc *scene.HitAlloc, title, meta string, lines []string) *textViewerOverlay {
	sb := widget.NewScrollBox(alloc, false)
	sb.Locale = i18n.ZhCN
	return &textViewerOverlay{
		title:  title,
		meta:   meta,
		lines:  lines,
		scroll: sb,
		hitID:  alloc.One(),
	}
}

func (tv *textViewerOverlay) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	switch ev.Code {
	case input.KeyEscape:
		ctx.PopOverlay(false)
	case input.KeyUp:
		tv.scroll.ScrollBy(-1)
	case input.KeyDown:
		tv.scroll.ScrollBy(1)
	case input.KeyPageUp:
		tv.scroll.ScrollBy(-max(4, tv.scroll.LastRect().H-2))
	case input.KeyPageDown:
		tv.scroll.ScrollBy(max(4, tv.scroll.LastRect().H-2))
	case input.KeyText:
		if ev.Mod == 0 && ev.Text == "c" && len(tv.lines) > 0 {
			method := ctx.Copy(strings.Join(tv.lines, "\n"))
			ctx.ShowToast("已复制输出 · "+method, scene.ToastOK)
		}
	}
	return true
}

func (tv *textViewerOverlay) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	return tv.scroll.HandleMouse(ctx, ev, hitID)
}
func (tv *textViewerOverlay) OnClose(_ *scene.Context, _ bool) {}
func (tv *textViewerOverlay) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	w := min(108, max(44, screen.W-6))
	h := min(28, max(10, screen.H-4))
	box := layout.Center(screen, w, h)
	widget.PaintDialogFrame(ctx, box, tv.hitID, t.Accent)
	b.DrawTextTrunc(box.X+3, box.Y+1, max(0, box.W-18), tv.title, t.TextPrimary, color.None, buffer.AttrBold)
	if tv.meta != "" {
		mw := text.StringWidth(tv.meta, b.WidthMode())
		b.DrawTextTrunc(box.Right()-mw-2, box.Y+1, mw, tv.meta, t.TextMuted, color.None, 0)
	}
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-3), '─', t.Hairline, color.None)
	body := buffer.Rect{X: box.X + 3, Y: box.Y + 3, W: max(0, box.W-5), H: max(1, box.H-4)}
	paintFooter := func() {
		b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), " ↑↓/PgUp/PgDn 滚动 · c 复制全部 · 拖选复制 · Esc 关闭 ", t.TextMuted, t.Float, 0)
	}
	if tv.loading {
		b.DrawText(body.X, body.Y, body.W, widget.SpinnerFrame(ctx.Now)+" 加载输出中…", t.TextSecondary, color.None, 0)
		paintFooter()
		return
	}
	if len(tv.lines) == 0 {
		b.DrawText(body.X, body.Y, body.W, "（无输出）", t.TextMuted, color.None, 0)
		paintFooter()
		return
	}
	rows := make([]widget.ScrollRow, len(tv.lines))
	for i, l := range tv.lines {
		ln := l
		rows[i] = widget.ScrollRow{
			Paint: func(c *scene.Context, x, y, rw int) {
				c.Buf.DrawTextTrunc(x, y, rw, ln, t.TextSecondary, color.None, 0)
			},
		}
	}
	tv.scroll.BarX = box.Right() - 1
	tv.scroll.PaintRows(ctx, body, rows)
	paintFooter()
}

// findDialog is an in-session search overlay implementing scene.CursorOwner with a real
// edit.Buffer so hardware IME candidate windows anchor accurately and editing feels native.
type findDialog struct {
	title      string
	query      *edit.Buffer
	list       *widget.SelectList
	hitID      uint32
	lastCursor render.CursorSpec
	onRefresh  func(q string) []widget.ListItem
	onPick     func(ctx *scene.Context, it widget.ListItem)
}

func newFindDialog(
	alloc *scene.HitAlloc,
	initial string,
	onRefresh func(q string) []widget.ListItem,
	onPick func(ctx *scene.Context, it widget.ListItem),
) *findDialog {
	l := widget.NewSelectList(alloc, 64)
	l.Locale = i18n.ZhCN
	l.LabelWidth = 12
	l.ShowCount = false
	l.EmptyText = "未找到匹配消息"
	buf := edit.NewBuffer()
	if strings.TrimSpace(initial) != "" {
		buf.SetText(strings.TrimSpace(initial))
	}
	fd := &findDialog{
		title:     "会话内搜索 · /find",
		query:     buf,
		list:      l,
		hitID:     alloc.One(),
		onRefresh: onRefresh,
		onPick:    onPick,
	}
	l.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		if fd.onPick != nil {
			fd.onPick(c, it)
		}
	}
	fd.rebuild()
	return fd
}

func (fd *findDialog) rebuild() {
	if fd.onRefresh != nil {
		fd.list.SetItems(fd.onRefresh(strings.TrimSpace(fd.query.Text())))
		fd.list.Selected = 0
	}
}

func (fd *findDialog) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if ev.Code == input.KeyEscape {
		ctx.PopOverlay(true)
		return true
	}
	if ev.Code == input.KeyUp || ev.Code == input.KeyDown || ev.Code == input.KeyPageUp || ev.Code == input.KeyPageDown || ev.Code == input.KeyEnter {
		fd.list.HandleKey(ctx, ev)
		return true
	}
	switch ev.Code {
	case input.KeyBackspace:
		if fd.query.Backspace(ctx.Now) {
			fd.rebuild()
		}
	case input.KeyDelete:
		if fd.query.Delete(ctx.Now) {
			fd.rebuild()
		}
	case input.KeyLeft:
		fd.query.MoveLeft(false)
	case input.KeyRight:
		fd.query.MoveRight(false)
	case input.KeyHome:
		fd.query.MoveLineStart(false)
	case input.KeyEnd:
		fd.query.MoveLineEnd(false)
	case input.KeyText:
		if ev.Mod == input.ModCtrl && strings.EqualFold(ev.Text, "u") {
			fd.query.Clear()
			fd.rebuild()
			return true
		}
		if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 && ev.Text != "" {
			fd.query.Insert(ev.Text, ctx.Now)
			fd.rebuild()
		}
	}
	return true
}

func (fd *findDialog) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	clean := strings.ReplaceAll(strings.ReplaceAll(ev.Text, "\r\n", " "), "\n", " ")
	if clean != "" {
		fd.query.Insert(clean, ctx.Now)
		fd.rebuild()
	}
	return true
}

func (fd *findDialog) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	return fd.list.HandleMouse(ctx, ev, hitID)
}

func (fd *findDialog) OnClose(_ *scene.Context, _ bool) {}
func (fd *findDialog) Cursor(_ *scene.Context) render.CursorSpec { return fd.lastCursor }

func (fd *findDialog) Paint(ctx *scene.Context, screen buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	w := min(84, max(42, screen.W-6))
	vis := max(1, min(len(fd.list.Items), 10))
	h := min(vis+5, max(7, screen.H-4))
	box := layout.Center(screen, w, h)
	widget.PaintDialogFrame(ctx, box, fd.hitID, t.Accent)

	rightTag := fmt.Sprintf("匹配 %d 条 · Esc", len(fd.list.Items))
	rw := text.StringWidth(rightTag, mode)
	qMax := max(4, box.W-rw-10)
	b.DrawText(box.X+3, box.Y+1, 2, "› ", t.Accent, color.None, buffer.AttrBold)
	q := fd.query.Text()
	if q == "" {
		b.DrawTextTrunc(box.X+5, box.Y+1, qMax, "输入关键词搜索对话与工具输出…", t.TextMuted, color.None, 0)
	} else {
		b.DrawTextTrunc(box.X+5, box.Y+1, qMax, q, t.TextPrimary, color.None, 0)
	}
	b.DrawText(box.Right()-rw-3, box.Y+1, rw, rightTag, t.TextMuted, color.None, 0)
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	listR := buffer.Rect{X: box.X + 1, Y: box.Y + 3, W: max(0, box.W-2), H: max(1, box.H-4)}
	fd.list.Paint(ctx, listR)
	b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), " ↑↓ 选择 · Enter 跳转 · Ctrl+U 清空 · Esc 关闭 ", t.TextMuted, t.Float, 0)

	beforeW := text.StringWidth(fd.query.Slice(0, fd.query.Cursor()), mode)
	fd.lastCursor = render.CursorSpec{
		X:       box.X + 5 + min(qMax, beforeW),
		Y:       box.Y + 1,
		Visible: true,
		Style:   render.CursorBar,
	}
}

// subagentsOverlay supports browsing subagents AND live streaming drill-down with bidirectional messaging.
type subagentsOverlay struct {
	root       *Root
	list       *widget.SelectList
	scroll     *widget.ScrollBox
	input      *widget.TextArea
	hitID      uint32
	backHitID  uint32
	detailID   string
	detailSnap *app.SubagentSnapshot
	detailMsgs []agent.Entry
	detailErr  string
	loading    bool
	cancelSSE  context.CancelFunc
	mdCache    *markdown.BlockCache
	lastCursor render.CursorSpec
}

func newSubagentsOverlay(root *Root, initialID string) *subagentsOverlay {
	so := &subagentsOverlay{
		root:      root,
		list:      widget.NewSelectList(root.alloc, 32),
		scroll:    widget.NewScrollBox(root.alloc, true),
		input:     widget.NewTextArea(root.alloc),
		hitID:     root.alloc.One(),
		backHitID: root.alloc.One(),
		mdCache:   markdown.NewBlockCache(128),
	}
	so.list.Locale = i18n.ZhCN
	so.scroll.Locale = i18n.ZhCN
	so.input.Locale = i18n.ZhCN
	so.list.LabelWidth = 20
	so.list.EmptyText = "当前会话暂无子 Agent 记录"
	so.list.OnConfirm = func(ctx *scene.Context, _ int, it widget.ListItem) {
		sa := it.Data.(app.SubagentEvent)
		so.openDetail(ctx, sa.ID)
	}
	so.input.MaxVisibleRows = 2
	so.input.Placeholder = "向运行中的子 Agent 发送消息（Tab 切换转向 »）…"
	so.input.OnToggleSteer = func(*scene.Context) { so.input.Steer = !so.input.Steer }
	so.input.OnSubmit = func(ctx *scene.Context, value string) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || so.detailID == "" || root.state == nil {
			return
		}
		sid := root.state.Snap.Session.ID
		aid := so.detailID
		kind := "followup"
		if so.input.Steer {
			kind = "steering"
			so.input.Steer = false
		}
		go func() {
			err := root.client.SendSubagentInput(context.Background(), sid, aid, agent.ID(), trimmed, kind)
			ctx.Post(func(c *scene.Context) {
				if err != nil {
					c.ShowToast("发送失败："+err.Error(), scene.ToastError)
				} else {
					c.ShowToast("已发送至子 Agent", scene.ToastOK)
				}
			})
		}()
	}
	so.syncList()
	if initialID != "" {
		so.detailID = initialID
	}
	return so
}

func (so *subagentsOverlay) syncList() {
	if so.root.state == nil {
		so.list.SetItems(nil)
		return
	}
	agents := so.root.state.Snap.Subagents
	var ordered []app.SubagentEvent
	for i := len(agents) - 1; i >= 0; i-- {
		if IsSubagentRunning(agents[i]) {
			ordered = append(ordered, agents[i])
		}
	}
	for i := len(agents) - 1; i >= 0; i-- {
		if !IsSubagentRunning(agents[i]) {
			ordered = append(ordered, agents[i])
		}
	}
	items := make([]widget.ListItem, len(ordered))
	for i, a := range ordered {
		desc := CleanText(a.Summary)
		if desc == "" {
			desc = CleanText(a.Detail)
		}
		if desc == "" {
			desc = CleanText(a.Task)
		}
		role := CleanText(a.Role)
		if role == "" {
			role = "task"
		}
		items[i] = widget.ListItem{
			ID:          a.ID,
			Label:       fmt.Sprintf("[%s] %s", role, subagentPhaseZH(a.Phase)),
			Description: singleLineSnippet(desc, 42),
			Tag:         CleanText(a.Model),
			Data:        a,
		}
	}
	so.list.SetItems(items)
}

func (so *subagentsOverlay) stopStream() {
	if so.cancelSSE != nil {
		so.cancelSSE()
		so.cancelSSE = nil
	}
}

func (so *subagentsOverlay) openDetail(ctx *scene.Context, agentID string) {
	so.stopStream()
	so.detailID = agentID
	so.detailSnap = nil
	so.detailMsgs = nil
	so.detailErr = ""
	so.loading = true
	if so.root.state == nil {
		return
	}
	sid := so.root.state.Snap.Session.ID
	sctx, cancel := context.WithCancel(context.Background())
	so.cancelSSE = cancel

	go func() {
		snap, err := so.root.client.SubagentSnapshot(sctx, sid, agentID)
		if err != nil {
			if sctx.Err() != nil {
				return
			}
			ctx.Post(func(*scene.Context) {
				if so.detailID == agentID {
					so.loading = false
					so.detailErr = err.Error()
				}
			})
			return
		}
		var msgs []agent.Entry
		for _, ev := range snap.Events {
			if ev.Type == "message.added" {
				var e agent.Entry
				if json.Unmarshal(ev.Data, &e) == nil {
					msgs = append(msgs, e)
				}
			}
		}
		after := snap.After
		ctx.Post(func(*scene.Context) {
			if so.detailID == agentID {
				so.loading = false
				cp := snap
				so.detailSnap = &cp
				so.detailMsgs = msgs
				so.scroll.ScrollToBottom()
			}
		})
		if !IsSubagentRunning(snap.Agent) {
			return
		}
		_ = so.root.client.StreamSubagentEvents(sctx, sid, agentID, after,
			func(ev app.Event) {
				ctx.Post(func(*scene.Context) {
					if so.detailID != agentID || so.detailSnap == nil || ev.ID <= so.detailSnap.After {
						return
					}
					so.detailSnap.After = ev.ID
					if ev.Type == "message.added" {
						var e agent.Entry
						if json.Unmarshal(ev.Data, &e) == nil {
							so.detailMsgs = append(so.detailMsgs, e)
						}
					} else if ev.Type == "subagent.updated" {
						var sa app.SubagentEvent
						if json.Unmarshal(ev.Data, &sa) == nil {
							so.detailSnap.Agent = sa
						}
					}
				})
			},
			func(p app.Partial) {
				ctx.Post(func(*scene.Context) {
					if so.detailID == agentID && so.detailSnap != nil && p.Revision >= so.detailSnap.Partial.Revision {
						so.detailSnap.Partial = p
					}
				})
			},
		)
	}()
}

func (so *subagentsOverlay) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	if so.detailID != "" {
		if ev.Code == input.KeyEscape {
			so.stopStream()
			so.detailID = ""
			so.lastCursor = render.CursorSpec{}
			return true
		}
		if ev.Code == input.KeyPageUp {
			so.scroll.ScrollBy(-max(3, so.scroll.LastRect().H-2))
			return true
		}
		if ev.Code == input.KeyPageDown {
			so.scroll.ScrollBy(max(3, so.scroll.LastRect().H-2))
			return true
		}
		if so.detailSnap != nil && so.detailSnap.CanSend && IsSubagentRunning(so.detailSnap.Agent) {
			return so.input.HandleKey(ctx, ev)
		}
		if ev.Code == input.KeyUp {
			so.scroll.ScrollBy(-1)
		} else if ev.Code == input.KeyDown {
			so.scroll.ScrollBy(1)
		}
		return true
	}
	if ev.Code == input.KeyEscape {
		ctx.PopOverlay(false)
		return true
	}
	so.list.HandleKey(ctx, ev)
	return true
}

func (so *subagentsOverlay) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	if so.detailID != "" {
		if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft && hitID == so.backHitID {
			so.stopStream()
			so.detailID = ""
			return true
		}
		return so.scroll.HandleMouse(ctx, ev, hitID)
	}
	return so.list.HandleMouse(ctx, ev, hitID)
}

func (so *subagentsOverlay) OnClose(_ *scene.Context, _ bool) { so.stopStream() }
func (so *subagentsOverlay) Cursor(_ *scene.Context) render.CursorSpec {
	return so.lastCursor
}

func (so *subagentsOverlay) Paint(ctx *scene.Context, screen buffer.Rect) {
	so.lastCursor = render.CursorSpec{}
	t := ctx.Theme
	b := ctx.Buf
	w := min(104, max(44, screen.W-6))
	h := min(28, max(12, screen.H-4))
	box := layout.Center(screen, w, h)
	widget.PaintDialogFrame(ctx, box, so.hitID, t.Accent)

	if so.detailID == "" {
		so.syncList()
		b.DrawTextTrunc(box.X+3, box.Y+1, max(0, box.W-14), "子 Agent 列表", t.TextPrimary, color.None, buffer.AttrBold)
		b.DrawText(box.Right()-10, box.Y+1, 8, "Esc 关闭", t.TextMuted, color.None, 0)
		b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-3), '─', t.Hairline, color.None)
		so.list.Paint(ctx, buffer.Rect{X: box.X + 1, Y: box.Y + 3, W: max(0, box.W-1), H: max(1, box.H-4)})
		b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), " ↑↓ 选择 · Enter 钻取会话 · Esc 关闭 ", t.TextMuted, t.Float, 0)
		return
	}

	// Trigger initial fetch if opened directly to an ID.
	if !so.loading && so.detailSnap == nil && so.detailErr == "" {
		so.openDetail(ctx, so.detailID)
	}

	title := so.detailID
	right := ""
	canSend := false
	if so.detailSnap != nil {
		title = fmt.Sprintf("[%s] %s", CleanText(so.detailSnap.Agent.Role), subagentPhaseZH(so.detailSnap.Agent.Phase))
		right = CleanText(so.detailSnap.Agent.Model)
		canSend = so.detailSnap.CanSend && IsSubagentRunning(so.detailSnap.Agent)
	}
	widget.Breadcrumb{
		BackLabel: "返回列表",
		Title:     title,
		Right:     right,
		BackHitID: so.backHitID,
	}.Paint(ctx, buffer.Rect{X: box.X + 3, Y: box.Y + 1, W: max(0, box.W-5), H: 1})
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-3), '─', t.Hairline, color.None)

	dockH := 0
	if canSend {
		dockH = 3
	}
	body := buffer.Rect{X: box.X + 3, Y: box.Y + 3, W: max(0, box.W-5), H: max(1, box.H-4-dockH)}
	if so.loading {
		b.DrawText(body.X, body.Y, body.W, widget.SpinnerFrame(ctx.Now)+" 加载子 Agent 会话…", t.TextSecondary, color.None, 0)
		return
	}
	if so.detailErr != "" {
		b.DrawTextTrunc(body.X, body.Y, body.W, "✕ "+so.detailErr, t.Danger, color.None, 0)
		return
	}

	var rows []widget.ScrollRow
	if so.detailSnap != nil && so.detailSnap.Report != "" && len(so.detailMsgs) == 0 {
		for _, ln := range so.mdCache.RenderCached("sub:rep:"+so.detailID, CleanText(so.detailSnap.Report), max(12, body.W), t, b.WidthMode(), false) {
			l := ln
			rows = append(rows, widget.ScrollRow{Paint: func(c *scene.Context, x, y, rw int) { markdown.PaintLine(c.Buf, x, y, rw, l) }})
		}
	}
	for _, m := range so.detailMsgs {
		txt := CleanText(strings.TrimSpace(m.Text))
		if txt == "" && len(m.Calls) > 0 {
			names := make([]string, len(m.Calls))
			for i, cl := range m.Calls {
				names[i] = cl.Name
			}
			line := "▸ 调用：" + strings.Join(names, ", ")
			rows = append(rows, widget.ScrollRow{Paint: func(c *scene.Context, x, y, rw int) {
				c.Buf.DrawTextTrunc(x, y, rw, line, t.TextMuted, color.None, 0)
			}})
			continue
		}
		if txt == "" || m.Role == "tool" {
			continue
		}
		if m.Role == "user" {
			for _, wl := range text.Wrap(txt, max(12, body.W-2), b.WidthMode()) {
				l := wl
				rows = append(rows, widget.ScrollRow{Paint: func(c *scene.Context, x, y, rw int) {
					c.Buf.SetRune(x, y, '▎', t.Accent, color.None, 0)
					c.Buf.DrawText(x+2, y, max(0, rw-2), l.Text, t.TextPrimary, color.None, buffer.AttrBold)
				}})
			}
			rows = append(rows, widget.ScrollRow{})
			continue
		}
		for _, ml := range so.mdCache.RenderCached(fmt.Sprintf("sub:%s:%d", so.detailID, m.Seq), txt, max(12, body.W), t, b.WidthMode(), false) {
			l := ml
			rows = append(rows, widget.ScrollRow{Paint: func(c *scene.Context, x, y, rw int) { markdown.PaintLine(c.Buf, x, y, rw, l) }})
		}
		rows = append(rows, widget.ScrollRow{})
	}
	if so.detailSnap != nil && strings.TrimSpace(so.detailSnap.Partial.Text) != "" {
		for _, ml := range so.mdCache.RenderCached("sub:p:"+so.detailID, CleanText(so.detailSnap.Partial.Text), max(12, body.W), t, b.WidthMode(), true) {
			l := ml
			rows = append(rows, widget.ScrollRow{Paint: func(c *scene.Context, x, y, rw int) { markdown.PaintLine(c.Buf, x, y, rw, l) }})
		}
	}
	so.scroll.BarX = box.Right() - 1
	so.scroll.PaintRows(ctx, body, rows)

	if canSend {
		ir := buffer.Rect{X: box.X + 2, Y: box.Bottom() - 1 - dockH, W: max(0, box.W-3), H: dockH}
		so.input.MetaLeft = "Enter 发送给子 Agent · Tab 转向 · Esc 返回"
		so.input.Paint(ctx, ir)
		so.lastCursor = so.input.Cursor(ctx)
	} else {
		b.DrawTextTrunc(box.X+3, box.Bottom()-1, max(0, box.W-6), " ↑↓/PgUp/PgDn 滚动 · Esc 返回列表 ", t.TextMuted, t.Float, 0)
	}
}

// Helper to split comma-separated policy rules cleanly.
func parseCSVList(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parsePositiveInt(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}
