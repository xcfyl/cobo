package image

import (
	"bytes"
	"encoding/base64"
	"fmt"
	stdimage "image"
	"image/png"
	"strconv"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/text"
)

// Protocol selects how images are rendered inside a terminal emulator.
type Protocol uint8

const (
	ProtoAuto Protocol = iota
	ProtoKitty
	ProtoITerm2
	ProtoSixel
	ProtoHalfblock
)

// FitMode controls aspect ratio behavior when painting inside a target Rect.
type FitMode uint8

const (
	FitContain FitMode = iota
	FitFill
)

// Options configures terminal image encoding across Kitty, iTerm2, and SIXEL.
type Options struct {
	Cols   int    // Target terminal cell width (0 = terminal default)
	Rows   int    // Target terminal cell height (0 = terminal default)
	ID     uint32 // Optional Kitty graphic ID for placement updates/deletion
	Fit    FitMode
	InTmux bool // Wrap escape payloads in tmux DCS passthrough envelopes
}

// Negotiate picks the highest-fidelity image protocol supported by caps.
func Negotiate(caps term.Capabilities) Protocol {
	switch {
	case caps.KittyGraphics:
		return ProtoKitty
	case caps.ITermImages:
		return ProtoITerm2
	case caps.Sixel:
		return ProtoSixel
	default:
		return ProtoHalfblock
	}
}

func wrapTmux(seq []byte, inTmux bool) []byte {
	if !inTmux {
		return seq
	}
	var out bytes.Buffer
	out.Grow(len(seq) + 16)
	out.WriteString("\x1bPtmux;")
	for _, b := range seq {
		if b == '\x1b' {
			out.WriteByte('\x1b')
		}
		out.WriteByte(b)
	}
	out.WriteString("\x1b\\")
	return out.Bytes()
}

func encodePNG(img stdimage.Image) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("image is nil")
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, img); err != nil {
		return nil, fmt.Errorf("encode png: %w", err)
	}
	return raw.Bytes(), nil
}

