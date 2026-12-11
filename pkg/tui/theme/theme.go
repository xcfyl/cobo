package theme

import "github.com/xcfyl/cobo/pkg/tui/color"

// Theme encodes Cobo's Chronicle Tape darkroom-instrument visual grammar:
// pure neutral or deep-phosphor base canvas, restrained luminance bands (no wireframe cages),
// and a single disciplined signal color so live agency pops effortlessly.
type Theme struct {
	ID          string
	Name        string
	Description string
	Light       bool
	Transparent bool

	// Surface luminance planes (micro-stepped over Canvas).
	Canvas   color.RGBA // Deepest stage behind conversation flow (None when Transparent)
	Recess   color.RGBA // Subtle recessed dock (e.g. approval card)
	Plane    color.RGBA // Turn anchor band & frameless code well
	Float    color.RGBA // Floating command palettes, dialogs, toasts
	Input    color.RGBA // Boxed composer surface (legacy / overlay inputs)
	Hover    color.RGBA // Subtle pointer hover tint
	Selected color.RGBA // Focused list row surface

	// Translucent compositing overlays (powered by Buffer RGBA alpha blending).
	Selection color.RGBA // Semi-transparent drag-selection highlight
	Scrim     color.RGBA // Backdrop dim overlay behind floating modals
	Shadow    color.RGBA // Soft 2x1 drop shadow behind floating surfaces

	// Minimal hairlines & semantic rails.
	Hairline color.RGBA // Whisper-quiet separator rule
	Rail     color.RGBA // Timeline tree connector (├─ / └─ / │)
	FocusBar color.RGBA // Active agency accent edge

	// Typography hierarchy.
	TextPrimary   color.RGBA
	TextSecondary color.RGBA
	TextMuted     color.RGBA
	TextInverse   color.RGBA

	// Single hero accent + restrained 4-signal semantic palette.
	Accent     color.RGBA
	AccentSoft color.RGBA
	BrandTop   color.RGBA
	BrandMid   color.RGBA
	BrandDeep  color.RGBA
	Info       color.RGBA
	Success    color.RGBA
	Warning    color.RGBA
	Danger     color.RGBA

	// Diff & syntax highlights.
	DiffAddFG color.RGBA
	DiffAddBG color.RGBA
	DiffDelFG color.RGBA
	DiffDelBG color.RGBA
	SynKey    color.RGBA
	SynStr    color.RGBA
	SynNum    color.RGBA
	SynType   color.RGBA
	SynCom    color.RGBA
}

// InfoColor returns the theme's dedicated cool Info signal color, falling back
// cleanly for custom themes that omit Info.
func (t Theme) InfoColor() color.RGBA {
	if !t.Info.IsNone() {
		return t.Info
	}
	if !t.SynType.IsNone() && t.SynType != t.Success {
		return t.SynType
	}
	return t.Accent
}

// WithTransparent returns a copy whose base Canvas becomes terminal-transparent
// while keeping elevated planes and floating modals delicately tinted for contrast.
func (t Theme) WithTransparent(on bool) Theme {
	t.Transparent = on
	if on {
		t.Canvas = color.None
		t.Recess = t.Recess.WithAlpha(165)
		t.Plane = t.Plane.WithAlpha(180)
		t.Input = t.Input.WithAlpha(190)
	}
	return t
}

var hex = color.MustHex

