package input

import (
	"bytes"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	pasteStart = []byte("\x1b[200~")
	pasteEnd   = []byte("\x1b[201~")
)

const (
	defaultEscTimeout   = 25 * time.Millisecond
	multiClickWindow    = 380 * time.Millisecond
	multiClickTolerance = 1
)

// Parser is a streaming terminal byte-stream decoder supporting:
//   - fragmented UTF-8 / CSI / SS3 / OSC / DCS chunks (SSH/tmux safe)
//   - timed Esc disambiguation (bare Esc vs escape sequences)
//   - bracketed paste (CSI 200~ ... CSI 201~)
//   - in-band window resize (CSI 48 ; rows ; cols ; hpx ; wpx t)
//   - SGR 1006 mouse events with double/triple-click synthesis
//   - Kitty CSI-u keyboard protocol (with associated text) + legacy xterm sequences
//   - focus in/out reports (CSI I / CSI O)
type Parser struct {
	buf        []byte
	escTimeout time.Duration
	pendingAt  time.Time

	inPaste  bool
	pasteBuf bytes.Buffer

	lastClickAt    time.Time
	lastClickX     int
	lastClickY     int
	lastClickBtn   MouseButton
	lastClickCount int
}

// NewParser constructs a streaming input Parser.
func NewParser() *Parser {
	return &Parser{
		escTimeout: defaultEscTimeout,
	}
}

// SetEscTimeout overrides the bare-Esc disambiguation delay (useful for fast tests).
func (p *Parser) SetEscTimeout(d time.Duration) {
	p.escTimeout = d
}

// HasPending reports whether incomplete bytes (e.g. a lone ESC) await more input or timeout.
func (p *Parser) HasPending() bool {
	return len(p.buf) > 0 && !p.inPaste
}

// Feed appends chunk and returns all completely decoded events at timestamp now.
func (p *Parser) Feed(chunk []byte, now time.Time) []Event {
	if len(chunk) > 0 {
		p.buf = append(p.buf, chunk...)
	}
	var events []Event

	for len(p.buf) > 0 {
		if p.inPaste {
			idx := bytes.Index(p.buf, pasteEnd)
			if idx >= 0 {
				p.pasteBuf.Write(p.buf[:idx])
				p.buf = p.buf[idx+len(pasteEnd):]
				p.inPaste = false
				text := strings.ReplaceAll(p.pasteBuf.String(), "\r\n", "\n")
				text = strings.ReplaceAll(text, "\r", "\n")
				p.pasteBuf.Reset()
				events = append(events, PasteEvent{Text: text})
				continue
			}
			// Retain a tiny tail in case pasteEnd is split across reads.
			keep := min(len(p.buf), len(pasteEnd)-1)
			flush := len(p.buf) - keep
			if flush > 0 {
				p.pasteBuf.Write(p.buf[:flush])
				p.buf = append(p.buf[:0], p.buf[flush:]...)
			}
			break
		}

		b := p.buf[0]
		if b == '\x1b' {
			ev, adv, needMore := p.parseEscape(now)
			if needMore {
				if p.pendingAt.IsZero() {
					p.pendingAt = now
				}
				break
			}
			p.pendingAt = time.Time{}
			p.buf = p.buf[adv:]
			if ev != nil {
				events = append(events, ev)
			}
			continue
		}

		p.pendingAt = time.Time{}
		if b < 0x20 || b == 0x7f {
			p.buf = p.buf[1:]
			events = append(events, decodeControl(b))
			continue
		}

		if b < utf8.RuneSelf {
			// Batch contiguous ASCII only when single-key? Emit single KeyText per char
			// for predictable shortcut & editing behavior.
			p.buf = p.buf[1:]
			events = append(events, KeyEvent{Code: KeyText, Text: string(b)})
			continue
		}

		if !utf8.FullRune(p.buf) {
			if p.pendingAt.IsZero() {
				p.pendingAt = now
			}
			break
		}
		r, size := utf8.DecodeRune(p.buf)
		p.buf = p.buf[size:]
		if r == utf8.RuneError && size == 1 {
			continue
		}
		events = append(events, KeyEvent{Code: KeyText, Text: string(r)})
	}

	if len(p.buf) == 0 {
		p.buf = p.buf[:0]
		p.pendingAt = time.Time{}
	}
	return events
}

