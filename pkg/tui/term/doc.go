// Package term abstracts raw terminal lifecycle across POSIX termios and
// Windows ConPTY, probing capabilities (?2026 sync, ?2027 graphemes, ?2031
// theme changes, OSC 11 background luminance) and native clipboard access
// (Layer 0).
package term
