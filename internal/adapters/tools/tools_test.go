package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cobo.local/agent/internal/app"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestCancellingCommandStopsItsChild(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := command(ctx, dir, "sh", "-c", "(sleep 2; printf stale > late.txt) & touch started.txt; wait")
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started.txt")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("command did not reach its fixture")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("command cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled command did not return promptly")
	}
	time.Sleep(2100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("child process outlived cancellation: %v", err)
	}
}

func TestSkillAndStdioTool(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, ".cobo", "skills", "verify")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: verify\ndescription: Check test output.\n---\nRead the fixture."), 0644); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := app.MCPConfig{Name: "fixture", Command: program, Args: []string{"-test.run=^TestMCPFixture$", "--", "mcp-fixture"}}
	tools, index, close, err := (Factory{}).Build(context.Background(), dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer close()
	if !strings.Contains(index, "Check test output.") || strings.Contains(index, "Read the fixture.") {
		t.Fatalf("wrong progressive index: %s", index)
	}
	found := 0
	for _, tool := range tools {
		switch {
		case tool.Spec().Name == "read_skill":
			text, err := tool.Run(context.Background(), json.RawMessage(`{"name":"verify"}`))
			if err != nil || text != "Read the fixture." {
				t.Fatalf("skill read %q: %v", text, err)
			}
			found++
		case strings.HasPrefix(tool.Spec().Name, "mcp_fixture_lookup"):
			text, err := tool.Run(context.Background(), json.RawMessage("{}"))
			if err != nil || strings.TrimSpace(text) != "42" {
				t.Fatalf("MCP result %q: %v", text, err)
			}
			found++
		}
	}
	if found != 2 {
		t.Fatalf("missing tool: %d found", found)
	}
}

func TestMCPFixture(t *testing.T) {
	if os.Args[len(os.Args)-1] != "mcp-fixture" {
		return
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "lookup", InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "42"}}}, nil
		})
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		t.Fatal(err)
	}
}