// FlushExpired flushes a pending lone ESC (or stalled incomplete sequence) once escTimeout elapses.
func (p *Parser) FlushExpired(now time.Time) []Event {
	if len(p.buf) == 0 || p.inPaste || p.pendingAt.IsZero() {
		return nil
	}
	if now.Sub(p.pendingAt) < p.escTimeout {
		return nil
	}
	p.pendingAt = time.Time{}
	if p.buf[0] == '\x1b' {
		p.buf = p.buf[1:]
		out := []Event{KeyEvent{Code: KeyEscape}}
		if len(p.buf) > 0 {
			out = append(out, p.Feed(nil, now)...)
		}
		return out
	}
	// Drop invalid truncated UTF-8 lead byte after timeout.
	p.buf = p.buf[1:]
	return p.Feed(nil, now)
}

func (p *Parser) parseEscape(now time.Time) (Event, int, bool) {
	if len(p.buf) == 1 {
		return nil, 0, true
	}
	next := p.buf[1]
	switch next {
	case '[': // CSI
		if bytes.HasPrefix(p.buf, pasteStart) {
			p.inPaste = true
			p.pasteBuf.Reset()
			return nil, len(pasteStart), false
		}
		j := 2
		for j < len(p.buf) && (p.buf[j] < 0x40 || p.buf[j] > 0x7e) {
			j++
		}
		if j >= len(p.buf) {
			if len(p.buf) > 128 {
				return nil, len(p.buf), false
			}
			return nil, 0, true
		}
		ev := p.decodeCSI(string(p.buf[2:j]), p.buf[j], now)
		return ev, j + 1, false

	case 'O': // SS3 (F1–F4, application cursor keys)
		if len(p.buf) < 3 {
			return nil, 0, true
		}
		return decodeSS3(p.buf[2]), 3, false

	case ']': // OSC (ignore unsolicited terminal notifications cleanly)
		for j := 2; j < len(p.buf); j++ {
			if p.buf[j] == '\x07' {
				return nil, j + 1, false
			}
			if p.buf[j] == '\x1b' && j+1 < len(p.buf) && p.buf[j+1] == '\\' {
				return nil, j + 2, false
			}
		}
		if len(p.buf) > 4096 {
			return nil, len(p.buf), false
		}
		return nil, 0, true

	case 'P', '_', '^', 'X': // DCS / APC / PM / SOS terminated by ST (ESC \)
		for j := 2; j+1 < len(p.buf); j++ {
			if p.buf[j] == '\x1b' && p.buf[j+1] == '\\' {
				return nil, j + 2, false
			}
		}
		if len(p.buf) > 4096 {
			return nil, len(p.buf), false
		}
		return nil, 0, true

	case '\x1b': // Double ESC -> emit first ESC immediately
		return KeyEvent{Code: KeyEscape}, 1, false

	default: // Alt + key (e.g. Opt+Enter, Alt+Backspace, Alt+b, Alt+f)
		if next < 0x20 || next == 0x7f {
			k := decodeControl(next)
			k.Mod |= ModAlt
			return k, 2, false
		}
		if next < utf8.RuneSelf {
			return KeyEvent{Code: KeyText, Text: string(next), Mod: ModAlt}, 2, false
		}
		if !utf8.FullRune(p.buf[1:]) {
			return nil, 0, true
		}
		r, size := utf8.DecodeRune(p.buf[1:])
		return KeyEvent{Code: KeyText, Text: string(r), Mod: ModAlt}, 1 + size, false
	}
}

