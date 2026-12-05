package mcpclient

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
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var toolChars = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

type Server struct {
	Name    string
	Command string
	Args    []string
}

type remoteTool struct {
	spec agent.Spec
	run  func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t remoteTool) Spec() agent.Spec { return t.spec }
func (t remoteTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.run(ctx, inv)
}

// Connect starts one stdio MCP server, discovers its tools under the service
// namespace, and returns them together with a cleanup closure.
func Connect(ctx context.Context, dir string, env []string, cfg Server) ([]agent.Tool, func(), error) {
	if cfg.Command == "" {
		return nil, nil, nil
	}
	cmd := exec.Command(cfg.Command, cfg.Args...)
	cmd.Dir, cmd.Env, cmd.Stderr = dir, env, io.Discard
	client := mcp.NewClient(&mcp.Implementation{Name: "cobo", Version: "0.1.0"}, nil)
	dial, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	session, err := client.Connect(dial, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("MCP %s: %w", cfg.Name, err)
	}
	cleanup := func() { _ = session.Close() }
	var tools []agent.Tool
	for found, err := range session.Tools(dial, nil) {
		if err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("list MCP tools: %w", err)
		}
		schema, err := json.Marshal(found.InputSchema)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		original := found.Name
		qualified := "mcp_" + toolChars.ReplaceAllString(cfg.Name+"_"+original, "_")
		if len(qualified) > 53 {
			qualified = qualified[:53]
		}
		sum := sha256.Sum256([]byte(original))
		qualified += fmt.Sprintf("_%x", sum[:4])
		spec := agent.Spec{Name: qualified, Description: found.Description, Schema: schema, Effect: agent.External}
		tools = append(tools, remoteTool{spec: spec, run: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
			ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
			defer cancel()
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: original, Arguments: inv.Args})
			if err != nil {
				return agent.Result{}, err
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
					return agent.Result{Text: b.String()}, err
				}
				b.Write(data)
			}
			if res.IsError {
				return agent.Result{Text: b.String()}, fmt.Errorf("MCP tool reported an error")
			}
			return agent.Result{Text: b.String()}, nil
		}})
	}
	return tools, cleanup, nil
}
