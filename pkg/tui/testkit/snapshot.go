package testkit

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
)

// AssertGolden compares h.PlainText() against the golden snapshot at path.
// When update is true (or env UPDATE_GOLDEN=1), it writes the current output instead.
func (h *Harness) AssertGolden(t testing.TB, path string, update bool) {
	t.Helper()
	got := h.PlainText() + "\n"
	if update || os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir golden dir: %v", err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
		return
	}
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s (run with UPDATE_GOLDEN=1 to create): %v", path, err)
	}
	want := string(wantBytes)
	if got != want {
		t.Fatalf("golden mismatch for %s:\n--- want ---\n%s\n--- got ---\n%s", path, want, got)
	}
}

// SVGOptions configures vector SVG terminal screenshot rendering.
type SVGOptions struct {
	Title      string
	FontFamily string
	FontSize   int
	CellW      float64
	CellH      float64
	Padding    int
	Chrome     bool       // draw subtle macOS-style window header bar
	DefaultBG  color.RGBA // canvas fallback for transparent cells
	DefaultFG  color.RGBA // foreground fallback for color.None
}

func (o SVGOptions) normalized() SVGOptions {
	if o.FontFamily == "" {
		o.FontFamily = "JetBrains Mono, SF Mono, Menlo, Consolas, monospace"
	}
	if o.FontSize <= 0 {
		o.FontSize = 13
	}
	if o.CellW <= 0 {
		o.CellW = float64(o.FontSize) * 0.62
	}
	if o.CellH <= 0 {
		o.CellH = float64(o.FontSize) * 1.42
	}
	if o.Padding <= 0 {
		o.Padding = 14
	}
	if o.DefaultBG.IsNone() {
		o.DefaultBG = color.RGB(9, 12, 10)
	}
	if o.DefaultFG.IsNone() {
		o.DefaultFG = color.RGB(226, 234, 228)
	}
	return o
}

// RenderSVG exports the Harness's current framebuffer as a crisp vector SVG document.
func (h *Harness) RenderSVG(opts ...SVGOptions) string {
	var o SVGOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	th := h.App.Theme()
	if o.DefaultBG.IsNone() && !th.Canvas.IsNone() {
		o.DefaultBG = th.Canvas
	}
	if o.DefaultFG.IsNone() && !th.TextPrimary.IsNone() {
		o.DefaultFG = th.TextPrimary
	}
	return RenderBufferSVG(h.App.Buffer(), o)
}

