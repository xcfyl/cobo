package theme

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/color"
)

type jsonThemeDoc struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Extends     string            `json:"extends"`
	Light       *bool             `json:"light"`
	Transparent *bool             `json:"transparent"`
	Colors      map[string]string `json:"colors"`
}

// LoadJSON decodes a semantic theme JSON document. When "extends" references a
// built-in theme ID, omitted tokens inherit automatically from that base theme.
func LoadJSON(r io.Reader) (Theme, error) {
	var doc jsonThemeDoc
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return Theme{}, fmt.Errorf("decode theme json: %w", err)
	}
	base := Builtins[0]
	if strings.TrimSpace(doc.Extends) != "" {
		found, ok := ByID(strings.TrimSpace(doc.Extends))
		if !ok {
			return Theme{}, fmt.Errorf("unknown base theme %q", doc.Extends)
		}
		base = found
	}
	if doc.ID != "" {
		base.ID = doc.ID
	}
	if doc.Name != "" {
		base.Name = doc.Name
	}
	if doc.Description != "" {
		base.Description = doc.Description
	}
	if doc.Light != nil {
		base.Light = *doc.Light
	}

	slots := map[string]*color.RGBA{
		"canvas":        &base.Canvas,
		"recess":        &base.Recess,
		"plane":         &base.Plane,
		"float":         &base.Float,
		"input":         &base.Input,
		"hover":         &base.Hover,
		"selected":      &base.Selected,
		"selection":     &base.Selection,
		"scrim":         &base.Scrim,
		"shadow":        &base.Shadow,
		"hairline":      &base.Hairline,
		"rail":          &base.Rail,
		"focusBar":      &base.FocusBar,
		"textPrimary":   &base.TextPrimary,
		"textSecondary": &base.TextSecondary,
		"textMuted":     &base.TextMuted,
		"textInverse":   &base.TextInverse,
		"accent":        &base.Accent,
		"accentSoft":    &base.AccentSoft,
		"brandTop":      &base.BrandTop,
		"brandMid":      &base.BrandMid,
		"brandDeep":     &base.BrandDeep,
		"success":       &base.Success,
		"warning":       &base.Warning,
		"danger":        &base.Danger,
		"diffAddFg":     &base.DiffAddFG,
		"diffAddBg":     &base.DiffAddBG,
		"diffDelFg":     &base.DiffDelFG,
		"diffDelBg":     &base.DiffDelBG,
		"synKey":        &base.SynKey,
		"synStr":        &base.SynStr,
		"synNum":        &base.SynNum,
		"synType":       &base.SynType,
		"synCom":        &base.SynCom,
	}
	for k, raw := range doc.Colors {
		dst, ok := slots[k]
		if !ok {
			return Theme{}, fmt.Errorf("unknown theme color token %q", k)
		}
		c, err := color.Hex(raw)
		if err != nil {
			return Theme{}, fmt.Errorf("invalid color %q for token %q: %w", raw, k, err)
		}
		*dst = c
	}
	if doc.Transparent != nil {
		base = base.WithTransparent(*doc.Transparent)
	}
	return base, nil
}

// LoadBase16 maps a standard Base16 JSON scheme (base00..base0F) onto semantic Theme tokens.
func LoadBase16(r io.Reader) (Theme, error) {
	var raw map[string]string
	if err := json.NewDecoder(r).Decode(&raw); err != nil {
		return Theme{}, fmt.Errorf("decode base16 json: %w", err)
	}
	get := func(key string) (color.RGBA, error) {
		v := strings.TrimSpace(raw[key])
		if v == "" {
			return color.None, fmt.Errorf("missing base16 slot %q", key)
		}
		if !strings.HasPrefix(v, "#") {
			v = "#" + v
		}
		return color.Hex(v)
	}
	var b [16]color.RGBA
	for i := range 16 {
		key := fmt.Sprintf("base%02X", i)
		c, err := get(key)
		if err != nil {
			return Theme{}, err
		}
		b[i] = c
	}
	name := strings.TrimSpace(raw["scheme"])
	if name == "" {
		name = "Base16 Custom"
	}
	id := strings.ToLower(strings.ReplaceAll(name, " ", "-"))
	isLight := b[0].RelativeLuminance() > 0.5
	scrim := color.New(4, 6, 8, 168)
	shadow := color.New(2, 4, 6, 148)
	if isLight {
		scrim = color.New(30, 28, 24, 90)
		shadow = color.New(30, 28, 24, 52)
	}
	return Theme{
		ID:            id,
		Name:          name,
		Description:   strings.TrimSpace(raw["author"]),
		Light:         isLight,
		Canvas:        b[0],
		Recess:        b[0].Lerp(b[1], 0.5),
		Plane:         b[1],
		Float:         b[1].Lerp(b[2], 0.35),
		Input:         b[0].Lerp(b[1], 0.65),
		Hover:         b[2],
		Selected:      b[2].Lerp(b[0xD], 0.22),
		Selection:     b[0xD].WithAlpha(56),
		Scrim:         scrim,
		Shadow:        shadow,
		Hairline:      b[2],
		Rail:          b[3],
		FocusBar:      b[0xD],
		TextPrimary:   b[5],
		TextSecondary: b[4],
		TextMuted:     b[3],
		TextInverse:   b[0],
		Accent:        b[0xD],
		AccentSoft:    b[0xC],
		BrandTop:      b[0xC],
		BrandMid:      b[0xD],
		BrandDeep:     b[0xE],
		Info:          b[0xC],
		Success:       b[0xB],
		Warning:       b[0xA],
		Danger:        b[0x8],
		DiffAddFG:     b[0xB],
		DiffAddBG:     b[0].Lerp(b[0xB], 0.16),
		DiffDelFG:     b[0x8],
		DiffDelBG:     b[0].Lerp(b[0x8], 0.16),
		SynKey:        b[0xE],
		SynStr:        b[0xB],
		SynNum:        b[0x9],
		SynType:       b[0xA],
		SynCom:        b[3],
	}, nil
}

// ValidateContrast checks WCAG 2.1 readability invariants:
// TextPrimary vs Canvas >= 7.0 (AAA) and TextSecondary vs Canvas >= 4.5 (AA).
func (t Theme) ValidateContrast() error {
	if t.Canvas.IsNone() {
		return nil
	}
	if cr := color.ContrastRatio(t.TextPrimary, t.Canvas); cr < 7.0 {
		return fmt.Errorf("theme %q TextPrimary contrast %.2f < 7.0 (WCAG AAA)", t.ID, cr)
	}
	if cr := color.ContrastRatio(t.TextSecondary, t.Canvas); cr < 4.5 {
		return fmt.Errorf("theme %q TextSecondary contrast %.2f < 4.5 (WCAG AA)", t.ID, cr)
	}
	return nil
}