func (p *Parser) decodeCSI(body string, final byte, now time.Time) Event {
	// SGR 1006 Mouse: CSI < btn ; col ; row M|m
	if strings.HasPrefix(body, "<") && (final == 'M' || final == 'm') {
		return p.decodeSGRMouse(body[1:], final == 'M', now)
	}
	// Focus In / Out
	if body == "" && final == 'I' {
		return FocusEvent{Focused: true}
	}
	if body == "" && final == 'O' {
		return FocusEvent{Focused: false}
	}
	// In-Band Resize (mode 2048): CSI 48 ; rows ; cols ; hpx ; wpx t
	if final == 't' && strings.HasPrefix(body, "48;") {
		parts := strings.Split(body, ";")
		if len(parts) >= 3 {
			rows, err1 := strconv.Atoi(parts[1])
			cols, err2 := strconv.Atoi(parts[2])
			if err1 == nil && err2 == nil && rows > 0 && cols > 0 {
				var hpx, wpx int
				if len(parts) >= 5 {
					hpx, _ = strconv.Atoi(parts[3])
					wpx, _ = strconv.Atoi(parts[4])
				}
				return ResizeEvent{Cols: cols, Rows: rows, WidthPx: wpx, HeightPx: hpx}
			}
		}
		return nil
	}
	// DEC mode 2031 color scheme notification: CSI ? 997 ; 1 n (dark) | 2 n (light)
	if final == 'n' && strings.HasPrefix(body, "?997;") {
		switch body[5:] {
		case "1":
			return ThemeChangeEvent{Light: false}
		case "2":
			return ThemeChangeEvent{Light: true}
		}
		return nil
	}
	// Ignore stray DECRPM / DA1 replies after probe
	if strings.HasPrefix(body, "?") && (final == 'y' || final == 'c' || final == 'u') {
		return nil
	}
	// Kitty keyboard CSI-u: CSI code[:shifted][:base] [; mods[:eventType] [; text]] u
	if final == 'u' {
		return decodeKittyCSIu(body)
	}
	// Backtab (Shift+Tab)
	if final == 'Z' {
		return KeyEvent{Code: KeyTab, Mod: ModShift}
	}

	// Standard xterm modified keys: CSI [num] [; mod] <final>
	param1, mod := parseCSIParams(body)
	switch final {
	case 'A':
		return KeyEvent{Code: KeyUp, Mod: mod}
	case 'B':
		return KeyEvent{Code: KeyDown, Mod: mod}
	case 'C':
		return KeyEvent{Code: KeyRight, Mod: mod}
	case 'D':
		return KeyEvent{Code: KeyLeft, Mod: mod}
	case 'H':
		return KeyEvent{Code: KeyHome, Mod: mod}
	case 'F':
		return KeyEvent{Code: KeyEnd, Mod: mod}
	case 'P':
		return KeyEvent{Code: KeyF1, Mod: mod}
	case 'Q':
		return KeyEvent{Code: KeyF2, Mod: mod}
	case 'R':
		// CPR reply (cursor position report) has 2 params without modifier semantics; ignore if >1
		if strings.Contains(body, ";") {
			return nil
		}
		return KeyEvent{Code: KeyF3, Mod: mod}
	case 'S':
		return KeyEvent{Code: KeyF4, Mod: mod}
	case '~':
		switch param1 {
		case 1, 7:
			return KeyEvent{Code: KeyHome, Mod: mod}
		case 2:
			return KeyEvent{Code: KeyInsert, Mod: mod}
		case 3:
			return KeyEvent{Code: KeyDelete, Mod: mod}
		case 4, 8:
			return KeyEvent{Code: KeyEnd, Mod: mod}
		case 5:
			return KeyEvent{Code: KeyPageUp, Mod: mod}
		case 6:
			return KeyEvent{Code: KeyPageDown, Mod: mod}
		case 15:
			return KeyEvent{Code: KeyF5, Mod: mod}
		case 17:
			return KeyEvent{Code: KeyF6, Mod: mod}
		case 18:
			return KeyEvent{Code: KeyF7, Mod: mod}
		case 19:
			return KeyEvent{Code: KeyF8, Mod: mod}
		case 20:
			return KeyEvent{Code: KeyF9, Mod: mod}
		case 21:
			return KeyEvent{Code: KeyF10, Mod: mod}
		case 23:
			return KeyEvent{Code: KeyF11, Mod: mod}
		case 24:
			return KeyEvent{Code: KeyF12, Mod: mod}
		case 27: // xterm modifyOtherKeys: CSI 27 ; mod ; key ~
			parts := strings.Split(body, ";")
			if len(parts) == 3 {
				mVal, _ := strconv.Atoi(parts[1])
				kVal, err := strconv.Atoi(parts[2])
				if err == nil {
					return kittyCodeToKey(kVal, decodeXtermMod(mVal), "")
				}
			}
		}
	}
	return nil
}

