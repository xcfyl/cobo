package cobotui

import (
	"testing"

	"github.com/xcfyl/cobo/internal/app"
)

func TestMergedSlashCommandsAllIncludesMCPPrompts(t *testing.T) {
	cmds := MergedSlashCommandsAll(nil, nil, []app.MCPPrompt{
		{
			Server:      "github",
			Name:        "review",
			Description: "Review pull request",
			Arguments: []app.MCPPromptArgument{
				{Name: "pr", Required: true},
				{Name: "focus"},
			},
		},
	})
	for _, c := range cmds {
		if c.Name == "/mcp:github:review" {
			if c.Hint != "<pr> [focus]" || c.Description != "[mcp:github] Review pull request" {
				t.Fatalf("unexpected MCP slash command entry: %+v", c)
			}
			return
		}
	}
	t.Fatalf("missing /mcp:github:review in merged slash commands: %+v", cmds)
}
