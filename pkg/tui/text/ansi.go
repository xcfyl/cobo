package text

import (
	"strconv"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/color"
)

// StyleAttr mirrors cell attribute bits for parsed ANSI spans.
type StyleAttr uint16

const (
	StyleBold StyleAttr = 1 << iota
	StyleDim
	StyleItalic
	StyleUnderline
	StyleStrike
	StyleInverse
	StyleBlink
	StyleCurlUnderline
)

// Span is a contiguous slice of styled text extracted from an ANSI string.
type Span struct {
	Text string
	FG   color.RGBA
	BG   color.RGBA
	Attr StyleAttr
	Link string
}

// ParseANSI parses SGR (16, 256, 24-bit TrueColor, attributes) and OSC 8 hyperlinks
// into styled spans without leaking escape bytes.
func ParseANSI(s string, baseFG, baseBG color.RGBA) []Span {
	if !strings.ContainsRune(s, '\x1b') {
		if s == "" {
			return nil
		}
		return []Span{{Text: s, FG: baseFG, BG: baseBG}}
	}
	fg, bg := baseFG, baseBG
	var attr StyleAttr
	link := ""
	var out []Span
	start := 0

	flush := func(end int) {
		if end > start {
			out = append(out, Span{Text: s[start:end], FG: fg, BG: bg, Attr: attr, Link: link})
		}
	}

	for i := 0; i < len(s); {
		if s[i] != '\x1b' {
			i++
			continue
		}
		flush(i)
		if i+1 >= len(s) {
			i++
			start = i
			break
		}
		switch s[i+1] {
		case '[': // CSI sequence
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			if j < len(s) {
				if s[j] == 'm' {
					applySGR(s[i+2:j], baseFG, baseBG, &fg, &bg, &attr)
				}
				i = j + 1
			} else {
				i = len(s)
			}
		case ']': // OSC sequence (e.g. OSC 8 hyperlinks)
			j := i + 2
			end := -1
			for j < len(s) {
				if s[j] == '\x07' {
					end = j
					j++
					break
				}
				if s[j] == '\x1b' && j+1 < len(s) && s[j+1] == '\\' {
					end = j
					j += 2
					break
				}
				j++
			}
			if end >= 0 {
				payload := s[i+2 : end]
				if strings.HasPrefix(payload, "8;") {
					rest := payload[2:]
					if semi := strings.IndexByte(rest, ';'); semi >= 0 {
						link = rest[semi+1:]
					}
				}
			}
			i = j
		default:
			i += 2
		}
		start = i
	}
	flush(len(s))
	return out
}

// StripANSI removes CSI and OSC escape sequences from s.
func StripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	spans := ParseANSI(s, color.None, color.None)
	var b strings.Builder
	for _, sp := range spans {
		b.WriteString(sp.Text)
	}
	return b.String()
}

func applySGR(raw string, baseFG, baseBG color.RGBA, fg, bg *color.RGBA, attr *StyleAttr) {
	if raw == "" {
		*fg, *bg, *attr = baseFG, baseBG, 0
		return
	}
	parts := strings.Split(strings.ReplaceAll(raw, ":", ";"), ";")
	nums := make([]int, len(parts))
	for i, p := range parts {
		if p == "" {
			nums[i] = 0
			continue
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			nums[i] = -1
			continue
		}
		nums[i] = v
	}
	for i := 0; i < len(nums); i++ {
		code := nums[i]
		switch {
		case code == 0:
			*fg, *bg, *attr = baseFG, baseBG, 0
		case code == 1:
			*attr |= StyleBold
		case code == 2:
			*attr |= StyleDim
		case code == 3:
			*attr |= StyleItalic
		case code == 4:
			*attr |= StyleUnderline
		case code == 5:
			*attr |= StyleBlink
		case code == 7:
			*attr |= StyleInverse
		case code == 9:
			*attr |= StyleStrike
		case code == 22:
			*attr &^= StyleBold | StyleDim
		case code == 23:
			*attr &^= StyleItalic
		case code == 24:
			*attr &^= StyleUnderline | StyleCurlUnderline
		case code == 25:
			*attr &^= StyleBlink
		case code == 27:
			*attr &^= StyleInverse
		case code == 29:
			*attr &^= StyleStrike
		case code >= 30 && code <= 37:
			*fg = color.FromANSI256(uint8(code - 30))
		case code == 38:
			if c, adv := parseExtendedColor(nums[i+1:]); adv > 0 {
				*fg = c
				i += adv
			}
		case code == 39:
			*fg = baseFG
		case code >= 40 && code <= 47:
			*bg = color.FromANSI256(uint8(code - 40))
		case code == 48:
			if c, adv := parseExtendedColor(nums[i+1:]); adv > 0 {
				*bg = c
				i += adv
			}
		case code == 49:
			*bg = baseBG
		case code >= 90 && code <= 97:
			*fg = color.FromANSI256(uint8(8 + code - 90))
		case code >= 100 && code <= 107:
			*bg = color.FromANSI256(uint8(8 + code - 100))
		}
	}
}

func parseExtendedColor(rest []int) (color.RGBA, int) {
	if len(rest) == 0 {
		return color.None, 0
	}
	switch rest[0] {
	case 5:
		if len(rest) >= 2 && rest[1] >= 0 && rest[1] <= 255 {
			return color.FromANSI256(uint8(rest[1])), 2
		}
	case 2:
		if len(rest) >= 4 && rest[1] >= 0 && rest[2] >= 0 && rest[3] >= 0 {
			return color.RGB(clampByte(rest[1]), clampByte(rest[2]), clampByte(rest[3])), 4
		}
	}
	return color.None, 0
}

func clampByte(v int) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}