func (p *Parser) decodeSGRMouse(body string, pressed bool, now time.Time) Event {
	parts := strings.Split(body, ";")
	if len(parts) != 3 {
		return nil
	}
	cb, err1 := strconv.Atoi(parts[0])
	col, err2 := strconv.Atoi(parts[1])
	row, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil
	}
	x := max(0, col-1)
	y := max(0, row-1)
	var mod Mod
	if cb&4 != 0 {
		mod |= ModShift
	}
	if cb&8 != 0 {
		mod |= ModAlt
	}
	if cb&16 != 0 {
		mod |= ModCtrl
	}
	isMotion := cb&32 != 0
	isWheel := cb&64 != 0
	low := cb & 3

	if isWheel {
		kind := MouseWheelUp
		switch low {
		case 1:
			kind = MouseWheelDown
		case 2:
			kind = MouseWheelLeft
		case 3:
			kind = MouseWheelRight
		}
		return MouseEvent{Kind: kind, X: x, Y: y, Mod: mod}
	}

	var btn MouseButton
	switch low {
	case 0:
		btn = ButtonLeft
	case 1:
		btn = ButtonMiddle
	case 2:
		btn = ButtonRight
	default:
		btn = ButtonNone
	}

	if isMotion {
		if btn == ButtonNone {
			return MouseEvent{Kind: MouseMove, Button: ButtonNone, X: x, Y: y, Mod: mod}
		}
		return MouseEvent{Kind: MouseDrag, Button: btn, X: x, Y: y, Mod: mod}
	}
	if !pressed {
		return MouseEvent{Kind: MouseRelease, Button: btn, X: x, Y: y, Mod: mod}
	}

	count := 1
	if btn == p.lastClickBtn && btn != ButtonNone &&
		!p.lastClickAt.IsZero() && now.Sub(p.lastClickAt) <= multiClickWindow &&
		absInt(x-p.lastClickX) <= multiClickTolerance && absInt(y-p.lastClickY) <= multiClickTolerance {
		count = (p.lastClickCount % 3) + 1
	}
	p.lastClickAt = now
	p.lastClickX = x
	p.lastClickY = y
	p.lastClickBtn = btn
	p.lastClickCount = count
	return MouseEvent{Kind: MousePress, Button: btn, X: x, Y: y, Mod: mod, ClickCount: count}
}

func decodeKittyCSIu(body string) Event {
	fields := strings.Split(body, ";")
	if len(fields) == 0 || fields[0] == "" {
		return nil
	}
	keyParts := strings.Split(fields[0], ":")
	code, err := strconv.Atoi(keyParts[0])
	if err != nil {
		return nil
	}
	var mod Mod
	if len(fields) >= 2 && fields[1] != "" {
		modParts := strings.Split(fields[1], ":")
		if mVal, err := strconv.Atoi(modParts[0]); err == nil {
			mod = decodeXtermMod(mVal)
		}
		// Ignore key-release events (eventType == 3).
		if len(modParts) >= 2 && modParts[1] == "3" {
			return nil
		}
	}
	var text strings.Builder
	if len(fields) >= 3 && fields[2] != "" {
		for _, cpStr := range strings.Split(fields[2], ":") {
			if cp, err := strconv.Atoi(cpStr); err == nil && cp > 0 && utf8.ValidRune(rune(cp)) {
				text.WriteRune(rune(cp))
			}
		}
	}
	if text.Len() == 0 && len(keyParts) >= 2 && mod&ModShift != 0 && mod&(ModCtrl|ModAlt|ModSuper) == 0 {
		if shifted, err := strconv.Atoi(keyParts[1]); err == nil && shifted >= 0x20 && utf8.ValidRune(rune(shifted)) {
			text.WriteRune(rune(shifted))
		}
	}
	return kittyCodeToKey(code, mod, text.String())
}

