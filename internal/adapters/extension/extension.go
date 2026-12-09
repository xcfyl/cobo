package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"cobo.local/agent/internal/adapters/workspace"
	"cobo.local/agent/internal/agent"
)

var segRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func sanitizeExt(s string) string {
	s = segRe.ReplaceAllString(strings.TrimSpace(s), "-")
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "ext"
	}
	return s
}

func sanitizeTool(s string) string {
	s = strings.Trim(segRe.ReplaceAllString(strings.TrimSpace(s), "_"), "_")
	if s == "" {
		return "tool"
	}
	return s
}

func QualifiedToolName(extName, toolName string) string {
	return "ext_" + sanitizeExt(extName) + "_" + sanitizeTool(toolName)
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Effect      string          `json:"effect,omitempty"` // "read_only", "writes", "external"
	Schema      json.RawMessage `json:"schema,omitempty"`
	Command     string          `json:"command"`
	Args        []string        `json:"args,omitempty"`
	TimeoutSec  int             `json:"timeoutSeconds,omitempty"`
}

type CommandSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Prompt      string `json:"prompt"`
}

type HookSpec struct {
	Command    string   `json:"command"`
	Args       []string `json:"args,omitempty"`
	TimeoutSec int      `json:"timeoutSeconds,omitempty"`
	Matcher    string   `json:"matcher,omitempty"`  // optional regex matching tool name
	FailMode   string   `json:"failMode,omitempty"` // "closed" (default for beforeToolCall) or "open"
}

type HooksSpec struct {
	BeforeToolCall   *HookSpec `json:"beforeToolCall,omitempty"`
	AfterToolCall    *HookSpec `json:"afterToolCall,omitempty"`
	OnCompaction     *HookSpec `json:"onCompaction,omitempty"`
	OnRunFinish      *HookSpec `json:"onRunFinish,omitempty"`
	Stop             *HookSpec `json:"stop,omitempty"`
	UserPromptSubmit *HookSpec `json:"userPromptSubmit,omitempty"`
	SessionStart     *HookSpec `json:"sessionStart,omitempty"`
	ContextTransform *HookSpec `json:"contextTransform,omitempty"`
}

type Manifest struct {
	Name        string        `json:"name"`
	Version     string        `json:"version,omitempty"`
	Description string        `json:"description,omitempty"`
	Enabled     *bool         `json:"enabled,omitempty"`
	Tools       []ToolSpec    `json:"tools,omitempty"`
	Commands    []CommandSpec `json:"commands,omitempty"`
	Hooks       HooksSpec     `json:"hooks,omitempty"`
}

func (m Manifest) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

type Info struct {
	Name        string        `json:"name"`
	Version     string        `json:"version,omitempty"`
	Description string        `json:"description,omitempty"`
	Source      string        `json:"source"`
	Enabled     bool          `json:"enabled"`
	Tools       []string      `json:"tools,omitempty"`
	Commands    []CommandSpec `json:"commands,omitempty"`
	Hooks       []string      `json:"hooks,omitempty"`
}

type loadedExt struct {
	dir      string
	source   string
	manifest Manifest
}

type boundHook struct {
	extName string
	extDir  string
	spec    HookSpec
	matcher *regexp.Regexp
	sandbox workspace.CommandOptions
}

func makeBoundHook(extName, extDir string, spec HookSpec, sandbox workspace.CommandOptions) boundHook {
	var re *regexp.Regexp
	if m := strings.TrimSpace(spec.Matcher); m != "" {
		compiled, err := regexp.Compile(m)
		if err != nil {
			slog.Warn("invalid hook matcher regex", "extension", extName, "matcher", m, "error", err)
		} else {
			re = compiled
		}
	}
	return boundHook{extName: extName, extDir: extDir, spec: spec, matcher: re, sandbox: sandbox}
}

func (b boundHook) matches(tool string) bool {
	if b.matcher == nil || tool == "" {
		return true
	}
	return b.matcher.MatchString(tool)
}

type BeforeToolCallEvent struct {
	Event     string          `json:"event"`
	SessionID string          `json:"sessionId"`
	RunID     string          `json:"runId"`
	Workspace string          `json:"workspace"`
	Tool      string          `json:"tool"`
	Effect    string          `json:"effect"`
	Args      json.RawMessage `json:"args,omitempty"`
	Approved  bool            `json:"approved,omitempty"`
}

