package tui_test

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui"
	"github.com/xcfyl/cobo/pkg/tui/agentkit"
	"github.com/xcfyl/cobo/pkg/tui/testkit"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func ExampleNewRuntime_counter() {
	count := tui.NewSignal(0)
	label := tui.Derive(func() string {
		return fmt.Sprintf("count=%d", count.Get())
	})
	root := tui.VStack(widget.TextBind(label).Bold().Node())
	rt := tui.NewRuntime(root, tui.DefaultTheme(false))
	defer rt.Close()

	h := testkit.New(20, 2, rt, tui.DefaultTheme(false), nil)
	count.Set(42)
	h.Render()
	fmt.Println(strings.TrimSpace(h.Lines()[0]))
	// Output: count=42
}

func Example_agentShell() {
	status := tui.NewSignal(agentkit.RunStatus{Model: "demo-model", Mode: "write"})
	blocks := tui.NewSignal([]agentkit.Block{
		{ID: "u1", Kind: agentkit.BlockUserTurn, Turn: 1, Text: "hello"},
		{ID: "a1", Kind: agentkit.BlockAssistant, Text: "ready"},
	})
	sh := agentkit.NewShell(agentkit.ShellConfig{
		Brand:  "DemoAgent",
		Status: status,
		Blocks: blocks,
	})
	rt := tui.NewRuntime(sh.Node(), tui.DefaultTheme(false))
	defer rt.Close()
	h := testkit.New(60, 12, rt, tui.DefaultTheme(false), nil)
	fmt.Println(strings.Contains(h.PlainText(), "DemoAgent"), strings.Contains(h.PlainText(), "ready"))
	// Output: true true
}
