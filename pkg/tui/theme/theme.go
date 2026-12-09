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

	// Single hero accent + restrained semantic pulse colors.
	Accent     color.RGBA
	AccentSoft color.RGBA
	BrandTop   color.RGBA
	BrandMid   color.RGBA
	BrandDeep  color.RGBA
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
		Recess:        hex("#0c110e"),
		Plane:         hex("#111814"),
		Float:         hex("#141e18"),
		Input:         hex("#0d1310"),
		Hover:         hex("#18241d"),
		Selected:      hex("#172e22"),
		Selection:     hex("#4ade9a36"),
		Scrim:         hex("#040605a8"),
		Shadow:        hex("#02040398"),
		Hairline:      hex("#1f2b24"),
		Rail:          hex("#2e4035"),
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
		Success:       hex("#4ade9a"),
		Warning:       hex("#dfc06b"),
		Danger:        hex("#e07b79"),
		DiffAddFG:     hex("#6be5ac"),
		DiffAddBG:     hex("#0e251a"),
		DiffDelFG:     hex("#ea9391"),
		DiffDelBG:     hex("#281314"),
		SynKey:        hex("#a8d5ba"),
		SynStr:        hex("#6be5ac"),
		SynNum:        hex("#dfc06b"),
		SynType:       hex("#86efbe"),
		SynCom:        hex("#4d6154"),
	},
	{
		ID:            "paper-draft",
		Name:          "Paper Draft",
		Description:   "Default light · architectural warm draft paper + copper ink",
		Light:         true,
		Canvas:        hex("#f4f1ea"),
		Recess:        hex("#ece8df"),
		Plane:         hex("#e9e4d9"),
		Float:         hex("#faf8f3"),
		Input:         hex("#efebe2"),
		Hover:         hex("#e2dcd0"),
		Selected:      hex("#e6dccb"),
		Selection:     hex("#b453092b"),
		Scrim:         hex("#2a251e59"),
		Shadow:        hex("#2a251e33"),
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
		Success:       hex("#1f7a4c"),
		Warning:       hex("#a16207"),
		Danger:        hex("#b4342d"),
		DiffAddFG:     hex("#1b6b42"),
		DiffAddBG:     hex("#e1efe7"),
		DiffDelFG:     hex("#a82c25"),
		DiffDelBG:     hex("#f4e3e3"),
		SynKey:        hex("#7c4a1d"),
		SynStr:        hex("#1f7a4c"),
		SynNum:        hex("#b45309"),
		SynType:       hex("#4d5c55"),
		SynCom:        hex("#8d8578"),
	},
	{
		ID:            "graphite-amber",
		Name:          "Graphite Amber",
		Description:   "Pure neutral graphite + warm Leica amber",
		Canvas:        hex("#0c0c0e"),
		Recess:        hex("#101013"),
		Plane:         hex("#141418"),
		Float:         hex("#19191f"),
		Input:         hex("#111115"),
		Hover:         hex("#1e1e25"),
		Selected:      hex("#29231a"),
		Selection:     hex("#e5a95c38"),
		Scrim:         hex("#050507a6"),
		Shadow:        hex("#02020396"),
		Hairline:      hex("#24242a"),
		Rail:          hex("#34343e"),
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
		Success:       hex("#7ec495"),
		Warning:       hex("#e5b25c"),
		Danger:        hex("#e07a72"),
		DiffAddFG:     hex("#8fd4a4"),
		DiffAddBG:     hex("#13261b"),
		DiffDelFG:     hex("#eb8f88"),
		DiffDelBG:     hex("#291514"),
		SynKey:        hex("#d4b48c"),
		SynStr:        hex("#8ec49e"),
		SynNum:        hex("#e5a95c"),
		SynType:       hex("#c9c6bd"),
		SynCom:        hex("#5b5954"),
	},
	{
		ID:            "titanium-mono",
		Name:          "Titanium Mono",
		Description:   "High-contrast charcoal + minimal silver titanium teal",
		Canvas:        hex("#0b0c0e"),
		Recess:        hex("#0f1114"),
		Plane:         hex("#14161a"),
		Float:         hex("#191c22"),
		Input:         hex("#101216"),
		Hover:         hex("#1e222a"),
		Selected:      hex("#1a292b"),
		Selection:     hex("#7dd3c836"),
		Scrim:         hex("#050608a6"),
		Shadow:        hex("#02030496"),
		Hairline:      hex("#22262e"),
		Rail:          hex("#333944"),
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
		Success:       hex("#7fd1a3"),
		Warning:       hex("#e3bd74"),
		Danger:        hex("#e38484"),
		DiffAddFG:     hex("#8ad9ae"),
		DiffAddBG:     hex("#11261e"),
		DiffDelFG:     hex("#ed9595"),
		DiffDelBG:     hex("#281517"),
		SynKey:        hex("#c5ccd8"),
		SynStr:        hex("#8ad9ae"),
		SynNum:        hex("#7dd3c8"),
		SynType:       hex("#a7e6de"),
		SynCom:        hex("#565d6a"),
	},
	{
		ID:            "vesper-ember",
		Name:          "Vesper Ember",
		Description:   "Warm charcoal ash + matte burnished copper",
		Canvas:        hex("#101010"),
		Recess:        hex("#151413"),
		Plane:         hex("#1a1917"),
		Float:         hex("#211f1c"),
		Input:         hex("#161513"),
		Hover:         hex("#262320"),
		Selected:      hex("#2e2620"),
		Selection:     hex("#e5a97c38"),
		Scrim:         hex("#060605a6"),
		Shadow:        hex("#02020296"),
		Hairline:      hex("#292623"),
		Rail:          hex("#3d3833"),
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
		Success:       hex("#8ac7a4"),
		Warning:       hex("#e8be72"),
		Danger:        hex("#e68383"),
		DiffAddFG:     hex("#9ed4b5"),
		DiffAddBG:     hex("#16251d"),
		DiffDelFG:     hex("#f09e9e"),
		DiffDelBG:     hex("#2b1717"),
		SynKey:        hex("#c9b8a8"),
		SynStr:        hex("#8ac7a4"),
		SynNum:        hex("#e5a97c"),
		SynType:       hex("#d9c2ae"),
		SynCom:        hex("#615c56"),
	},
	{
		ID:            "obsidian-lens",
		Name:          "Obsidian Lens",
		Description:   "Dusk deep slate + soft mist steel blue",
		Canvas:        hex("#0c0f14"),
		Recess:        hex("#10141b"),
		Plane:         hex("#141a23"),
		Float:         hex("#1a222e"),
		Input:         hex("#11161e"),
		Hover:         hex("#1f2836"),
		Selected:      hex("#1d2b3c"),
		Selection:     hex("#7eaed936"),
		Scrim:         hex("#06080ca6"),
		Shadow:        hex("#03040796"),
		Hairline:      hex("#212a38"),
		Rail:          hex("#313e52"),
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
		Success:       hex("#7ec9a1"),
		Warning:       hex("#e5be74"),
		Danger:        hex("#e38888"),
		DiffAddFG:     hex("#9ad9b6"),
		DiffAddBG:     hex("#12241b"),
		DiffDelFG:     hex("#f0a2a2"),
		DiffDelBG:     hex("#281619"),
		SynKey:        hex("#aeb8d9"),
		SynStr:        hex("#8fcba6"),
		SynNum:        hex("#e5be74"),
		SynType:       hex("#7eaed9"),
		SynCom:        hex("#556173"),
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
