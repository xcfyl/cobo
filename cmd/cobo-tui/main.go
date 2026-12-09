package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/cobotui"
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

func buildDemoSnapshot(mode string) app.Snapshot {
	if mode == "welcome" {
		return app.Snapshot{
			Session: app.Session{
				ID:        "demo_welcome",
				Title:     "cobo",
				Workspace: "/Users/dql/cobo",
				Mode:      "workspace-write",
			},
			Runs: []app.Run{{ID: "r0", Model: "deepseek-flash", State: "completed"}},
		}
	}

	oldDiff := "func Add(a, b int) int {\n\treturn a - b\n}\n"
	newDiff := "func Add(a, b int) int {\n\treturn a + b\n}\n"
	snap := app.Snapshot{
		Session: app.Session{
			ID:        "demo_1",
			Title:     "dql",
			Workspace: "/Users/dql/cobo",
			Mode:      "workspace-write",
		},
		Undo: []app.UndoCheckpoint{
			{ID: 1, RunID: "run_1", Turn: 1, Seq: 1, Created: "00:30"},
		},
		Messages: []agent.Entry{
			{
				Seq: 1,
				Message: agent.Message{
					Role: "user",
					Text: "介绍一下你能帮我做什么，并修复 calc.go 的加法函数？",
				},
			},
			{
				Seq: 2,
				Message: agent.Message{
					Role:      "assistant",
					Reasoning: "先读 calc.go 定位错误再做最小改动并验证。",
					Calls: []agent.Call{
						{ID: "c1", Name: "read_file", Args: mustRaw(map[string]any{"path": "pkg/calc/calc.go"})},
						{ID: "c2", Name: "edit_file", Args: mustRaw(map[string]any{"path": "pkg/calc/calc.go", "old": oldDiff, "new": newDiff})},
						{ID: "c3", Name: "shell", Args: mustRaw(map[string]any{"command": "go test ./pkg/calc"})},
					},
				},
			},
			{Seq: 3, Message: agent.Message{Role: "tool", CallID: "c1", Text: oldDiff}},
			{Seq: 4, Message: agent.Message{Role: "tool", CallID: "c2", Text: "Updated pkg/calc/calc.go"}},
			{Seq: 5, Message: agent.Message{Role: "tool", CallID: "c3", Text: "ok  example.org/calc  0.01s\n"}},
			{
				Seq: 6,
				Message: agent.Message{
					Role: "assistant",
					Text: strings.TrimSpace(`
**查看与查找** — 列目录、找文件、全文正则搜索、读代码/日志/配置并解释

**运行与验证** — 跑测试、构建、装依赖、git 操作；启动开发服务器并观察输出。改完会真的去验证，失败会照实说

- “帮我查一下 xx 报错是什么原因”
- “写个脚本把某目录下的文件批量重命名”
- “解释一下这段 Go 差分渲染器在干嘛”

` + "```go" + `
func Add(a, b int) int { return a + b } // 已修复并验证通过
` + "```" + `

想从哪件事开始？给我路径或一句话就行。
`),
				},
			},
		},
		Tools: []app.ToolRecord{
			{ID: "c1", Name: "read_file", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 14}},
			{ID: "c2", Name: "edit_file", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 28}},
			{ID: "c3", Name: "shell", RunID: "run_1", State: "completed", Execution: &agent.Execution{DurationMs: 560}},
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
		After: 10,
	}

	switch mode {
	case "running":
		snap.Messages = append(snap.Messages,
			agent.Entry{Seq: 7, Message: agent.Message{Role: "user", Text: "查看一下当前目录？"}},
			agent.Entry{Seq: 8, Message: agent.Message{
				Role: "assistant",
				Calls: []agent.Call{
					{ID: "c4", Name: "shell", Args: mustRaw(map[string]any{"command": "ls -la /Users/dql"})},
				},
			}},
		)
		snap.Tools = append(snap.Tools, app.ToolRecord{
			ID:    "c4",
			Name:  "shell",
			RunID: "run_2",
			State: "running",
			Preview: []agent.OutputChunk{
				{Stream: agent.Stdout, Text: "drwxr-xr-x  14 dql  staff   448 Dec  7 00:30 cobo\n-rw-r--r--   1 dql  staff  1284 Dec  6 22:10 .zshrc\n"},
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
			agent.Entry{Seq: 7, Message: agent.Message{Role: "user", Text: "把 term.go 默认 KittyKeys 关掉以保护中文输入法"}},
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
				Reason:        "策略要求确认 edit_file",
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
	transparent := flag.Bool("transparent", false, "enable transparent glass canvas")
	dump := flag.Bool("dump", false, "render one deterministic plain-text frame to stdout and exit")
	svgOut := flag.String("svg", "", "write a vector SVG screenshot to this path (with --dump or --gallery)")
	dumpCols := flag.Int("cols", 120, "columns for --dump")
	dumpRows := flag.Int("rows", 30, "rows for --dump")
	dumpOverlay := flag.String("overlay", "", "optional state/overlay for --dump (welcome|running|approval|palette|themes|help|inspector)")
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
			Transparent: transOverride,
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	th := resolveDemoTheme(*themeID, *transparent)
	root := cobotui.NewRoot(nil, cobotui.Options{HomeDir: *homeDir})
	defer root.Close()
	root.SetSnapshot(buildDemoSnapshot(*dumpOverlay))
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
		fmt.Fprintln(os.Stderr, "cobo-tui 需要交互式终端（可使用 --dump 预览静态帧）。")
		os.Exit(1)
	}
	if _, err := tty.Enter(term.DefaultOptions()); err != nil {
		fmt.Fprintf(os.Stderr, "初始化终端失败：%v\n", err)
		os.Exit(1)
	}
	defer func() { _ = tty.Restore() }()

	appInst, err := scene.NewApp(tty, root, th, km)
	if err != nil {
		fmt.Fprintf(os.Stderr, "创建场景失败：%v\n", err)
		os.Exit(1)
	}
	appInst.OnAction(root.HandleAction)
	if err := appInst.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "运行错误：%v\n", err)
		os.Exit(1)
	}
}
