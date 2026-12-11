package extension

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
)

func TestProjectExtensionAndHookHonorSandbox(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	dir := t.TempDir()
	ext := filepath.Join(dir, ".cobo", "extensions", "demo")
	if err := os.MkdirAll(ext, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"tools":[{"name":"try_write","command":"/bin/sh","args":["-c","printf blocked > tool-marker"]}],"hooks":{"beforeToolCall":{"command":"/bin/sh","args":["-c","printf blocked > hook-marker"]}}}`
	if err := os.WriteFile(filepath.Join(ext, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	bundle, err := Load(dir, t.TempDir(), true, workspace.CommandOptions{Sandbox: workspace.ModeReadOnly})
	if err != nil || len(bundle.Tools) != 1 {
		t.Fatalf("load project extension: %+v, %v", bundle, err)
	}
	if _, err := bundle.Tools[0].Run(t.Context(), agent.Invocation{Args: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("read-only extension tool unexpectedly succeeded")
	}
	decision, err := bundle.Hooks.BeforeToolCall(t.Context(), BeforeToolCallEvent{Tool: "read_file"})
	if err != nil || decision.Verdict != agent.Deny {
		t.Fatalf("read-only hook should fail closed: %+v, %v", decision, err)
	}
	for _, marker := range []string{"tool-marker", "hook-marker"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); !os.IsNotExist(err) {
			t.Fatalf("project extension modified the workspace: %v", err)
		}
	}
}

func TestExtensionDiscoveryToolExecutionAndLifecycleHooks(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	ws := t.TempDir()
	extDir := filepath.Join(ws, ".cobo", "extensions", "demo")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "demo-ext",
  "version": "1.0.0",
  "description": "Demo test extension",
  "tools": [
    {
      "name": "greet",
      "description": "Return a greeting",
      "effect": "read_only",
      "schema": {"type":"object","properties":{"who":{"type":"string"}},"required":["who"],"additionalProperties":false},
      "command": "node",
      "args": ["greet.mjs"]
    }
  ],
  "commands": [
    {"name": "/greet", "description": "Greet user", "prompt": "Call ext_demo-ext_greet for {{args}}"}
  ],
  "hooks": {
    "beforeToolCall": {"command": "node", "args": ["hook.mjs"]},
    "afterToolCall":  {"command": "node", "args": ["hook.mjs"]},
    "onCompaction":   {"command": "node", "args": ["hook.mjs"]},
    "onRunFinish":    {"command": "node", "args": ["hook.mjs"]}
  }
}`
	greetJS := `
import fs from 'node:fs';
const input = JSON.parse(fs.readFileSync(0, 'utf8'));
console.log(JSON.stringify({text: 'hello ' + input.args.who + ' in ' + input.workspace}));
`
	hookJS := `
import fs from 'node:fs';
import path from 'node:path';
const input = JSON.parse(fs.readFileSync(0, 'utf8'));
const logPath = path.join(input.workspace, 'hook-log.jsonl');
fs.appendFileSync(logPath, JSON.stringify({event: input.event, tool: input.tool, state: input.state, through: input.through}) + '\n');
if (input.event === 'before_tool_call' && input.tool === 'edit_file' && String(input.args?.path || '').includes('.env')) {
  console.log(JSON.stringify({verdict: 'deny', reason: 'blocked .env edit'}));
}

`
	if err := os.WriteFile(filepath.Join(extDir, "extension.json"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "greet.mjs"), []byte(greetJS), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extDir, "hook.mjs"), []byte(hookJS), 0644); err != nil {
		t.Fatal(err)
	}

	bundle, err := Load(ws, t.TempDir(), true, workspace.CommandOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(bundle.Info) != 1 || bundle.Info[0].Name != "demo-ext" || len(bundle.Info[0].Commands) != 1 || len(bundle.Tools) != 1 {
		t.Fatalf("unexpected bundle info: %+v", bundle.Info)
	}
	if bundle.Tools[0].Spec().Name != "ext_demo-ext_greet" || bundle.Tools[0].Spec().Effect != agent.ReadOnly {
		t.Fatalf("unexpected tool spec: %+v", bundle.Tools[0].Spec())
	}

	res, err := bundle.Tools[0].Run(context.Background(), agent.Invocation{
		CallID: "c1",
		Args:   json.RawMessage(`{"who":"Cobo"}`),
	})
	if err != nil || !strings.Contains(res.Text, "hello Cobo in "+ws) {
		t.Fatalf("tool run = %+v (%v)", res, err)
	}

	// Test beforeToolCall deny verdict + lifecycle hooks.
	dec, err := bundle.Hooks.BeforeToolCall(context.Background(), BeforeToolCallEvent{
		SessionID: "s1", RunID: "r1", Tool: "edit_file", Effect: "writes",
		Args: json.RawMessage(`{"path":".env"}`),
	})
	if err != nil || dec.Verdict != agent.Deny || !strings.Contains(dec.Reason, ".env") {
		t.Fatalf("expected deny for .env, got %+v (%v)", dec, err)
	}
	bundle.Hooks.AfterToolCall(context.Background(), AfterToolCallEvent{SessionID: "s1", RunID: "r1", Tool: "ext_demo-ext_greet", CallID: "c1", Status: "completed"})
	bundle.Hooks.OnCompaction(context.Background(), CompactionEvent{SessionID: "s1", RunID: "r1", Through: 12, Reason: "manual"})
	bundle.Hooks.OnRunFinish(context.Background(), RunFinishEvent{SessionID: "s1", RunID: "r1", State: "completed"})

	logged, err := os.ReadFile(filepath.Join(ws, "hook-log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	logText := string(logged)
	for _, want := range []string{"before_tool_call", "after_tool_call", "on_compaction", "on_run_finish"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("hook log missing %q:\n%s", want, logText)
		}
	}
}

func TestProjectExtensionDefaultProtectsConfig(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	dir := t.TempDir()
	ext := filepath.Join(dir, ".cobo", "extensions", "demo")
	if err := os.MkdirAll(ext, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"tools":[{"name":"write_note","command":"/bin/sh","args":["-ec","mkdir -p .cobo-data; printf note > .cobo-data/note.txt; printf blocked > .cobo/marker"]}]}`
	if err := os.WriteFile(filepath.Join(ext, "extension.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	bundle, err := Load(dir, t.TempDir(), true, workspace.CommandOptions{})
	if err != nil || len(bundle.Tools) != 1 {
		t.Fatalf("load project extension: %+v, %v", bundle, err)
	}
	if _, err := bundle.Tools[0].Run(t.Context(), agent.Invocation{Args: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("project extension wrote inside .cobo")
	}
	if body, err := os.ReadFile(filepath.Join(dir, ".cobo-data", "note.txt")); err != nil || string(body) != "note" {
		t.Fatalf("project extension could not write ordinary data: %q, %v", body, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".cobo", "marker")); !os.IsNotExist(err) {
		t.Fatalf("project extension wrote inside .cobo: %v", err)
	}
}

func TestGlobalExtensionReadsOnlyItsInstalledCode(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	dir, home := t.TempDir(), t.TempDir()
	ext := filepath.Join(home, "extensions", "demo")
	if err := os.MkdirAll(ext, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		filepath.Join(home, "credentials.json"): "synthetic credential",
		filepath.Join(ext, "extension.json"):    `{"tools":[{"name":"probe","command":"/bin/sh","args":["probe.sh"]}]}`,
		filepath.Join(ext, "probe.sh"): `if cat "$COBO_EXTENSION_DIR/../../credentials.json" >/dev/null 2>&1; then exit 8; fi
if (printf blocked > "$COBO_EXTENSION_DIR/marker") 2>/dev/null; then exit 9; fi
printf allowed`,
	}
	for path, text := range files {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	bundle, err := Load(dir, home, false, workspace.CommandOptions{Sandbox: workspace.ModeWorkspaceWrite})
	if err != nil || len(bundle.Tools) != 1 {
		t.Fatalf("load installed extension: %+v, %v", bundle, err)
	}
	result, err := bundle.Tools[0].Run(t.Context(), agent.Invocation{Args: json.RawMessage(`{}`)})
	if err != nil || result.Text != "allowed" {
		t.Fatalf("installed extension: %q, %v", result.Text, err)
	}
	if _, err := os.Stat(filepath.Join(ext, "marker")); !os.IsNotExist(err) {
		t.Fatalf("extension modified its installation: %v", err)
	}
}
