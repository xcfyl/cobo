package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/internal/cobotui"
	"github.com/xcfyl/cobo/pkg/tui"
	"github.com/xcfyl/cobo/pkg/tui/gallery"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

func mustRaw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func buildDemoSnapshot(mode, lang string) app.Snapshot {
	zh := strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "zh")
	tr := func(enText, zhText string) string {
		if zh {
			return zhText
		}
		return enText
	}
	if mode == "welcome" {
		return app.Snapshot{
			Session: app.Session{
				ID:        "demo_welcome",
				Title:     "cobo",
				Workspace: "/workspace/cobo",
				Mode:      "workspace-write",
			},
			Runs: []app.Run{{ID: "r0", Model: "deepseek-flash", State: "completed"}},
		}
	}

	if mode == "thinking" {
		return app.Snapshot{
			Session: app.Session{
				ID:        "demo_think",
				Title:     "cobo",
				Workspace: "/workspace/cobo",
				Mode:      "workspace-write",
			},
			Messages: []agent.Entry{
				{Seq: 1, Message: agent.Message{Role: "user", Text: tr("Inspect this project and summarize the TUI architecture", "探查一下这个项目，梳理 TUI 渲染架构")}},
				{Seq: 2, Message: agent.Message{
					Role: "assistant",
					Calls: []agent.Call{
						{ID: "t1", Name: "list_files", Args: mustRaw(map[string]any{"path": "pkg/tui"})},
						{ID: "t2", Name: "search", Args: mustRaw(map[string]any{"pattern": "SyncOutput2026", "path": "pkg/tui"})},
						{ID: "t3", Name: "read_file", Args: mustRaw(map[string]any{"path": "pkg/tui/render/diff.go"})},
					},
				}},
				{Seq: 3, Message: agent.Message{Role: "tool", CallID: "t1", Text: "agentkit/\nbuffer/\nrender/\nscene/\nterm/\nwidget/"}},
				{Seq: 4, Message: agent.Message{Role: "tool", CallID: "t2", Text: "pkg/tui/render/diff.go:42: SyncOutput2026"}},
				{Seq: 5, Message: agent.Message{Role: "tool", CallID: "t3", Text: "package render\n// Double-buffered diff engine"}},
			},
			Tools: []app.ToolRecord{
				{ID: "t1", Name: "list_files", RunID: "r_think", State: "completed", Execution: &agent.Execution{DurationMs: 6}},
				{ID: "t2", Name: "search", RunID: "r_think", State: "completed", Execution: &agent.Execution{DurationMs: 14}},
				{ID: "t3", Name: "read_file", RunID: "r_think", State: "completed", Execution: &agent.Execution{DurationMs: 9}},
			},
			Runs: []app.Run{{ID: "r_think", State: "running", Model: "deepseek-flash"}},
			Partial: app.Partial{
				RunID:     "r_think",
				Revision:  3,
				Phase:     "thinking",
				Reasoning: "Let me organize the architectural layers clearly before replying.",
			},
		}
	}

	oldDiff := "func Add(a, b int) int {\n\treturn a - b\n}\n"
	newDiff := "func Add(a, b int) int {\n\treturn a + b\n}\n"
	snap := app.Snapshot{
		Session: app.Session{
			ID:        "demo_1",
			Title:     "cobo",
			Workspace: "/workspace/cobo",
			Mode:      "workspace-write",
		},
		Checkpoints: []app.RewindCheckpoint{
			{ID: 1, RunID: "run_1", Turn: 1, Seq: 1, Created: "00:30"},
		},
		Messages: []agent.Entry{
			{
				Seq: 1,
				Message: agent.Message{
					Role: "user",
					Text: tr("Fix the addition bug in calc.go and verify with unit tests", "修复 calc.go 的加法函数错误并跑单测验证"),
				},
			},
			{
				Seq: 2,
				Message: agent.Message{
					Role:      "assistant",
					Reasoning: "Search for Add references and read calc.go + calc_test.go before patching.",
					Calls: []agent.Call{
						{ID: "c0", Name: "search", Args: mustRaw(map[string]any{"pattern": "func Add", "path": "pkg/calc"})},
						{ID: "c1", Name: "read_file", Args: mustRaw(map[string]any{"path": "pkg/calc/calc.go"})},
						{ID: "c1b", Name: "read_file", Args: mustRaw(map[string]any{"path": "pkg/calc/calc_test.go"})},
						{ID: "c2", Name: "edit_file", Args: mustRaw(map[string]any{"path": "pkg/calc/calc.go", "old": oldDiff, "new": newDiff})},
						{ID: "c3", Name: "shell", Args: mustRaw(map[string]any{"command": "go test ./pkg/calc", "description": tr("Run calc unit tests", "运行 calc 单元测试")})},
					},
				},
			},
			{Seq: 3, Message: agent.Message{Role: "tool", CallID: "c0", Text: "pkg/calc/calc.go:1: func Add(a, b int) int {"}},
			{Seq: 4, Message: agent.Message{Role: "tool", CallID: "c1", Text: oldDiff}},
			{Seq: 5, Message: agent.Message{Role: "tool", CallID: "c1b", Text: "func TestAdd(t *testing.T) { ... }"}},
			{Seq: 6, Message: agent.Message{Role: "tool", CallID: "c2", Text: "Updated pkg/calc/calc.go"}},
			{Seq: 7, Message: agent.Message{Role: "tool", CallID: "c3", Text: "ok  \texample.org/calc\t0.01s\n"}},
			{
				Seq: 8,
				Message: agent.Message{
					Role:      "assistant",
					Reasoning: "The subtraction typo in Add() is fixed and pkg/calc passes cleanly. Give a crisp summary.",
					Text: tr(strings.TrimSpace(`
Fixed the operator bug in `+"`pkg/calc/calc.go`"+` (`+"`a - b`"+` → `+"`a + b`"+`) and verified with `+"`go test ./pkg/calc`"+`.

`+"```go"+`
func Add(a, b int) int { return a + b } // verified passing
`+"```"+`

Ready for the next task whenever you are.
`), strings.TrimSpace(`
已修复 `+"`pkg/calc/calc.go`"+` 中的运算符错误（`+"`a - b`"+` → `+"`a + b`"+`），并通过 `+"`go test ./pkg/calc`"+` 验证。

`+"```go"+`
func Add(a, b int) int { return a + b } // 已修复并验证通过
`+"```"+`

接下来需要处理哪部分？直接给我路径或目标就行。
`)),
				},
			},
		},
		Tools: []app.ToolRecord{
			{ID: "c0", Name: "search", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 11}},
			{ID: "c1", Name: "read_file", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 8}},
			{ID: "c1b", Name: "read_file", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 7}},
			{ID: "c2", Name: "edit_file", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 22}},
			{ID: "c3", Name: "shell", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 320}},
		},
		Runs: []app.Run{
			{
				ID:       "run_1",
				State:    "completed",
				Provider: "anthropic",
				Model:    "deepseek-flash",
				Usage: &app.RunUsage{
					Usage:               agent.Usage{InputTokens: 11200, OutputTokens: 320, CacheReadTokens: 10864},
					LastInputTokens:     11200,
					LastCacheReadTokens: 10864,
					ContextWindow:       65536,
				},
			},
		},
		After: 12,
	}

	switch mode {
	case "running":
		snap.Messages = append(snap.Messages,
			agent.Entry{Seq: 9, Message: agent.Message{Role: "user", Text: tr("Run the full TUI race suite", "跑一下全量 TUI 竞态测试")}},
			agent.Entry{Seq: 10, Message: agent.Message{
				Role: "assistant",
				Calls: []agent.Call{
					{ID: "c4", Name: "shell", Args: mustRaw(map[string]any{"command": "go test -race ./pkg/tui/...", "description": tr("Run TUI race test suite", "运行 TUI 竞态测试")})},
				},
			}},
		)
		snap.Tools = append(snap.Tools, app.ToolRecord{
			ID:    "c4",
			Name:  "shell",
			RunID: "run_2",
			State: "running",
			Preview: []agent.OutputChunk{
				{Stream: agent.Stdout, Text: "ok  \tgithub.com/xcfyl/cobo/pkg/tui/render\t0.14s\nok  \tgithub.com/xcfyl/cobo/pkg/tui/scene\t0.18s\nok  \tgithub.com/xcfyl/cobo/pkg/tui/widget\t0.22s\n"},
			},
		})
		snap.Runs = append(snap.Runs, app.Run{
			ID:    "run_2",
			State: "running",
			Model: "deepseek-flash",
			Usage: snap.Runs[0].Usage,
		})

	case "approval":
		snap.Messages = append(snap.Messages,
			agent.Entry{Seq: 9, Message: agent.Message{Role: "user", Text: tr("Disable KittyKeys by default in term.go to protect CJK IME input", "把 term.go 默认 KittyKeys 关掉以保护中文输入法")}},
		)
		oldOpt := "func DefaultOptions() Options {\n\treturn Options{AltScreen: true, KittyKeys: true}\n}\n"
		newOpt := "func DefaultOptions() Options {\n\treturn Options{AltScreen: true, KittyKeys: false}\n}\n"
		snap.Approvals = []app.Approval{
			{
				ID:            "appr_demo",
				RunID:         "run_2",
				CallID:        "c_appr",
				Tool:          "edit_file",
				Args:          mustRaw(map[string]any{"path": "pkg/tui/term/term.go", "old": oldOpt, "new": newOpt}),
				Reason:        "approval required by tool policy",
				SuggestedRule: "edit_file",
			},
		}
		snap.Runs = append(snap.Runs, app.Run{
			ID:    "run_2",
			State: "waiting",
			Model: "deepseek-flash",
			Usage: snap.Runs[0].Usage,
		})
	}
	return snap
}

