package input

import "strings"

// Event is implemented by all decoded terminal input events.
type Event interface {
	isEvent()
}

// Mod represents keyboard/mouse modifier bitflags.
type Mod uint8

const (
	ModShift Mod = 1 << iota
	ModAlt
	ModCtrl
	ModSuper
)

// KeyCode identifies named non-printable keys (or KeyText for UTF-8 input).
type KeyCode uint16

const (
	KeyNone KeyCode = iota
	KeyText
	KeyEnter
	KeyTab
	KeyBackspace
	KeyDelete
	KeyEscape
	KeyUp
	KeyDown
	KeyLeft
	KeyRight
	KeyHome
	KeyEnd
	KeyPageUp
	KeyPageDown
	KeyInsert
	KeyF1
	KeyF2
	KeyF3
	KeyF4
	KeyF5
	KeyF6
	KeyF7
	KeyF8
	KeyF9
	KeyF10
	KeyF11
	KeyF12
)

// KeyEvent represents a decoded keyboard press or repeat.
type KeyEvent struct {
	Code KeyCode
	Text string // UTF-8 text when Code == KeyText (or ASCII letter on Ctrl+<ch>)
	Mod  Mod
}

func (KeyEvent) isEvent() {}

// String formats k in canonical lowercase keymap notation (e.g. "ctrl+p", "shift+tab", "enter", "a").
func (k KeyEvent) String() string {
	var parts []string
	if k.Mod&ModCtrl != 0 {
		parts = append(parts, "ctrl")
	}
	if k.Mod&ModAlt != 0 {
		parts = append(parts, "alt")
	}
	if k.Mod&ModSuper != 0 {
		parts = append(parts, "super")
	}
	if k.Mod&ModShift != 0 && (k.Code != KeyText || k.Mod&(ModCtrl|ModAlt|ModSuper) != 0) {
		parts = append(parts, "shift")
	}
	name := keyCodeName(k.Code)
	if k.Code == KeyText {
		if k.Text == " " {
			name = "space"
		} else if k.Mod&(ModCtrl|ModAlt|ModSuper) != 0 {
			name = strings.ToLower(k.Text)
		} else {
			name = k.Text
		}
	}
	parts = append(parts, name)
	return strings.Join(parts, "+")
}

func keyCodeName(c KeyCode) string {
	switch c {
	case KeyEnter:
		return "enter"
	case KeyTab:
		return "tab"
	case KeyBackspace:
		return "backspace"
	case KeyDelete:
		return "delete"
	case KeyEscape:
		return "esc"
	case KeyUp:
		return "up"
	case KeyDown:
		return "down"
	case KeyLeft:
		return "left"
	case KeyRight:
		return "right"
	case KeyHome:
		return "home"
	case KeyEnd:
		return "end"
	case KeyPageUp:
		return "pgup"
	case KeyPageDown:
		return "pgdn"
	case KeyInsert:
		return "insert"
	case KeyF1:
		return "f1"
	case KeyF2:
		return "f2"
	case KeyF3:
		return "f3"
	case KeyF4:
		return "f4"
	case KeyF5:
		return "f5"
	case KeyF6:
		return "f6"
	case KeyF7:
		return "f7"
	case KeyF8:
		return "f8"
	case KeyF9:
		return "f9"
	case KeyF10:
		return "f10"
	case KeyF11:
		return "f11"
	case KeyF12:
		return "f12"
	default:
		return ""
	}
}

// MouseKind classifies SGR mouse events.
type MouseKind uint8

const (
	MousePress MouseKind = iota
	MouseRelease
	MouseDrag
	MouseMove
	MouseWheelUp
	MouseWheelDown
	MouseWheelLeft
	MouseWheelRight
)

// MouseButton identifies mouse buttons.
type MouseButton uint8

const (
	ButtonNone MouseButton = iota
	ButtonLeft
	ButtonMiddle
	ButtonRight
)

// MouseEvent uses 0-based terminal coordinates (X = col, Y = row).
type MouseEvent struct {
	Kind       MouseKind
	Button     MouseButton
	X, Y       int
	Mod        Mod
	ClickCount int // 1 = single, 2 = double, 3 = triple click (on MousePress)
}

func (MouseEvent) isEvent() {}

// PasteEvent contains an atomic bracketed-paste payload (?2004h).
type PasteEvent struct {
	Text string
}

func (PasteEvent) isEvent() {}

// ResizeEvent is emitted from In-Band Resize (CSI 48;rows;cols;hpx;wpx t) or SIGWINCH.
type ResizeEvent struct {
	Cols     int
	Rows     int
	WidthPx  int
	HeightPx int
}

func (ResizeEvent) isEvent() {}

// FocusEvent reports terminal window focus gain/loss (?1004h).
type FocusEvent struct {
	Focused bool
}

func (FocusEvent) isEvent() {}

// ThemeChangeEvent is emitted by DEC mode 2031 (?2031h) when the host terminal
// switches between dark (CSI ? 997 ; 1 n) and light (CSI ? 997 ; 2 n) color schemes.
type ThemeChangeEvent struct {
	Light bool
}

func (ThemeChangeEvent) isEvent() {}