// RenderBufferSVG renders any buffer.Buffer into a standalone vector SVG screenshot,
// preserving truecolor backgrounds, bold/italic/dim/underline/curly-underline/strike,
// wide CJK/emoji cell strides, and clickable OSC 8 hyperlinks.
func RenderBufferSVG(buf *buffer.Buffer, opts SVGOptions) string {
	if buf == nil || buf.Bounds().Empty() {
		return `<svg xmlns="http://www.w3.org/2000/svg" width="0" height="0"/>`
	}
	o := opts.normalized()
	cols, rows := buf.Width(), buf.Height()
	chromeH := 0
	if o.Chrome {
		chromeH = 28
	}
	svgW := float64(cols)*o.CellW + float64(o.Padding*2)
	svgH := float64(rows)*o.CellH + float64(o.Padding*2) + float64(chromeH)

	var sb strings.Builder
	sb.Grow(cols * rows * 12)
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" width="%.1f" height="%.1f" viewBox="0 0 %.1f %.1f">`,
		svgW, svgH, svgW, svgH)
	sb.WriteByte('\n')
	fmt.Fprintf(&sb, `<rect width="100%%" height="100%%" rx="8" fill="%s"/>`, hexRGB(o.DefaultBG))
	sb.WriteByte('\n')

	if o.Chrome {
		cy := float64(chromeH) / 2
		fmt.Fprintf(&sb, `<circle cx="16" cy="%.1f" r="5" fill="#e07b79"/>`, cy)
		fmt.Fprintf(&sb, `<circle cx="32" cy="%.1f" r="5" fill="#dfc06b"/>`, cy)
		fmt.Fprintf(&sb, `<circle cx="48" cy="%.1f" r="5" fill="#4ade9a"/>`, cy)
		if o.Title != "" {
			fmt.Fprintf(&sb, `<text x="%.1f" y="%.1f" text-anchor="middle" fill="%s" opacity="0.65" font-family="%s" font-size="11">%s</text>`,
				svgW/2, cy+4, hexRGB(o.DefaultFG), html.EscapeString(o.FontFamily), html.EscapeString(o.Title))
		}
		sb.WriteByte('\n')
	}

	ox := float64(o.Padding)
	oy := float64(o.Padding + chromeH)

	// Pass 1: coalesce horizontal background spans into minimal <rect> elements.
	for y := range rows {
		py := oy + float64(y)*o.CellH
		for x := 0; x < cols; {
			bg := buf.CellAt(x, y).BG
			j := x + 1
			for j < cols && buf.CellAt(j, y).BG == bg {
				j++
			}
			if !bg.IsNone() && bg != o.DefaultBG {
				fmt.Fprintf(&sb, `<rect x="%.2f" y="%.2f" width="%.2f" height="%.2f" fill="%s"/>`,
					ox+float64(x)*o.CellW, py, float64(j-x)*o.CellW+0.2, o.CellH+0.2, hexRGB(bg))
			}
			x = j
		}
	}
	sb.WriteByte('\n')

	// Pass 2: exact cell-grid geometric box/block primitives (Kitty/Ghostty-style crisp
	// vector shaders so BrandMark, rails, hairlines, meters, and sparklines never drift
	// across macOS/Linux/GitHub fallback fonts) + styled text runs & OSC 8 hyperlinks.
	fmt.Fprintf(&sb, `<g font-family="%s" font-size="%d" xml:space="preserve" style="white-space:pre">`,
		html.EscapeString(o.FontFamily), o.FontSize)
	sb.WriteByte('\n')
	baseline := o.CellH * 0.78

	for y := range rows {
		cellY := oy + float64(y)*o.CellH
		py := cellY + baseline
		for x := 0; x < cols; {
			c := buf.CellAt(x, y)
			if c.Width == 0 {
				x++
				continue
			}
			if c.Text == " " && c.Attr&(buffer.AttrUnderline|buffer.AttrCurlUnderline|buffer.AttrStrike) == 0 && c.Link == "" {
				x++
				continue
			}
			fg := c.FG
			if fg.IsNone() {
				fg = o.DefaultFG
			}
			if c.Width == 1 && c.Link == "" && emitSVGGeometric(&sb, c.Text, ox+float64(x)*o.CellW, cellY, o.CellW, o.CellH, fg, c.Attr&buffer.AttrDim != 0) {
				x++
				continue
			}
			var run strings.Builder
			run.WriteString(c.Text)
			spanCols := int(c.Width)
			nx := x + spanCols
			plainRun := c.Attr&(buffer.AttrUnderline|buffer.AttrCurlUnderline|buffer.AttrStrike) == 0 && c.Link == ""
			consecSpaces := 0
			for nx < cols {
				nc := buf.CellAt(nx, y)
				if nc.Width == 0 {
					nx++
					continue
				}
				nfg := nc.FG
				if nfg.IsNone() {
					nfg = o.DefaultFG
				}
				if nfg != fg || nc.Attr != c.Attr || nc.Link != c.Link || nc.ULColor != c.ULColor || nc.Width != 1 || c.Width != 1 || isSVGGeometric(nc.Text) {
					break
				}
				if plainRun && nc.Text == " " {
					consecSpaces++
					if consecSpaces >= 2 {
						break
					}
				} else {
					consecSpaces = 0
				}
				run.WriteString(nc.Text)
				spanCols++
				nx++
			}
			runStr := run.String()
			if plainRun {
				runStr = strings.TrimRight(runStr, " ")
				spanCols = len(runStr)
			}
			px := ox + float64(x)*o.CellW
			if c.Link != "" {
				fmt.Fprintf(&sb, `<a href="%s">`, html.EscapeString(c.Link))
			}
			fmt.Fprintf(&sb, `<text x="%.2f" y="%.2f" fill="%s"`, px, py, hexRGB(fg))
			if c.Attr&buffer.AttrBold != 0 {
				sb.WriteString(` font-weight="bold"`)
			}
			if c.Attr&buffer.AttrItalic != 0 {
				sb.WriteString(` font-style="italic"`)
			}
			if c.Attr&buffer.AttrDim != 0 {
				sb.WriteString(` opacity="0.6"`)
			}
			if c.Attr&buffer.AttrUnderline != 0 {
				sb.WriteString(` text-decoration="underline"`)
			} else if c.Attr&buffer.AttrStrike != 0 {
				sb.WriteString(` text-decoration="line-through"`)
			}
			sb.WriteByte('>')
			sb.WriteString(html.EscapeString(runStr))
			sb.WriteString(`</text>`)
			if c.Attr&buffer.AttrCurlUnderline != 0 {
				ulc := c.ULColor
				if ulc.IsNone() {
					ulc = fg
				}
				uy := oy + float64(y)*o.CellH + o.CellH - 1.5
				fmt.Fprintf(&sb, `<line x1="%.2f" y1="%.2f" x2="%.2f" y2="%.2f" stroke="%s" stroke-width="1.2" stroke-dasharray="2,1"/>`,
					px, uy, px+float64(spanCols)*o.CellW, uy, hexRGB(ulc))
			}
			if c.Link != "" {
				sb.WriteString(`</a>`)
			}
			x = nx
		}
	}
	sb.WriteString("\n</g>\n</svg>\n")
	return sb.String()
}

