package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var toolChars = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func connectMCP(ctx context.Context, dir string, cfg app.MCPConfig) ([]agent.Tool, func(), error) {
	if cfg.Command == "" {
		return nil, nil, nil
	}
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Dir, cmd.Env, cmd.Stderr = dir, environment(), io.Discard
	client := mcp.NewClient(&mcp.Implementation{Name: "cobo", Version: "0.1.0"}, nil)
	dial, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	session, err := client.Connect(dial, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("MCP %s: %w", cfg.Name, err)
	}
	close := func() { _ = session.Close() }
	var tools []agent.Tool
	for found, err := range session.Tools(dial, nil) {
		if err != nil {
			close()
			return nil, nil, fmt.Errorf("list MCP tools: %w", err)
		}
		schema, err := json.Marshal(found.InputSchema)
		if err != nil {
			close()
			return nil, nil, err
		}
		original := found.Name
		qualified := "mcp_" + toolChars.ReplaceAllString(cfg.Name+"_"+original, "_")
		if len(qualified) > 53 {
			qualified = qualified[:53]
		}
		sum := sha256.Sum256([]byte(original))
		qualified += fmt.Sprintf("_%x", sum[:4])
		spec := agent.Spec{Name: qualified, Description: found.Description, Schema: schema}
		tools = append(tools, tool{spec, func(ctx context.Context, args json.RawMessage) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: original, Arguments: args})
			if err != nil {
				return "", err
			}
			var b strings.Builder
			for _, c := range res.Content {
				if t, ok := c.(*mcp.TextContent); ok {
					b.WriteString(t.Text)
					b.WriteByte('\n')
				}
			}
			if res.StructuredContent != nil {
				data, err := json.Marshal(res.StructuredContent)
				if err != nil {
					return b.String(), err
				}
				b.Write(data)
			}
			if res.IsError {
				return b.String(), fmt.Errorf("MCP tool reported an error")
			}
			return b.String(), nil
		}})
	}
	return tools, close, nil
}