type AfterToolCallEvent struct {
	Event     string          `json:"event"`
	SessionID string          `json:"sessionId"`
	RunID     string          `json:"runId"`
	Workspace string          `json:"workspace"`
	Tool      string          `json:"tool"`
	CallID    string          `json:"callId"`
	Status    string          `json:"status"`
	Args      json.RawMessage `json:"args,omitempty"`
	Text      string          `json:"text,omitempty"`
}

type CompactionEvent struct {
	Event     string `json:"event"`
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId"`
	Workspace string `json:"workspace"`
	Through   int64  `json:"through"`
	Reason    string `json:"reason,omitempty"`
	Estimate  int    `json:"estimate,omitempty"`
	Budget    int    `json:"budget,omitempty"`
}

type RunFinishEvent struct {
	Event     string `json:"event"`
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId"`
	Workspace string `json:"workspace"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
}

type StopEvent struct {
	Event     string `json:"event"`
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId"`
	Workspace string `json:"workspace"`
	Turns     int    `json:"turns"`
	ReplyText string `json:"replyText,omitempty"`
}

type UserPromptEvent struct {
	Event     string `json:"event"`
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId"`
	Workspace string `json:"workspace"`
	Prompt    string `json:"prompt"`
}

type SessionStartEvent struct {
	Event     string `json:"event"`
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId"`
	Workspace string `json:"workspace"`
}

type ContextTransformEvent struct {
	Event        string          `json:"event"`
	SessionID    string          `json:"sessionId"`
	RunID        string          `json:"runId"`
	Workspace    string          `json:"workspace"`
	Instructions string          `json:"instructions"`
	Messages     []agent.Message `json:"messages"`
}

type Hooks struct {
	workspace        string
	env              []string
	beforeCall       []boundHook
	afterCall        []boundHook
	compaction       []boundHook
	runFinish        []boundHook
	stop             []boundHook
	userPromptSubmit []boundHook
	sessionStart     []boundHook
	contextTransform []boundHook
}

type Bundle struct {
	Info  []Info
	Tools []agent.Tool
	Hooks *Hooks
}

func scanDir(root, source string) ([]loadedExt, error) {
	if strings.TrimSpace(root) == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []loadedExt
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		manifestPath := filepath.Join(dir, "extension.json")
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			slog.Warn("read extension manifest", "path", manifestPath, "error", err)
			continue
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			slog.Warn("parse extension manifest", "path", manifestPath, "error", err)
			continue
		}
		m.Name = strings.TrimSpace(m.Name)
		if m.Name == "" {
			m.Name = entry.Name()
		}
		out = append(out, loadedExt{dir: dir, source: source, manifest: m})
	}
	return out, nil
}

// Load discovers global (<homeDir>/extensions) and workspace
// (<workspace>/.cobo/extensions) extensions, merging by Name so project
// extensions override global ones.
func Load(workspace, homeDir string, env []string) (*Bundle, error) {
	return LoadWithOptions(workspace, homeDir, env, true)
}

// LoadWithOptions loads global extensions and, only when trustProject is true,
// project extensions from <workspace>/.cobo/extensions.
func LoadWithOptions(workDir, homeDir string, env []string, trustProject bool) (*Bundle, error) {
	return LoadWithSandbox(workDir, homeDir, env, trustProject, workspace.CommandOptions{})
}

