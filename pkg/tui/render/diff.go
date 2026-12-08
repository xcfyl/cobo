package render

import (
	"io"
	"strconv"
	"time"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/term"
)

// CursorStyle maps directly to DECSCUSR (CSI Ps SP q) terminal cursor shapes.
type CursorStyle uint8

const (
	CursorDefault        CursorStyle = 0
	CursorBlockBlink     CursorStyle = 1
	CursorBlock          CursorStyle = 2
	CursorUnderlineBlink CursorStyle = 3
	CursorUnderline      CursorStyle = 4
	CursorBarBlink       CursorStyle = 5
	CursorBar            CursorStyle = 6
)

// CursorSpec describes the desired hardware terminal cursor at the end of a frame.
// Keeping the real hardware cursor aligned with the focused editor ensures native
// OS CJK IME candidate windows float right over the insertion point.
type CursorSpec struct {
	X, Y    int
	Visible bool
	Style   CursorStyle
}

// FrameStats records real-time profiling metrics for each rendered frame.
type FrameStats struct {
	ChangedCells int
	Bytes        int
	Duration     time.Duration
	Full         bool
}

// DiffRenderer diffs a SoA back buffer against the previous front buffer and
// emits minimal ANSI/SGR/OSC 8 bytes wrapped in CSI 2026 synchronized output.
// It reuses a scratch []byte buffer to achieve 0 heap allocations in steady state.
type DiffRenderer struct {
	front      *buffer.Buffer
	caps       term.Capabilities
	scratch    []byte
	forceFull  bool
	lastCursor CursorSpec
	hasCursor  bool
}

// New creates a DiffRenderer configured with detected host capabilities.
func New(caps term.Capabilities) *DiffRenderer {
	return &DiffRenderer{
		caps:      caps,
		scratch:   make([]byte, 0, 16*1024),
		forceFull: true,
	}
}

// SetCapabilities updates runtime capability flags (e.g. TrueColor, SyncOutput2026).
func (r *DiffRenderer) SetCapabilities(caps term.Capabilities) {
	r.caps = caps
	r.forceFull = true
}

// ForceFull requests a complete repaint on the next Render call (e.g. after resize).
func (r *DiffRenderer) ForceFull() {
	r.forceFull = true
}

// Release frees pooled glyph and hyperlink references retained by the internal front buffer.
func (r *DiffRenderer) Release() {
	if r.front != nil {
		r.front.Release()
		r.front = nil
		r.forceFull = true
	}
}