func kittyCodeToKey(code int, mod Mod, assocText string) Event {
	switch code {
	case 13:
		return KeyEvent{Code: KeyEnter, Mod: mod}
	case 9:
		return KeyEvent{Code: KeyTab, Mod: mod}
	case 27:
		return KeyEvent{Code: KeyEscape, Mod: mod}
	case 127, 8:
		return KeyEvent{Code: KeyBackspace, Mod: mod}
	}
	if assocText != "" && mod&(ModCtrl|ModAlt|ModSuper) == 0 {
		return KeyEvent{Code: KeyText, Text: assocText, Mod: mod}
	}
	if code >= 0x20 && utf8.ValidRune(rune(code)) {
		r := rune(code)
		if mod&ModShift != 0 && mod&(ModCtrl|ModAlt|ModSuper) == 0 && r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		return KeyEvent{Code: KeyText, Text: string(r), Mod: mod}
	}
	return nil
}

func decodeSS3(final byte) Event {
	switch final {
	case 'A':
		return KeyEvent{Code: KeyUp}
	case 'B':
		return KeyEvent{Code: KeyDown}
	case 'C':
		return KeyEvent{Code: KeyRight}
	case 'D':
		return KeyEvent{Code: KeyLeft}
	case 'H':
		return KeyEvent{Code: KeyHome}
	case 'F':
		return KeyEvent{Code: KeyEnd}
	case 'P':
		return KeyEvent{Code: KeyF1}
	case 'Q':
		return KeyEvent{Code: KeyF2}
	case 'R':
		return KeyEvent{Code: KeyF3}
	case 'S':
		return KeyEvent{Code: KeyF4}
	default:
		return nil
	}
}

func decodeControl(b byte) KeyEvent {
	switch b {
	case '\r', '\n':
		return KeyEvent{Code: KeyEnter}
	case '\t':
		return KeyEvent{Code: KeyTab}
	case 0x08, 0x7f:
		return KeyEvent{Code: KeyBackspace}
	case 0x1b:
		return KeyEvent{Code: KeyEscape}
	case 0x00:
		return KeyEvent{Code: KeyText, Text: " ", Mod: ModCtrl}
	default:
		if b >= 1 && b <= 26 {
			return KeyEvent{Code: KeyText, Text: string(rune('a' + b - 1)), Mod: ModCtrl}
		}
		return KeyEvent{Code: KeyNone}
	}
}

func parseCSIParams(body string) (int, Mod) {
	if body == "" {
		return 0, 0
	}
	parts := strings.Split(body, ";")
	p1, _ := strconv.Atoi(strings.Split(parts[0], ":")[0])
	var mod Mod
	if len(parts) >= 2 {
		mVal, _ := strconv.Atoi(strings.Split(parts[1], ":")[0])
		mod = decodeXtermMod(mVal)
	}
	return p1, mod
}

func decodeXtermMod(m int) Mod {
	if m <= 1 {
		return 0
	}
	bits := m - 1
	var mod Mod
	if bits&1 != 0 {
		mod |= ModShift
	}
	if bits&2 != 0 {
		mod |= ModAlt
	}
	if bits&4 != 0 {
		mod |= ModCtrl
	}
	if bits&8 != 0 {
		mod |= ModSuper
	}
	return mod
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