// LoadWithSandbox runs project extensions under the workspace's policy. Global
// extensions are installed by the user and may reference their files in Cobo home.
func LoadWithSandbox(workDir, homeDir string, env []string, trustProject bool, sandbox workspace.CommandOptions) (*Bundle, error) {
	var globalRoot, projectRoot string
	if strings.TrimSpace(homeDir) != "" {
		globalRoot = filepath.Join(homeDir, "extensions")
	}
	if trustProject && strings.TrimSpace(workDir) != "" {
		projectRoot = filepath.Join(workDir, ".cobo", "extensions")
	}
	globalExts, err := scanDir(globalRoot, "global")
	if err != nil {
		return nil, err
	}
	projectExts, err := scanDir(projectRoot, "project")
	if err != nil {
		return nil, err
	}

	merged := make([]loadedExt, 0, len(globalExts)+len(projectExts))
	idx := map[string]int{}
	for _, ext := range append(globalExts, projectExts...) {
		if pos, ok := idx[ext.manifest.Name]; ok {
			merged[pos] = ext
		} else {
			idx[ext.manifest.Name] = len(merged)
			merged = append(merged, ext)
		}
	}

	bundle := &Bundle{
		Info: make([]Info, 0, len(merged)),
		Hooks: &Hooks{
			workspace: workDir,
			env:       append([]string(nil), env...),
		},
	}

	for _, ext := range merged {
		m := ext.manifest
		var opts workspace.CommandOptions
		if ext.source == "project" {
			opts = sandbox
		}
		info := Info{
			Name:        m.Name,
			Version:     m.Version,
			Description: m.Description,
			Source:      ext.source,
			Enabled:     m.IsEnabled(),
		}
		for _, c := range m.Commands {
			name := strings.TrimSpace(c.Name)
			if name == "" {
				continue
			}
			if !strings.HasPrefix(name, "/") {
				name = "/" + name
			}
			c.Name = name
			info.Commands = append(info.Commands, c)
		}
		if m.Hooks.BeforeToolCall != nil && strings.TrimSpace(m.Hooks.BeforeToolCall.Command) != "" {
			info.Hooks = append(info.Hooks, "beforeToolCall")
		}
		if m.Hooks.AfterToolCall != nil && strings.TrimSpace(m.Hooks.AfterToolCall.Command) != "" {
			info.Hooks = append(info.Hooks, "afterToolCall")
		}
		if m.Hooks.OnCompaction != nil && strings.TrimSpace(m.Hooks.OnCompaction.Command) != "" {
			info.Hooks = append(info.Hooks, "onCompaction")
		}
		if m.Hooks.OnRunFinish != nil && strings.TrimSpace(m.Hooks.OnRunFinish.Command) != "" {
			info.Hooks = append(info.Hooks, "onRunFinish")
		}
		if m.Hooks.Stop != nil && strings.TrimSpace(m.Hooks.Stop.Command) != "" {
			info.Hooks = append(info.Hooks, "stop")
		}
		if m.Hooks.UserPromptSubmit != nil && strings.TrimSpace(m.Hooks.UserPromptSubmit.Command) != "" {
			info.Hooks = append(info.Hooks, "userPromptSubmit")
		}
		if m.Hooks.SessionStart != nil && strings.TrimSpace(m.Hooks.SessionStart.Command) != "" {
			info.Hooks = append(info.Hooks, "sessionStart")
		}
		if m.Hooks.ContextTransform != nil && strings.TrimSpace(m.Hooks.ContextTransform.Command) != "" {
			info.Hooks = append(info.Hooks, "contextTransform")
		}
		for _, ts := range m.Tools {
			if strings.TrimSpace(ts.Name) == "" || strings.TrimSpace(ts.Command) == "" {
				continue
			}
			qname := QualifiedToolName(m.Name, ts.Name)
			info.Tools = append(info.Tools, qname)
			if m.IsEnabled() {
				bundle.Tools = append(bundle.Tools, buildTool(ext.dir, workDir, env, m.Name, qname, ts, opts))
			}
		}
		if m.IsEnabled() {
			if m.Hooks.BeforeToolCall != nil && strings.TrimSpace(m.Hooks.BeforeToolCall.Command) != "" {
				bundle.Hooks.beforeCall = append(bundle.Hooks.beforeCall, makeBoundHook(m.Name, ext.dir, *m.Hooks.BeforeToolCall, opts))
			}
			if m.Hooks.AfterToolCall != nil && strings.TrimSpace(m.Hooks.AfterToolCall.Command) != "" {
				bundle.Hooks.afterCall = append(bundle.Hooks.afterCall, makeBoundHook(m.Name, ext.dir, *m.Hooks.AfterToolCall, opts))
			}
			if m.Hooks.OnCompaction != nil && strings.TrimSpace(m.Hooks.OnCompaction.Command) != "" {
				bundle.Hooks.compaction = append(bundle.Hooks.compaction, makeBoundHook(m.Name, ext.dir, *m.Hooks.OnCompaction, opts))
			}
			if m.Hooks.OnRunFinish != nil && strings.TrimSpace(m.Hooks.OnRunFinish.Command) != "" {
				bundle.Hooks.runFinish = append(bundle.Hooks.runFinish, makeBoundHook(m.Name, ext.dir, *m.Hooks.OnRunFinish, opts))
			}
			if m.Hooks.Stop != nil && strings.TrimSpace(m.Hooks.Stop.Command) != "" {
				bundle.Hooks.stop = append(bundle.Hooks.stop, makeBoundHook(m.Name, ext.dir, *m.Hooks.Stop, opts))
			}
			if m.Hooks.UserPromptSubmit != nil && strings.TrimSpace(m.Hooks.UserPromptSubmit.Command) != "" {
				bundle.Hooks.userPromptSubmit = append(bundle.Hooks.userPromptSubmit, makeBoundHook(m.Name, ext.dir, *m.Hooks.UserPromptSubmit, opts))
			}
			if m.Hooks.SessionStart != nil && strings.TrimSpace(m.Hooks.SessionStart.Command) != "" {
				bundle.Hooks.sessionStart = append(bundle.Hooks.sessionStart, makeBoundHook(m.Name, ext.dir, *m.Hooks.SessionStart, opts))
			}
			if m.Hooks.ContextTransform != nil && strings.TrimSpace(m.Hooks.ContextTransform.Command) != "" {
				bundle.Hooks.contextTransform = append(bundle.Hooks.contextTransform, makeBoundHook(m.Name, ext.dir, *m.Hooks.ContextTransform, opts))
			}
		}
		bundle.Info = append(bundle.Info, info)
	}
	return bundle, nil
}

