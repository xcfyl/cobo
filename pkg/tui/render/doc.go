// Package render diffs consecutive SoA framebuffers into minimal ANSI escape
// sequences using shortest-SGR transitions, cursor motion/REP optimization,
// and DEC ?2026 synchronized output framing (Layer 0).
package render