func resolveDemoTheme(id string, transparent bool) theme.Theme {
	if id != "" {
		if th, ok := theme.ByID(id); ok {
			return th.WithTransparent(transparent)
		}
	}
	light := term.DetectLightTheme(os.Getenv)
	switch strings.ToLower(strings.TrimSpace(os.Getenv("COBO_THEME"))) {
	case "light":
		light = true
	case "dark":
		light = false
	}
	return theme.Default(light).WithTransparent(transparent)
}

func main() {
	demo := flag.Bool("demo", false, "run offline Chronicle Tape interactive preview")
	showGallery := flag.Bool("gallery", false, "run standalone pkg/tui v2 Storybook component gallery")
	sessionID := flag.String("session", "", "attach directly to an existing cobod session ID")
	workspace := flag.String("workspace", "", "workspace directory when creating/selecting a session")
	homeDir := flag.String("home", "", "override COBO_HOME directory")
	rawURL := flag.String("url", "", "override cobod base URL (e.g. http://127.0.0.1:8080)")
	rawToken := flag.String("token", "", "override cobod bearer token")
	themeID := flag.String("theme", "", "theme id (phosphor-moss, paper-draft, graphite-amber, titanium-mono, vesper-ember, obsidian-lens)")
	langID := flag.String("lang", "", "interface language (en, zh)")
	transparent := flag.Bool("transparent", false, "enable transparent glass canvas")
	dump := flag.Bool("dump", false, "render one deterministic plain-text frame to stdout and exit")
	svgOut := flag.String("svg", "", "write a vector SVG screenshot to this path (with --dump or --gallery)")
	dumpCols := flag.Int("cols", 120, "columns for --dump")
	dumpRows := flag.Int("rows", 30, "rows for --dump")
	dumpOverlay := flag.String("overlay", "", "optional state/overlay for --dump (welcome|thinking|running|approval|palette|themes|lang|config|daemon|help|inspector)")
	flag.Parse()

	if *showGallery {
		th := resolveDemoTheme(*themeID, *transparent)
		gRoot := gallery.New(th)
		if *dump || *svgOut != "" {
			rt := tui.NewRuntime(gRoot, th)
			defer rt.Close()
			h := testkit.New(*dumpCols, *dumpRows, rt, th, nil)
			stats, _ := h.App.StepFrame(h.Now.Add(250*time.Millisecond), true)
			if *svgOut != "" {
				svg := h.RenderSVG(testkit.SVGOptions{Title: "Cobo TUI v2 Gallery — " + th.Name, Chrome: true})
				if err := os.WriteFile(*svgOut, []byte(svg), 0o644); err != nil {
					fmt.Fprintf(os.Stderr, "write svg error: %v\n", err)
					os.Exit(1)
				}
				fmt.Fprintf(os.Stderr, "[gallery-svg] %s (%dx%d theme=%s bytes=%d)\n", *svgOut, *dumpCols, *dumpRows, th.ID, len(svg))
			}
			if *dump {
				fmt.Println(h.PlainText())
				fmt.Fprintf(os.Stderr, "[gallery-dump] %dx%d theme=%s changed=%d bytes=%d dur=%s\n",
					*dumpCols, *dumpRows, th.ID, stats.ChangedCells, stats.Bytes, stats.Duration)
			}
			return
		}
		if err := tui.Run(gRoot,
			tui.WithTitle("Cobo TUI v2 Gallery"),
			tui.WithTheme(th),
			tui.WithDevTools(true),
		); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	var transOverride *bool
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "transparent" {
			v := *transparent
			transOverride = &v
		}
	})

	if !*demo && !*dump && *svgOut == "" {
		err := cobotui.Run(cobotui.Options{
			HomeDir:     *homeDir,
			URL:         *rawURL,
			Token:       *rawToken,
			SessionID:   *sessionID,
			Workspace:   *workspace,
			ThemeID:     *themeID,
			Language:    *langID,
			Transparent: transOverride,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	th := resolveDemoTheme(*themeID, *transparent)
	root := cobotui.NewRoot(nil, cobotui.Options{HomeDir: *homeDir, Language: *langID})
	defer root.Close()
	root.SetSnapshot(buildDemoSnapshot(*dumpOverlay, *langID))
	km := cobotui.BuildKeymap()

	if *dump || *svgOut != "" {
		caps := term.Capabilities{SyncOutput2026: true, Grapheme2027: true, InBandResize2048: true, TrueColor: true}
		mem := term.NewMemory(*dumpCols, *dumpRows, caps)
		_, _ = mem.Enter(term.DefaultOptions())
		appInst, err := scene.NewApp(mem, root, th, km)
		if err != nil {
			fmt.Fprintf(os.Stderr, "init error: %v\n", err)
			os.Exit(1)
		}
		appInst.OnAction(root.HandleAction)
		now := time.Unix(1_700_000_000, 0)
		switch *dumpOverlay {
		case "palette":
			appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "p", Mod: input.ModCtrl}, now)
		case "themes":
			appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "t", Mod: input.ModCtrl}, now)
		case "lang":
			appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "p", Mod: input.ModCtrl}, now)
			for _, ch := range "Language" {
				appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
			}
			appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)
		case "config":
			for _, ch := range "/config" {
				appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
			}
			appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)
		case "daemon":
			for _, ch := range "/daemon" {
				appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
			}
			appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)
		case "help":
			appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "?"}, now)
		case "inspector":
			appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "b", Mod: input.ModCtrl}, now)
		}
		stats, _ := appInst.StepFrame(now.Add(250*time.Millisecond), true)
		if *svgOut != "" {
			curTh := appInst.Theme()
			svg := testkit.RenderBufferSVG(appInst.Buffer(), testkit.SVGOptions{
				Title:     "cobo-tui — " + curTh.Name,
				Chrome:    true,
				DefaultBG: curTh.Canvas,
				DefaultFG: curTh.TextPrimary,
			})
			if err := os.WriteFile(*svgOut, []byte(svg), 0o644); err != nil {
				fmt.Fprintf(os.Stderr, "write svg error: %v\n", err)
				os.Exit(1)
			}
			fmt.Fprintf(os.Stderr, "[svg] %s (%dx%d theme=%s bytes=%d)\n", *svgOut, *dumpCols, *dumpRows, curTh.ID, len(svg))
		}
		if *dump {
			for _, line := range appInst.Buffer().PlainLines() {
				fmt.Println(line)
			}
			cur := appInst.LastCursor()
			fmt.Fprintf(os.Stderr, "[dump] %dx%d theme=%s changed=%d bytes=%d dur=%s cursor=(%d,%d,vis=%v)\n",
				*dumpCols, *dumpRows, appInst.Theme().ID, stats.ChangedCells, stats.Bytes, stats.Duration, cur.X, cur.Y, cur.Visible)
		}
		return
	}

	tty, err := term.NewUnix(os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cobo-tui requires an interactive terminal (use --dump to preview a static frame).")
		os.Exit(1)
	}
	if _, err := tty.Enter(term.DefaultOptions()); err != nil {
		fmt.Fprintf(os.Stderr, "terminal init failed: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = tty.Restore() }()

	appInst, err := scene.NewApp(tty, root, th, km)
	if err != nil {
		fmt.Fprintf(os.Stderr, "scene init failed: %v\n", err)
		os.Exit(1)
	}
	appInst.OnAction(root.HandleAction)
	if err := appInst.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "runtime error: %v\n", err)
		os.Exit(1)
	}
}
