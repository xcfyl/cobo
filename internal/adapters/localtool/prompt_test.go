package localtool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
	"github.com/xcfyl/cobo/internal/app"
)

func specNames(specs []agent.Spec) map[string]bool {
	out := make(map[string]bool, len(specs))
	for _, sp := range specs {
		out[sp.Name] = true
	}
	return out
}

func runSingleRequest(t *testing.T, env app.Environment, steps []agenttest.Step, before agent.BeforeToolCall) (*agenttest.Model, *agenttest.Recorder) {
	t.Helper()
	mdl := &agenttest.Model{Steps: steps}
	rec := agenttest.NewRecorder(agent.Message{Role: "user", Text: "inspect"})
	loop := agent.Loop{
		Model:    mdl,
		Tools:    env.Tools,
		Recorder: rec,
		Before:   before,
		Config: agent.Config{
			Instructions:     env.Instructions,
			ToolInstructions: env.ToolInstructions,
			Window:           32000,
			Output:           2000,
			MaxTurns:         8,
		},
	}
	out, err := loop.Run(context.Background(), rec.State(env.Tools.Digests()))
	if err != nil || out.Kind != agent.Finished {
		t.Fatalf("loop.Run = %+v, %v", out, err)
	}
	return mdl, rec
}

func TestPromptMatchesActiveSpecsAcrossModesDisabledAndActivation(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()

	t.Run("normal workspace-write and deferred activation", func(t *testing.T) {
		env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
			Mode:              workspace.ModeWorkspaceWrite,
			Protocol:          "chat",
			ModelName:         "deepseek-flash",
			Profiles:          []string{"p1 (Fast: deepseek-flash)"},
			MemoryEnabled:     true,
			DeferBuiltinTools: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer env.Cleanup()

		mdl, _ := runSingleRequest(t, env, []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{{Name: "search_tools", Args: json.RawMessage(`{"query":"memory"}`)}}}},
			{Reply: agent.Reply{Text: "done"}},
		}, nil)

		if len(mdl.Requests) != 2 {
			t.Fatalf("expected 2 requests, got %d", len(mdl.Requests))
		}
		req1 := mdl.Requests[0]
		names1 := specNames(req1.Specs)
		for _, want := range []string{"read_file", "write_file", "edit_file", "shell", "glob", "search", "search_tools"} {
			if !names1[want] {
				t.Fatalf("turn 1 missing active spec %q", want)
			}
		}
		if names1["apply_patch"] {
			t.Fatal("turn 1 for DeepSeek should hide apply_patch under edit ToolStyle")
		}
		if names1["memory"] {
			t.Fatal("turn 1 should keep memory deferred")
		}
		if strings.Contains(req1.System, "apply_patch") {
			t.Fatalf("turn 1 prompt leaked hidden apply_patch:\n%s", req1.System)
		}
		if !strings.Contains(req1.System, "Use write_file to create a new file") {
			t.Fatalf("expected write_file guidance in turn 1:\n%s", req1.System)
		}
		if !strings.Contains(req1.System, "Use edit_file to modify existing files") {
			t.Fatalf("expected edit_file guidance in turn 1:\n%s", req1.System)
		}
		if strings.Contains(req1.System, "Use memory for durable project conventions") {
			t.Fatalf("turn 1 should not emit active memory rule while deferred:\n%s", req1.System)
		}
		if !strings.Contains(req1.System, "search_tools(query=...)") || !strings.Contains(req1.System, "memory") {
			t.Fatalf("turn 1 should list deferred memory behind search_tools:\n%s", req1.System)
		}
		if strings.Contains(req1.System, "profileId") || strings.Contains(req1.System, "p1 (Fast:") {
			t.Fatalf("turn 1 leaked subagent profiles without run_subagent registered:\n%s", req1.System)
		}

		req2 := mdl.Requests[1]
		if !specNames(req2.Specs)["memory"] {
			t.Fatal("turn 2 should expose activated memory spec")
		}
		if !strings.Contains(req2.System, "Use memory for durable project conventions") {
			t.Fatalf("turn 2 missing active memory guidance:\n%s", req2.System)
		}
		for _, line := range strings.Split(req2.System, "\n") {
			if strings.Contains(line, "search_tools(query=...)") && strings.Contains(line, "memory") {
				t.Fatalf("turn 2 still listed activated memory as deferred: %s", line)
			}
		}
	})

	t.Run("profiles shown only when run_subagent is registered", func(t *testing.T) {
		env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
			Mode:      workspace.ModeWorkspaceWrite,
			Protocol:  "responses",
			ModelName: "gpt-5-codex",
			Profiles:  []string{"p1 (Fast: deepseek-flash)"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer env.Cleanup()
		if err := env.Tools.Add(&agenttest.Tool{ToolSpec: agent.Spec{Name: "run_subagent", Effect: agent.External}}); err != nil {
			t.Fatal(err)
		}
		mdl, _ := runSingleRequest(t, env, []agenttest.Step{{Reply: agent.Reply{Text: "ok"}}}, nil)
		names := specNames(mdl.Requests[0].Specs)
		if !names["apply_patch"] {
			t.Fatalf("gpt-5-codex should expose apply_patch")
		}
		for _, hidden := range []string{"edit_file", "write_file"} {
			if names[hidden] {
				t.Fatalf("gpt-5-codex should hide %q under patch ToolStyle", hidden)
			}
			if strings.Contains(mdl.Requests[0].System, hidden) {
				t.Fatalf("gpt-5-codex prompt leaked hidden %q:\n%s", hidden, mdl.Requests[0].System)
			}
		}
		sys := mdl.Requests[0].System
		if !strings.Contains(sys, "Available profileId values: p1 (Fast: deepseek-flash)") {
			t.Fatalf("expected profileId list when run_subagent is active:\n%s", sys)
		}
		if !strings.Contains(sys, "Use apply_patch for coordinated edits") {
			t.Fatalf("expected apply_patch guidance for gpt-5-codex:\n%s", sys)
		}
	})

	t.Run("disabled edit tools removed from specs and prompt", func(t *testing.T) {
		env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
			Mode:     workspace.ModeWorkspaceWrite,
			Disabled: []string{"write_file", "edit_file", "apply_patch"},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer env.Cleanup()

		mdl, _ := runSingleRequest(t, env, []agenttest.Step{{Reply: agent.Reply{Text: "ok"}}}, nil)
		names := specNames(mdl.Requests[0].Specs)
		for _, gone := range []string{"write_file", "edit_file", "apply_patch"} {
			if names[gone] {
				t.Fatalf("disabled tool %q still in model specs", gone)
			}
			if _, ok := env.Tools.Lookup(gone); ok {
				t.Fatalf("disabled tool %q still in Lookup", gone)
			}
			if strings.Contains(mdl.Requests[0].System, gone) {
				t.Fatalf("disabled tool %q still referenced in prompt:\n%s", gone, mdl.Requests[0].System)
			}
		}
	})

	t.Run("read-only hides write tools from specs, search_tools, and prompt while preserving lookup and digests", func(t *testing.T) {
		env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
			Mode:              workspace.ModeReadOnly,
			DeferBuiltinTools: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer env.Cleanup()

		before := func(_ context.Context, ch agent.Check) (agent.Decision, error) {
			if ch.Spec.Effect == agent.Writes {
				return agent.Decision{Verdict: agent.Deny, Reason: "read-only mode"}, nil
			}
			return agent.Decision{Verdict: agent.Allow}, nil
		}
		mdl, rec := runSingleRequest(t, env, []agenttest.Step{
			{Reply: agent.Reply{Calls: []agent.Call{
				{Name: "search_tools", Args: json.RawMessage(`{"query":"*"}`)},
				{Name: "edit_file", Args: json.RawMessage(`{"path":"x.txt","create":true,"new":"hi"}`)},
			}}},
			{Reply: agent.Reply{Text: "plan ready"}},
		}, before)

		names := specNames(mdl.Requests[0].Specs)
		for _, hidden := range []string{"write_file", "edit_file", "apply_patch", "skill_manage"} {
			if names[hidden] {
				t.Fatalf("read-only exposed write tool %q", hidden)
			}
			if strings.Contains(mdl.Requests[0].System, hidden) {
				t.Fatalf("read-only prompt mentioned write tool %q:\n%s", hidden, mdl.Requests[0].System)
			}
			if _, ok := env.Tools.Lookup(hidden); !ok {
				t.Fatalf("read-only should retain %q in Lookup for policy/recovery", hidden)
			}
			if env.Tools.Digests()[hidden] == "" {
				t.Fatalf("read-only should retain digest for %q", hidden)
			}
		}
		if strings.Contains(rec.Entries[2].Text, "skill_manage") {
			t.Fatalf("search_tools in read-only leaked write tool skill_manage: %s", rec.Entries[2].Text)
		}
		if rec.Calls[1].Terminal != agent.Denied {
			t.Fatalf("hallucinated edit_file in read-only expected Denied, got %s", rec.Calls[1].Terminal)
		}
		if !strings.Contains(mdl.Requests[0].System, "Filesystem writes are blocked in read-only mode.") {
			t.Fatalf("expected read-only shell guidance:\n%s", mdl.Requests[0].System)
		}
	})

	t.Run("subagent Restrict hides disallowed tools and updates prompt", func(t *testing.T) {
		env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
			Mode:              workspace.ModeReadOnly,
			DeferBuiltinTools: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer env.Cleanup()
		env.Tools.Restrict(func(sp agent.Spec) bool {
			return sp.Name == "read_file" || sp.Name == "search"
		})
		mdl, _ := runSingleRequest(t, env, []agenttest.Step{{Reply: agent.Reply{Text: "done"}}}, nil)
		sys := mdl.Requests[0].System
		for _, absent := range []string{"glob", "list_files", "shell", "edit_file", "apply_patch", "search_tools"} {
			if strings.Contains(sys, "## Tool use") && strings.Contains(strings.Split(sys, "## Tool use")[1], absent) {
				t.Fatalf("restricted subagent prompt mentioned %q:\n%s", absent, sys)
			}
		}
		if !strings.Contains(sys, "read_file") || !strings.Contains(sys, "search") {
			t.Fatalf("restricted subagent prompt missing allowed tools:\n%s", sys)
		}
	})
}

