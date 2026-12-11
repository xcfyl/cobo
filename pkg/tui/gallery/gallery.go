// Package gallery provides an interactive Storybook-style terminal showcase
// demonstrating every Layer 2 widget and Layer 3 agentkit component with live
// theme switching, glass transparency, locale toggling, responsive width presets,
// stress-test pages, and F12 DevTools inspection.
package gallery

import (
	"fmt"
	stdimage "image"
	stdcolor "image/color"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/markdown"
	"github.com/xcfyl/cobo/pkg/tui/state"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/ui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type pageSpec struct {
	id    string
	label string
	tag   string
	build func(loc i18n.Bundle) *ui.Node
}

var widthPresets = []int{0, 120, 80, 60, 40}

// New builds the interactive component gallery root ui.Node.
// Hotkeys: t (cycle theme), g (toggle glass transparency), l (toggle EnUS/ZhCN), w (cycle width cap), F12 (DevTools).
func New(initialTheme ...theme.Theme) *ui.Node {
	thIdx := 0
	glass := false
	if len(initialTheme) > 0 {
		glass = initialTheme[0].Transparent
		for i, b := range theme.Builtins {
			if b.ID == initialTheme[0].ID {
				thIdx = i
				break
			}
		}
	}
	isZh := state.New(false)
	widthIdx := state.New(0)
	activePage := state.New("overview")
	statusText := state.Derive(func() string {
		loc := "en-US"
		if isZh.Get() {
			loc = "zh-CN"
		}
		w := widthPresets[widthIdx.Get()]
		wStr := "auto"
		if w > 0 {
			wStr = fmt.Sprintf("%dcols", w)
		}
		return fmt.Sprintf("page=%s · %s · width=%s · [t] theme · [g] glass · [l] locale · [w] width · [F12] DevTools",
			activePage.Get(), loc, wStr)
	})

	pages := []pageSpec{
		{id: "overview", label: "Overview", tag: "L1", build: buildOverview},
		{id: "inputs", label: "Inputs & Forms", tag: "L2", build: buildInputs},
		{id: "data", label: "Table & Tree", tag: "L2", build: buildData},
		{id: "code", label: "Code & LSP", tag: "L2", build: buildCode},
		{id: "diff", label: "Myers Diff", tag: "L2", build: buildDiff},
		{id: "markdown", label: "Markdown AST", tag: "L2", build: buildMarkdown},
		{id: "image", label: "Image Halfblock", tag: "L0", build: buildImage},
		{id: "agent", label: "AgentKit Shell", tag: "L3", build: buildAgent},
		{id: "stress", label: "10K Log Stress", tag: "perf", build: buildStress},
	}
	pageMap := make(map[string]pageSpec, len(pages))
	treeNodes := make([]*widget.TreeNode[string], 0, len(pages))
	for _, p := range pages {
		pageMap[p.id] = p
		treeNodes = append(treeNodes, &widget.TreeNode[string]{
			ID:    p.id,
			Label: p.label,
			Tag:   p.tag,
			Data:  p.id,
		})
	}

	nav := widget.NewTree[string]()
	nav.SetRoots(treeNodes)
	nav.OnSelect = func(n *widget.TreeNode[string]) {
		if n != nil && n.ID != "" {
			activePage.Set(n.ID)
		}
	}
	nav.OnActivate = nav.OnSelect

	stage := widget.VStack().Flex(1).Padding(layout.PadXY(2, 1)).SetDebugName("GalleryStage")
	stage.Effect(func(n *ui.Node) func() {
		pid := activePage.Get()
		loc := i18n.EnUS
		if isZh.Get() {
			loc = i18n.ZhCN
		}
		w := widthPresets[widthIdx.Get()]
		var content *ui.Node
		if ps, ok := pageMap[pid]; ok {
			content = ps.build(loc).Flex(1)
		} else {
			content = widget.EmptyState("Unknown Page", pid)
		}
		if w > 0 {
			content.MaxSize(w, 0)
		}
		n.SetChildren([]*ui.Node{content})
		return nil
	})

	sidebar := widget.VStack(
		widget.Text("TUI v2 Gallery").Bold().Tone(widget.ToneAccent).Node(),
		widget.Divider(false),
		nav.Node().Flex(1),
	).Padding(layout.PadXY(1, 1)).SetDebugName("GalleryNav")

	split := widget.NewSplitPane(false, sidebar, stage, 0.24)
	footer := widget.HStack(
		widget.TextBind(statusText).Dim().Node(),
	).Height(layout.Px(1)).Padding(layout.PadXY(2, 0))

	root := widget.VStack(split.Node().Flex(1), widget.Divider(false), footer).SetDebugName("GalleryRoot")
	root.On(func(ctx *ui.EventCtx, ev ui.Event) {
		ke, ok := ev.(ui.KeyEvent)
		if !ok || ke.Mod != 0 || ke.Code != input.KeyText {
			return
		}
		switch ke.Text {
		case "l":
			next := !isZh.Peek()
			isZh.Set(next)
			if ctx.Runtime != nil {
				if next {
					ctx.Runtime.SetLocale(i18n.ZhCN)
				} else {
					ctx.Runtime.SetLocale(i18n.EnUS)
				}
			}
			ctx.StopPropagation()
		case "w":
			widthIdx.Update(func(i int) int { return (i + 1) % len(widthPresets) })
			ctx.StopPropagation()
		case "t":
			thIdx = (thIdx + 1) % len(theme.Builtins)
			nextTh := theme.Builtins[thIdx].WithTransparent(glass)
			ctx.SetTheme(nextTh)
			ctx.ShowToast("Theme: "+nextTh.Name, 0)
			ctx.StopPropagation()
		case "g":
			glass = !glass
			nextTh := theme.Builtins[thIdx].WithTransparent(glass)
			ctx.SetTheme(nextTh)
			label := "off"
			if glass {
				label = "on"
			}
			ctx.ShowToast("Glass: "+label, 0)
			ctx.StopPropagation()
		}
	})
	return root
}

func buildOverview(_ i18n.Bundle) *ui.Node {
	ratio := state.New(float32(0.72))
	spark := state.New([]float64{12, 18, 14, 9, 25, 19, 11, 8, 6, 7, 5, 6})
	bars := state.New([]widget.BarItem{
		{Label: "diff 200x60", Value: 0.30, Tone: widget.ToneSuccess},
		{Label: "vlist 100k", Value: 0.03, Tone: widget.ToneAccent},
		{Label: "md 100t", Value: 13.6, Tone: widget.ToneWarning},
	})
	return widget.VStack(
		widget.BrandMark("COBO"),
		widget.Text("Pure-Go Retained Terminal UI Engine · Chronicle Tape").Bold().Tone(widget.ToneAccent).Node(),
		widget.Text("Zero CGO · 3 external deps · SoA framebuffer · 64-bit Damage bitsets · SolidJS-style Signal[T]").Dim().Node(),
		widget.HStack(
			widget.Badge("CGO=0", widget.ToneSuccess),
			widget.Badge("0 allocs diff", widget.ToneAccent),
			widget.Badge("DEC 2026/2027/2031", widget.ToneNeutral),
			widget.Badge("20-lang syntax", widget.ToneWarning),
		).Gap(1).Wrap(layout.Wrap),
		widget.Card("Optical Progress & Telemetry", widget.VStack(
			widget.ProgressBar(ratio, "Context 72%"),
			widget.Sparkline(spark, widget.ToneAccent),
			widget.BarChart(bars),
		).Gap(1), widget.ToneAccent),
		widget.Banner("Press F12 to toggle live DevTools HUD (Alt+d damage tint, Alt+b box model).", widget.ToneAccent, "", nil, nil),
	).Gap(1)
}

func buildInputs(_ i18n.Bundle) *ui.Node {
	count := state.New(0)
	chk := state.New(true)
	sw := state.New(false)
	rad := state.New("signal")
	lbl := state.Derive(func() string { return fmt.Sprintf("Clicks: %d", count.Get()) })

	ti := widget.NewTextInput()
	ti.Placeholder = "Type or paste text (Cmd+V supported)…"
	sec := widget.NewTextInput()
	sec.Placeholder = "API Key (Ctrl+E reveals)"
	sec.Secret = true
	sec.SetValue("sk-demo-secret")

	return widget.VStack(
		widget.Text("Interactive Controls").Bold().Node(),
		widget.HStack(
			widget.Button("Increment", func() { count.Update(func(n int) int { return n + 1 }) }).Primary().Node(),
			widget.Button("Reset", func() { count.Set(0) }).Ghost().Node(),
			widget.Button("Danger", nil).Danger().Node(),
			widget.TextBind(lbl).Tone(widget.ToneAccent).Node(),
		).Gap(2).Height(layout.Px(1)),
		ti.Node().Height(layout.Px(1)),
		sec.Node().Height(layout.Px(1)),
		widget.Checkbox("Enable synchronized output (?2026)", chk),
		widget.Switch("Transparent glass canvas", sw),
		widget.RadioGroup([]widget.RadioOption[string]{
			{Value: "signal", Label: "Retained Node + Signal[T]"},
			{Value: "imperative", Label: "Imperative setter updates"},
		}, rad),
	).Gap(1)
}

func buildData(_ i18n.Bundle) *ui.Node {
	type pkgRow struct {
		name  string
		layer string
		speed string
	}
	tb := widget.NewTable([]widget.TableColumn[pkgRow]{
		{Title: "Package", Flex: 1, Cell: func(r pkgRow) string { return r.name }, SortLess: func(a, b pkgRow) bool { return a.name < b.name }},
		{Title: "Layer", Width: 8, Cell: func(r pkgRow) string { return r.layer }},
		{Title: "Benchmark", Width: 18, Align: layout.AlignEnd, Cell: func(r pkgRow) string { return r.speed }},
	})
	tb.SetRows([]pkgRow{
		{"render", "L0", "0.29 µs/op"},
		{"widget.VirtualList", "L2", "32.9 ns/op"},
		{"markdown", "L2", "13.6 µs/op"},
		{"diffview", "L2", "1.10 ms / 10K"},
		{"agentkit.Shell", "L3", "0.17 ms / 500t"},
	}, func(r pkgRow) string { return r.name })
	return widget.VStack(
		widget.Text("Sortable Virtualized Table (click column header)").Bold().Node(),
		tb.Node().Flex(1),
	).Gap(1)
}

func buildCode(_ i18n.Bundle) *ui.Node {
	src := `package engine

/* Multi-line stateful comment
   preserved across blank lines */
func Render(cells []uint32) int {
	raw := ` + "`hello\nworld`" + `
	_ = raw
	return unusedVar
}`
	cv := widget.NewCodeView(src, "go")
	cv.SetActiveLine(8)
	cv.SetDiagnostics([]widget.Diagnostic{
		{Line: 8, Col: 8, EndCol: 17, Severity: widget.ToneDanger, Message: "undefined: unusedVar"},
	})
	return widget.VStack(
		widget.Text("Stateful Syntax Highlighter + LSP Curly Underline Diagnostics (SGR 4:3 + 58:2)").Bold().Node(),
		cv.Node().Flex(1),
	).Gap(1)
}

func buildDiff(loc i18n.Bundle) *ui.Node {
	oldCode := "func Swap(a, b int) (int, int) {\n\t// Swap two integers in place.\n\treturn a, b\n}\n"
	newCode := "func Swap[T any](a, b T) (T, T) {\n\t// Generic swap supporting arbitrary comparable or value types cleanly across call sites.\n\treturn b, a\n}\n"
	d := diffview.Compute("swap.go", oldCode, newCode, false)
	dc := widget.NewDiffCard(d).SetLocale(loc)
	dv := widget.NewDiffView(d, true)
	return widget.VStack(
		widget.Text("DiffCard (Auto Unified/Split · click mode pill · swipe/←→ pan)").Bold().Node(),
		dc.Node(),
		widget.Text("DiffView (s: split/unified · n/p: hunk · ←→/swipe: sticky-gutter pan)").Bold().Node(),
		dv.Node().Flex(1),
	).Gap(1)
}

func buildMarkdown(_ i18n.Bundle) *ui.Node {
	doc := `# Incremental Block AST

> [!TIP]
> Closed prefix blocks are memoized by hash during token streaming.

- [x] GFM Task lists
- [x] CJK table alignment
- [ ] Zero-compromise polish

| Engine | Language | Diff (200×60) |
| :--- | :---: | ---: |
| **pkg/tui** | Pure Go | 0.29 µs |
| OpenTUI | Zig + FFI | native |
`
	mv := widget.NewMarkdownView(doc, markdown.RenderOptions{ShowLineNumbers: true})
	return mv.Node()
}

func buildImage(_ i18n.Bundle) *ui.Node {
	img := stdimage.NewNRGBA(stdimage.Rect(0, 0, 48, 24))
	for y := range 24 {
		for x := range 48 {
			img.SetNRGBA(x, y, stdcolor.NRGBA{
				R: uint8(x * 255 / 47),
				G: uint8(220 - y*160/23),
				B: uint8(140 + y*115/23),
				A: 255,
			})
		}
	}
	iv := widget.NewImageView(img)
	return widget.VStack(
		widget.Text("Truecolor Half-Block Image (with Kitty / iTerm2 / SIXEL encoders in pkg/tui/image)").Bold().Node(),
		iv.Node().Size(layout.Px(48), layout.Px(12)),
	).Gap(1)
}

func buildAgent(loc i18n.Bundle) *ui.Node {
	status := state.New(agentkit.RunStatus{
		Model:         "deepseek-chat",
		Mode:          "workspace-write",
		Workspace:     "cobo",
		Branch:        "main",
		ContextUsed:   14200,
		ContextWindow: 65536,
		CacheHitRatio: 0.91,
	})
	d := diffview.Compute("calc.go", "return a - b\n", "return a + b\n", false)
	blocks := state.New([]agentkit.Block{
		{ID: "u1", Kind: agentkit.BlockUserTurn, Turn: 1, Text: "Fix Add() in calc.go and verify tests."},
		{ID: "t1", Kind: agentkit.BlockToolGroup, Calls: []agentkit.ToolCall{
			{ID: "c1", Name: "read_file", Args: map[string]any{"path": "calc.go"}, State: "completed", DurationMs: 9},
			{ID: "c2", Name: "edit_file", Args: map[string]any{"path": "calc.go", "old": "a - b", "new": "a + b"}, State: "completed", DurationMs: 14},
			{ID: "c3", Name: "shell", Args: map[string]any{"command": "go test ./..."}, State: "completed", DurationMs: 420},
		}},
		{ID: "d1", Kind: agentkit.BlockDiff, Diff: &d},
		{ID: "s1", Kind: agentkit.BlockSubagentTree, Subagents: []agentkit.SubagentInfo{
			{ID: "sub1", Role: "explore", Model: "deepseek-chat", State: "completed", Turn: 2, Elapsed: 2 * time.Second},
		}},
		{ID: "a1", Kind: agentkit.BlockAssistant, Text: "Fixed `Add()` sign bug in `calc.go` and verified `go test ./...` passes."},
	})
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:  "AgentKit",
		Locale: loc,
		Status: status,
		Blocks: blocks,
	})
	return sh.Node()
}

func buildStress(_ i18n.Bundle) *ui.Node {
	lv := widget.NewLogViewer(true)
	lines := make([]string, 10_000)
	for i := range lines {
		if i%500 == 0 {
			lines[i] = fmt.Sprintf("\x1b[33m[%05d] WARN checkpoint synced (10,000 virtualized rows)\x1b[0m", i)
		} else {
			lines[i] = fmt.Sprintf("[%05d] INFO stream token batch committed in 0.29µs", i)
		}
	}
	lv.SetLines(lines)
	return widget.VStack(
		widget.Text("10,000-Line Virtualized ANSI LogViewer (Fenwick Tree O(log N))").Bold().Node(),
		lv.Node().Flex(1),
	).Gap(1)
}
