package term

import (
	"bytes"
	"strconv"
)

// ProbeQuery returns the batched DECRQM queries (?2026, ?2027, ?2048), Kitty
// keyboard query (?u), and a trailing DA1 (\x1b[c) barrier.
// Because nearly every VT-compatible terminal answers DA1 synchronously in order,
// seeing the DA1 reply lets probing finish in ~1–2ms without waiting for a timeout.
const ProbeQuery = "\x1b[?2026$p\x1b[?2027$p\x1b[?2048$p\x1b[?u\x1b[c"

// ParseProbeResponse consumes DECRPM, Kitty keyboard, and DA1 replies from raw,
// updating caps in place. It returns:
//   - done: true when the DA1 terminator reply (\x1b[?...c) was observed
//   - leftover: any unrelated user bytes received during probing so zero keystrokes are lost
func ParseProbeResponse(raw []byte, caps *Capabilities) (done bool, leftover []byte) {
	i := 0
	for i < len(raw) {
		if raw[i] != '\x1b' || i+1 >= len(raw) || raw[i+1] != '[' {
			leftover = append(leftover, raw[i])
			i++
			continue
		}
		// Scan CSI sequence starting at i.
		j := i + 2
		for j < len(raw) && (raw[j] < 0x40 || raw[j] > 0x7e) {
			j++
		}
		if j >= len(raw) {
			// Incomplete CSI sequence — preserve so caller can append more bytes.
			leftover = append(leftover, raw[i:]...)
			break
		}
		body := raw[i+2 : j]
		final := raw[j]
		consumed := false

		switch {
		case final == 'y' && len(body) >= 4 && body[0] == '?' && body[len(body)-1] == '$':
			// DECRPM reply: CSI ? <mode> ; <pm> $ y
			// pm: 1=set, 2=reset (changeable), 3=permanently set, 4=permanently reset, 0=not recognized.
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
					}
				}
			}
		case final == 'u' && len(body) >= 1 && body[0] == '?':
			// Kitty keyboard query reply: CSI ? <flags> u
			caps.KittyKeyboard = true
			consumed = true
		case final == 'c' && len(body) >= 1 && body[0] == '?':
			// DA1 barrier reply: CSI ? ... c
			done = true
			consumed = true
		}

		if !consumed {
			leftover = append(leftover, raw[i:j+1]...)
		}
		i = j + 1
	}
	return done, leftover
}