func parseEffect(raw string) agent.Effect {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "read_only", "readonly", "read-only":
		return agent.ReadOnly
	case "writes", "write":
		return agent.Writes
	default:
		return agent.External
	}
}

func resolveCommand(extDir, command string, args []string) (string, []string) {
	if strings.HasPrefix(command, "./") || strings.HasPrefix(command, "../") {
		command = filepath.Join(extDir, command)
	}
	resolvedArgs := make([]string, len(args))
	for i, a := range args {
		if i == 0 && (strings.HasPrefix(a, "./") || (!filepath.IsAbs(a) && fileExists(filepath.Join(extDir, a)))) {
			resolvedArgs[i] = filepath.Join(extDir, a)
		} else {
			resolvedArgs[i] = a
		}
	}
	return command, resolvedArgs
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func runSubprocess(ctx context.Context, workDir, extDir string, baseEnv []string, sandbox workspace.CommandOptions, command string, args []string, stdin []byte, timeout time.Duration, extraEnv ...string) (string, string, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	prog, argv := resolveCommand(extDir, command, args)
	dir := workDir
	if dir == "" {
		dir = extDir
	}
	cmd, cleanup, err := workspace.NewCommandWithOptions(runCtx, dir, dir, prog, argv, sandbox)
	if err != nil {
		return "", "", err
	}
	defer cleanup()
	env := cmd.Env
	if sandbox.Sandbox == "" {
		env = append([]string(nil), baseEnv...)
		if len(env) == 0 {
			env = os.Environ()
		}
	}
	env = append(env,
		"COBO_WORKSPACE="+workDir,
		"COBO_EXTENSION_DIR="+extDir,
	)
	env = append(env, extraEnv...)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(stdin)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if runCtx.Err() != nil {
		err = runCtx.Err()
	}
	return stdout.String(), stderr.String(), err
}

type extTool struct {
	spec agent.Spec
	run  func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t extTool) Spec() agent.Spec { return t.spec }
func (t extTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.run(ctx, inv)
}

func buildTool(extDir, workDir string, baseEnv []string, extName, qualifiedName string, ts ToolSpec, sandbox workspace.CommandOptions) agent.Tool {
	schema := ts.Schema
	if len(bytes.TrimSpace(schema)) == 0 {
		schema = json.RawMessage(`{"type":"object","properties":{},"additionalProperties":true}`)
	}
	timeout := time.Duration(ts.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	spec := agent.Spec{
		Name:        qualifiedName,
		Description: fmt.Sprintf("[Extension %s] %s", extName, ts.Description),
		Schema:      schema,
		Effect:      parseEffect(ts.Effect),
	}
	return extTool{
		spec: spec,
		run: func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
			payload, err := json.Marshal(map[string]any{
				"extension": extName,
				"tool":      ts.Name,
				"callId":    inv.CallID,
				"workspace": workDir,
				"args":      json.RawMessage(inv.Args),
			})
			if err != nil {
				return agent.Result{Status: agent.Failed}, err
			}
			out, errOut, runErr := runSubprocess(
				ctx, workDir, extDir, baseEnv, sandbox, ts.Command, ts.Args, payload, timeout,
				"COBO_EXTENSION_NAME="+extName,
				"COBO_TOOL_NAME="+ts.Name,
			)
			if runErr != nil {
				status := agent.Failed
				if ctx.Err() != nil {
					status = agent.Cancelled
				}
				detail := strings.TrimSpace(errOut)
				if detail == "" {
					detail = strings.TrimSpace(out)
				}
				if detail != "" {
					return agent.Result{Status: status, Text: detail}, fmt.Errorf("%s: %w", detail, runErr)
				}
				return agent.Result{Status: status}, runErr
			}
			trimmed := strings.TrimSpace(out)
			if strings.HasPrefix(trimmed, "{") {
				var parsed struct {
					Text  string `json:"text"`
					Error string `json:"error"`
				}
				if json.Unmarshal([]byte(trimmed), &parsed) == nil && (parsed.Text != "" || parsed.Error != "") {
					if parsed.Error != "" {
						return agent.Result{Status: agent.Failed, Text: parsed.Text}, errors.New(parsed.Error)
					}
					return agent.Result{Status: agent.Completed, Text: parsed.Text}, nil
				}
			}
			return agent.Result{Status: agent.Completed, Text: out}, nil
		},
	}
}

func (h *Hooks) HasAny() bool {
	if h == nil {
		return false
	}
	return len(h.beforeCall) > 0 || len(h.afterCall) > 0 || len(h.compaction) > 0 ||
		len(h.runFinish) > 0 || len(h.stop) > 0 || len(h.userPromptSubmit) > 0 ||
		len(h.sessionStart) > 0 || len(h.contextTransform) > 0
}

func (h *Hooks) BeforeToolCall(ctx context.Context, ev BeforeToolCallEvent) (agent.Decision, error) {
	if h == nil || len(h.beforeCall) == 0 {
		return agent.Decision{Verdict: agent.Allow}, nil
	}
	ev.Event = "before_tool_call"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	origArgs := ev.Args
	currentArgs := ev.Args
	var askDecision *agent.Decision
	for _, hook := range h.beforeCall {
		if !hook.matches(ev.Tool) {
			continue
		}
		ev.Args = currentArgs
		raw, err := json.Marshal(ev)
		if err != nil {
			return agent.Decision{Verdict: agent.Allow}, err
		}
		timeout := time.Duration(hook.spec.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		failOpen := strings.EqualFold(strings.TrimSpace(hook.spec.FailMode), "open")
		out, errOut, runErr := runSubprocess(ctx, h.workspace, hook.extDir, h.env, hook.sandbox, hook.spec.Command, hook.spec.Args, raw, timeout,
			"COBO_EXTENSION_NAME="+hook.extName, "COBO_HOOK_EVENT=before_tool_call")
		if runErr != nil {
			slog.Warn("extension beforeToolCall hook failed", "extension", hook.extName, "stderr", strings.TrimSpace(errOut), "error", runErr)
			if !failOpen {
				return agent.Decision{
					Verdict: agent.Deny,
					Reason:  fmt.Sprintf("Blocked because guardrail hook in extension %s failed (%v).", hook.extName, runErr),
				}, nil
			}
			continue
		}
		trimmed := strings.TrimSpace(out)
		if trimmed == "" {
			continue
		}
		var resp struct {
			Verdict     string          `json:"verdict"`
			Reason      string          `json:"reason"`
			UpdatedArgs json.RawMessage `json:"updatedArgs"`
		}
		if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
			slog.Warn("invalid beforeToolCall hook JSON", "extension", hook.extName, "output", trimmed)
			if !failOpen {
				return agent.Decision{
					Verdict: agent.Deny,
					Reason:  fmt.Sprintf("Blocked because guardrail hook in extension %s returned invalid JSON.", hook.extName),
				}, nil
			}
			continue
		}
		if updated := bytes.TrimSpace(resp.UpdatedArgs); !ev.Approved && len(updated) != 0 {
			if updated[0] != '{' || !json.Valid(updated) {
				if !failOpen {
					return agent.Decision{Verdict: agent.Deny, Reason: "A guardrail hook returned invalid tool arguments."}, nil
				}
			} else {
				currentArgs = updated
			}
		}
		switch strings.ToLower(strings.TrimSpace(resp.Verdict)) {
		case "deny":
			reason := strings.TrimSpace(resp.Reason)
			if reason == "" {
				reason = fmt.Sprintf("Blocked by extension %s.", hook.extName)
			}
			return agent.Decision{Verdict: agent.Deny, Reason: reason}, nil
		case "ask":
			reason := strings.TrimSpace(resp.Reason)
			if reason == "" {
				reason = fmt.Sprintf("Approval requested by extension %s.", hook.extName)
			}
			d := agent.Decision{Verdict: agent.Ask, Reason: reason}
			askDecision = &d
		}
	}
	if askDecision != nil {
		if !bytes.Equal(currentArgs, origArgs) {
			askDecision.UpdatedArgs = currentArgs
		}
		return *askDecision, nil
	}
	if !bytes.Equal(currentArgs, origArgs) {
		return agent.Decision{Verdict: agent.Allow, UpdatedArgs: currentArgs}, nil
	}
	return agent.Decision{Verdict: agent.Allow}, nil
}

// AfterToolCall executes matching afterToolCall hooks and collects any optional
// additionalContext strings returned via JSON {"additionalContext": "..."} so
// the runtime can append diagnostics (e.g. linter/typecheck output) to tool results.
func (h *Hooks) AfterToolCall(ctx context.Context, ev AfterToolCallEvent) string {
	if h == nil || len(h.afterCall) == 0 {
		return ""
	}
	ev.Event = "after_tool_call"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return ""
	}
	var notes []string
	for _, hook := range h.afterCall {
		if !hook.matches(ev.Tool) {
			continue
		}
		timeout := time.Duration(hook.spec.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		out, errOut, runErr := runSubprocess(ctx, h.workspace, hook.extDir, h.env, hook.sandbox, hook.spec.Command, hook.spec.Args, raw, timeout,
			"COBO_EXTENSION_NAME="+hook.extName, "COBO_HOOK_EVENT=after_tool_call")
		if runErr != nil {
			slog.Warn("extension lifecycle hook failed", "extension", hook.extName, "event", "after_tool_call", "stderr", strings.TrimSpace(errOut), "error", runErr)
			continue
		}
		trimmed := strings.TrimSpace(out)
		if strings.HasPrefix(trimmed, "{") {
			var resp struct {
				AdditionalContext string `json:"additionalContext"`
			}
			if json.Unmarshal([]byte(trimmed), &resp) == nil && strings.TrimSpace(resp.AdditionalContext) != "" {
				notes = append(notes, fmt.Sprintf("[hook:%s]\n%s", hook.extName, strings.TrimSpace(resp.AdditionalContext)))
			}
		}
	}
	return strings.Join(notes, "\n\n")
}

// Stop checks extension stop hooks; returning a non-empty prompt blocks stopping
// and injects that continuation instruction into the next loop turn.
func (h *Hooks) Stop(ctx context.Context, ev StopEvent) string {
	if h == nil || len(h.stop) == 0 {
		return ""
	}
	ev.Event = "stop"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return ""
	}
	for _, hook := range h.stop {
		timeout := time.Duration(hook.spec.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		out, errOut, runErr := runSubprocess(ctx, h.workspace, hook.extDir, h.env, hook.sandbox, hook.spec.Command, hook.spec.Args, raw, timeout,
			"COBO_EXTENSION_NAME="+hook.extName, "COBO_HOOK_EVENT=stop")
		if runErr != nil {
			slog.Warn("extension stop hook failed", "extension", hook.extName, "stderr", strings.TrimSpace(errOut), "error", runErr)
			continue
		}
		trimmed := strings.TrimSpace(out)
		if strings.HasPrefix(trimmed, "{") {
			var resp struct {
				Block  bool   `json:"block"`
				Reason string `json:"reason"`
			}
			if json.Unmarshal([]byte(trimmed), &resp) == nil && resp.Block {
				reason := strings.TrimSpace(resp.Reason)
				if reason == "" {
					reason = fmt.Sprintf("Extension %s stop hook requires additional verification before finishing.", hook.extName)
				}
				return reason
			}
		}
	}
	return ""
}

func (h *Hooks) UserPromptSubmit(ctx context.Context, ev UserPromptEvent) {
	if h == nil || len(h.userPromptSubmit) == 0 {
		return
	}
	ev.Event = "user_prompt_submit"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	h.fireNotification(ctx, h.userPromptSubmit, "user_prompt_submit", ev)
}

func (h *Hooks) SessionStart(ctx context.Context, ev SessionStartEvent) {
	if h == nil || len(h.sessionStart) == 0 {
		return
	}
	ev.Event = "session_start"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	h.fireNotification(ctx, h.sessionStart, "session_start", ev)
}

// ContextTransform runs pi-style non-destructive contextTransform hooks in sequence
// before each model request. Each hook receives {"instructions","messages",...} and
// may return JSON with optional "instructions", "appendInstructions", and/or "messages".
// Invalid output or subprocess failure logs a warning and fails open so the run continues.
func (h *Hooks) ContextTransform(ctx context.Context, ev ContextTransformEvent) (string, []agent.Message) {
	curInst := ev.Instructions
	curMsgs := ev.Messages
	if h == nil || len(h.contextTransform) == 0 {
		return curInst, curMsgs
	}
	ev.Event = "context_transform"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	for _, hook := range h.contextTransform {
		ev.Instructions = curInst
		ev.Messages = curMsgs
		raw, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		timeout := time.Duration(hook.spec.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		out, errOut, runErr := runSubprocess(ctx, h.workspace, hook.extDir, h.env, hook.sandbox, hook.spec.Command, hook.spec.Args, raw, timeout,
			"COBO_EXTENSION_NAME="+hook.extName, "COBO_HOOK_EVENT=context_transform")
		if runErr != nil {
			slog.Warn("extension contextTransform hook failed", "extension", hook.extName, "stderr", strings.TrimSpace(errOut), "error", runErr)
			continue
		}
		trimmed := strings.TrimSpace(out)
		if !strings.HasPrefix(trimmed, "{") {
			continue
		}
		var resp struct {
			Instructions       *string         `json:"instructions"`
			AppendInstructions string          `json:"appendInstructions"`
			Messages           []agent.Message `json:"messages"`
		}
		if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
			slog.Warn("invalid contextTransform hook JSON", "extension", hook.extName, "error", err)
			continue
		}
		if resp.Instructions != nil && strings.TrimSpace(*resp.Instructions) != "" {
			curInst = *resp.Instructions
		}
		if extra := strings.TrimSpace(resp.AppendInstructions); extra != "" {
			curInst += "\n\n" + extra
		}
		if resp.Messages != nil {
			curMsgs = resp.Messages
		}
	}
	return curInst, curMsgs
}

func (h *Hooks) OnCompaction(ctx context.Context, ev CompactionEvent) {
	if h == nil || len(h.compaction) == 0 {
		return
	}
	ev.Event = "on_compaction"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	h.fireNotification(ctx, h.compaction, "on_compaction", ev)
}

func (h *Hooks) OnRunFinish(ctx context.Context, ev RunFinishEvent) {
	if h == nil || len(h.runFinish) == 0 {
		return
	}
	ev.Event = "on_run_finish"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	h.fireNotification(ctx, h.runFinish, "on_run_finish", ev)
}

func (h *Hooks) fireNotification(ctx context.Context, hooks []boundHook, eventName string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	for _, hook := range hooks {
		timeout := time.Duration(hook.spec.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		_, errOut, runErr := runSubprocess(ctx, h.workspace, hook.extDir, h.env, hook.sandbox, hook.spec.Command, hook.spec.Args, raw, timeout,
			"COBO_EXTENSION_NAME="+hook.extName, "COBO_HOOK_EVENT="+eventName)
		if runErr != nil {
			slog.Warn("extension lifecycle hook failed", "extension", hook.extName, "event", eventName, "stderr", strings.TrimSpace(errOut), "error", runErr)
		}
	}
}