func TestEditWriteAndPatchArgumentValidation(t *testing.T) {
	dir := t.TempDir()
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	set, err := agent.NewToolset(Core(ws, workspace.CommandOptions{Sandbox: workspace.ModeWorkspaceWrite}, nil))
	if err != nil {
		t.Fatal(err)
	}

	writeTool, ok := set.Lookup("write_file")
	if !ok {
		t.Fatal("missing write_file tool")
	}
	writeVal, ok := writeTool.(agent.ArgumentValidator)
	if !ok {
		t.Fatal("write_file does not implement ArgumentValidator")
	}
	for _, tc := range []struct {
		name    string
		args    string
		wantErr string
	}{
		{name: "valid write", args: `{"path":"a.go","content":"package a\n"}`},
		{name: "valid empty write", args: `{"path":"a.go","content":""}`},
		{name: "aliases accepted", args: `{"file_path":"a.go","contents":"hi"}`},
		{name: "missing path", args: `{"content":"hi"}`, wantErr: "path is required"},
		{name: "missing content", args: `{"path":"a.go"}`, wantErr: "content is required"},
		{name: "append rejected", args: `{"path":"a.go","content":"hi","append":true}`, wantErr: `unsupported parameter "append"`},
	} {
		t.Run("write/"+tc.name, func(t *testing.T) {
			err := writeVal.ValidateArgs(json.RawMessage(tc.args))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	editTool, _ := set.Lookup("edit_file")
	patchTool, _ := set.Lookup("apply_patch")

	editVal, ok := editTool.(agent.ArgumentValidator)
	if !ok {
		t.Fatal("edit_file does not implement ArgumentValidator")
	}
	editCases := []struct {
		name    string
		args    string
		wantErr string
	}{
		{name: "aliases normalized for replace", args: `{"file_path":"a.go","old_string":"a","new_string":"b"}`},
		{name: "aliases normalized for legacy create", args: `{"path":"a.go","create":true,"content":"hi"}`},
		{name: "edits array valid", args: `{"path":"a.go","edits":[{"old":"a","new":"b"},{"old":"c","new":"d"}]}`},
		{name: "single object edits coerced to array", args: `{"path":"a.go","edits":{"old_string":"a","new_string":"b"}}`},
		{name: "edits cannot combine with old", args: `{"path":"a.go","old":"x","edits":[{"old":"a","new":"b"}]}`, wantErr: "cannot be combined"},
		{name: "edits empty old rejected", args: `{"path":"a.go","edits":[{"old":"","new":"b"}]}`, wantErr: "edits[0].old must be non-empty"},
		{name: "missing new", args: `{"path":"a.go","old":"x"}`, wantErr: "new is required"},
		{name: "create and overwrite mutually exclusive", args: `{"path":"a.go","create":true,"overwrite":true,"new":"x"}`, wantErr: "cannot both be true"},
		{name: "create with old rejected", args: `{"path":"a.go","create":true,"old":"x","new":"y"}`, wantErr: "create does not accept old"},
		{name: "overwrite with old rejected", args: `{"path":"a.go","overwrite":true,"old":"x","new":"y"}`, wantErr: "overwrite does not accept old"},
		{name: "create with replaceAll rejected", args: `{"path":"a.go","create":true,"replaceAll":true,"new":"y"}`, wantErr: "replaceAll only applies"},
		{name: "replace missing old", args: `{"path":"a.go","new":"y"}`, wantErr: "old is required"},
		{name: "dry_run rejected", args: `{"path":"a.go","old":"a","new":"b","dry_run":true}`, wantErr: `unsupported parameter "dry_run"`},
		{name: "trailing json rejected", args: `{"path":"a.go","create":true,"new":""} extra`, wantErr: "trailing content"},
		{name: "valid empty create", args: `{"path":"a.go","create":true,"new":""}`},
		{name: "valid replace with empty new", args: `{"path":"a.go","old":"drop","new":""}`},
	}
	for _, tc := range editCases {
		t.Run("edit/"+tc.name, func(t *testing.T) {
			err := editVal.ValidateArgs(json.RawMessage(tc.args))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	patchVal, ok := patchTool.(agent.ArgumentValidator)
	if !ok {
		t.Fatal("apply_patch does not implement ArgumentValidator")
	}
	patchCases := []struct {
		name    string
		args    string
		wantErr string
	}{
		{name: "neither patch nor files", args: `{}`, wantErr: "provide exactly one"},
		{name: "both patch and files", args: `{"patch":"*** Begin Patch\n*** End Patch","files":[{"path":"a.txt","delete":true}]}`, wantErr: "provide exactly one"},
		{name: "diff alias normalized to patch", args: `{"diff":"*** Begin Patch\n*** Add File: a.txt\n+hello\n*** End Patch"}`},
		{name: "malformed unified patch caught pre-approval", args: `{"patch":"not a patch"}`, wantErr: "*** Begin Patch"},
		{name: "duplicate target caught pre-approval", args: `{"files":[{"path":"a.txt","delete":true},{"path":"a.txt","delete":true}]}`, wantErr: "duplicate target"},
		{name: "empty hunks caught pre-approval", args: `{"files":[{"path":"a.txt"}]}`, wantErr: "supply one or more hunks"},
		{name: "empty hunk old caught pre-approval", args: `{"files":[{"path":"a.txt","hunks":[{"old":"","new":"x"}]}]}`, wantErr: "non-empty old text"},
		{name: "valid files patch", args: `{"files":[{"path":"a.txt","hunks":[{"old":"a","new":"b"}]}]}`},
		{name: "valid unified patch", args: `{"patch":"*** Begin Patch\n*** Add File: a.txt\n+hello\n*** End Patch"}`},
	}
	for _, tc := range patchCases {
		t.Run("patch/"+tc.name, func(t *testing.T) {
			err := patchVal.ValidateArgs(json.RawMessage(tc.args))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
