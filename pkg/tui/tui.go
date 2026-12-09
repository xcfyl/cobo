package tui

import (
	"io"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

// Core runtime and component aliases.
type (
	Runtime    = ui.Runtime
	Node       = ui.Node
	NodeID     = ui.NodeID
	Component  = ui.Component
	Element    = ui.Element
	Event      = ui.Event
	EventCtx   = ui.EventCtx
	FocusScope = ui.FocusScope
	Option     = ui.Option
	DirtyFlags = ui.DirtyFlags
	LayerKind  = ui.LayerKind
)

// Geometry, layout, color, theme, and localization aliases.
type (
	Rect     = buffer.Rect
	Point    = buffer.Point
	RGBA     = color.RGBA
	SizeSpec = layout.SizeSpec
	Insets   = layout.Insets
	Theme    = theme.Theme
	Locale   = i18n.Bundle
	Scope    = state.Scope
)

// Common locale bundles.
var (
	EnUS = i18n.EnUS
	ZhCN = i18n.ZhCN
)

// Application entrypoints and runtime options.
func Run(root *Node, opts ...Option) error              { return ui.Run(root, opts...) }
func NewRuntime(root *Node, th ...Theme) *Runtime       { return ui.NewRuntime(root, th...) }
func WithTitle(t string) Option                         { return ui.WithTitle(t) }
func WithTheme(th Theme) Option                         { return ui.WithTheme(th) }
func WithThemeID(id string) Option                      { return ui.WithThemeID(id) }
func WithAutoTheme() Option                             { return ui.WithAutoTheme() }
func WithLocale(b Locale) Option                        { return ui.WithLocale(b) }
func WithDevTools(on bool) Option                       { return ui.WithDevTools(on) }
func WithReducedMotion(on bool) Option                  { return ui.WithReducedMotion(on) }
func WithKeymap(km *input.Keymap) Option                { return ui.WithKeymap(km) }
func WithMouse(on bool) Option                          { return ui.WithMouse(on) }
func WithMouseHover(on bool) Option                     { return ui.WithMouseHover(on) }
func WithKittyKeyboard(on bool) Option                  { return ui.WithKittyKeyboard(on) }
func WithMinFrameInterval(d time.Duration) Option       { return ui.WithMinFrameInterval(d) }

// Declarative container & control-flow helpers.
func Box(children ...*Node) *Node    { return ui.Box(children...) }
func VStack(children ...*Node) *Node { return ui.VStack(children...) }
func HStack(children ...*Node) *Node { return ui.HStack(children...) }
func Spacer() *Node                  { return ui.Spacer() }
func When(cond state.Readonly[bool], thenFn func() *Node, elseFn ...func() *Node) *Node {
	return ui.When(cond, thenFn, elseFn...)
}
func ForEach[T any, K comparable](items state.Readonly[[]T], keyFn func(T) K, buildFn func(T, int) *Node) *Node {
	return ui.ForEach(items, keyFn, buildFn)
}

// Fine-grained reactive state helpers.
func NewSignal[T any](initial T, eq ...func(a, b T) bool) *state.Signal[T] {
	return state.New(initial, eq...)
}
func Derive[T any](fn func() T, eq ...func(a, b T) bool) *state.Computed[T] {
	return state.Derive(fn, eq...)
}
func Effect(fn func() func()) func() { return state.Effect(fn) }
func Batch(fn func())                { state.Batch(fn) }

// Layout sizing & spacing helpers.
func Auto() SizeSpec          { return layout.Auto() }
func Px(n int) SizeSpec       { return layout.Px(n) }
func Pct(p float32) SizeSpec  { return layout.Pct(p) }
func Flex(w float32) SizeSpec { return layout.Flex(w) }
func PadAll(n int) Insets     { return layout.PadAll(n) }
func PadXY(x, y int) Insets   { return layout.PadXY(x, y) }

// Color & theme helpers.
func RGB(r, g, b uint8) RGBA                  { return color.RGB(r, g, b) }
func Hex(s string) (RGBA, error)              { return color.Hex(s) }
func DefaultTheme(light bool) Theme           { return theme.Default(light) }
func ThemeByID(id string) (Theme, bool)       { return theme.ByID(id) }
func LoadThemeJSON(r io.Reader) (Theme, error)   { return theme.LoadJSON(r) }
func LoadThemeBase16(r io.Reader) (Theme, error) { return theme.LoadBase16(r) }
