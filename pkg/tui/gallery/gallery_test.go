package gallery_test

import (
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/gallery"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
)

func TestGalleryRendersAllPagesAndExportsSVG(t *testing.T) {
	root := gallery.New(theme.Builtins[0])
	rt := ui.NewRuntime(root, theme.Builtins[0])
	rt.DevTools().Enabled = true
	defer rt.Close()

	h := testkit.New(110, 30, rt, theme.Builtins[0], nil)
	if !strings.Contains(h.PlainText(), "TUI v2 Gallery") || !strings.Contains(h.PlainText(), "Pure-Go Retained Terminal UI Engine") {
		t.Fatalf("unexpected overview render:\n%s", h.PlainText())
	}

	// Step through sidebar pages via Down arrow to confirm zero panics on every showcase page.
	rt.Focus().FocusFirst(root, h.Now)
	for range 8 {
		h.Press(input.KeyEvent{Code: input.KeyDown})
	}
	if !strings.Contains(h.PlainText(), "10,000-Line Virtualized") {
		t.Fatalf("expected final stress page rendered:\n%s", h.PlainText())
	}

	svg := h.RenderSVG(testkit.SVGOptions{Title: "TUI v2 Gallery", Chrome: true})
	if !strings.Contains(svg, "<svg ") || !strings.Contains(svg, "TUI v2 Gallery") {
		t.Fatal("failed to export gallery SVG snapshot")
	}
}
