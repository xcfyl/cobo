package testkit_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

type miniRoot struct{}

func (miniRoot) Paint(ctx *scene.Context, r buffer.Rect) {
	ctx.Buf.DrawLinkedText(1, 0, r.W-1, "docs", ctx.Theme.Accent, color.None, buffer.AttrBold, "https://example.com")
	ctx.Buf.DrawText(1, 1, r.W-1, "err", ctx.Theme.TextPrimary, color.None, buffer.AttrCurlUnderline)
	ctx.Buf.SetUnderlineColor(1, 1, ctx.Theme.Danger)
}
func (miniRoot) HandleKey(*scene.Context, input.KeyEvent) bool           { return false }
func (miniRoot) HandleMouse(*scene.Context, input.MouseEvent, uint32) bool { return false }
func (miniRoot) Tick(*scene.Context) bool                                { return false }
func (miniRoot) NeedsTick(time.Time) bool                                { return false }

func TestAssertGoldenAndRenderSVG(t *testing.T) {
	h := testkit.New(20, 3, miniRoot{}, theme.Builtins[0], nil)
	gp := filepath.Join(t.TempDir(), "mini.golden")
	h.AssertGolden(t, gp, true)
	h.AssertGolden(t, gp, false)

	svg := h.RenderSVG(testkit.SVGOptions{Title: "Preview", Chrome: true})
	for _, want := range []string{"<svg ", "Preview", `href="https://example.com"`, "stroke-dasharray", "</svg>"} {
		if !strings.Contains(svg, want) {
			t.Fatalf("SVG missing %q:\n%s", want, svg)
		}
	}
}
