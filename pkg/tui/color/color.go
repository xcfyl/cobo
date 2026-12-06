package color

import (
	"fmt"
	"strings"
)

// RGBA represents an 8-bit straight-alpha TrueColor value.
// A == 0 (None) denotes transparent / terminal default color.
type RGBA struct {
	R, G, B, A uint8
}

// None is the zero-alpha sentinel representing terminal default / transparent.
var None = RGBA{}

// RGB constructs an opaque RGBA color.
func RGB(r, g, b uint8) RGBA {
	return RGBA{R: r, G: g, B: b, A: 255}
}

// New constructs an RGBA color with explicit alpha.
func New(r, g, b, a uint8) RGBA {
	return RGBA{R: r, G: g, B: b, A: a}
}

// IsNone reports whether the color is completely transparent / unset.
func (c RGBA) IsNone() bool { return c.A == 0 }

// IsOpaque reports whether the color has full alpha coverage.
func (c RGBA) IsOpaque() bool { return c.A == 255 }

// WithAlpha returns a copy with alpha replaced by a.
func (c RGBA) WithAlpha(a uint8) RGBA {
	c.A = a
	return c
}

// WithAlphaF returns a copy with alpha set from a normalized [0, 1] float.
func (c RGBA) WithAlphaF(a float32) RGBA {
	if a <= 0 {
		c.A = 0
		return c
	}
	if a >= 1 {
		c.A = 255
		return c
	}
	c.A = uint8(a*255 + 0.5)
	return c
}

// ScaleAlpha multiplies the color's existing alpha by factor in [0, 1].
func (c RGBA) ScaleAlpha(factor float32) RGBA {
	if factor <= 0 || c.A == 0 {
		c.A = 0
		return c
	}
	if factor >= 1 {
		return c
	}
	c.A = uint8(float32(c.A)*factor + 0.5)
	return c
}

// Over composites c (source) over dst (destination) using integer-exact
// straight-alpha Porter-Duff source-over blending with zero allocations.
func (c RGBA) Over(dst RGBA) RGBA {
	if c.A == 255 {
		return c
	}
	if c.A == 0 {
		return dst
	}
	if dst.A == 0 {
		return c
	}
	sa := uint32(c.A)
	inv := 255 - sa
	if dst.A == 255 {
		return RGBA{
			R: uint8((uint32(c.R)*sa + uint32(dst.R)*inv + 127) / 255),
			G: uint8((uint32(c.G)*sa + uint32(dst.G)*inv + 127) / 255),
			B: uint8((uint32(c.B)*sa + uint32(dst.B)*inv + 127) / 255),
			A: 255,
		}
	}
	da := uint32(dst.A)
	outA := sa + (da*inv+127)/255
	if outA == 0 {
		return None
	}
	dWeight := (da * inv) / 255
	r := (uint32(c.R)*sa + uint32(dst.R)*dWeight + outA/2) / outA
	g := (uint32(c.G)*sa + uint32(dst.G)*dWeight + outA/2) / outA
	b := (uint32(c.B)*sa + uint32(dst.B)*dWeight + outA/2) / outA
	return RGBA{R: clampU8(r), G: clampU8(g), B: clampU8(b), A: clampU8(outA)}
}

// Lerp linearly interpolates between c and other by t in [0, 1].
func (c RGBA) Lerp(other RGBA, t float32) RGBA {
	if t <= 0 {
		return c
	}
	if t >= 1 {
		return other
	}
	u := uint32(t*255 + 0.5)
	inv := 255 - u
	return RGBA{
		R: uint8((uint32(c.R)*inv + uint32(other.R)*u + 127) / 255),
		G: uint8((uint32(c.G)*inv + uint32(other.G)*u + 127) / 255),
		B: uint8((uint32(c.B)*inv + uint32(other.B)*u + 127) / 255),
		A: uint8((uint32(c.A)*inv + uint32(other.A)*u + 127) / 255),
	}
}

