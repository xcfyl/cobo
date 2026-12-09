package image

import (
	"bytes"
	stdimage "image"
	stdcolor "image/color"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/term"
)

func makeChecker(w, h int) *stdimage.NRGBA {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			if y < h/2 {
				img.SetNRGBA(x, y, stdcolor.NRGBA{R: 255, G: 40, B: 60, A: 255})
			} else {
				img.SetNRGBA(x, y, stdcolor.NRGBA{R: 30, G: 180, B: 255, A: 255})
			}
		}
	}
	return img
}

func TestNegotiateProtocolPriority(t *testing.T) {
	if got := Negotiate(term.Capabilities{KittyGraphics: true, ITermImages: true, Sixel: true}); got != ProtoKitty {
		t.Fatalf("expected ProtoKitty, got %v", got)
	}
	if got := Negotiate(term.Capabilities{ITermImages: true, Sixel: true}); got != ProtoITerm2 {
		t.Fatalf("expected ProtoITerm2, got %v", got)
	}
	if got := Negotiate(term.Capabilities{Sixel: true}); got != ProtoSixel {
		t.Fatalf("expected ProtoSixel, got %v", got)
	}
	if got := Negotiate(term.Capabilities{}); got != ProtoHalfblock {
		t.Fatalf("expected ProtoHalfblock fallback, got %v", got)
	}
}

func TestEncodeKittyITerm2AndSixel(t *testing.T) {
	img := makeChecker(16, 12)

	kitty, err := EncodeKitty(img, Options{Cols: 8, Rows: 4, ID: 7})
	if err != nil {
		t.Fatal(err)
	}
	ks := string(kitty)
	if !strings.HasPrefix(ks, "\x1b_Ga=T,f=100,q=2,i=7,c=8,r=4,m=") || !strings.HasSuffix(ks, "\x1b\\") {
		t.Fatalf("unexpected Kitty APC framing: %q", ks[:min(len(ks), 80)])
	}
	del := string(DeleteKitty(7, true))
	if !strings.HasPrefix(del, "\x1bPtmux;\x1b\x1b_Ga=d,d=i,i=7,q=2") || !strings.HasSuffix(del, "\x1b\\") {
		t.Fatalf("unexpected tmux Kitty delete: %q", del)
	}

	iterm, err := EncodeITerm2(img, Options{Cols: 8, Rows: 4})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(iterm, []byte("\x1b]1337;File=inline=1;")) || !bytes.HasSuffix(iterm, []byte("\x07")) {
		t.Fatalf("unexpected iTerm2 OSC 1337 framing")
	}

	sixel, err := EncodeSixel(img, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ss := string(sixel)
	if !strings.HasPrefix(ss, "\x1bP0;1;q\"1;1;16;12") || !strings.HasSuffix(ss, "\x1b\\") {
		t.Fatalf("unexpected SIXEL DCS framing: %q", ss[:min(len(ss), 60)])
	}
	if !strings.Contains(ss, "!16") {
		t.Fatalf("expected RLE run compression (!16) for solid horizontal band, got %q", ss)
	}
}

func TestPaintHalfblockSamplesTopAndBottomPixels(t *testing.T) {
	img := makeChecker(4, 2) // top row red, bottom row cyan
	buf := buffer.New(10, 5, nil)
	buf.Clear(color.RGB(0, 0, 0))
	placed := PaintHalfblock(buf, buffer.Rect{X: 1, Y: 1, W: 4, H: 1}, img, FitFill)
	if placed != (buffer.Rect{X: 1, Y: 1, W: 4, H: 1}) {
		t.Fatalf("unexpected placed rect: %+v", placed)
	}
	c := buf.CellAt(1, 1)
	if c.Text != "▀" {
		t.Fatalf("expected upper halfblock rune, got %q", c.Text)
	}
	if c.FG.R < 250 || c.BG.B < 250 {
		t.Fatalf("expected red top FG and cyan bottom BG, got fg=%+v bg=%+v", c.FG, c.BG)
	}
}
