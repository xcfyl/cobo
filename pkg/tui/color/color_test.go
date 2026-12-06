package color

import "testing"

func TestHexAndOverBlending(t *testing.T) {
	c, err := Hex("#7cc4fa")
	if err != nil || c != RGB(0x7c, 0xc4, 0xfa) {
		t.Fatalf("unexpected Hex: %+v err=%v", c, err)
	}
	short, err := Hex("#f80a")
	if err != nil || short != New(0xff, 0x88, 0x00, 0xaa) {
		t.Fatalf("unexpected short Hex: %+v err=%v", short, err)
	}
	if _, err := Hex("#12"); err == nil {
		t.Fatal("expected error for invalid hex length")
	}

	dst := RGB(20, 40, 60)
	src := New(220, 40, 60, 128) // ~50% alpha
	got := src.Over(dst)
	if got.A != 255 || got.R < 118 || got.R > 122 || got.G != 40 || got.B != 60 {
		t.Fatalf("unexpected Over blend: %+v", got)
	}
	if None.Over(dst) != dst {
		t.Fatal("transparent source should preserve destination")
	}
	if src.WithAlpha(255).Over(dst) != RGB(220, 40, 60) {
		t.Fatal("opaque source should replace destination")
	}
}

func TestANSI256RoundTripSanity(t *testing.T) {
	if idx := RGB(0, 0, 0).ToANSI256(); idx != 16 {
		t.Fatalf("black -> %d, want 16", idx)
	}
	if idx := RGB(255, 255, 255).ToANSI256(); idx != 231 {
		t.Fatalf("white -> %d, want 231", idx)
	}
	gray := RGB(128, 128, 128).ToANSI256()
	if gray < 232 {
		t.Fatalf("gray -> %d, expected grayscale ramp >= 232", gray)
	}
}