// Builtins contains Cobo's 6 original signature instrument themes.
// Builtins[0] (phosphor-moss) is the default dark theme; Builtins[1] (paper-draft) is light.
var Builtins = []Theme{
	{
		ID:            "phosphor-moss",
		Name:          "Phosphor Moss",
		Description:   "Default dark · deep phosphor green-black + emerald",
		Canvas:        hex("#090c0a"),
		Recess:        hex("#0d120f"),
		Plane:         hex("#121915"),
		Float:         hex("#1b2821"),
		Input:         hex("#0e1511"),
		Hover:         hex("#213028"),
		Selected:      hex("#172e22"),
		Selection:     hex("#4ade9a36"),
		Scrim:         hex("#040605a8"),
		Shadow:        hex("#020403b0"),
		Hairline:      hex("#233329"),
		Rail:          hex("#33483c"),
		FocusBar:      hex("#4ade9a"),
		TextPrimary:   hex("#e2eae4"),
		TextSecondary: hex("#94a69a"),
		TextMuted:     hex("#586b5f"),
		TextInverse:   hex("#090c0a"),
		Accent:        hex("#4ade9a"),
		AccentSoft:    hex("#86efbe"),
		BrandTop:      hex("#86efbe"),
		BrandMid:      hex("#4ade9a"),
		BrandDeep:     hex("#2eb87a"),
		Info:          hex("#7cc4fa"),
		Success:       hex("#4ade9a"),
		Warning:       hex("#dfc06b"),
		Danger:        hex("#e07b79"),
		DiffAddFG:     hex("#6be5ac"),
		DiffAddBG:     hex("#0e251a"),
		DiffDelFG:     hex("#ea9391"),
		DiffDelBG:     hex("#281314"),
		SynKey:        hex("#7cc4fa"),
		SynStr:        hex("#a3e69e"),
		SynNum:        hex("#f0c674"),
		SynType:       hex("#5eead4"),
		SynCom:        hex("#5e7568"),
	},
	{
		ID:            "paper-draft",
		Name:          "Paper Draft",
		Description:   "Default light · architectural warm draft paper + copper ink",
		Light:         true,
		Canvas:        hex("#f4f1ea"),
		Recess:        hex("#ebe6dc"),
		Plane:         hex("#e6e0d3"),
		Float:         hex("#fdfbf7"),
		Input:         hex("#efebe2"),
		Hover:         hex("#ded7c8"),
		Selected:      hex("#e6dccb"),
		Selection:     hex("#b453092b"),
		Scrim:         hex("#2a251e59"),
		Shadow:        hex("#2a251e40"),
		Hairline:      hex("#d4cec1"),
		Rail:          hex("#b8b0a0"),
		FocusBar:      hex("#b45309"),
		TextPrimary:   hex("#1f1d1a"),
		TextSecondary: hex("#575249"),
		TextMuted:     hex("#867f72"),
		TextInverse:   hex("#f4f1ea"),
		Accent:        hex("#b45309"),
		AccentSoft:    hex("#92400e"),
		BrandTop:      hex("#c2610c"),
		BrandMid:      hex("#b45309"),
		BrandDeep:     hex("#92400e"),
		Info:          hex("#1d6473"),
		Success:       hex("#1f7a4c"),
		Warning:       hex("#a16207"),
		Danger:        hex("#b4342d"),
		DiffAddFG:     hex("#1b6b42"),
		DiffAddBG:     hex("#e1efe7"),
		DiffDelFG:     hex("#a82c25"),
		DiffDelBG:     hex("#f4e3e3"),
		SynKey:        hex("#8b3e15"),
		SynStr:        hex("#1b7346"),
		SynNum:        hex("#b45309"),
		SynType:       hex("#1d6473"),
		SynCom:        hex("#8a8275"),
	},
	{
		ID:            "graphite-amber",
		Name:          "Graphite Amber",
		Description:   "Pure neutral graphite + warm Leica amber",
		Canvas:        hex("#0c0c0e"),
		Recess:        hex("#101014"),
		Plane:         hex("#15151a"),
		Float:         hex("#21212a"),
		Input:         hex("#111115"),
		Hover:         hex("#272732"),
		Selected:      hex("#29231a"),
		Selection:     hex("#e5a95c38"),
		Scrim:         hex("#050507a6"),
		Shadow:        hex("#020203b0"),
		Hairline:      hex("#282832"),
		Rail:          hex("#393947"),
		FocusBar:      hex("#e5a95c"),
		TextPrimary:   hex("#e6e4df"),
		TextSecondary: hex("#a4a199"),
		TextMuted:     hex("#63615b"),
		TextInverse:   hex("#0c0c0e"),
		Accent:        hex("#e5a95c"),
		AccentSoft:    hex("#f1c98d"),
		BrandTop:      hex("#f1c98d"),
		BrandMid:      hex("#e5a95c"),
		BrandDeep:     hex("#c78b3e"),
		Info:          hex("#82c4d6"),
		Success:       hex("#7ec495"),
		Warning:       hex("#e5b25c"),
		Danger:        hex("#e07a72"),
		DiffAddFG:     hex("#8fd4a4"),
		DiffAddBG:     hex("#13261b"),
		DiffDelFG:     hex("#eb8f88"),
		DiffDelBG:     hex("#291514"),
		SynKey:        hex("#e5a95c"),
		SynStr:        hex("#8fd4a4"),
		SynNum:        hex("#e89a78"),
		SynType:       hex("#82c4d6"),
		SynCom:        hex("#6b6862"),
	},
	{
		ID:            "titanium-mono",
		Name:          "Titanium Mono",
		Description:   "High-contrast charcoal + minimal silver titanium teal",
		Canvas:        hex("#0b0c0e"),
		Recess:        hex("#0f1115"),
		Plane:         hex("#14171c"),
		Float:         hex("#20252f"),
		Input:         hex("#101216"),
		Hover:         hex("#262c38"),
		Selected:      hex("#1a292b"),
		Selection:     hex("#7dd3c836"),
		Scrim:         hex("#050608a6"),
		Shadow:        hex("#020304b0"),
		Hairline:      hex("#272d38"),
		Rail:          hex("#38404f"),
		FocusBar:      hex("#7dd3c8"),
		TextPrimary:   hex("#eceef2"),
		TextSecondary: hex("#9ca3af"),
		TextMuted:     hex("#5e6573"),
		TextInverse:   hex("#0b0c0e"),
		Accent:        hex("#7dd3c8"),
		AccentSoft:    hex("#a7e6de"),
		BrandTop:      hex("#a7e6de"),
		BrandMid:      hex("#7dd3c8"),
		BrandDeep:     hex("#55b2a6"),
		Info:          hex("#8cb4f5"),
		Success:       hex("#7fd1a3"),
		Warning:       hex("#e3bd74"),
		Danger:        hex("#e38484"),
		DiffAddFG:     hex("#8ad9ae"),
		DiffAddBG:     hex("#11261e"),
		DiffDelFG:     hex("#ed9595"),
		DiffDelBG:     hex("#281517"),
		SynKey:        hex("#8cb4f5"),
		SynStr:        hex("#8ad9ae"),
		SynNum:        hex("#e6c07b"),
		SynType:       hex("#7dd3c8"),
		SynCom:        hex("#646d7d"),
	},
	{
		ID:            "vesper-ember",
		Name:          "Vesper Ember",
		Description:   "Warm charcoal ash + matte burnished copper",
		Canvas:        hex("#101010"),
		Recess:        hex("#151413"),
		Plane:         hex("#1b1917"),
		Float:         hex("#282420"),
		Input:         hex("#161513"),
		Hover:         hex("#2f2a25"),
		Selected:      hex("#2e2620"),
		Selection:     hex("#e5a97c38"),
		Scrim:         hex("#060605a6"),
		Shadow:        hex("#020202b0"),
		Hairline:      hex("#302c28"),
		Rail:          hex("#443e38"),
		FocusBar:      hex("#e5a97c"),
		TextPrimary:   hex("#ebe7e1"),
		TextSecondary: hex("#a59e95"),
		TextMuted:     hex("#6b655e"),
		TextInverse:   hex("#101010"),
		Accent:        hex("#e5a97c"),
		AccentSoft:    hex("#f2c5a2"),
		BrandTop:      hex("#f2c5a2"),
		BrandMid:      hex("#e5a97c"),
		BrandDeep:     hex("#c98a63"),
		Info:          hex("#8cc4c9"),
		Success:       hex("#8ac7a4"),
		Warning:       hex("#e8be72"),
		Danger:        hex("#e68383"),
		DiffAddFG:     hex("#9ed4b5"),
		DiffAddBG:     hex("#16251d"),
		DiffDelFG:     hex("#f09e9e"),
		DiffDelBG:     hex("#2b1717"),
		SynKey:        hex("#e5a97c"),
		SynStr:        hex("#99d1a8"),
		SynNum:        hex("#ebd089"),
		SynType:       hex("#8cc4c9"),
		SynCom:        hex("#736d66"),
	},
	{
		ID:            "obsidian-lens",
		Name:          "Obsidian Lens",
		Description:   "Dusk deep slate + soft mist steel blue",
		Canvas:        hex("#0c0f14"),
		Recess:        hex("#10141c"),
		Plane:         hex("#151b25"),
		Float:         hex("#202a3a"),
		Input:         hex("#11161e"),
		Hover:         hex("#263244"),
		Selected:      hex("#1d2b3c"),
		Selection:     hex("#7eaed936"),
		Scrim:         hex("#06080ca6"),
		Shadow:        hex("#030407b0"),
		Hairline:      hex("#273244"),
		Rail:          hex("#374760"),
		FocusBar:      hex("#7eaed9"),
		TextPrimary:   hex("#e3e8f0"),
		TextSecondary: hex("#94a0b2"),
		TextMuted:     hex("#5c687a"),
		TextInverse:   hex("#0b0f14"),
		Accent:        hex("#7eaed9"),
		AccentSoft:    hex("#a8cce8"),
		BrandTop:      hex("#a8cce8"),
		BrandMid:      hex("#7eaed9"),
		BrandDeep:     hex("#638db8"),
		Info:          hex("#7eaed9"),
		Success:       hex("#7ec9a1"),
		Warning:       hex("#e5be74"),
		Danger:        hex("#e38888"),
		DiffAddFG:     hex("#9ad9b6"),
		DiffAddBG:     hex("#12241b"),
		DiffDelFG:     hex("#f0a2a2"),
		DiffDelBG:     hex("#281619"),
		SynKey:        hex("#a8b8f0"),
		SynStr:        hex("#8fd4a9"),
		SynNum:        hex("#e8c37c"),
		SynType:       hex("#70cbe0"),
		SynCom:        hex("#647287"),
	},
}

// Legacy ID aliases keep saved tui_prefs.json and CLI flags backward compatible.
var legacyAliases = map[string]string{
	"moss-lab":    "phosphor-moss",
	"leica-slate": "graphite-amber",
	"tokyo-dusk":  "titanium-mono",
}

// Default returns the signature theme matching the terminal's light/dark polarity.
func Default(light bool) Theme {
	if light {
		return Builtins[1] // paper-draft
	}
	return Builtins[0] // phosphor-moss
}

// ByID finds a builtin theme by ID (or legacy alias), falling back to phosphor-moss.
func ByID(id string) (Theme, bool) {
	if mapped, ok := legacyAliases[id]; ok {
		id = mapped
	}
	for _, t := range Builtins {
		if t.ID == id {
			return t, true
		}
	}
	return Builtins[0], false
}
