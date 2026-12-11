package run

import (
	"context"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
)

type noopTool struct{ spec agent.Spec }

func (t noopTool) Spec() agent.Spec { return t.spec }
func (t noopTool) Run(context.Context, agent.Invocation) (agent.Result, error) {
	return agent.Result{}, nil
}

func TestHideDeniedToolsPreservesConditionalRulesAndDigests(t *testing.T) {
	tools := []agent.Tool{
		noopTool{agent.Spec{Name: "read_file", Effect: agent.ReadOnly}},
		noopTool{agent.Spec{Name: "edit_file", Effect: agent.Writes}},
		noopTool{agent.Spec{Name: "apply_patch", Effect: agent.Writes}},
		noopTool{agent.Spec{Name: "shell", Effect: agent.External}},
		noopTool{agent.Spec{Name: "mcp_github_create_issue_deadbeef", Effect: agent.External}},
	}
	set, err := agent.NewToolset(tools)
	if err != nil {
		t.Fatal(err)
	}
	origDigests := set.Digests()

	hideDeniedTools(set, []string{
		"apply_patch",    // unconditional bare tool name -> hidden
		"mcp:github:*",   // unconditional MCP server wildcard -> hidden
		"shell:rm",       // conditional shell command -> stays visible
		"edit_file:*.go", // conditional path pattern -> stays visible
	})

	visible := make(map[string]bool)
	for _, sp := range set.ActiveSpecs() {
		visible[sp.Name] = true
	}
	for _, want := range []string{"read_file", "edit_file", "shell"} {
		if !visible[want] {
			t.Fatalf("expected %q to stay visible, got %+v", want, visible)
		}
	}
	for _, gone := range []string{"apply_patch", "mcp_github_create_issue_deadbeef"} {
		if visible[gone] {
			t.Fatalf("expected %q to be hidden, got %+v", gone, visible)
		}
		if _, ok := set.Lookup(gone); !ok {
			t.Fatalf("expected %q to remain in Lookup", gone)
		}
		if set.Digests()[gone] != origDigests[gone] {
			t.Fatalf("digest for %q changed", gone)
		}
	}
}
