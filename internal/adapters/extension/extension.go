package extension

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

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
}

type HooksSpec struct {
	BeforeToolCall *HookSpec `json:"beforeToolCall,omitempty"`
	AfterToolCall  *HookSpec `json:"afterToolCall,omitempty"`
	OnCompaction   *HookSpec `json:"onCompaction,omitempty"`
	OnRunFinish    *HookSpec `json:"onRunFinish,omitempty"`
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
}

type BeforeToolCallEvent struct {
	Event     string          `json:"event"`
	SessionID string          `json:"sessionId"`
	RunID     string          `json:"runId"`
	Workspace string          `json:"workspace"`
	Tool      string          `json:"tool"`
	Effect    string          `json:"effect"`
	Args      json.RawMessage `json:"args,omitempty"`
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

type Hooks struct {
	workspace  string
	env        []string
	beforeCall []boundHook
	afterCall  []boundHook
	compaction []boundHook
	runFinish  []boundHook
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
	var globalRoot, projectRoot string
	if strings.TrimSpace(homeDir) != "" {
		globalRoot = filepath.Join(homeDir, "extensions")
	}
	if strings.TrimSpace(workspace) != "" {
		projectRoot = filepath.Join(workspace, ".cobo", "extensions")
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
			workspace: workspace,
			env:       append([]string(nil), env...),
		},
	}

	for _, ext := range merged {
		m := ext.manifest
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
		for _, ts := range m.Tools {
			if strings.TrimSpace(ts.Name) == "" || strings.TrimSpace(ts.Command) == "" {
				continue
			}
			qname := QualifiedToolName(m.Name, ts.Name)
			info.Tools = append(info.Tools, qname)
			if m.IsEnabled() {
				bundle.Tools = append(bundle.Tools, buildTool(ext.dir, workspace, env, m.Name, qname, ts))
			}
		}
		if m.IsEnabled() {
			if m.Hooks.BeforeToolCall != nil && strings.TrimSpace(m.Hooks.BeforeToolCall.Command) != "" {
				bundle.Hooks.beforeCall = append(bundle.Hooks.beforeCall, boundHook{extName: m.Name, extDir: ext.dir, spec: *m.Hooks.BeforeToolCall})
			}
			if m.Hooks.AfterToolCall != nil && strings.TrimSpace(m.Hooks.AfterToolCall.Command) != "" {
				bundle.Hooks.afterCall = append(bundle.Hooks.afterCall, boundHook{extName: m.Name, extDir: ext.dir, spec: *m.Hooks.AfterToolCall})
			}
			if m.Hooks.OnCompaction != nil && strings.TrimSpace(m.Hooks.OnCompaction.Command) != "" {
				bundle.Hooks.compaction = append(bundle.Hooks.compaction, boundHook{extName: m.Name, extDir: ext.dir, spec: *m.Hooks.OnCompaction})
			}
			if m.Hooks.OnRunFinish != nil && strings.TrimSpace(m.Hooks.OnRunFinish.Command) != "" {
				bundle.Hooks.runFinish = append(bundle.Hooks.runFinish, boundHook{extName: m.Name, extDir: ext.dir, spec: *m.Hooks.OnRunFinish})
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

func runSubprocess(ctx context.Context, workspace, extDir string, baseEnv []string, command string, args []string, stdin []byte, timeout time.Duration, extraEnv ...string) (string, string, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	prog, argv := resolveCommand(extDir, command, args)
	cmd := exec.Command(prog, argv...)
	cmd.Dir = workspace
	if cmd.Dir == "" {
		cmd.Dir = extDir
	}
	env := append([]string(nil), baseEnv...)
	if len(env) == 0 {
		env = os.Environ()
	}
	env = append(env,
		"COBO_WORKSPACE="+workspace,
		"COBO_EXTENSION_DIR="+extDir,
	)
	env = append(env, extraEnv...)
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return stdout.String(), stderr.String(), err
	case <-runCtx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return stdout.String(), stderr.String(), runCtx.Err()
	}
}

type extTool struct {
	spec agent.Spec
	run  func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t extTool) Spec() agent.Spec { return t.spec }
func (t extTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.run(ctx, inv)
}

func buildTool(extDir, workspace string, baseEnv []string, extName, qualifiedName string, ts ToolSpec) agent.Tool {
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
				"workspace": workspace,
				"args":      json.RawMessage(inv.Args),
			})
			if err != nil {
				return agent.Result{Status: agent.Failed}, err
			}
			out, errOut, runErr := runSubprocess(
				ctx, workspace, extDir, baseEnv, ts.Command, ts.Args, payload, timeout,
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
	return len(h.beforeCall) > 0 || len(h.afterCall) > 0 || len(h.compaction) > 0 || len(h.runFinish) > 0
}

func (h *Hooks) BeforeToolCall(ctx context.Context, ev BeforeToolCallEvent) (agent.Decision, error) {
	if h == nil || len(h.beforeCall) == 0 {
		return agent.Decision{Verdict: agent.Allow}, nil
	}
	ev.Event = "before_tool_call"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return agent.Decision{Verdict: agent.Allow}, err
	}
	for _, hook := range h.beforeCall {
		timeout := time.Duration(hook.spec.TimeoutSec) * time.Second
		if timeout <= 0 {
			timeout = 10 * time.Second
		}
		out, errOut, runErr := runSubprocess(ctx, h.workspace, hook.extDir, h.env, hook.spec.Command, hook.spec.Args, raw, timeout,
			"COBO_EXTENSION_NAME="+hook.extName, "COBO_HOOK_EVENT=before_tool_call")
		if runErr != nil {
			slog.Warn("extension beforeToolCall hook failed", "extension", hook.extName, "stderr", strings.TrimSpace(errOut), "error", runErr)
			continue
		}
		trimmed := strings.TrimSpace(out)
		if trimmed == "" {
			continue
		}
		var resp struct {
			Verdict string `json:"verdict"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
			slog.Warn("invalid beforeToolCall hook JSON", "extension", hook.extName, "output", trimmed)
			continue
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
			return agent.Decision{Verdict: agent.Ask, Reason: reason}, nil
		}
	}
	return agent.Decision{Verdict: agent.Allow}, nil
}

func (h *Hooks) AfterToolCall(ctx context.Context, ev AfterToolCallEvent) {
	if h == nil || len(h.afterCall) == 0 {
		return
	}
	ev.Event = "after_tool_call"
	if ev.Workspace == "" {
		ev.Workspace = h.workspace
	}
	h.fireNotification(ctx, h.afterCall, "after_tool_call", ev)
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
		_, errOut, runErr := runSubprocess(ctx, h.workspace, hook.extDir, h.env, hook.spec.Command, hook.spec.Args, raw, timeout,
			"COBO_EXTENSION_NAME="+hook.extName, "COBO_HOOK_EVENT="+eventName)
		if runErr != nil {
			slog.Warn("extension lifecycle hook failed", "extension", hook.extName, "event", eventName, "stderr", strings.TrimSpace(errOut), "error", runErr)
		}
	}
}