// EncodeKitty encodes img using the chunked Kitty Graphics Protocol (PNG, 4096-byte
// base64 APC frames, quiet mode q=2).
func EncodeKitty(img stdimage.Image, opts Options) ([]byte, error) {
	raw, err := encodePNG(img)
	if err != nil {
		return nil, err
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	const chunkSize = 4096

	var out bytes.Buffer
	out.Grow(len(b64) + 128)
	for off := 0; off < len(b64) || off == 0; off += chunkSize {
		end := min(len(b64), off+chunkSize)
		more := 0
		if end < len(b64) {
			more = 1
		}
		var frame bytes.Buffer
		frame.WriteString("\x1b_G")
		if off == 0 {
			frame.WriteString("a=T,f=100,q=2")
			if opts.ID != 0 {
				frame.WriteString(",i=")
				frame.WriteString(strconv.FormatUint(uint64(opts.ID), 10))
			}
			if opts.Cols > 0 {
				frame.WriteString(",c=")
				frame.WriteString(strconv.Itoa(opts.Cols))
			}
			if opts.Rows > 0 {
				frame.WriteString(",r=")
				frame.WriteString(strconv.Itoa(opts.Rows))
			}
			frame.WriteString(",m=")
			frame.WriteString(strconv.Itoa(more))
		} else {
			frame.WriteString("m=")
			frame.WriteString(strconv.Itoa(more))
		}
		frame.WriteByte(';')
		frame.WriteString(b64[off:end])
		frame.WriteString("\x1b\\")
		out.Write(wrapTmux(frame.Bytes(), opts.InTmux))
		if end == len(b64) {
			break
		}
	}
	return out.Bytes(), nil
}

// DeleteKitty builds a Kitty Graphics delete sequence (id == 0 deletes all visible images).
func DeleteKitty(id uint32, inTmux bool) []byte {
	var seq string
	if id == 0 {
		seq = "\x1b_Ga=d,d=a,q=2\x1b\\"
	} else {
		seq = fmt.Sprintf("\x1b_Ga=d,d=i,i=%d,q=2\x1b\\", id)
	}
	return wrapTmux([]byte(seq), inTmux)
}

// EncodeITerm2 encodes img using iTerm2's OSC 1337 inline image protocol.
func EncodeITerm2(img stdimage.Image, opts Options) ([]byte, error) {
	raw, err := encodePNG(img)
	if err != nil {
		return nil, err
	}
	var params []string
	params = append(params, "inline=1", fmt.Sprintf("size=%d", len(raw)))
	if opts.Cols > 0 {
		params = append(params, fmt.Sprintf("width=%d", opts.Cols))
	}
	if opts.Rows > 0 {
		params = append(params, fmt.Sprintf("height=%d", opts.Rows))
	}
	if opts.Fit == FitFill {
		params = append(params, "preserveAspectRatio=0")
	} else {
		params = append(params, "preserveAspectRatio=1")
	}
	seq := fmt.Sprintf("\x1b]1337;File=%s:%s\x07", strings.Join(params, ";"), base64.StdEncoding.EncodeToString(raw))
	return wrapTmux([]byte(seq), opts.InTmux), nil
}

// EncodeSixel encodes img into a DEC SIXEL DCS stream using a 6×6×6 (216-color)
// uniform RGB palette with dynamic register allocation and RLE (!n<ch>) compression.
func EncodeSixel(img stdimage.Image, opts Options) ([]byte, error) {
	if img == nil {
		return nil, fmt.Errorf("image is nil")
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("image has empty bounds")
	}

	// Quantize to 6x6x6 cube; -1 marks transparent pixel.
	indices := make([]int16, w*h)
	used := make([]bool, 216)
	for y := range h {
		rowOff := y * w
		for x := range w {
			r, g, bl, a := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			if a < 0x8000 {
				indices[rowOff+x] = -1
				continue
			}
			ri := int((r>>8)*5+127) / 255
			gi := int((g>>8)*5+127) / 255
			bi := int((bl>>8)*5+127) / 255
			idx := ri*36 + gi*6 + bi
			indices[rowOff+x] = int16(idx)
			used[idx] = true
		}
	}

	var raw bytes.Buffer
	raw.WriteString("\x1bP0;1;q")
	fmt.Fprintf(&raw, "\"1;1;%d;%d", w, h)
	for idx, ok := range used {
		if !ok {
			continue
		}
		ri := idx / 36
		gi := (idx / 6) % 6
		bi := idx % 6
		fmt.Fprintf(&raw, "#%d;2;%d;%d;%d", idx, ri*20, gi*20, bi*20)
	}

	bandColors := make([]int, 0, 32)
	seen := make([]bool, 216)
	sixelLine := make([]byte, w)

	for bandY := 0; bandY < h; bandY += 6 {
		bandColors = bandColors[:0]
		bandH := min(6, h-bandY)
		for dy := range bandH {
			rowOff := (bandY + dy) * w
			for x := range w {
				ci := indices[rowOff+x]
				if ci >= 0 && !seen[ci] {
					seen[ci] = true
					bandColors = append(bandColors, int(ci))
				}
			}
		}
		for i, ci := range bandColors {
			seen[ci] = false
			lastNonZero := -1
			for x := range w {
				var mask byte
				for dy := range bandH {
					if int(indices[(bandY+dy)*w+x]) == ci {
						mask |= 1 << uint(dy)
					}
				}
				sixelLine[x] = mask + 63
				if mask != 0 {
					lastNonZero = x
				}
			}
			if lastNonZero < 0 {
				continue
			}
			if i > 0 {
				raw.WriteByte('$') // graphics carriage return within same 6-row band
			}
			fmt.Fprintf(&raw, "#%d", ci)
			writeSixelRLE(&raw, sixelLine[:lastNonZero+1])
		}
		if bandY+6 < h {
			raw.WriteByte('-') // graphics next line (down 6 px)
		}
	}
	raw.WriteString("\x1b\\")
	return wrapTmux(raw.Bytes(), opts.InTmux), nil
}

func writeSixelRLE(dst *bytes.Buffer, line []byte) {
	for i := 0; i < len(line); {
		ch := line[i]
		j := i + 1
		for j < len(line) && line[j] == ch {
			j++
		}
		run := j - i
		if run >= 4 {
			dst.WriteByte('!')
			dst.WriteString(strconv.Itoa(run))
			dst.WriteByte(ch)
		} else {
			for range run {
				dst.WriteByte(ch)
			}
		}
		i = j
	}
}

// PaintHalfblock renders img directly into buf within rect at 2× vertical pixel
// resolution using the upper half-block glyph ('▀'), blending translucent pixels
// cleanly over the destination background. Works universally across all terminals.
func PaintHalfblock(buf *buffer.Buffer, rect buffer.Rect, img stdimage.Image, fit FitMode) buffer.Rect {
	if buf == nil || img == nil || rect.Empty() {
		return buffer.Rect{}
	}
	sb := img.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return buffer.Rect{}
	}

	target := rect
	if fit == FitContain {
		// Each terminal cell holds 1x2 logical halfblock pixels (roughly square visually).
		availW := float64(rect.W)
		availH := float64(rect.H * 2)
		scale := min(availW/float64(sw), availH/float64(sh))
		dw := max(1, int(float64(sw)*scale+0.5))
		dhPx := max(1, int(float64(sh)*scale+0.5))
		dh := max(1, (dhPx+1)/2)
		dw = min(dw, rect.W)
		dh = min(dh, rect.H)
		target = buffer.Rect{
			X: rect.X + (rect.W-dw)/2,
			Y: rect.Y + (rect.H-dh)/2,
			W: dw,
			H: dh,
		}
	}

	pxW := target.W
	pxH := target.H * 2
	for cy := range target.H {
		for cx := range target.W {
			top := sampleBox(img, sb, cx, cy*2, pxW, pxH)
			bot := sampleBox(img, sb, cx, cy*2+1, pxW, pxH)
			if top.IsNone() && bot.IsNone() {
				continue
			}
			buf.SetCell(target.X+cx, target.Y+cy, text.Glyph('▀'), 1, false, top, bot, 0, 0)
		}
	}
	return target
}

