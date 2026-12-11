# `github.com/xcfyl/cobo/pkg/tui`

A standalone, **pure-Go (`CGO_ENABLED=0`)** retained-mode terminal UI engine and reusable **Coding Agent UI Kit**.

[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Design Charter](https://img.shields.io/badge/Design-Chronicle%20Tape-4ade9a)](DESIGN.md)

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../../docs/assets/cobo-gallery-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="../../docs/assets/cobo-gallery-light.svg">
  <img alt="pkg/tui Standalone Component Gallery — Dark & Light" src="../../docs/assets/cobo-gallery-dark.svg" width="100%">
</picture>
</div>

- **Zero CGO / zero FFI** — only 3 external dependencies (`rivo/uniseg`, `golang.org/x/sys`, `golang.org/x/term`), cross-compiles cleanly to macOS, Linux, and Windows (ConPTY).
- **Sub-microsecond diffing** — Struct-of-Arrays (SoA) framebuffer, zero-GC ref-counted `GraphemePool` & `LinkPool`, 64-bit row `Damage` bitsets, O(1) `RenderSwap` double buffering, stack-allocated shortest SGR/cursor/`REP` optimizer, and CSI 2026 synchronized output.
- **Retained `Node` tree + fine-grained `Signal[T]`** — glitch-free SolidJS-style reactivity without VDOM churn, automatic subscription disposal on `Unmount`, O(1) `HitGrid → NodeID` routing, DOM-grade Capture/Target/Bubble events with pointer capture, `FocusScope` trapping & IME cursor restoration, and Floating UI-style collision-aware `Popover` portals.
- **Rich developer content** — 20-language stateful syntax lexers (zero cross-language keyword pollution), Patience + linear-space bidirectional Myers diff with syntax tinting, incremental Block AST Markdown (GFM tables, task lists, GitHub Callouts, copy hooks), delta-undo gap buffer with atomic inline pills & ghost text, and Kitty / iTerm2 / SIXEL / half-block terminal image support.
- **Modern terminal protocols** — DEC `?2026` sync output, `?2027` grapheme clusters, `?2048` in-band resize, `?2031` reactive dark/light mode + OSC 11 startup luminance probe, Kitty CSI-u keyboard disambiguation, `ScreenAlt` & primary-screen `ScreenInline` (`FlushAbove`), SGR `4:3` curly underlines with ITU `58:2::r:g:b` color, OSC 8 hyperlinks, and OSC 52 + native clipboard (`pbcopy` / `wl-copy` / `xclip` / `xsel` / `clip.exe`).
- **Built-in Agent UI Kit (`agentkit`)** — drop-in `TranscriptView`, `AgentComposer`, `ApprovalDock`, `QuestionWizard`, `SubagentTree`, `TodoStrip`, `QueueStrip`, `TrustBanner`, `ContextMeter`, and batteries-included `Shell`.
- **Craft & tooling** — `F12` live DevTools overlay (frame sparkline, damage highlight, box-model inspector), interactive Storybook gallery (`cobo-tui --gallery`), and `testkit` deterministic headless harness with golden & vector SVG screenshot export.

## Verified Benchmarks (Apple M1 Pro, `CGO_ENABLED=0`)

| Benchmark | Result | Allocs |
|---|---:|---:|
| `BenchmarkDiff200x60SteadySingleSpinner` | **0.30 µs/op** (`299 ns`) | `0 B/op · 0 allocs` |
| `BenchmarkDiff200x60SwapSingleRow` | **0.29 µs/op** (`292 ns`) | `0 B/op · 0 allocs` |
| `BenchmarkVirtualList100K` (variable heights) | **32.9 ns/op** | `0 B/op · 0 allocs` |
| `BenchmarkMarkdown100TurnsCached` | **13.6 µs/op** | `0 B/op · 0 allocs` |
| `BenchmarkStreaming500Turns` (1,001 blocks, 120×40) | **0.17 ms/frame** (`170 µs`) | `36 KB · 175 allocs` |
| `BenchmarkDiff10KLines` (Myers + Patience) | **1.10–1.25 ms/op** | `2.1–2.6 MB` |

## Quickstart — Reactive Counter

```go
package main

import (
	"fmt"

	"github.com/xcfyl/cobo/pkg/tui"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func main() {
	count := tui.NewSignal(0)
	label := tui.Derive(func() string {
		return fmt.Sprintf("Clicked %d times", count.Get())
	})

	root := tui.VStack(
		widget.TextBind(label).Bold().Node(),
		tui.HStack(
			widget.Button("-1", func() { count.Update(func(n int) int { return n - 1 }) }).Node(),
			widget.Button("+1", func() { count.Update(func(n int) int { return n + 1 }) }).Primary().Node(),
		).Gap(2),
	).Padding(tui.PadXY(2, 1)).Gap(1)

	_ = tui.Run(root, tui.WithTitle("Counter"), tui.WithAutoTheme(), tui.WithDevTools(true))
}
```

## Quickstart — Coding Agent TUI (`agentkit`)

```go
status := tui.NewSignal(agentkit.RunStatus{Model: "deepseek-chat", Mode: "write", Workspace: "repo"})
blocks := tui.NewSignal([]agentkit.Block(nil))
approval := tui.NewSignal[*agentkit.ApprovalRequest](nil)
question := tui.NewSignal[*agentkit.QuestionSet](nil)

shell := agentkit.NewShell(agentkit.ShellConfig{
	Brand:       "MyAgent",
	Status:      status,
	Blocks:      blocks,
	Approval:    approval,
	Question:    question,
	Completions: []edit.AutocompleteProvider{&edit.AtFileProvider{RootDir: "."}},
	OnSubmit:    func(ev agentkit.SubmitEvent) { /* stream tokens via SetAsync / UpdateTail */ },
	OnApprove:   func(id string, d agentkit.Decision) { approval.Set(nil) },
	OnAnswer:    func(id string, answers []string) { question.Set(nil) },
})

_ = tui.Run(shell.Node(), tui.WithLocale(tui.EnUS), tui.WithThemeID("phosphor-moss"), tui.WithDevTools(true))
```

## Interactive Component Gallery & SVG Snapshots

```sh
# Launch live terminal Storybook (t: theme, g: glass, l: locale, w: width, F12: DevTools)
./build/cobo-tui --gallery

# Render deterministic plain-text or vector SVG snapshot headlessly
./build/cobo-tui --gallery --dump --cols 120 --rows 34
./build/cobo-tui --gallery --dump --svg /tmp/gallery.svg
```

## Custom Syntax Highlighters

Core `pkg/tui/syntax` ships 20 zero-dependency stateful grammars. To plug in external highlighters (such as `alecthomas/chroma` for 200+ languages or Tree-sitter AST highlighting) in your own module without bloating core `pkg/tui/go.mod`, implement `syntax.Highlighter`:

```go
type Highlighter interface {
	Supports(lang string) bool
	TokenizeLine(line string, prev syntax.LexState) (tokens []syntax.Token, next syntax.LexState)
}
```

Register with `syntax.DefaultRegistry().Register([]string{"nix", "zig"}, myHighlighter)`.

## Standalone Verification

```sh
cd pkg/tui && GOWORK=off go test -race ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...
GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build ./...
```
