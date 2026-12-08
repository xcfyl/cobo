package term

import (
	"bytes"
	"strconv"
	"strings"
)

// ProbeQuery returns batched DECRQM queries (?2026, ?2027, ?2048, ?2031), Kitty
// keyboard query (?u), OSC 11 background luminance query, and a trailing DA1
// (\x1b[c) barrier. Seeing the DA1 reply lets probing finish in ~1–2ms without
// waiting for a timeout.
const ProbeQuery = "\x1b[?2026$p\x1b[?2027$p\x1b[?2048$p\x1b[?2031$p\x1b[?u\x1b]11;?\x07\x1b[c"

// ParseProbeResponse consumes DECRPM, Kitty keyboard, DEC 2031 DSR (?997), OSC 11
// background color, and DA1 replies from raw, updating caps in place. It returns:
//   - done: true when the DA1 terminator reply (\x1b[?...c) was observed
//   - leftover: any unrelated user bytes or incomplete escape tails so zero input is lost
func ParseProbeResponse(raw []byte, caps *Capabilities) (done bool, leftover []byte) {
	i := 0
	for i < len(raw) {
		if raw[i] != '\x1b' {
			leftover = append(leftover, raw[i])
			i++
			continue
		}
		if i+1 >= len(raw) {
			leftover = append(leftover, raw[i])
			break
		}
		switch raw[i+1] {
		case '[':
			// Scan CSI sequence starting at i.
			j := i + 2
			for j < len(raw) && (raw[j] < 0x40 || raw[j] > 0x7e) {
				j++
			}
			if j >= len(raw) {
				leftover = append(leftover, raw[i:]...)
				return done, leftover
			}
			body := raw[i+2 : j]
			final := raw[j]
			consumed := false

			switch {
			case final == 'y' && len(body) >= 4 && body[0] == '?' && body[len(body)-1] == '$':
				// DECRPM reply: CSI ? <mode> ; <pm> $ y
				inner := body[1 : len(body)-1]
				if semi := bytes.IndexByte(inner, ';'); semi > 0 {
					mode, err1 := strconv.Atoi(string(inner[:semi]))
					pm, err2 := strconv.Atoi(string(inner[semi+1:]))
					if err1 == nil && err2 == nil {
						supported := pm == 1 || pm == 2 || pm == 3
						switch mode {
						case 2026:
							caps.SyncOutput2026 = supported
							consumed = true
						case 2027:
							caps.Grapheme2027 = supported
							consumed = true
						case 2048:
							caps.InBandResize2048 = supported
							consumed = true
						case 2031:
							caps.ColorScheme2031 = supported
							consumed = true
						}
					}
				}
			case final == 'n' && bytes.HasPrefix(body, []byte("?997;")):
				// DEC 2031 color scheme DSR: CSI ? 997 ; 1 n (dark) | 2 n (light)
				switch string(body[5:]) {
				case "1":
					caps.LightTheme = false
					consumed = true
				case "2":
					caps.LightTheme = true
					consumed = true
				}
			case final == 'u' && len(body) >= 1 && body[0] == '?':
				caps.KittyKeyboard = true
				consumed = true
			case final == 'c' && len(body) >= 1 && body[0] == '?':
				done = true
				consumed = true
			}

			if !consumed {
				leftover = append(leftover, raw[i:j+1]...)
			}
			i = j + 1

		case ']':
			// Scan OSC sequence terminated by BEL (\x07) or ST (\x1b\\).
			j := i + 2
			termLen := 0
			for j < len(raw) {
				if raw[j] == '\x07' {
					termLen = 1
					break
				}
				if raw[j] == '\x1b' {
					if j+1 >= len(raw) {
						leftover = append(leftover, raw[i:]...)
						return done, leftover
					}
					if raw[j+1] == '\\' {
						termLen = 2
						break
					}
				}
				j++
			}
			if termLen == 0 {
				leftover = append(leftover, raw[i:]...)
				return done, leftover
			}
			payload := string(raw[i+2 : j])
			if light, ok := parseOSC11Light(payload); ok {
				caps.LightTheme = light
			} else if !strings.HasPrefix(payload, "11;") {
				leftover = append(leftover, raw[i:j+termLen]...)
			}
			i = j + termLen

		default:
			leftover = append(leftover, raw[i])
			i++
		}
	}
	return done, leftover
}

// parseOSC11Light parses "11;rgb:RRRR/GGGG/BBBB" (1–4 hex digits per channel) and
// reports whether relative BT.709 luminance exceeds 0.5 (light background).
func parseOSC11Light(payload string) (light bool, ok bool) {
	if !strings.HasPrefix(payload, "11;") {
		return false, false
	}
	spec := strings.TrimSpace(payload[3:])
	if !strings.HasPrefix(strings.ToLower(spec), "rgb:") {
		return false, false
	}
	parts := strings.Split(spec[4:], "/")
	if len(parts) != 3 {
		return false, false
	}
	r, okR := parseX11HexChannel(parts[0])
	g, okG := parseX11HexChannel(parts[1])
	b, okB := parseX11HexChannel(parts[2])
	if !okR || !okG || !okB {
		return false, false
	}
	lum := 0.2126*r + 0.7152*g + 0.0722*b
	return lum > 0.5, true
}

func parseX11HexChannel(s string) (float64, bool) {
	if len(s) < 1 || len(s) > 4 {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 16)
	if err != nil {
		return 0, false
	}
	maxVal := float64((uint32(1) << (4 * len(s))) - 1)
	return float64(v) / maxVal, true
}
