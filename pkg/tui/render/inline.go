package render

import (
	"io"
	"strconv"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/term"
)

// InlineRenderer renders a height-adaptive live viewport directly in the terminal's
// primary screen buffer (ScreenInline), keeping native scrollback history intact.
// It uses strictly relative vertical cursor positioning (CUU/CUD) — never absolute
// CUP — and supports committing finalized output permanently above the viewport via
// FlushAbove.
type InlineRenderer struct {
	front        *buffer.Buffer
	caps         term.Capabilities
	scratch      []byte
	activeHeight int // reserved rows currently occupied on screen
	cursorRow    int // 0-based hardware row offset inside the inline region
	forceFull    bool
	lastCursor   CursorSpec
	hasCursor    bool
}

// NewInline creates an InlineRenderer configured with host terminal capabilities.
func NewInline(caps term.Capabilities) *InlineRenderer {
	return &InlineRenderer{
		caps:      caps,
		scratch:   make([]byte, 0, 8*1024),
		forceFull: true,
	}
}

// ActiveHeight returns the number of primary-screen rows currently owned by the viewport.
func (r *InlineRenderer) ActiveHeight() int { return r.activeHeight }

// ForceFull requests a full repaint of the inline region on the next Render.
func (r *InlineRenderer) ForceFull() { r.forceFull = true }

// Release frees pooled glyph and hyperlink references held by the internal front buffer.
func (r *InlineRenderer) Release() {
	if r.front != nil {
		r.front.Release()
		r.front = nil
	}
	r.forceFull = true
}

// Render paints back inside the anchored inline region, smoothly growing or shrinking
// the reserved row block inside a synchronized update (?2026h/l) when supported.
func (r *InlineRenderer) Render(w io.Writer, back *buffer.Buffer, cursor CursorSpec) (FrameStats, error) {
	start := time.Now()
	if back == nil {
		return FrameStats{}, nil
	}
	bw, bh := back.Width(), back.Height()
	if bw <= 0 || bh <= 0 {
		return FrameStats{}, nil
	}

	full := r.forceFull || r.front == nil || r.front.Width() != bw || r.front.Height() != bh || r.activeHeight != bh
	if r.front != nil && (r.front.Pool() != back.Pool() || r.front.Links() != back.Links()) {
		r.front.Release()
		r.front = nil
		full = true
	}
	if r.front == nil {
		r.front = buffer.NewWithPools(bw, bh, back.Pool(), back.Links())
	} else if r.front.Width() != bw || r.front.Height() != bh {
		r.front.Resize(bw, bh)
		full = true
	}

	dmg := back.Damage()
	if !full && dmg.Empty() && r.hasCursor && r.lastCursor == cursor {
		return FrameStats{Duration: time.Since(start)}, nil
	}

	out := r.scratch[:0]
	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026h"...)
	}
	out = append(out, "\x1b[?25l"...)

	// Move from previous hardware row back to top row (0) of the inline region.
	if r.activeHeight == 0 {
		// Reserve bh rows beneath the current cursor row without overwriting scrollback.
		out = append(out, '\r')
		for range bh - 1 {
			out = append(out, "\r\n"...)
		}
		if bh > 1 {
			out = appendCSICount(out, bh-1, 'A')
		}
		out = append(out, '\r')
		r.activeHeight = bh
		r.cursorRow = 0
		full = true
	} else if bh > r.activeHeight {
		// Move to bottom reserved row, allocate extra rows, then return to row 0.
		if down := r.activeHeight - 1 - r.cursorRow; down > 0 {
			out = appendCSICount(out, down, 'B')
		}
		for range bh - r.activeHeight {
			out = append(out, "\r\n"...)
		}
		if bh > 1 {
			out = appendCSICount(out, bh-1, 'A')
		}
		out = append(out, '\r')
		r.activeHeight = bh
		r.cursorRow = 0
		full = true
	} else {
		if r.cursorRow > 0 {
			out = appendCSICount(out, r.cursorRow, 'A')
		}
		out = append(out, '\r')
		r.cursorRow = 0
	}

	bGlyphs := back.Glyphs()
	bWidths := back.Widths()
	bUncert := back.Uncertain()
	bFG := back.FGs()
	bBG := back.BGs()
	bAttrs := back.Attrs()
	bLinks := back.LinkIDs()
	bUL := back.UnderlineColors()
	pool := back.Pool()
	links := back.Links()

	curY, curX := 0, 0
	styleValid := false
	var curFG, curBG, curUL color.RGBA
	var curAttr buffer.Attr
	var curLink uint32
	changed := 0

	moveRel := func(tx, ty int) {
		if ty > curY {
			out = appendCSICount(out, ty-curY, 'B')
		} else if ty < curY {
			out = appendCSICount(out, curY-ty, 'A')
		}
		curY = ty
		if tx == 0 {
			out = append(out, '\r')
		} else if curX < 0 || tx != curX {
			out = appendCSICount(out, tx+1, 'G')
		}
		curX = tx
	}

	fGlyphs := r.front.Glyphs()
	fWidths := r.front.Widths()
	fFG := r.front.FGs()
	fBG := r.front.BGs()
	fAttrs := r.front.Attrs()
	fLinks := r.front.LinkIDs()
	fUL := r.front.UnderlineColors()
	checkUL := bUL != nil || fUL != nil

	for y := range bh {
		if !full && !dmg.RowDirty(y) {
			continue
		}
		off := y * bw
		rowChanged := full
		if !rowChanged {
			for x := range bw {
				i := off + x
				if bGlyphs[i] != fGlyphs[i] || bWidths[i] != fWidths[i] ||
					bFG[i] != fFG[i] || bBG[i] != fBG[i] || bAttrs[i] != fAttrs[i] ||
					bLinks[i] != fLinks[i] || (checkUL && colorAt(bUL, i) != colorAt(fUL, i)) {
					rowChanged = true
					break
				}
			}
		}
		if !rowChanged {
			continue
		}
		moveRel(0, y)
		for x := range bw {
			idx := off + x
			wCell := bWidths[idx]
			if wCell == 0 {
				continue
			}
			ul := colorAt(bUL, idx)
			fg, bg, attr, link := bFG[idx], bBG[idx], bAttrs[idx], bLinks[idx]
			if curX != x {
				moveRel(x, y)
			}
			if !styleValid || attr != curAttr || fg != curFG || bg != curBG || ul != curUL {
				out = appendSGRDelta(out, styleValid, curAttr, curFG, curBG, curUL, attr, fg, bg, ul, r.caps.TrueColor)
				curAttr, curFG, curBG, curUL = attr, fg, bg, ul
				styleValid = true
			}
			if link != curLink {
				out = appendOSC8(out, links.URL(link))
				curLink = link
			}
			g := bGlyphs[idx]
			out = pool.AppendUTF8(out, g)
			changed++
			if bUncert[idx] || (g.IsPooled() && !r.caps.Grapheme2027) {
				curX = -1
			} else {
				curX += int(wCell)
			}
		}
		if curLink != 0 {
			out = append(out, "\x1b]8;;\x07"...)
			curLink = 0
		}
		out = append(out, "\x1b[0m\x1b[K"...)
		styleValid = false
		curAttr, curFG, curBG, curUL = 0, color.None, color.None, color.None
	}

	// Clear leftover trailing lines when the inline viewport shrinks.
	if bh < r.activeHeight {
		moveRel(0, bh)
		out = append(out, "\x1b[J"...)
		r.activeHeight = bh
	}

	if curLink != 0 {
		out = append(out, "\x1b]8;;\x07"...)
	}
	out = append(out, "\x1b[0m"...)

	if cursor.Visible {
		cx := max(0, min(bw-1, cursor.X))
		cy := max(0, min(bh-1, cursor.Y))
		moveRel(cx, cy)
		if !r.hasCursor || r.lastCursor.Style != cursor.Style {
			out = append(out, "\x1b["...)
			out = strconv.AppendInt(out, int64(cursor.Style), 10)
			out = append(out, " q"...)
		}
		out = append(out, "\x1b[?25h"...)
	}
	r.cursorRow = curY

	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026l"...)
	}

	r.scratch = out
	if _, err := w.Write(out); err != nil {
		return FrameStats{}, err
	}

	r.front.CopyFrom(back)
	back.ClearDamage()
	r.forceFull = false
	r.lastCursor = cursor
	r.hasCursor = true
	return FrameStats{
		ChangedCells: changed,
		Bytes:        len(out),
		Duration:     time.Since(start),
		Full:         full,
	}, nil
}

