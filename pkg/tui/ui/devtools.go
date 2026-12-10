package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

var sparkGlyphs = [8]rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}

// DevTools renders an integrated F12 diagnostic HUD on LayerDebug showing frame
// timing sparkline, changed cells/bytes, live mounted node counts, focus path,
// optional damage-row tinting ('d'), and hovered box-model inspection ('b').
type DevTools struct {
	Enabled    bool
	Visible    bool
	ShowDamage bool
	ShowBox    bool

	samples [48]time.Duration
	sampleN int
	head    int

	// Zero-flicker probe counters accumulated across rendered frames.
	sync2026     bool
	cursorResets int
	fullFrames   int
	maxBytes     int
	totalFrames  int
	lastRecorded render.FrameStats
}

// Toggle flips HUD visibility when DevTools.Enabled is true.
func (dt *DevTools) Toggle() bool {
	if !dt.Enabled {
		return false
	}
	dt.Visible = !dt.Visible
	return true
}

// Record appends a frame duration sample into the rolling 48-frame ring buffer.
func (dt *DevTools) Record(d time.Duration) {
	if d <= 0 {
		return
	}
	dt.samples[dt.head] = d
	dt.head = (dt.head + 1) % len(dt.samples)
	if dt.sampleN < len(dt.samples) {
		dt.sampleN++
	}
}

// RecordStats ingests FrameStats for both latency sparklines and zero-flicker telemetry.
func (dt *DevTools) RecordStats(st render.FrameStats) {
	if st.Duration <= 0 && st.Bytes == 0 && !st.Full {
		return
	}
	if st == dt.lastRecorded {
		return
	}
	dt.lastRecorded = st
	dt.Record(st.Duration)
	dt.totalFrames++
	dt.sync2026 = st.Sync2026
	if st.CursorReset {
		dt.cursorResets++
	}
	if st.Full {
		dt.fullFrames++
	}
	if st.Bytes > dt.maxBytes {
		dt.maxBytes = st.Bytes
	}
}

func (dt *DevTools) handleKey(ev input.KeyEvent) bool {
	if !dt.Enabled {
		return false
	}
	if ev.Code == input.KeyF12 {
		dt.Visible = !dt.Visible
		return true
	}
	if !dt.Visible {
		return false
	}
	if ev.Code == input.KeyText && ev.Mod == input.ModAlt {
		switch strings.ToLower(ev.Text) {
		case "d":
			dt.ShowDamage = !dt.ShowDamage
			return true
		case "b":
			dt.ShowBox = !dt.ShowBox
			return true
		}
	}
	return false
}

