package localtool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSkillAndStdioTool(t *testing.T) {
	dir := t.TempDir()
	skillDir := filepath.Join(dir, ".cobo", "skills", "verify")
	if err := os.MkdirAll(skillDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: verify\ndescription: Check test output.\n---\nRead the fixture."), 0644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "AGENTS.md"), []byte("Global Cobo rule."), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Project coding rule."), 0644); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := app.MCPConfig{Name: "fixture", Command: program, Args: []string{"-test.run=^TestMCPFixture$", "--", "mcp-fixture"}}
	env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
		MCP:           cfg,
		Disabled:      []string{"git_diff"},
		TrustProject:  true,
		ExtraReadDirs: []string{filepath.Dir(program)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer env.Cleanup()
	if !strings.Contains(env.Instructions, "Check test output.") || strings.Contains(env.Instructions, "Read the fixture.") {
		t.Fatalf("wrong progressive index: %s", env.Instructions)
	}
	if !strings.Contains(env.Instructions, "Global Cobo rule.") || !strings.Contains(env.Instructions, "Project coding rule.") {
		t.Fatalf("missing discovered instructions: %s", env.Instructions)
	}
	if _, ok := env.Tools.Lookup("git_diff"); ok {
		t.Fatal("disabled tool git_diff should not be registered")
	}
	found := 0
	for _, spec := range env.Tools.Specs() {
		tool, _ := env.Tools.Lookup(spec.Name)
		switch {
		case spec.Name == "list_files":
			res, err := tool.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{}`)})
			if err != nil || !strings.Contains(res.Text, "SKILL.md") {
				t.Fatalf("list_files %+v: %v", res, err)
			}
			found++
		case spec.Name == "read_skill":
			res, err := tool.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{"name":"verify"}`)})
			if err != nil || !strings.Contains(res.Text, "Read the fixture.") {
				t.Fatalf("skill read %q: %v", res.Text, err)
			}
			found++
		case strings.HasPrefix(spec.Name, "mcp_fixture_lookup"):
			res, err := tool.Run(context.Background(), agent.Invocation{Args: json.RawMessage("{}")})
			if err != nil || strings.TrimSpace(res.Text) != "42" {
				t.Fatalf("MCP result %q: %v", res.Text, err)
			}
			found++
		}
	}
	if found != 3 {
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
