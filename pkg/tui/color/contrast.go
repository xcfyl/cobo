package color

import "math"

// RelativeLuminance returns the WCAG 2.1 relative luminance in [0, 1] for sRGB color c.
func (c RGBA) RelativeLuminance() float64 {
	return 0.2126*linearizeSRGB(c.R) + 0.7152*linearizeSRGB(c.G) + 0.0722*linearizeSRGB(c.B)
}

func linearizeSRGB(ch uint8) float64 {
	v := float64(ch) / 255.0
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

// ContrastRatio returns the WCAG 2.1 contrast ratio in [1, 21] between fg and bg.
// If fg is translucent, it is first composited over bg.
func ContrastRatio(fg, bg RGBA) float64 {
	if fg.A < 255 && !bg.IsNone() {
		fg = fg.Over(bg)
	}
	l1 := fg.RelativeLuminance()
	l2 := bg.RelativeLuminance()
	if l2 > l1 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}