// FlushAbove clears the active inline viewport, writes finalized lines directly into
// the terminal's native scrollback buffer, and forces the next Render to redraw the
// live viewport seamlessly beneath them.
func (r *InlineRenderer) FlushAbove(w io.Writer, lines ...string) error {
	if len(lines) == 0 {
		return nil
	}
	out := r.scratch[:0]
	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026h"...)
	}
	if r.activeHeight > 0 {
		if r.cursorRow > 0 {
			out = appendCSICount(out, r.cursorRow, 'A')
		}
		out = append(out, "\r\x1b[J"...)
	}
	for _, ln := range lines {
		out = append(out, ln...)
		out = append(out, "\r\n"...)
	}
	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026l"...)
	}
	r.scratch = out
	r.activeHeight = 0
	r.cursorRow = 0
	r.forceFull = true
	_, err := w.Write(out)
	return err
}

// Finish concludes an inline session, either erasing the live viewport or placing the
// shell cursor cleanly below the last rendered row.
func (r *InlineRenderer) Finish(w io.Writer, erase bool) error {
	out := r.scratch[:0]
	if r.activeHeight > 0 {
		if erase {
			if r.cursorRow > 0 {
				out = appendCSICount(out, r.cursorRow, 'A')
			}
			out = append(out, "\r\x1b[J"...)
		} else {
			if down := r.activeHeight - 1 - r.cursorRow; down > 0 {
				out = appendCSICount(out, down, 'B')
			}
			out = append(out, "\r\n"...)
		}
	}
	out = append(out, "\x1b[0m\x1b[?25h"...)
	r.scratch = out
	r.activeHeight = 0
	r.cursorRow = 0
	r.forceFull = true
	_, err := w.Write(out)
	return err
}