// Hex parses #rgb, #rgba, #rrggbb, or #rrggbbaa strings (leading '#' optional).
func Hex(s string) (RGBA, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	switch len(s) {
	case 3, 4:
		r, ok1 := hexNibble(s[0])
		g, ok2 := hexNibble(s[1])
		b, ok3 := hexNibble(s[2])
		a := uint8(0x0f)
		ok4 := true
		if len(s) == 4 {
			a, ok4 = hexNibble(s[3])
		}
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return None, fmt.Errorf("invalid hex color %q", s)
		}
		return RGBA{R: r * 17, G: g * 17, B: b * 17, A: a * 17}, nil
	case 6, 8:
		r, ok1 := hexByte(s[0], s[1])
		g, ok2 := hexByte(s[2], s[3])
		b, ok3 := hexByte(s[4], s[5])
		a := uint8(0xff)
		ok4 := true
		if len(s) == 8 {
			a, ok4 = hexByte(s[6], s[7])
		}
		if !ok1 || !ok2 || !ok3 || !ok4 {
			return None, fmt.Errorf("invalid hex color %q", s)
		}
		return RGBA{R: r, G: g, B: b, A: a}, nil
	default:
		return None, fmt.Errorf("invalid hex color length %q", s)
	}
}

// MustHex parses a hex color string and panics on invalid input (for static palettes).
func MustHex(s string) RGBA {
	c, err := Hex(s)
	if err != nil {
		panic(err)
	}
	return c
}

// ToANSI256 approximates an RGB color to the closest xterm 256-color index.
func (c RGBA) ToANSI256() uint8 {
	// Near-grayscale check.
	if absDiff(c.R, c.G) <= 6 && absDiff(c.G, c.B) <= 6 && absDiff(c.R, c.B) <= 6 {
		avg := (int(c.R) + int(c.G) + int(c.B)) / 3
		if avg < 8 {
			return 16
		}
		if avg > 248 {
			return 231
		}
		return uint8(232 + (avg-8)*24/247)
	}
	ri := cubeIndex(c.R)
	gi := cubeIndex(c.G)
	bi := cubeIndex(c.B)
	return uint8(16 + 36*ri + 6*gi + bi)
}

func cubeIndex(v uint8) int {
	if v < 48 {
		return 0
	}
	if v < 115 {
		return 1
	}
	return int((int(v) - 35) / 40)
}

func absDiff(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

func clampU8(v uint32) uint8 {
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func hexNibble(b byte) (uint8, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

func hexByte(hi, lo byte) (uint8, bool) {
	h, ok1 := hexNibble(hi)
	l, ok2 := hexNibble(lo)
	return h<<4 | l, ok1 && ok2
}

// FromANSI256 expands an xterm 256-color index into an opaque RGBA color.
func FromANSI256(idx uint8) RGBA {
	if idx < 16 {
		return ansi16Table[idx]
	}
	if idx >= 232 {
		v := uint8(8 + int(idx-232)*10)
		return RGB(v, v, v)
	}
	n := int(idx - 16)
	r := cubeLevel(n / 36)
	g := cubeLevel((n / 6) % 6)
	b := cubeLevel(n % 6)
	return RGB(r, g, b)
}

func cubeLevel(i int) uint8 {
	if i == 0 {
		return 0
	}
	return uint8(55 + i*40)
}

var ansi16Table = [16]RGBA{
	RGB(0x18, 0x1c, 0x24), RGB(0xd9, 0x6c, 0x6c), RGB(0x7d, 0xc4, 0x97), RGB(0xe5, 0xc0, 0x7b),
	RGB(0x73, 0xb0, 0xf2), RGB(0xb8, 0x99, 0xe8), RGB(0x6c, 0xc4, 0xd4), RGB(0xc8, 0xd0, 0xdc),
	RGB(0x5c, 0x67, 0x78), RGB(0xf0, 0x8b, 0x8b), RGB(0x98, 0xd6, 0xaf), RGB(0xf2, 0xd4, 0x96),
	RGB(0x98, 0xc8, 0xf8), RGB(0xcf, 0xb4, 0xf5), RGB(0x8c, 0xd9, 0xe6), RGB(0xf0, 0xf4, 0xfa),
}
