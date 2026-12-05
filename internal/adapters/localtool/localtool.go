package localtool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"cobo.local/agent/internal/adapters/mcpclient"
	"cobo.local/agent/internal/adapters/skill"
	"cobo.local/agent/internal/adapters/workspace"
	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
)

// Factory assembles the per-run runtime environment (workspace tools, project
// instructions, skills, and MCP tools) for the application layer.
type Factory struct {
	HomeDir   string
	SkillsDir string
}

type tool struct {
	spec agent.Spec
	fn   func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t tool) Spec() agent.Spec { return t.spec }
func (t tool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.fn(ctx, inv)
}

func define[T any](name string, effect agent.Effect, descr, properties, required string, fn func(context.Context, T) (string, error)) agent.Tool {
	schema := fmt.Sprintf(`{"type":"object","properties":%s,"required":%s,"additionalProperties":false}`, properties, required)
	return tool{agent.Spec{Name: name, Description: descr, Schema: json.RawMessage(schema), Effect: effect}, func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
		var args T
		decoder := json.NewDecoder(bytes.NewReader(inv.Args))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&args); err != nil {
			return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
		}
		text, err := fn(ctx, args)
		return agent.Result{Text: text}, err
	}}
}

type commandTool struct {
	dir  string
	opts workspace.CommandOptions
}

func (t commandTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "run_command",
		Description: "Run a program with explicit arguments in the selected workspace. Use it for project builds and tests.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"program":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"timeoutSeconds":{"type":"integer","minimum":1,"maximum":300}},"required":["program","args"],"additionalProperties":false}`),
		Effect:      agent.External,
	}
}

func (t commandTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Program        string
		Args           []string
		TimeoutSeconds int
	}
	decoder := json.NewDecoder(bytes.NewReader(inv.Args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	if args.Program == "" || len(args.Args) > 128 {
		return agent.Result{Status: agent.Invalid}, errors.New("provide a program and a bounded argument list")
	}
	timeout := args.TimeoutSeconds
	if timeout == 0 {
		timeout = 90
	}
	if timeout < 1 || timeout > 300 {
		return agent.Result{Status: agent.Invalid}, errors.New("timeout must be 1–300 seconds")
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	output, info, err := workspace.StreamCommandWithOptions(runCtx, t.dir, args.Program, args.Args, t.opts, inv.Output)
	status := agent.Completed
	if err != nil {
		status = agent.Failed
		if ctx.Err() != nil {
			status = agent.Cancelled
		}
	}
	return agent.Result{Status: status, Text: output, Execution: info}, err
}

// Core returns the built-in local workspace tools.
func Core(w *workspace.Workspace, cmdOpts workspace.CommandOptions) []agent.Tool {
	return []agent.Tool{
		define("list_files", agent.ReadOnly, "List files and directories relative to the workspace.", `{"path":{"type":"string","description":"Directory relative to workspace, defaults to ."}}`, `[]`,
			func(ctx context.Context, a struct{ Path string }) (string, error) {
				return w.ListFiles(ctx, a.Path)
			}),
		define("search", agent.ReadOnly, "Search text in the current workspace with a Go regular expression.", `{"pattern":{"type":"string"},"path":{"type":"string","description":"Directory relative to workspace, defaults to ."}}`, `["pattern"]`,
			func(ctx context.Context, a struct{ Pattern, Path string }) (string, error) {
				return w.Search(ctx, a.Path, a.Pattern)
			}),
		define("read_file", agent.ReadOnly, "Read lines of a text file relative to the workspace.", `{"path":{"type":"string"},"start":{"type":"integer","minimum":1},"end":{"type":"integer","minimum":1}}`, `["path"]`,
			func(_ context.Context, a struct {
				Path       string
				Start, End int
			}) (string, error) {
				return w.ReadLines(a.Path, a.Start, a.End)
			}),
		define("edit_file", agent.Writes, "Apply an exact replacement in a workspace file. To create a new file, set create=true and leave old empty.", `{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"create":{"type":"boolean"}}`, `["path","new"]`,
			func(ctx context.Context, a struct {
				Path, Old, New string
				Create         bool
			}) (string, error) {
				return w.Edit(ctx, a.Path, a.Old, a.New, a.Create)
			}),
		commandTool{dir: w.Dir(), opts: cmdOpts},
		define("git_diff", agent.ReadOnly, "Show changes and untracked file names in the selected workspace.", `{}`, `[]`,
			func(ctx context.Context, _ struct{}) (string, error) { return workspace.Diff(ctx, w.Dir()) }),
	}
}

func (f Factory) Build(ctx context.Context, dir string, opts app.BuildOptions) (app.Environment, error) {
	ws, err := workspace.Open(dir)
	if err != nil {
		return app.Environment{}, err
	}
	mode := opts.Mode
	if mode == "" {
		mode = workspace.ModeWorkspaceWrite
	}
	all := Core(ws, workspace.CommandOptions{
		Sandbox:      mode,
		AllowNetwork: opts.AllowNetwork,
	})
	instructions, skillTool, closeSkills := skill.Load(ws.Root(), f.SkillsDir)
	if skillTool != nil {
		all = append(all, skillTool)
	}
	external, closeMCP, err := mcpclient.Connect(ctx, dir, workspace.Environment(), mcpclient.Server{
		Name: opts.MCP.Name, Command: opts.MCP.Command, Args: opts.MCP.Args,
	})
	cleanup := func() {
		if closeMCP != nil {
			closeMCP()
		}
		closeSkills()
		_ = ws.Close()
	}
	if err != nil {
		cleanup()
		return app.Environment{}, err
	}
	blocked := make(map[string]bool, len(opts.Disabled))
	for _, name := range opts.Disabled {
		blocked[name] = true
	}
	var enabled []agent.Tool
	for _, t := range append(all, external...) {
		if !blocked[t.Spec().Name] {
			enabled = append(enabled, t)
		}
	}
	set, err := agent.NewToolset(enabled)
	if err != nil {
		cleanup()
		return app.Environment{}, err
	}
	parts := []string{"Workspace: " + dir}
	if mode == workspace.ModeReadOnly {
		parts = append(parts, "Execution mode: read-only (Plan Mode). Inspect the codebase and propose a clear plan. Do not attempt to edit files; write tools are blocked in this mode.")
	}
	if projectInstructions := workspace.DiscoverInstructions(dir, f.HomeDir); projectInstructions != "" {
		parts = append(parts, projectInstructions)
	}
	if instructions != "" {
		parts = append(parts, instructions)
	}
	return app.Environment{
		Tools:        set,
		Instructions: strings.Join(parts, "\n\n"),
		Cleanup:      cleanup,
	}, nil
}

func (f Factory) Diff(ctx context.Context, dir string) (string, error) {
	return workspace.Diff(ctx, dir)
}

func (f Factory) CaptureSnapshot(dir, prevManifest string, blobs app.BlobStore) (string, error) {
	return workspace.CaptureSnapshot(dir, prevManifest, blobs)
}

func (f Factory) RestoreSnapshot(dir, manifest string, blobs app.BlobStore) ([]string, []string, error) {
	return workspace.RestoreSnapshot(dir, manifest, blobs)
}
