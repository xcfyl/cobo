package theme

import "testing"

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
		glass := th.WithTransparent(true)
		if !glass.Canvas.IsNone() || !glass.Transparent {
			t.Fatalf("theme %q transparent mode should clear Canvas", th.ID)
		}
	}
	if !Default(true).Light || Default(false).Light {
		t.Fatal("Default(light) polarity mismatch")
	}
}