// Render computes the minimal delta from the previous frame to back, writes it to w,
// positions the hardware cursor, and updates the internal front buffer.
func (r *DiffRenderer) Render(w io.Writer, back *buffer.Buffer, cursor CursorSpec) (FrameStats, error) {
	start := time.Now()
	bw, bh := back.Width(), back.Height()
	if bw <= 0 || bh <= 0 {
		return FrameStats{}, nil
	}

	full := r.forceFull || r.front == nil || r.front.Width() != bw || r.front.Height() != bh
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

	out := r.scratch[:0]
	bGlyphs := back.Glyphs()
	bWidths := back.Widths()
	bUncert := back.Uncertain()
	bFG := back.FGs()
	bBG := back.BGs()
	bAttrs := back.Attrs()
	bLinks := back.LinkIDs()
	bUL := back.UnderlineColors()

	fGlyphs := r.front.Glyphs()
	fWidths := r.front.Widths()
	fFG := r.front.FGs()
	fBG := r.front.BGs()
	fAttrs := r.front.Attrs()
	fLinks := r.front.LinkIDs()
	fUL := r.front.UnderlineColors()
	checkUL := bUL != nil || fUL != nil

	pool := back.Pool()
	links := back.Links()

	// Fast check: because front and back share the ref-counted LinkPool, bLinks[i] == fLinks[i]
	// guarantees exact OSC 8 URL equality in O(1).
	changed := 0
	if !full {
		total := bw * bh
		if !checkUL {
			for i := range total {
				if bGlyphs[i] != fGlyphs[i] ||
					bWidths[i] != fWidths[i] ||
					bFG[i] != fFG[i] ||
					bBG[i] != fBG[i] ||
					bAttrs[i] != fAttrs[i] ||
					bLinks[i] != fLinks[i] {
					changed = 1
					break
				}
			}
		} else {
			for i := range total {
				if bGlyphs[i] != fGlyphs[i] ||
					bWidths[i] != fWidths[i] ||
					bFG[i] != fFG[i] ||
					bBG[i] != fBG[i] ||
					bAttrs[i] != fAttrs[i] ||
					bLinks[i] != fLinks[i] ||
					colorAt(bUL, i) != colorAt(fUL, i) {
					changed = 1
					break
				}
			}
		}
		if changed == 0 && r.hasCursor && r.lastCursor == cursor {
			return FrameStats{Duration: time.Since(start)}, nil
		}
		// Only cursor moved/changed shape — emit tiny cursor update without touching cells.
		if changed == 0 {
			out = appendCursor(out, cursor, bw, bh, r.lastCursor, r.hasCursor)
			r.lastCursor = cursor
			r.hasCursor = true
			r.scratch = out
			if _, err := w.Write(out); err != nil {
				return FrameStats{}, err
			}
			return FrameStats{Bytes: len(out), Duration: time.Since(start)}, nil
		}
	}

	changed = 0
	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026h"...)
	}
	// Hide hardware cursor while painting so it never flashes across cells mid-frame.
	out = append(out, "\x1b[?25l"...)
	if full {
		out = append(out, "\x1b[0m\x1b[H"...)
	}

	curX, curY := -1, -1
	styleValid := full
	var curFG, curBG, curUL color.RGBA
	var curAttr buffer.Attr
	var curLink uint32
	if full {
		curX, curY = 0, 0
	}

	for y := range bh {
		off := y * bw
		for x := range bw {
			idx := off + x
			wCell := bWidths[idx]
			if wCell == 0 {
				// Continuation half of a 2-column glyph is painted by its lead cell.
				continue
			}
			var ul color.RGBA
			if bUL != nil {
				ul = bUL[idx]
			}
			if !full {
				same := bGlyphs[idx] == fGlyphs[idx] &&
					wCell == fWidths[idx] &&
					bFG[idx] == fFG[idx] &&
					bBG[idx] == fBG[idx] &&
					bAttrs[idx] == fAttrs[idx] &&
					bLinks[idx] == fLinks[idx]
				if same && checkUL {
					same = ul == colorAt(fUL, idx)
				}
				if same && wCell == 2 && x+1 < bw {
					n := idx + 1
					same = bWidths[n] == fWidths[n] && bBG[n] == fBG[n] && bFG[n] == fFG[n]
					if same && checkUL {
						same = colorAt(bUL, n) == colorAt(fUL, n)
					}
				}
				if same {
					continue
				}
			}

			changed++
			if curY != y || curX != x {
				out = appendCUP(out, y+1, x+1)
				curX, curY = x, y
			}

			fg := bFG[idx]
			bg := bBG[idx]
			attr := bAttrs[idx]
			link := bLinks[idx]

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

			// Explicit CUP guardrail: after ambiguous multi-codepoint emoji (VS16/ZWJ/flags)
			// or pooled glyphs on terminals without mode 2027, force the next cell to issue
			// an explicit CUP so right-hand split borders can never drift by 1 column.
			if bUncert[idx] || (g.IsPooled() && !r.caps.Grapheme2027) {
				curX = -1
			} else {
				curX += int(wCell)
			}
		}
	}

	if curLink != 0 {
		out = append(out, "\x1b]8;;\x07"...)
	}
	out = append(out, "\x1b[0m"...)
	out = appendCursor(out, cursor, bw, bh, r.lastCursor, false)

	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026l"...)
	}

	r.scratch = out
	if _, err := w.Write(out); err != nil {
		return FrameStats{}, err
	}

	// Sync front buffer in-place without reallocating slices.
	r.syncFront(back)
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

func (r *DiffRenderer) syncFront(back *buffer.Buffer) {
	pool := back.Pool()
	bG := back.Glyphs()
	fG := r.front.Glyphs()
	for i := range bG {
		if fG[i] != bG[i] {
			if fG[i].IsPooled() {
				pool.Release(fG[i])
			}
			if bG[i].IsPooled() {
				pool.Retain(bG[i])
			}
			fG[i] = bG[i]
		}
	}
	copy(r.front.Widths(), back.Widths())
	copy(r.front.Uncertain(), back.Uncertain())
	copy(r.front.FGs(), back.FGs())
	copy(r.front.BGs(), back.BGs())
	copy(r.front.Attrs(), back.Attrs())

	if back.HasLinks() || r.front.HasLinks() {
		links := back.Links()
		bL := back.LinkIDs()
		fL := r.front.LinkIDs()
		anyLink := false
		for i := range bL {
			if fL[i] != bL[i] {
				if fL[i] != 0 {
					links.Release(fL[i])
				}
				if bL[i] != 0 {
					links.Retain(bL[i])
				}
				fL[i] = bL[i]
			}
			if fL[i] != 0 {
				anyLink = true
			}
		}
		r.front.SetHasLinks(anyLink)
	}
	r.front.SyncUnderlineColors(back)
}

func colorAt(s []color.RGBA, idx int) color.RGBA {
	if s == nil {
		return color.None
	}
	return s[idx]
}