func hexRGB(c color.RGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

func isSVGGeometric(s string) bool {
	if len(s) == 0 {
		return false
	}
	var r rune
	for i, ch := range s {
		if i > 0 {
			return false
		}
		r = ch
	}
	switch {
	case r == '─' || r == '━' || r == '│' || r == '┃' || r == '┌' || r == '┐' || r == '└' || r == '┘' || r == '├':
		return true
	case r == '▀' || r == '▄' || r == '█' || r == '▌' || r == '▐' || r == '▕':
		return true
	case r >= '▁' && r <= '▇':
		return true
	case r >= '▉' && r <= '▏':
		return true
	}
	return false
}

func emitSVGGeometric(sb *strings.Builder, s string, x, y, cw, ch float64, fg color.RGBA, dim bool) bool {
	if !isSVGGeometric(s) {
		return false
	}
	var r rune
	for _, chRune := range s {
		r = chRune
		break
	}
	fill := hexRGB(fg)
	op := ""
	if dim {
		op = ` opacity="0.6"`
	}
	rect := func(rx, ry, rw, rh float64) {
		fmt.Fprintf(sb, `<rect x="%.2f" y="%.2f" width="%.2f" height="%.2f" fill="%s"%s/>`, rx, ry, rw, rh, fill, op)
	}
	midX := x + cw*0.5
	midY := y + ch*0.5
	switch {
	case r == '█':
		rect(x, y, cw+0.25, ch+0.25)
	case r == '▀':
		rect(x, y, cw+0.25, ch*0.5+0.25)
	case r == '▄':
		rect(x, midY, cw+0.25, ch*0.5+0.25)
	case r == '▌':
		rect(x, y, cw*0.5+0.25, ch+0.25)
	case r == '▐':
		rect(midX, y, cw*0.5+0.25, ch+0.25)
	case r == '▕':
		w := max(1.6, cw*0.22)
		rect(x+cw-w, y, w, ch+0.25)
	case r >= '▁' && r <= '▇':
		frac := float64(r-'▁'+1) / 8.0
		h := ch * frac
		rect(x, y+ch-h, cw+0.25, h+0.25)
	case r >= '▉' && r <= '▏':
		frac := float64(8-int(r-'▉')-1) / 8.0
		rect(x, y, cw*frac+0.25, ch+0.25)
	case r == '─':
		rect(x, midY-0.5, cw+0.25, 1.0)
	case r == '━':
		rect(x, midY-1.1, cw+0.25, 2.2)
	case r == '│':
		rect(midX-0.5, y, 1.0, ch+0.25)
	case r == '┃':
		w := max(2.2, cw*0.28)
		rect(x+cw*0.34, y, w, ch+0.25)
	case r == '┌':
		rect(midX-0.5, midY-0.5, cw*0.5+0.75, 1.0)
		rect(midX-0.5, midY-0.5, 1.0, ch*0.5+0.75)
	case r == '┐':
		rect(x, midY-0.5, cw*0.5+0.5, 1.0)
		rect(midX-0.5, midY-0.5, 1.0, ch*0.5+0.75)
	case r == '└':
		rect(midX-0.5, midY-0.5, cw*0.5+0.75, 1.0)
		rect(midX-0.5, y, 1.0, ch*0.5+0.5)
	case r == '┘':
		rect(x, midY-0.5, cw*0.5+0.5, 1.0)
		rect(midX-0.5, y, 1.0, ch*0.5+0.5)
	case r == '├':
		rect(midX-0.5, y, 1.0, ch+0.25)
		rect(midX-0.5, midY-0.5, cw*0.5+0.75, 1.0)
	default:
		return false
	}
	return true
}
