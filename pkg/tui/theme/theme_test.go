package theme

import (
	"math"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/color"
)

func relLuminance(c color.RGBA) float64 {
	lin := func(u uint8) float64 {
		v := float64(u) / 255.0
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

func contrastRatio(a, b color.RGBA) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func TestBuiltinsAndTransparent(t *testing.T) {
	if len(Builtins) < 6 {
		t.Fatalf("expected at least 6 signature themes, got %d", len(Builtins))
	}
	seen := make(map[string]bool, len(Builtins))
	for _, th := range Builtins {
		if th.ID == "" || seen[th.ID] {
			t.Fatalf("duplicate or empty theme ID: %q", th.ID)
		}
		seen[th.ID] = true
		if th.Canvas.IsNone() || th.Accent.IsNone() || th.TextPrimary.IsNone() {
			t.Fatalf("theme %q missing core colors", th.ID)
		}
		if th.BrandTop.IsNone() || th.BrandMid.IsNone() || th.BrandDeep.IsNone() {
			t.Fatalf("theme %q missing 3-stop brand gradient tokens", th.ID)
		}
		glass := th.WithTransparent(true)
		if !glass.Canvas.IsNone() || !glass.Transparent {
			t.Fatalf("theme %q transparent mode should clear Canvas", th.ID)
		}
	}
	if !Default(true).Light || Default(false).Light {
		t.Fatal("Default(light) polarity mismatch")
	}
}

// TestBuiltinDesignContracts enforces DESIGN.md contrast floors and elevation
// polarity so future theme additions never regress legibility or surface depth.
func TestBuiltinDesignContracts(t *testing.T) {
	for _, th := range Builtins {
		if cr := contrastRatio(th.TextPrimary, th.Canvas); cr < 10.0 {
			t.Errorf("theme %q TextPrimary/Canvas contrast %.2f < 10.0", th.ID, cr)
		}
		if cr := contrastRatio(th.TextSecondary, th.Canvas); cr < 5.0 {
			t.Errorf("theme %q TextSecondary/Canvas contrast %.2f < 5.0", th.ID, cr)
		}
		if cr := contrastRatio(th.TextMuted, th.Canvas); cr < 2.8 {
			t.Errorf("theme %q TextMuted/Canvas contrast %.2f < 2.8", th.ID, cr)
		}
		if cr := contrastRatio(th.Accent, th.Canvas); cr < 4.0 {
			t.Errorf("theme %q Accent/Canvas contrast %.2f < 4.0", th.ID, cr)
		}
		if cr := contrastRatio(th.TextPrimary, th.Float); cr < 9.0 {
			t.Errorf("theme %q TextPrimary/Float contrast %.2f < 9.0", th.ID, cr)
		}

		// Surface polarity: dark themes step progressively brighter Canvas < Recess < Plane < Float;
		// light themes keep Float brighter than Canvas while Recess/Plane step gently darker.
		lc, lr, lp, lf := relLuminance(th.Canvas), relLuminance(th.Recess), relLuminance(th.Plane), relLuminance(th.Float)
		if !th.Light {
			if !(lc < lr && lr < lp && lp < lf) {
				t.Errorf("dark theme %q luminance planes not strictly ascending: Canvas=%.4f Recess=%.4f Plane=%.4f Float=%.4f",
					th.ID, lc, lr, lp, lf)
			}
			// Float must visibly step above Plane so floating toasts/popovers never melt into cards.
			if lf-lp < 0.008 {
				t.Errorf("dark theme %q Plane->Float lift too faint (%.4f < 0.008)", th.ID, lf-lp)
			}
		} else {
			if !(lf > lc && lp < lc && lr < lc) {
				t.Errorf("light theme %q luminance planes malformed: Canvas=%.4f Recess=%.4f Plane=%.4f Float=%.4f",
					th.ID, lc, lr, lp, lf)
			}
			if lf-lp < 0.10 {
				t.Errorf("light theme %q Plane->Float lift too faint (%.4f < 0.10)", th.ID, lf-lp)
			}
		}
		if th.InfoColor() == th.Success {
			t.Errorf("theme %q InfoColor collides with Success (%v)", th.ID, th.Success)
		}
	}
}
