package theme

import (
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/color"
)

func TestBuiltinThemesPassWCAGContrast(t *testing.T) {
	for _, th := range Builtins {
		if err := th.ValidateContrast(); err != nil {
			t.Errorf("%v", err)
		}
	}
	if cr := color.ContrastRatio(color.RGB(255, 255, 255), color.RGB(0, 0, 0)); cr < 20.9 {
		t.Fatalf("expected ~21:1 white/black contrast, got %.2f", cr)
	}
}

func TestLoadJSONExtendsAndBase16(t *testing.T) {
	src := `{
		"id": "emerald-night",
		"name": "Emerald Night",
		"extends": "phosphor-moss",
		"colors": {
			"accent": "#22d3ee",
			"canvas": "#050708"
		}
	}`
	th, err := LoadJSON(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if th.ID != "emerald-night" || th.Accent != color.MustHex("#22d3ee") || th.Canvas != color.MustHex("#050708") {
		t.Fatalf("unexpected loaded JSON theme: id=%s accent=%+v canvas=%+v", th.ID, th.Accent, th.Canvas)
	}
	if th.TextPrimary != Builtins[0].TextPrimary {
		t.Fatalf("expected omitted token inherited from base theme")
	}

	b16 := `{
		"scheme": "Nord Mini",
		"author": "test",
		"base00": "2E3440", "base01": "3B4252", "base02": "434C5E", "base03": "4C566A",
		"base04": "D8DEE9", "base05": "E5E9F0", "base06": "ECEFF4", "base07": "8FBCBB",
		"base08": "BF616A", "base09": "D08770", "base0A": "EBCB8B", "base0B": "A3BE8C",
		"base0C": "88C0D0", "base0D": "81A1C1", "base0E": "B48EAD", "base0F": "5E81AC"
	}`
	nt, err := LoadBase16(strings.NewReader(b16))
	if err != nil {
		t.Fatal(err)
	}
	if nt.ID != "nord-mini" || nt.Light || nt.Accent != color.MustHex("#81A1C1") {
		t.Fatalf("unexpected Base16 theme: %+v", nt)
	}
}