func sampleBox(img stdimage.Image, sb stdimage.Rectangle, px, py, dstW, dstH int) color.RGBA {
	sw, sh := sb.Dx(), sb.Dy()
	x0 := sb.Min.X + (px*sw)/dstW
	x1 := sb.Min.X + ((px+1)*sw+dstW-1)/dstW
	y0 := sb.Min.Y + (py*sh)/dstH
	y1 := sb.Min.Y + ((py+1)*sh+dstH-1)/dstH
	if x1 <= x0 {
		x1 = x0 + 1
	}
	if y1 <= y0 {
		y1 = y0 + 1
	}
	if x1 > sb.Max.X {
		x1 = sb.Max.X
	}
	if y1 > sb.Max.Y {
		y1 = sb.Max.Y
	}
	var sumR, sumG, sumB, sumA uint64
	var count uint64
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			sumR += uint64(r)
			sumG += uint64(g)
			sumB += uint64(b)
			sumA += uint64(a)
			count++
		}
	}
	if count == 0 || sumA == 0 {
		return color.None
	}
	// Go's image.Color.RGBA() returns alpha-premultiplied 16-bit values; un-premultiply for straight RGBA.
	avgA := sumA / count
	r := uint8(min(255, (sumR*255+sumA/2)/sumA))
	g := uint8(min(255, (sumG*255+sumA/2)/sumA))
	b := uint8(min(255, (sumB*255+sumA/2)/sumA))
	a := uint8(min(255, avgA>>8))
	return color.New(r, g, b, a)
}
