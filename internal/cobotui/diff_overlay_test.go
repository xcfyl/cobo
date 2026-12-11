package cobotui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/hitgrid"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

func TestDiffInspectorOverlayTabScrolling(t *testing.T) {
	paths := []string{
		"progress.md",
		".github/workflows/ci.yml",
		"FEATURE-PARITY-STATUS.json",
		"docs/command-palette.png",
		"e2e/app.spec.ts",
		"package.json",
		"scripts/prepare.mjs",
		"scripts/verify-build.mjs",
		"src/main/index.ts",
		"src/preload/bridge.ts",
		"src/renderer/App.tsx",
		"src/shared/ipc.ts",
		"src/shared/store.ts",
		"README.md",
	}
	diffs := make([]diffview.Diff, len(paths))
	for i, p := range paths {
		diffs[i] = diffview.Diff{
			Path:  p,
			Added: 1,
			Hunks: []diffview.Hunk{{
				Header: "@@ -1,1 +1,2 @@",
				Lines: []diffview.Line{
					{Kind: diffview.LineContext, OldLine: 1, NewLine: 1, Text: "line 1"},
					{Kind: diffview.LineAdd, NewLine: 2, Text: fmt.Sprintf("added in %s", p)},
				},
			}},
		}
	}

	alloc := scene.NewHitAlloc()
	ov := newDiffInspectorOverlay(alloc, i18n.ZhCN, diffs, 0, true, nil)

	const screenW, screenH = 128, 34
	paint := func() (*buffer.Buffer, *hitgrid.Grid, *scene.Context, []string) {
		b := buffer.New(screenW, screenH, text.NewGraphemePool())
		hg := hitgrid.New(screenW, screenH)
		b.AttachHitGrid(hg)
		ctx := &scene.Context{Buf: b, Theme: theme.Default(false), Width: screenW, Height: screenH}
		ov.Paint(ctx, buffer.Rect{W: screenW, H: screenH})
		return b, hg, ctx, b.PlainLines()
	}

	// Find the tab bar row (directly below the "Diff (1/14)" header).
	findTabRow := func(lines []string) int {
		for y, ln := range lines {
			if strings.Contains(ln, "Diff (") {
				return y + 1
			}
		}
		t.Fatalf("Diff header row not found:\n%s", strings.Join(lines, "\n"))
		return -1
	}

	_, _, ctx, lines := paint()
	tabY := findTabRow(lines)
	if !strings.Contains(lines[tabY], "progress.md") || !strings.Contains(lines[tabY], "▸") {
		t.Fatalf("expected initial tab row to show progress.md and right overflow cue ▸, got %q", lines[tabY])
	}

	// Press Tab across all 14 files: every active file name must scroll into view in the tab row.
	for step := 1; step < len(paths); step++ {
		ov.HandleKey(ctx, input.KeyEvent{Code: input.KeyTab})
		_, _, ctx, lines = paint()
		tabRow := lines[tabY]
		wantName := ov.tabs.Labels[step]
		if !strings.Contains(tabRow, wantName) {
			t.Fatalf("after Tab #%d, expected active file %q visible in tab row, got %q", step, wantName, tabRow)
		}
		first, last := ov.tabs.VisibleRange()
		if step < first || step > last {
			t.Fatalf("after Tab #%d, active %d outside visible range [%d..%d]", step, step, first, last)
		}
	}
	// At the last file (14/14), left cue ◂ is shown and right cue ▸ is gone.
	if !strings.Contains(lines[tabY], "◂") || strings.Contains(lines[tabY], "▸") {
		t.Fatalf("at last file (14/14), expected only ◂ in tab row, got %q", lines[tabY])
	}

	// Continuing Tab wraps to 1/14 and scrolls tab bar back to the beginning.
	ov.HandleKey(ctx, input.KeyEvent{Code: input.KeyTab})
	_, _, ctx, lines = paint()
	if ov.active != 0 || !strings.Contains(lines[tabY], "progress.md") || strings.Contains(lines[tabY], "◂") {
		t.Fatalf("expected wrap to file 0 to scroll back to start, active=%d row=%q", ov.active, lines[tabY])
	}

	// Shift+Tab from 1/14 wraps backward to 14/14 and scrolls README.md into view.
	ov.HandleKey(ctx, input.KeyEvent{Code: input.KeyTab, Mod: input.ModShift})
	_, hg, ctx, lines := paint()
	if ov.active != len(paths)-1 || !strings.Contains(lines[tabY], "README.md") {
		t.Fatalf("expected Shift+Tab wrap to last file, active=%d row=%q", ov.active, lines[tabY])
	}

	// Clicking ◂ scrolls left and selects the file immediately before the left edge.
	firstBefore, _ := ov.tabs.VisibleRange()
	leftCueX := strings.Index(lines[tabY], "◂")
	// Convert byte offset to display column (ASCII before ◂ except leading box border '│').
	cueCol := text.StringWidth(lines[tabY][:leftCueX], text.WidthUnicode2027)
	hitID := hg.At(cueCol, tabY)
	if !ov.HandleMouse(ctx, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: cueCol, Y: tabY}, hitID) {
		t.Fatalf("expected clicking ◂ at (%d,%d) hit=%d to be handled", cueCol, tabY, hitID)
	}
	if ov.active != firstBefore-1 {
		t.Fatalf("clicking ◂ expected active=%d, got %d", firstBefore-1, ov.active)
	}

	// Verify >32 files are all represented in tabs and clickable after scrolling in.
	many := make([]diffview.Diff, 40)
	for i := range many {
		many[i] = diffview.Diff{
			Path:  fmt.Sprintf("pkg/mod/file_%02d.go", i+1),
			Added: 1,
			Hunks: []diffview.Hunk{{
				Header: "@@ -1,1 +1,2 @@",
				Lines:  []diffview.Line{{Kind: diffview.LineAdd, NewLine: 1, Text: "ok"}},
			}},
		}
	}
	ov.setDiffs(many, 37)
	_, hg, ctx, lines = paint()
	if len(ov.tabs.Labels) != 40 {
		t.Fatalf("expected all 40 diff files in tabs, got %d", len(ov.tabs.Labels))
	}
	tabY = findTabRow(lines)
	if !strings.Contains(lines[tabY], "file_38.go") {
		t.Fatalf("expected initial focus on file 38/40 to scroll file_38.go into view, got %q", lines[tabY])
	}
	// Click file_36.go (index 35, beyond legacy 32 cap) in the scrolled tab bar.
	idx36 := strings.Index(lines[tabY], "file_36.go")
	if idx36 < 0 {
		t.Fatalf("expected file_36.go visible in scrolled window, got %q", lines[tabY])
	}
	col36 := text.StringWidth(lines[tabY][:idx36], text.WidthUnicode2027)
	hit36 := hg.At(col36+1, tabY)
	if !ov.HandleMouse(ctx, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: col36 + 1, Y: tabY}, hit36) || ov.active != 35 {
		t.Fatalf("clicking scrolled-in file_36.go failed: hit=%d active=%d", hit36, ov.active)
	}
	// Click right cue ▸ to advance past file_38.go to file_39.go (index 38).
	rightCueX := strings.Index(lines[tabY], "▸")
	if rightCueX < 0 {
		t.Fatalf("expected right cue ▸ visible at 38/40, got %q", lines[tabY])
	}
	rCol := text.StringWidth(lines[tabY][:rightCueX], text.WidthUnicode2027)
	rHit := hg.At(rCol, tabY)
	if !ov.HandleMouse(ctx, input.MouseEvent{Kind: input.MousePress, Button: input.ButtonLeft, X: rCol, Y: tabY}, rHit) || ov.active != 38 {
		t.Fatalf("clicking ▸ expected active=38 (file_39.go), got hit=%d active=%d", rHit, ov.active)
	}
	_, _, _, lines = paint()
	if !strings.Contains(lines[tabY], "file_39.go") {
		t.Fatalf("expected file_39.go scrolled into view after clicking ▸, got %q", lines[tabY])
	}
}