func (dt *DevTools) paint(buf *buffer.Buffer, th theme.Theme, loc i18n.Bundle, stats render.FrameStats, rt *Runtime, dmg *buffer.Damage) {
	if !dt.Visible || buf == nil {
		return
	}
	screen := buf.Bounds()
	if screen.W < 28 || screen.H < 6 {
		return
	}

	// 1. Optional damage-row overlay tint.
	if dt.ShowDamage && dmg != nil && !dmg.Empty() {
		tint := th.Accent.WithAlpha(44)
		for y := dmg.NextDirtyRow(0); y >= 0; y = dmg.NextDirtyRow(y + 1) {
			x0, x1, _ := dmg.RowSpan(y)
			buf.TintBackground(buffer.Rect{X: x0, Y: y, W: x1 - x0, H: 1}, tint)
		}
	}

	// 2. Optional hovered node box-model visualization (margin -> border -> content).
	if dt.ShowBox && rt.hoverNode != nil && !rt.hoverNode.bounds.Empty() {
		hn := rt.hoverNode
		m := hn.style.Margin
		outer := buffer.Rect{
			X: hn.bounds.X - m.Left,
			Y: hn.bounds.Y - m.Top,
			W: hn.bounds.W + m.Horizontal(),
			H: hn.bounds.H + m.Vertical(),
		}
		if outer != hn.bounds {
			buf.TintBackground(outer, th.Warning.WithAlpha(36))
		}
		buf.TintBackground(hn.bounds, th.Accent.WithAlpha(48))
		if !hn.content.Empty() {
			buf.TintBackground(hn.content, th.Success.WithAlpha(48))
		}
	}

	// 3. Compact floating telemetry HUD anchored below TopBar & top-right Toasts.
	w := min(54, screen.W-2)
	h := 7
	topY := 5
	if topY+h > screen.H {
		topY = max(1, screen.H-h)
	}
	box := buffer.Rect{X: screen.Right() - w - 1, Y: topY, W: w, H: h}
	buf.DrawDropShadow(box, th.Shadow)
	buf.FillRect(box, th.Float)
	buf.DrawBorder(box, buffer.BorderLeftRail, th.Accent, color.None)

	title := loc.T(i18n.KeyDevToolsTitle)
	flags := fmt.Sprintf("Alt+%s  Alt+%s  F12", loc.T(i18n.KeyDevToolsDamage), loc.T(i18n.KeyDevToolsBox))
	buf.DrawTextTrunc(box.X+2, box.Y, w-3, title+" · "+flags, th.Accent, color.None, buffer.AttrBold)

	us := float64(stats.Duration.Nanoseconds()) / 1000.0
	fps := 0
	if stats.Duration > 0 {
		fps = min(9999, int(time.Second/stats.Duration))
	}
	line1 := fmt.Sprintf("%.1fµs (~%d fps) · %d cells · %dB", us, fps, stats.ChangedCells, stats.Bytes)
	buf.DrawTextTrunc(box.X+2, box.Y+1, w-3, line1, th.TextPrimary, color.None, 0)

	// Zero-flicker physical invariant telemetry probe.
	syncLbl := "OFF"
	syncCol := th.Warning
	if dt.sync2026 || stats.Sync2026 {
		syncLbl = "ON"
		syncCol = th.Success
	}
	if dt.cursorResets > 0 {
		syncCol = th.Danger
	}
	probeLine := fmt.Sprintf("SYNC2026=%s · curRst=%d · full=%d · maxB=%d",
		syncLbl, dt.cursorResets, dt.fullFrames, dt.maxBytes)
	buf.DrawTextTrunc(box.X+2, box.Y+2, w-3, probeLine, syncCol, color.None, 0)

	// Rolling frame-time sparkline.
	sparkW := min(w-3, dt.sampleN)
	if sparkW > 0 {
		var maxD time.Duration = time.Microsecond
		for i := range dt.sampleN {
			if dt.samples[i] > maxD {
				maxD = dt.samples[i]
			}
		}
		start := (dt.head - sparkW + len(dt.samples)) % len(dt.samples)
		for i := range sparkW {
			d := dt.samples[(start+i)%len(dt.samples)]
			idx := int((float64(d) / float64(maxD)) * 7.0)
			idx = max(0, min(7, idx))
			buf.SetRune(box.X+2+i, box.Y+3, sparkGlyphs[idx], th.AccentSoft, color.None, 0)
		}
	}

	line4 := fmt.Sprintf("nodes=%d overlays=%d frames=%d", len(rt.byID), rt.overlays.Len(), dt.totalFrames)
	buf.DrawTextTrunc(box.X+2, box.Y+4, w-3, line4, th.TextSecondary, color.None, 0)

	focusStr := "focus: (none)"
	if fp := rt.focus.FocusPath(); len(fp) > 0 {
		names := make([]string, len(fp))
		for i, n := range fp {
			names[i] = fmt.Sprintf("%s#%d", n.DebugName(), n.id)
		}
		focusStr = "focus: " + strings.Join(names, " › ")
	}
	buf.DrawTextTrunc(box.X+2, box.Y+5, w-3, focusStr, th.TextMuted, color.None, 0)

	hoverStr := "hover: (none)"
	if hn := rt.hoverNode; hn != nil {
		hoverStr = fmt.Sprintf("hover: %s#%d (%d,%d %dx%d)",
			hn.DebugName(), hn.id, hn.bounds.X, hn.bounds.Y, hn.bounds.W, hn.bounds.H)
	}
	buf.DrawTextTrunc(box.X+2, box.Y+6, w-3, hoverStr, th.TextMuted, color.None, 0)
}
