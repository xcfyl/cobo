package localtool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"cobo.local/agent/internal/adapters/extension"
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
func Core(w *workspace.Workspace, cmdOpts workspace.CommandOptions, terms *workspace.TerminalManager) []agent.Tool {
	tools := []agent.Tool{
		define("list_files", agent.ReadOnly, "List files and directories relative to the workspace.", `{"path":{"type":"string","description":"Directory relative to workspace, defaults to ."}}`, `[]`,
			func(ctx context.Context, a struct{ Path string }) (string, error) {
				return w.ListFiles(ctx, a.Path)
			}),
		define("search", agent.ReadOnly, "Search text in the current workspace with a regular expression, respecting .gitignore and optional glob/context filters.", `{"pattern":{"type":"string"},"path":{"type":"string","description":"Directory relative to workspace, defaults to ."},"glob":{"type":"string","description":"Optional file glob filter such as *.go or **/*.ts"},"context":{"type":"integer","minimum":0,"maximum":5,"description":"Optional surrounding context lines"}}`, `["pattern"]`,
			func(ctx context.Context, a struct {
				Pattern, Path, Glob string
				Context             int
			}) (string, error) {
				return w.SearchWithOptions(ctx, workspace.SearchOptions{
					Path:    a.Path,
					Pattern: a.Pattern,
					Glob:    a.Glob,
					Context: a.Context,
				})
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
		define("apply_patch", agent.Writes, "Apply multiple exact hunk replacements, file creations, or deletions across one or more workspace files in a single call.", `{"files":{"type":"array","minItems":1,"maxItems":32,"items":{"type":"object","properties":{"path":{"type":"string"},"create":{"type":"boolean"},"delete":{"type":"boolean"},"content":{"type":"string"},"hunks":{"type":"array","items":{"type":"object","properties":{"old":{"type":"string"},"new":{"type":"string"}},"required":["old","new"],"additionalProperties":false}}},"required":["path"],"additionalProperties":false}}}`, `["files"]`,
			func(ctx context.Context, a struct {
				Files []workspace.FilePatch `json:"files"`
			}) (string, error) {
				return w.ApplyPatch(ctx, a.Files)
			}),
		commandTool{dir: w.Dir(), opts: cmdOpts},
		define("git_diff", agent.ReadOnly, "Show changes and untracked file names in the selected workspace.", `{}`, `[]`,
			func(ctx context.Context, _ struct{}) (string, error) { return workspace.Diff(ctx, w.Dir()) }),
	}
	if terms != nil {
		marshalSnap := func(s workspace.TerminalSnapshot) (string, error) {
			raw, err := json.Marshal(s)
			return string(raw), err
		}
		tools = append(tools,
			define("start_terminal", agent.External, "Start a persistent interactive PTY/background command session (for dev servers or interactive CLIs). All sessions are cleaned up automatically when the run finishes.", `{"program":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"cols":{"type":"integer","minimum":20,"maximum":400},"rows":{"type":"integer","minimum":5,"maximum":200}}`, `["program"]`,
				func(ctx context.Context, a struct {
					Program    string
					Args       []string
					Cols, Rows int
				}) (string, error) {
					snap, err := terms.Start(ctx, a.Program, a.Args, a.Cols, a.Rows)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
			define("read_terminal", agent.ReadOnly, "Read incremental output and status from a running or exited terminal session.", `{"id":{"type":"string"},"waitMs":{"type":"integer","minimum":0,"maximum":5000}}`, `["id"]`,
				func(ctx context.Context, a struct {
					ID     string
					WaitMs int
				}) (string, error) {
					snap, err := terms.Read(ctx, a.ID, a.WaitMs)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
			define("write_terminal", agent.External, "Write input bytes (including newlines or control characters) to a running terminal session.", `{"id":{"type":"string"},"input":{"type":"string"}}`, `["id","input"]`,
				func(ctx context.Context, a struct {
					ID, Input string
				}) (string, error) {
					snap, err := terms.Write(ctx, a.ID, a.Input)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
			define("close_terminal", agent.External, "Terminate and clean up a persistent terminal session and its child process group.", `{"id":{"type":"string"}}`, `["id"]`,
				func(_ context.Context, a struct{ ID string }) (string, error) {
					snap, err := terms.Close(a.ID)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
		)
	}
	return tools
}

func toClientServers(list []app.MCPServer) []mcpclient.Server {
	out := make([]mcpclient.Server, 0, len(list))
	for _, s := range list {
		var oauth *mcpclient.OAuthConfig
		if s.OAuth != nil {
			oauth = &mcpclient.OAuthConfig{
				TokenURL:     s.OAuth.TokenURL,
				ClientID:     s.OAuth.ClientID,
				ClientSecret: s.OAuth.ClientSecret,
				RefreshToken: s.OAuth.RefreshToken,
				Scopes:       s.OAuth.Scopes,
				AccessToken:  s.OAuth.AccessToken,
				ExpiresAt:    s.OAuth.ExpiresAt,
			}
		}
		out = append(out, mcpclient.Server{
			Name:      s.Name,
			Transport: s.Transport,
			Enabled:   s.Enabled,
			Command:   s.Command,
			Args:      s.Args,
			Env:       s.Env,
			URL:       s.URL,
			Headers:   s.Headers,
			OAuth:     oauth,
			Source:    s.Source,
		})
	}
	return out
}

func fromClientServers(list []mcpclient.Server) []app.MCPServer {
	out := make([]app.MCPServer, 0, len(list))
	for _, s := range list {
		var oauth *app.MCPOAuth
		if s.OAuth != nil {
			oauth = &app.MCPOAuth{
				TokenURL:     s.OAuth.TokenURL,
				ClientID:     s.OAuth.ClientID,
				ClientSecret: s.OAuth.ClientSecret,
				RefreshToken: s.OAuth.RefreshToken,
				Scopes:       s.OAuth.Scopes,
				AccessToken:  s.OAuth.AccessToken,
				ExpiresAt:    s.OAuth.ExpiresAt,
			}
		}
		out = append(out, app.MCPServer{
			Name:      s.Name,
			Transport: s.EffectiveTransport(),
			Enabled:   s.Enabled,
			Command:   s.Command,
			Args:      s.Args,
			Env:       s.Env,
			URL:       s.URL,
			Headers:   s.Headers,
			OAuth:     oauth,
			Source:    s.Source,
		})
	}
	return out
}

type extHooksAdapter struct{ hooks *extension.Hooks }

func effectName(e agent.Effect) string {
	switch e {
	case agent.ReadOnly:
		return "read_only"
	case agent.Writes:
		return "writes"
	default:
		return "external"
	}
}

func (a extHooksAdapter) BeforeToolCall(ctx context.Context, sessionID, runID string, ch agent.Check) (agent.Decision, error) {
	return a.hooks.BeforeToolCall(ctx, extension.BeforeToolCallEvent{
		SessionID: sessionID,
		RunID:     runID,
		Tool:      ch.Call.Name,
		Effect:    effectName(ch.Spec.Effect),
		Args:      ch.Call.Args,
	})
}

func (a extHooksAdapter) AfterToolCall(ctx context.Context, sessionID, runID string, c agent.Call, res agent.Result) {
	a.hooks.AfterToolCall(ctx, extension.AfterToolCallEvent{
		SessionID: sessionID,
		RunID:     runID,
		Tool:      c.Name,
		CallID:    c.ID,
		Status:    string(res.Status),
		Args:      c.Args,
		Text:      res.Text,
	})
}

func (a extHooksAdapter) OnCompaction(ctx context.Context, sessionID, runID string, cp agent.Checkpoint, stats agent.CompactStats) {
	a.hooks.OnCompaction(ctx, extension.CompactionEvent{
		SessionID: sessionID,
		RunID:     runID,
		Through:   cp.Through,
		Reason:    stats.Reason,
		Estimate:  stats.Estimate,
		Budget:    stats.Budget,
	})
}

func (a extHooksAdapter) OnRunFinish(ctx context.Context, sessionID, runID, state, detail string) {
	a.hooks.OnRunFinish(ctx, extension.RunFinishEvent{
		SessionID: sessionID,
		RunID:     runID,
		State:     state,
		Error:     detail,
	})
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
	cmdOpts := workspace.CommandOptions{
		Sandbox:      mode,
		AllowNetwork: opts.AllowNetwork,
	}
	terms := workspace.NewTerminalManager(dir, cmdOpts)
	all := Core(ws, cmdOpts, terms)
	instructions, skillTool, closeSkills := skill.Load(ws.Root(), f.SkillsDir)
	if skillTool != nil {
		all = append(all, skillTool)
	}
	projMCP, err := mcpclient.LoadProjectConfig(dir)
	if err != nil {
		terms.CloseAll()
		closeSkills()
		_ = ws.Close()
		return app.Environment{}, err
	}
	mergedMCP := mcpclient.Merge(toClientServers(app.EffectiveMCPServers(opts.MCP, opts.MCPServers)), projMCP)
	external, closeMCP, err := mcpclient.ConnectAll(ctx, dir, workspace.Environment(), mergedMCP)
	cleanup := func() {
		terms.CloseAll()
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
	extBundle, err := extension.Load(dir, f.HomeDir, workspace.Environment())
	if err != nil {
		cleanup()
		return app.Environment{}, err
	}
	var hooks app.LifecycleHooks
	if extBundle != nil && extBundle.Hooks.HasAny() {
		hooks = extHooksAdapter{hooks: extBundle.Hooks}
	}
	candidates := make([]agent.Tool, 0, len(all)+len(external)+len(extBundle.Tools))
	candidates = append(candidates, all...)
	candidates = append(candidates, external...)
	candidates = append(candidates, extBundle.Tools...)
	var enabled []agent.Tool
	for _, t := range candidates {
		spec := t.Spec()
		disabled := false
		ch := agent.Check{Call: agent.Call{Name: spec.Name}, Spec: spec}
		for _, rule := range opts.Disabled {
			if rule == spec.Name || app.MatchesRule(rule, ch) {
				disabled = true
				break
			}
		}
		if !disabled {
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
		Hooks:        hooks,
		Cleanup:      cleanup,
	}, nil
}

func (f Factory) Diff(ctx context.Context, dir string) (string, error) {
	return workspace.Diff(ctx, dir)
}

func (f Factory) ListFiles(ctx context.Context, dir, query string, limit int) ([]string, error) {
	return workspace.ListWorkspaceFiles(ctx, dir, query, limit)
}

func (f Factory) CaptureSnapshot(dir, prevManifest string, blobs app.BlobStore) (string, error) {
	return workspace.CaptureSnapshot(dir, prevManifest, blobs)
}

func (f Factory) RestoreSnapshot(dir, manifest string, blobs app.BlobStore) ([]string, []string, error) {
	return workspace.RestoreSnapshot(dir, manifest, blobs)
}

func (f Factory) CreateWorktree(ctx context.Context, repoDir, label string) (worktreePath, repoRoot, branch string, err error) {
	baseDir := ""
	if f.HomeDir != "" {
		baseDir = filepath.Join(f.HomeDir, "worktrees")
	}
	return workspace.CreateWorktree(ctx, repoDir, baseDir, label)
}

func (f Factory) MergeWorktree(ctx context.Context, repoRoot, worktreePath, branch string) (string, error) {
	return workspace.MergeWorktree(ctx, repoRoot, worktreePath, branch)
}

func (f Factory) RemoveWorktree(ctx context.Context, repoRoot, worktreePath, branch string) error {
	return workspace.RemoveWorktree(ctx, repoRoot, worktreePath, branch)
}

func (f Factory) ListMCPServers(dir string, global []app.MCPServer) ([]app.MCPServer, error) {
	proj, err := mcpclient.LoadProjectConfig(dir)
	if err != nil {
		return nil, err
	}
	return fromClientServers(mcpclient.Merge(toClientServers(global), proj)), nil
}

func (f Factory) MCPHealth(ctx context.Context, dir string, global []app.MCPServer) ([]app.MCPServerStatus, error) {
	proj, err := mcpclient.LoadProjectConfig(dir)
	if err != nil {
		return nil, err
	}
	merged := mcpclient.Merge(toClientServers(global), proj)
	raw := mcpclient.HealthCheck(ctx, dir, workspace.Environment(), merged)
	out := make([]app.MCPServerStatus, len(raw))
	for i, s := range raw {
		out[i] = app.MCPServerStatus{
			Name:      s.Name,
			Transport: s.Transport,
			Source:    s.Source,
			Enabled:   s.Enabled,
			Healthy:   s.Healthy,
			Tools:     s.Tools,
			Error:     s.Error,
			LatencyMs: s.LatencyMs,
		}
	}
	return out, nil
}

func (f Factory) ListExtensions(dir string) ([]app.ExtensionInfo, error) {
	bundle, err := extension.Load(dir, f.HomeDir, workspace.Environment())
	if err != nil {
		return nil, err
	}
	out := make([]app.ExtensionInfo, 0, len(bundle.Info))
	for _, info := range bundle.Info {
		cmds := make([]app.ExtensionCommand, len(info.Commands))
		for i, c := range info.Commands {
			cmds[i] = app.ExtensionCommand{Name: c.Name, Description: c.Description, Prompt: c.Prompt}
		}
		out = append(out, app.ExtensionInfo{
			Name:        info.Name,
			Version:     info.Version,
			Description: info.Description,
			Source:      info.Source,
			Enabled:     info.Enabled,
			Tools:       info.Tools,
			Commands:    cmds,
			Hooks:       info.Hooks,
		})
	}
	return out, nil
}
