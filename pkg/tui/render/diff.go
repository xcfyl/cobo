package render

import (
	"io"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/text"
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

// FrameStats records real-time profiling and zero-flicker metrics for each rendered frame.
type FrameStats struct {
	ChangedCells int
	Bytes        int
	Duration     time.Duration
	Full         bool
	Sync2026     bool // true when frame was wrapped in CSI ?2026h ... CSI ?2026l
	CursorReset  bool // true when DECSCUSR or redundant ?25l/?25h was emitted while cursor stayed visible
	ControlsSent int  // queued control sequences (e.g. OSC 2) merged atomically into this frame
	Scrolled     bool // true when VT102 DECSTBM + DL/IL hardware scroll accelerated this frame
}

// DiffRenderer diffs a SoA back buffer against the previous front buffer and
// emits minimal ANSI/SGR/OSC 8 bytes wrapped in CSI 2026 synchronized output.
// It consumes back.Damage() row bitsets to touch only dirty rows/spans, optimizes
// SGR transitions, cursor motion, EL trailing blanks, VT102 hardware scroll regions,
// and REP runs, and reuses scratch buffers to achieve 0 heap allocations in steady state.
type DiffRenderer struct {
	front         *buffer.Buffer
	prevDamage    buffer.Damage
	caps          term.Capabilities
	scratch       []byte
	pendingCtrl   []byte
	pendingCount  int
	frontHash     []uint64
	backHash      []uint64
	backNonBlank  []bool
	rowStationary []bool
	forceFull     bool
	lastCursor    CursorSpec
	hasCursor     bool
}

// New creates a DiffRenderer configured with detected host capabilities.
func New(caps term.Capabilities) *DiffRenderer {
	return &DiffRenderer{
		caps:      caps,
		scratch:   make([]byte, 0, 16*1024),
		forceFull: true,
	}
}

// SetCapabilities updates runtime capability flags (e.g. TrueColor, SyncOutput2026, RepeatChar).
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
		r.prevDamage.Clear()
		r.forceFull = true
	}
}

// PrevDamage returns the damage tracker from the most recently swapped frame.
func (r *DiffRenderer) PrevDamage() *buffer.Damage {
	return &r.prevDamage
}

// Front returns the most recently rendered front buffer (may be nil before the first Render).
func (r *DiffRenderer) Front() *buffer.Buffer {
	return r.front
}

// QueueControl schedules a terminal control sequence (such as an OSC 2 title update)
// to be flushed atomically inside the next synchronized frame write so zero
// out-of-band writes split frame delivery.
func (r *DiffRenderer) QueueControl(seq []byte) {
	if len(seq) == 0 {
		return
	}
	r.pendingCtrl = append(r.pendingCtrl, seq...)
	r.pendingCount++
}

// HasPendingControl reports whether queued out-of-band control bytes await flush.
func (r *DiffRenderer) HasPendingControl() bool {
	return len(r.pendingCtrl) > 0
}

// Render computes the minimal delta from the previous frame to back, writes it to w,
// positions the hardware cursor, syncs only damaged spans into the internal front buffer,
// and clears back's damage bitset.
func (r *DiffRenderer) Render(w io.Writer, back *buffer.Buffer, cursor CursorSpec) (FrameStats, error) {
	return r.renderInternal(w, &back, cursor, false)
}

// RenderSwap works like Render, but performs an O(1) front/back pointer swap instead
// of copying damaged cells into front. Retained compositors should union the returned
// prevDamage with the next frame's current damage (2-frame double-buffer damage rule)
// before repainting *backPtr.
func (r *DiffRenderer) RenderSwap(w io.Writer, backPtr **buffer.Buffer, cursor CursorSpec) (*buffer.Damage, FrameStats, error) {
	if backPtr == nil || *backPtr == nil {
		return nil, FrameStats{}, nil
	}
	st, err := r.renderInternal(w, backPtr, cursor, true)
	return &r.prevDamage, st, err
}