func appendCUP(dst []byte, row, col int) []byte {
	dst = append(dst, "\x1b["...)
	dst = strconv.AppendInt(dst, int64(row), 10)
	dst = append(dst, ';')
	dst = strconv.AppendInt(dst, int64(col), 10)
	return append(dst, 'H')
}

func appendOSC8(dst []byte, url string) []byte {
	dst = append(dst, "\x1b]8;;"...)
	dst = append(dst, url...)
	return append(dst, '\x07')
}

func appendCursor(dst []byte, c CursorSpec, w, h int, prev CursorSpec, prevValid bool) []byte {
	if !c.Visible {
		if !prevValid || prev.Visible {
			dst = append(dst, "\x1b[?25l"...)
		}
		return dst
	}
	x := max(0, min(w-1, c.X))
	y := max(0, min(h-1, c.Y))
	dst = appendCUP(dst, y+1, x+1)
	if !prevValid || prev.Style != c.Style {
		dst = append(dst, "\x1b["...)
		dst = strconv.AppendInt(dst, int64(c.Style), 10)
		dst = append(dst, " q"...)
	}
	return append(dst, "\x1b[?25h"...)
}

func appendSGRDelta(
	dst []byte,
	valid bool,
	curAttr buffer.Attr, curFG, curBG, curUL color.RGBA,
	attr buffer.Attr, fg, bg, ul color.RGBA,
	trueColor bool,
) []byte {
	needReset := !valid || (curAttr&^attr != 0)
	dst = append(dst, "\x1b["...)
	first := true
	sep := func() {
		if !first {
			dst = append(dst, ';')
		}
		first = false
	}

	if needReset {
		sep()
		dst = append(dst, '0')
		curAttr = 0
		curFG = color.None
		curBG = color.None
		curUL = color.None
	}

	added := attr &^ curAttr
	if added&buffer.AttrBold != 0 {
		sep()
		dst = append(dst, '1')
	}
	if added&buffer.AttrDim != 0 {
		sep()
		dst = append(dst, '2')
	}
	if added&buffer.AttrItalic != 0 {
		sep()
		dst = append(dst, '3')
	}
	if added&buffer.AttrCurlUnderline != 0 {
		sep()
		dst = append(dst, "4:3"...)
	} else if added&buffer.AttrUnderline != 0 {
		sep()
		dst = append(dst, '4')
	}
	if added&buffer.AttrBlink != 0 {
		sep()
		dst = append(dst, '5')
	}
	if added&buffer.AttrInverse != 0 {
		sep()
		dst = append(dst, '7')
	}
	if added&buffer.AttrStrike != 0 {
		sep()
		dst = append(dst, '9')
	}

	if fg != curFG {
		sep()
		if fg.IsNone() {
			dst = append(dst, "39"...)
		} else if trueColor {
			dst = append(dst, "38;2;"...)
			dst = strconv.AppendInt(dst, int64(fg.R), 10)
			dst = append(dst, ';')
			dst = strconv.AppendInt(dst, int64(fg.G), 10)
			dst = append(dst, ';')
			dst = strconv.AppendInt(dst, int64(fg.B), 10)
		} else {
			dst = append(dst, "38;5;"...)
			dst = strconv.AppendInt(dst, int64(fg.ToANSI256()), 10)
		}
	}

	if bg != curBG {
		sep()
		if bg.IsNone() {
			dst = append(dst, "49"...)
		} else if trueColor {
			dst = append(dst, "48;2;"...)
			dst = strconv.AppendInt(dst, int64(bg.R), 10)
			dst = append(dst, ';')
			dst = strconv.AppendInt(dst, int64(bg.G), 10)
			dst = append(dst, ';')
			dst = strconv.AppendInt(dst, int64(bg.B), 10)
		} else {
			dst = append(dst, "48;5;"...)
			dst = strconv.AppendInt(dst, int64(bg.ToANSI256()), 10)
		}
	}

	if ul != curUL {
		sep()
		if ul.IsNone() {
			dst = append(dst, "59"...)
		} else if trueColor {
			// Use ITU T.416 colon subparameters so terminals without SGR 58 ignore
			// it safely instead of misinterpreting ";2;" as dim or ";0" as reset.
			dst = append(dst, "58:2::"...)
			dst = strconv.AppendInt(dst, int64(ul.R), 10)
			dst = append(dst, ':')
			dst = strconv.AppendInt(dst, int64(ul.G), 10)
			dst = append(dst, ':')
			dst = strconv.AppendInt(dst, int64(ul.B), 10)
		} else {
			dst = append(dst, "58:5:"...)
			dst = strconv.AppendInt(dst, int64(ul.ToANSI256()), 10)
		}
	}

	return append(dst, 'm')
}