func (r *DiffRenderer) renderInternal(w io.Writer, backPtr **buffer.Buffer, cursor CursorSpec, swap bool) (FrameStats, error) {
	start := time.Now()
	back := *backPtr
	if back == nil {
		return FrameStats{}, nil
	}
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

	dmg := back.Damage()
	if !full && dmg.Empty() {
		if r.hasCursor && r.lastCursor == cursor && len(r.pendingCtrl) == 0 {
			return FrameStats{Duration: time.Since(start), Sync2026: r.caps.SyncOutput2026}, nil
		}
		out := r.scratch[:0]
		ctrlCount := r.pendingCount
		if len(r.pendingCtrl) > 0 {
			out = append(out, r.pendingCtrl...)
			r.pendingCtrl = r.pendingCtrl[:0]
			r.pendingCount = 0
		}
		curReset := false
		if !r.hasCursor || r.lastCursor != cursor {
			out, curReset = appendCursor(out, cursor, bw, bh, r.lastCursor, r.hasCursor, false)
			r.lastCursor = cursor
			r.hasCursor = true
		}
		r.scratch = out
		if len(out) > 0 {
			if _, err := w.Write(out); err != nil {
				return FrameStats{}, err
			}
		}
		return FrameStats{
			Bytes:        len(out),
			Duration:     time.Since(start),
			Sync2026:     r.caps.SyncOutput2026,
			CursorReset:  curReset,
			ControlsSent: ctrlCount,
		}, nil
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

	// Fast check restricted strictly to damaged spans.
	// Because front and back share the ref-counted LinkPool, bLinks[i] == fLinks[i]
	// guarantees exact OSC 8 URL equality in O(1).
	if !full {
		anyDiff := false
		for y := dmg.NextDirtyRow(0); y >= 0; y = dmg.NextDirtyRow(y + 1) {
			x0, x1, _ := dmg.RowSpan(y)
			off := y * bw
			if x0 > 0 && bWidths[off+x0] == 0 {
				x0--
			}
			if x1 < bw && bWidths[off+x1] == 0 {
				x1++
			}
			if !checkUL {
				for x := x0; x < x1; x++ {
					i := off + x
					if bGlyphs[i] != fGlyphs[i] ||
						bWidths[i] != fWidths[i] ||
						bFG[i] != fFG[i] ||
						bBG[i] != fBG[i] ||
						bAttrs[i] != fAttrs[i] ||
						bLinks[i] != fLinks[i] {
						anyDiff = true
						break
					}
				}
			} else {
				for x := x0; x < x1; x++ {
					i := off + x
					if bGlyphs[i] != fGlyphs[i] ||
						bWidths[i] != fWidths[i] ||
						bFG[i] != fFG[i] ||
						bBG[i] != fBG[i] ||
						bAttrs[i] != fAttrs[i] ||
						bLinks[i] != fLinks[i] ||
						colorAt(bUL, i) != colorAt(fUL, i) {
						anyDiff = true
						break
					}
				}
			}
			if anyDiff {
				break
			}
		}
		if !anyDiff {
			back.ClearDamage()
			if swap {
				r.prevDamage.Clear()
			}
			if r.hasCursor && r.lastCursor == cursor && len(r.pendingCtrl) == 0 {
				return FrameStats{Duration: time.Since(start), Sync2026: r.caps.SyncOutput2026}, nil
			}
			ctrlCount := r.pendingCount
			if len(r.pendingCtrl) > 0 {
				out = append(out, r.pendingCtrl...)
				r.pendingCtrl = r.pendingCtrl[:0]
				r.pendingCount = 0
			}
			curReset := false
			if !r.hasCursor || r.lastCursor != cursor {
				out, curReset = appendCursor(out, cursor, bw, bh, r.lastCursor, r.hasCursor, false)
				r.lastCursor = cursor
				r.hasCursor = true
			}
			r.scratch = out
			if len(out) > 0 {
				if _, err := w.Write(out); err != nil {
					return FrameStats{}, err
				}
			}
			return FrameStats{
				Bytes:        len(out),
				Duration:     time.Since(start),
				Sync2026:     r.caps.SyncOutput2026,
				CursorReset:  curReset,
				ControlsSent: ctrlCount,
			}, nil
		}
	}

	changed := 0
	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026h"...)
	}
	ctrlCount := r.pendingCount
	if len(r.pendingCtrl) > 0 {
		out = append(out, r.pendingCtrl...)
		r.pendingCtrl = r.pendingCtrl[:0]
		r.pendingCount = 0
	}
	// Hide hardware cursor during mid-frame painting ONLY when synchronized output
	// (?2026) is unavailable or the cursor is transitioning from visible to hidden.
	// With ?2026 active, steady visible (true->true) AND steady hidden (false->false)
	// frames emit zero ?25l/?25h/DECSCUSR sequences so GPU terminal cursor layers
	// (e.g. iTerm2 Metal) never reset cursor blink or shape.
	hidCursor := false
	if r.caps.SyncOutput2026 {
		if !r.hasCursor || (r.lastCursor.Visible && !cursor.Visible) {
			out = append(out, "\x1b[?25l"...)
			hidCursor = true
		}
	} else {
		if !r.hasCursor || r.lastCursor.Visible {
			out = append(out, "\x1b[?25l"...)
			hidCursor = true
		}
	}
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

	// VT102 hardware scroll-region optimization (DECSTBM + DL/IL): when a vertical
	// transcript scroll shifts a contiguous multi-row band, ask the terminal to move
	// unchanged rows in hardware (~22 bytes) and mirror the shift in r.front so only
	// newly revealed rows (and any 1-col scrollbar thumb) are transmitted.
	scrolled := false
	if !full && r.caps.ScrollRegion && bh >= 6 {
		if top, bot, delta, ok := r.detectScroll(back, dmg, checkUL); ok {
			out = append(out, "\x1b[0m\x1b["...)
			out = strconv.AppendInt(out, int64(top+1), 10)
			out = append(out, ';')
			out = strconv.AppendInt(out, int64(bot+1), 10)
			out = append(out, "r\x1b["...)
			out = strconv.AppendInt(out, int64(top+1), 10)
			out = append(out, ";1H\x1b["...)
			if delta > 0 {
				out = strconv.AppendInt(out, int64(delta), 10)
				out = append(out, 'M') // DL: pull content UP inside [top..bot]
			} else {
				out = strconv.AppendInt(out, int64(-delta), 10)
				out = append(out, 'L') // IL: push content DOWN inside [top..bot]
			}
			out = append(out, "\x1b[r"...)
			curX, curY = -1, -1
			styleValid = false
			curFG, curBG, curUL, curAttr = color.None, color.None, color.None, 0
			r.front.ShiftRows(top, bot, delta)
			dmg.MarkRect(buffer.Rect{X: 0, Y: top, W: bw, H: bot - top + 1})
			scrolled = true
		}
	}

	cellSame := func(x, idx int, wCell uint8, ul color.RGBA) bool {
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
		return same
	}

	emitRow := func(y, x0, x1 int) {
		off := y * bw
		if !full && x0 > 0 && bWidths[off+x0] == 0 {
			x0--
		}
		for x := x0; x < x1; x++ {
			idx := off + x
			wCell := bWidths[idx]
			if wCell == 0 {
				continue
			}
			var ul color.RGBA
			if bUL != nil {
				ul = bUL[idx]
			}
			if !full && cellSame(x, idx, wCell, ul) {
				continue
			}

			fg := bFG[idx]
			bg := bBG[idx]
			attr := bAttrs[idx]
			link := bLinks[idx]
			g := bGlyphs[idx]

			// VT100 EL (CSI K) trailing-blank compression with BCE: whenever the entire
			// remaining row suffix [x..bw) is uniform plain spaces on bg (no attr/link/ul),
			// replace 4+ dirty space cells with a single 3-byte `\x1b[K`. Cuts theme switches,
			// X-Ray expands, and Apple Terminal.app full-row frames by 50-70%.
			if r.caps.EraseLine && g == text.SpaceGlyph && wCell == 1 && !bUncert[idx] &&
				attr == 0 && link == 0 && (!checkUL || ul.IsNone()) && bw-x >= 4 {
				allBlank := true
				needUpdate := 1
				for k := x + 1; k < bw; k++ {
					ni := off + k
					if bGlyphs[ni] != text.SpaceGlyph || bWidths[ni] != 1 || bUncert[ni] ||
						bBG[ni] != bg || bAttrs[ni] != 0 || bLinks[ni] != 0 ||
						(checkUL && !colorAt(bUL, ni).IsNone()) {
						allBlank = false
						break
					}
					if full || !cellSame(k, ni, 1, color.None) {
						needUpdate++
					}
				}
				if allBlank && needUpdate >= 4 {
					if curY != y || curX != x {
						out = appendMoveCursor(out, curX, curY, x, y)
						curX, curY = x, y
					}
					eraseFG := fg
					if styleValid {
						eraseFG = curFG
					}
					if !styleValid || curAttr != 0 || curBG != bg || !curUL.IsNone() {
						out = appendSGRDelta(out, styleValid, curAttr, curFG, curBG, curUL, 0, eraseFG, bg, color.None, r.caps.TrueColor)
						curAttr, curFG, curBG, curUL = 0, eraseFG, bg, color.None
						styleValid = true
					}
					if curLink != 0 {
						out = appendOSC8(out, "")
						curLink = 0
					}
					out = append(out, "\x1b[K"...)
					changed += needUpdate
					return
				}
			}

			if curY != y || curX != x {
				out = appendMoveCursor(out, curX, curY, x, y)
				curX, curY = x, y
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
			// Optional ECMA-48 REP (CSI Pn b) compression for long homogeneous runs.
			if r.caps.RepeatChar && wCell == 1 && !bUncert[idx] && !g.IsPooled() && g.Rune() >= 0x20 {
				runLen := 1
				for x+runLen < x1 {
					ni := idx + runLen
					if bGlyphs[ni] != g || bWidths[ni] != 1 || bUncert[ni] ||
						bFG[ni] != fg || bBG[ni] != bg || bAttrs[ni] != attr || bLinks[ni] != link ||
						(checkUL && colorAt(bUL, ni) != ul) {
						break
					}
					if !full && cellSame(x+runLen, ni, 1, ul) {
						break
					}
					runLen++
				}
				rep := runLen - 1
				glyphBytes := utf8.RuneLen(g.Rune())
				if glyphBytes > 0 && rep > 1 && glyphBytes*rep > repSeqLen(rep) {
					out = pool.AppendUTF8(out, g)
					out = append(out, "\x1b["...)
					out = strconv.AppendInt(out, int64(rep), 10)
					out = append(out, 'b')
					changed += runLen
					curX += runLen
					x += runLen - 1
					continue
				}
			}

			out = pool.AppendUTF8(out, g)
			changed++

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

	if full {
		for y := range bh {
			emitRow(y, 0, bw)
		}
	} else {
		for y := dmg.NextDirtyRow(0); y >= 0; y = dmg.NextDirtyRow(y + 1) {
			x0, x1, _ := dmg.RowSpan(y)
			emitRow(y, x0, x1)
		}
	}

	if curLink != 0 {
		out = append(out, "\x1b]8;;\x07"...)
	}
	out = append(out, "\x1b[0m"...)
	var curReset bool
	out, curReset = appendCursor(out, cursor, bw, bh, r.lastCursor, r.hasCursor, hidCursor)

	if r.caps.SyncOutput2026 {
		out = append(out, "\x1b[?2026l"...)
	}

	r.scratch = out
	if _, err := w.Write(out); err != nil {
		return FrameStats{}, err
	}

	if swap {
		if full {
			r.prevDamage.Resize(bw, bh)
			r.prevDamage.MarkAll()
		} else {
			r.prevDamage.CopyFrom(dmg)
		}
		hg := back.HitGrid()
		wm := back.WidthMode()
		back.ClearDamage()
		*backPtr, r.front = r.front, back
		(*backPtr).AttachHitGrid(hg)
		(*backPtr).SetWidthMode(wm)
		(*backPtr).ClearDamage()
	} else {
		r.syncFront(back, full)
		back.ClearDamage()
	}
	r.forceFull = false
	r.lastCursor = cursor
	r.hasCursor = true

	return FrameStats{
		ChangedCells: changed,
		Bytes:        len(out),
		Duration:     time.Since(start),
		Full:         full,
		Sync2026:     r.caps.SyncOutput2026,
		CursorReset:  curReset,
		ControlsSent: ctrlCount,
		Scrolled:     scrolled,
	}, nil
}

// detectScroll identifies a dominant vertical row shift within the dirty band so
// VT102 DECSTBM + DL/IL can move unchanged rows in hardware. Returns (top, bot, delta, true)
// where [top, bot] is inclusive and delta > 0 means content moved UP (new rows at bottom).
func (r *DiffRenderer) detectScroll(back *buffer.Buffer, dmg *buffer.Damage, checkUL bool) (top, bot, delta int, ok bool) {
	bw, bh := back.Width(), back.Height()
	dirtyCount := 0
	yLo, yHi := bh, -1
	for y := dmg.NextDirtyRow(0); y >= 0; y = dmg.NextDirtyRow(y + 1) {
		dirtyCount++
		if y < yLo {
			yLo = y
		}
		if y+1 > yHi {
			yHi = y + 1
		}
	}
	if dirtyCount < 4 || yHi-yLo < 6 {
		return 0, 0, 0, false
	}

	// Exclude the rightmost column on wide viewports so a moving 1-cell overlay
	// scrollbar thumb never defeats scroll detection (the cell diff patches it after).
	compareW := bw
	if bw >= 12 {
		compareW = bw - 1
	}

	if cap(r.frontHash) < bh {
		r.frontHash = make([]uint64, bh)
		r.backHash = make([]uint64, bh)
		r.backNonBlank = make([]bool, bh)
		r.rowStationary = make([]bool, bh)
	} else {
		r.frontHash = r.frontHash[:bh]
		r.backHash = r.backHash[:bh]
		r.backNonBlank = r.backNonBlank[:bh]
		r.rowStationary = r.rowStationary[:bh]
	}

	bG, bW, bFG, bBG, bA, bL, bUL := back.Glyphs(), back.Widths(), back.FGs(), back.BGs(), back.Attrs(), back.LinkIDs(), back.UnderlineColors()
	fG, fW, fFG, fBG, fA, fL, fUL := r.front.Glyphs(), r.front.Widths(), r.front.FGs(), r.front.BGs(), r.front.Attrs(), r.front.LinkIDs(), r.front.UnderlineColors()

	hashRow := func(y int, g []text.Glyph, w []uint8, fg, bg []color.RGBA, a []buffer.Attr, l []uint32, ul []color.RGBA) (uint64, bool) {
		const (
			offset64 = 14695981039346656037
			prime64  = 1099511628211
		)
		var h uint64 = offset64
		nonBlank := false
		off := y * bw
		for x := 0; x < compareW; x++ {
			i := off + x
			gi := g[i]
			if gi != text.SpaceGlyph {
				nonBlank = true
			}
			v := uint64(gi) ^ (uint64(w[i]) << 32) ^ (uint64(a[i]) << 40) ^ (uint64(l[i]) << 48)
			h ^= v
			h *= prime64
			c := uint64(fg[i].R) | uint64(fg[i].G)<<8 | uint64(fg[i].B)<<16 | uint64(fg[i].A)<<24 |
				uint64(bg[i].R)<<32 | uint64(bg[i].G)<<40 | uint64(bg[i].B)<<48 | uint64(bg[i].A)<<56
			h ^= c
			h *= prime64
			if checkUL && ul != nil {
				u := ul[i]
				h ^= uint64(u.R) | uint64(u.G)<<8 | uint64(u.B)<<16 | uint64(u.A)<<24
				h *= prime64
			}
		}
		return h, nonBlank
	}

	rowsEqual := func(by, fy int) bool {
		boff := by * bw
		foff := fy * bw
		for x := 0; x < compareW; x++ {
			bi, fi := boff+x, foff+x
			if bG[bi] != fG[fi] || bW[bi] != fW[fi] || bFG[bi] != fFG[fi] ||
				bBG[bi] != fBG[fi] || bA[bi] != fA[fi] || bL[bi] != fL[fi] {
				return false
			}
			if checkUL && colorAt(bUL, bi) != colorAt(fUL, fi) {
				return false
			}
		}
		return true
	}

	for y := yLo; y < yHi; y++ {
		r.frontHash[y], _ = hashRow(y, fG, fW, fFG, fBG, fA, fL, fUL)
		bhv, nb := hashRow(y, bG, bW, bFG, bBG, bA, bL, bUL)
		r.backHash[y] = bhv
		r.backNonBlank[y] = nb
		r.rowStationary[y] = nb && bhv == r.frontHash[y] && rowsEqual(y, y)
	}

	maxShift := min(20, (yHi-yLo)/2)
	bestScore := 0
	var bestTop, bestBot, bestDelta int

	evalShift := func(d int) {
		absD := d
		if absD < 0 {
			absD = -absD
		}
		runStart := -1
		for y := yLo; y <= yHi; y++ {
			matched := false
			if y < yHi && !r.rowStationary[y] {
				fy := y + d
				if fy >= yLo && fy < yHi && r.backHash[y] == r.frontHash[fy] && rowsEqual(y, fy) {
					matched = true
				}
			}
			if matched {
				if runStart < 0 {
					runStart = y
				}
				continue
			}
			if runStart >= 0 {
				rs, re := runStart, y-1
				runStart = -1
				// Compute implied [rTop, rBot] and trim so we never clobber stationary chrome.
				var rTop, rBot int
				if d > 0 {
					rTop = rs
					for re >= rs {
						rBot = re + d
						if rBot < yHi {
							clobbers := false
							for k := re + 1; k <= rBot; k++ {
								if r.rowStationary[k] {
									clobbers = true
									break
								}
							}
							if !clobbers {
								break
							}
						}
						re--
					}
					rBot = re + d
				} else {
					rBot = re
					for rs <= re {
						rTop = rs - absD
						if rTop >= yLo {
							clobbers := false
							for k := rTop; k < rs; k++ {
								if r.rowStationary[k] {
									clobbers = true
									break
								}
							}
							if !clobbers {
								break
							}
						}
						rs++
					}
					rTop = rs - absD
				}
				matchedRows := re - rs + 1
				if matchedRows < 4 || matchedRows < absD {
					continue
				}
				nonBlankMatches := 0
				for k := rs; k <= re; k++ {
					if r.backNonBlank[k] {
						nonBlankMatches++
					}
				}
				if nonBlankMatches < 2 {
					continue
				}
				score := nonBlankMatches*8 + matchedRows*2 - absD*3
				if score > bestScore {
					bestScore = score
					bestTop, bestBot, bestDelta = rTop, rBot, d
				}
			}
		}
	}

	for d := 1; d <= maxShift; d++ {
		evalShift(d)
		evalShift(-d)
	}
	if bestScore <= 0 {
		return 0, 0, 0, false
	}
	return bestTop, bestBot, bestDelta, true
}

func (r *DiffRenderer) syncFront(back *buffer.Buffer, full bool) {
	bw, bh := back.Width(), back.Height()
	dmg := back.Damage()
	if full || dmg.All() {
		r.syncSpan(back, 0, bw*bh)
		if back.HasLinks() || r.front.HasLinks() {
			r.front.SetHasLinks(r.syncLinkSpan(back, 0, bw*bh))
		}
		r.front.SyncUnderlineColors(back)
		return
	}

	syncLinks := back.HasLinks() || r.front.HasLinks()
	bW := back.Widths()
	bUL := back.UnderlineColors()
	fUL := r.front.UnderlineColors()
	if bUL != nil && fUL == nil {
		r.front.SyncUnderlineColors(back)
		fUL = r.front.UnderlineColors()
	}
	for y := dmg.NextDirtyRow(0); y >= 0; y = dmg.NextDirtyRow(y + 1) {
		x0, x1, _ := dmg.RowSpan(y)
		off := y * bw
		if x0 > 0 && bW[off+x0] == 0 {
			x0--
		}
		if x1 < bw && bW[off+x1] == 0 {
			x1++
		}
		lo, hi := off+x0, off+x1
		r.syncSpan(back, lo, hi)
		if syncLinks {
			if r.syncLinkSpan(back, lo, hi) {
				r.front.SetHasLinks(true)
			}
		}
		if bUL != nil {
			copy(fUL[lo:hi], bUL[lo:hi])
		} else if fUL != nil {
			clear(fUL[lo:hi])
		}
	}
	if bUL == nil && fUL != nil {
		r.front.SyncUnderlineColors(back)
	}
}

func (r *DiffRenderer) syncSpan(back *buffer.Buffer, lo, hi int) {
	pool := back.Pool()
	bG := back.Glyphs()
	fG := r.front.Glyphs()
	for i := lo; i < hi; i++ {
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
	copy(r.front.Widths()[lo:hi], back.Widths()[lo:hi])
	copy(r.front.Uncertain()[lo:hi], back.Uncertain()[lo:hi])
	copy(r.front.FGs()[lo:hi], back.FGs()[lo:hi])
	copy(r.front.BGs()[lo:hi], back.BGs()[lo:hi])
	copy(r.front.Attrs()[lo:hi], back.Attrs()[lo:hi])
}

func (r *DiffRenderer) syncLinkSpan(back *buffer.Buffer, lo, hi int) bool {
	links := back.Links()
	bL := back.LinkIDs()
	fL := r.front.LinkIDs()
	anyLink := false
	for i := lo; i < hi; i++ {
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
	return anyLink
}

func colorAt(s []color.RGBA, idx int) color.RGBA {
	if s == nil {
		return color.None
	}
	return s[idx]
}

func repSeqLen(n int) int {
	switch {
	case n < 10:
		return 4 // ESC [ d b
	case n < 100:
		return 5
	case n < 1000:
		return 6
	default:
		return 7
	}
}

func appendCUP(dst []byte, row, col int) []byte {
	if row == 1 && col == 1 {
		return append(dst, "\x1b[H"...)
	}
	dst = append(dst, "\x1b["...)
	dst = strconv.AppendInt(dst, int64(row), 10)
	dst = append(dst, ';')
	dst = strconv.AppendInt(dst, int64(col), 10)
	return append(dst, 'H')
}

// appendMoveCursor emits the shortest safe VT cursor positioning sequence from (curX, curY)
// to (x, y). When curX < 0 or curY < 0 (e.g. after uncertain emoji widths), it always emits
// an explicit CUP so terminal column drift can never propagate.
func appendMoveCursor(dst []byte, curX, curY, x, y int) []byte {
	if curX < 0 || curY < 0 {
		return appendCUP(dst, y+1, x+1)
	}
	var cupBuf [16]byte
	best := appendCUP(cupBuf[:0], y+1, x+1)

	var altBuf [16]byte
	if curY == y {
		if x == 0 {
			return append(dst, '\r')
		}
		if x > curX {
			alt := appendCSICount(altBuf[:0], x-curX, 'C')
			if len(alt) < len(best) {
				best = alt
			}
		} else if x < curX {
			alt := appendCSICount(altBuf[:0], curX-x, 'D')
			if len(alt) < len(best) {
				best = alt
			}
			var chaBuf [12]byte
			cha := appendCSICount(chaBuf[:0], x+1, 'G')
			if len(cha) < len(best) {
				best = cha
			}
		}
	} else if curX == x {
		if y > curY {
			alt := appendCSICount(altBuf[:0], y-curY, 'B')
			if len(alt) < len(best) {
				best = alt
			}
		} else if y < curY {
			alt := appendCSICount(altBuf[:0], curY-y, 'A')
			if len(alt) < len(best) {
				best = alt
			}
		}
	}
	return append(dst, best...)
}

func appendCSICount(dst []byte, n int, final byte) []byte {
	dst = append(dst, "\x1b["...)
	if n != 1 {
		dst = strconv.AppendInt(dst, int64(n), 10)
	}
	return append(dst, final)
}

func appendOSC8(dst []byte, url string) []byte {
	dst = append(dst, "\x1b]8;;"...)
	dst = append(dst, url...)
	return append(dst, '\x07')
}

func appendCursor(dst []byte, c CursorSpec, w, h int, prev CursorSpec, prevValid bool, hidThisFrame bool) ([]byte, bool) {
	if !c.Visible {
		if !hidThisFrame && (!prevValid || prev.Visible) {
			dst = append(dst, "\x1b[?25l"...)
		}
		return dst, false
	}
	x := max(0, min(w-1, c.X))
	y := max(0, min(h-1, c.Y))
	dst = appendCUP(dst, y+1, x+1)
	reset := false
	if !prevValid || prev.Style != c.Style {
		dst = append(dst, "\x1b["...)
		dst = strconv.AppendInt(dst, int64(c.Style), 10)
		dst = append(dst, " q"...)
		if prevValid && prev.Visible {
			reset = true
		}
	}
	if hidThisFrame || !prevValid || !prev.Visible {
		dst = append(dst, "\x1b[?25h"...)
		if prevValid && prev.Visible && hidThisFrame {
			reset = true
		}
	}
	return dst, reset
}

func appendSGRDelta(
	dst []byte,
	valid bool,
	curAttr buffer.Attr, curFG, curBG, curUL color.RGBA,
	attr buffer.Attr, fg, bg, ul color.RGBA,
	trueColor bool,
) []byte {
	if !valid {
		return encodeSGRReset(dst, attr, fg, bg, ul, trueColor)
	}
	if curAttr&^attr == 0 {
		return encodeSGRSelective(dst, curAttr, curFG, curBG, curUL, attr, fg, bg, ul, trueColor)
	}
	// Compare selective attribute-off codes (22/23/24/25/27/29) against full reset (0)
	// in zero-alloc stack buffers and pick whichever sequence is strictly shorter.
	var resetBuf, selBuf [96]byte
	r := encodeSGRReset(resetBuf[:0], attr, fg, bg, ul, trueColor)
	s := encodeSGRSelective(selBuf[:0], curAttr, curFG, curBG, curUL, attr, fg, bg, ul, trueColor)
	if len(s) < len(r) {
		return append(dst, s...)
	}
	return append(dst, r...)
}

func encodeSGRReset(dst []byte, attr buffer.Attr, fg, bg, ul color.RGBA, trueColor bool) []byte {
	dst = append(dst, "\x1b[0"...)
	dst = appendSGRParams(dst, false, 0, color.None, color.None, color.None, attr, fg, bg, ul, trueColor)
	return append(dst, 'm')
}

func encodeSGRSelective(
	dst []byte,
	curAttr buffer.Attr, curFG, curBG, curUL color.RGBA,
	attr buffer.Attr, fg, bg, ul color.RGBA,
	trueColor bool,
) []byte {
	dst = append(dst, "\x1b["...)
	first := true
	sep := func() {
		if !first {
			dst = append(dst, ';')
		}
		first = false
	}

	removed := curAttr &^ attr
	if removed&(buffer.AttrBold|buffer.AttrDim) != 0 {
		sep()
		dst = append(dst, "22"...)
		curAttr &^= buffer.AttrBold | buffer.AttrDim
	}
	if removed&buffer.AttrItalic != 0 {
		sep()
		dst = append(dst, "23"...)
		curAttr &^= buffer.AttrItalic
	}
	if removed&(buffer.AttrUnderline|buffer.AttrCurlUnderline) != 0 {
		sep()
		dst = append(dst, "24"...)
		curAttr &^= buffer.AttrUnderline | buffer.AttrCurlUnderline
	}
	if removed&buffer.AttrBlink != 0 {
		sep()
		dst = append(dst, "25"...)
		curAttr &^= buffer.AttrBlink
	}
	if removed&buffer.AttrInverse != 0 {
		sep()
		dst = append(dst, "27"...)
		curAttr &^= buffer.AttrInverse
	}
	if removed&buffer.AttrStrike != 0 {
		sep()
		dst = append(dst, "29"...)
		curAttr &^= buffer.AttrStrike
	}

	dst = appendSGRParams(dst, first, curAttr, curFG, curBG, curUL, attr, fg, bg, ul, trueColor)
	return append(dst, 'm')
}

func appendSGRParams(
	dst []byte,
	first bool,
	curAttr buffer.Attr, curFG, curBG, curUL color.RGBA,
	attr buffer.Attr, fg, bg, ul color.RGBA,
	trueColor bool,
) []byte {
	sep := func() {
		if !first {
			dst = append(dst, ';')
		}
		first = false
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

	return dst
}
