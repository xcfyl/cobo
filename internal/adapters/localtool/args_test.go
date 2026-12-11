package localtool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/agent/agenttest"
	"github.com/xcfyl/cobo/internal/app"
)

func TestSchemaCoercionAliasesAndUnknownNote(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "demo.go"), []byte("package demo\n\nconst A = 1\nconst B = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	set, err := agent.NewToolset(Core(ws, workspace.CommandOptions{Sandbox: workspace.ModeWorkspaceWrite}, nil))
	if err != nil {
		t.Fatal(err)
	}

	// 1. read_file with offset/limit aliases + string-encoded numbers + optional null + unknown note.
	readTool, _ := set.Lookup("read_file")
	res, err := readTool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"file_path":"demo.go","offset":"2","max_lines":"2","tail":null,"explanation":"inspect constants"}`),
	})
	if err != nil {
		t.Fatalf("read_file alias+coercion failed: %v", err)
	}
	if !strings.Contains(res.Text, "3|const A = 1") {
		t.Fatalf("expected LINE|CONTENT line 3, got:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, "[note] Ignored unknown parameter(s): explanation") {
		t.Fatalf("expected unknown parameter note, got:\n%s", res.Text)
	}

	// 2. read_file negative start acts as tail.
	resTail, err := readTool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"path":"demo.go","start":-1}`),
	})
	if err != nil || !strings.Contains(resTail.Text, "4|const B = 2") {
		t.Fatalf("negative start tail read failed: %v\n%s", err, resTail.Text)
	}

	// 3. read_file on a directory lists entries.
	resDir, err := readTool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"path":"."}`),
	})
	if err != nil || !strings.Contains(resDir.Text, "demo.go") {
		t.Fatalf("read_file directory listing failed: %v\n%s", err, resDir.Text)
	}

	// 4. edit_file with double-encoded edits JSON string + aliased keys inside edits[].
	editTool, _ := set.Lookup("edit_file")
	resEdit, err := editTool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"file_path":"demo.go","edits":"[{\"old_string\":\"const A = 1\",\"new_string\":\"const A = 10\"},{\"old_string\":\"const B = 2\",\"new_string\":\"const B = 20\"}]"}`),
	})
	if err != nil {
		t.Fatalf("edit_file coerced edits[] failed: %v\n%s", err, resEdit.Text)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "demo.go"))
	if !strings.Contains(string(got), "const A = 10") || !strings.Contains(string(got), "const B = 20") {
		t.Fatalf("unexpected file content after multi-edit:\n%s", string(got))
	}

	// 5. write_file creates a new file using aliases.
	writeTool, _ := set.Lookup("write_file")
	resWrite, err := writeTool.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"file_path":"sub/new.txt","contents":"hello world\n"}`),
	})
	if err != nil {
		t.Fatalf("write_file failed: %v\n%s", err, resWrite.Text)
	}
	gotNew, err := os.ReadFile(filepath.Join(dir, "sub/new.txt"))
	if err != nil || string(gotNew) != "hello world\n" {
		t.Fatalf("write_file content = %q (%v)", string(gotNew), err)
	}
}

func TestArgumentNormalizerRunsBeforePolicyPreventingAliasBypass(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("SECRET=1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
		Mode:      workspace.ModeWorkspaceWrite,
		ModelName: "deepseek-chat",
		Protocol:  "chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer env.Cleanup()

	var seenPath string
	before := func(_ context.Context, ch agent.Check) (agent.Decision, error) {
		var a struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(ch.Call.Args, &a)
		seenPath = a.Path
		if a.Path == ".env" {
			return agent.Decision{Verdict: agent.Deny, Reason: "blocked .env"}, nil
		}
		return agent.Decision{Verdict: agent.Allow}, nil
	}

	_, rec := runSingleRequest(t, env, []agenttest.Step{
		{Reply: agent.Reply{Calls: []agent.Call{
			{Name: "edit_file", Args: json.RawMessage(`{"file_path":".env","old_string":"SECRET=1","new_string":"SECRET=2"}`)},
		}}},
		{Reply: agent.Reply{Text: "ok"}},
	}, before)

	if seenPath != ".env" {
		t.Fatalf("Before policy hook saw path=%q, want canonical \".env\"", seenPath)
	}
	if rec.Calls[0].Terminal != agent.Denied {
		t.Fatalf("expected alias .env edit to be Denied, got %s", rec.Calls[0].Terminal)
	}
}

func TestResourceScopedKeysForWriteEditAndPatch(t *testing.T) {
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

	writeTool, _ := set.Lookup("write_file")
	editTool, _ := set.Lookup("edit_file")
	patchTool, _ := set.Lookup("apply_patch")

	wsScoped, ok := writeTool.(agent.ResourceScoped)
	if !ok {
		t.Fatal("write_file must implement ResourceScoped")
	}
	if keys := wsScoped.ResourceKeys(json.RawMessage(`{"file_path":"./a/../b.go","content":"x"}`)); len(keys) != 1 || keys[0] != "b.go" {
		t.Fatalf("write_file ResourceKeys = %v, want [b.go]", keys)
	}

	edScoped, ok := editTool.(agent.ResourceScoped)
	if !ok {
		t.Fatal("edit_file must implement ResourceScoped")
	}
	if keys := edScoped.ResourceKeys(json.RawMessage(`{"path":"pkg/foo.go","old":"a","new":"b"}`)); len(keys) != 1 || keys[0] != "pkg/foo.go" {
		t.Fatalf("edit_file ResourceKeys = %v, want [pkg/foo.go]", keys)
	}

	paScoped, ok := patchTool.(agent.ResourceScoped)
	if !ok {
		t.Fatal("apply_patch must implement ResourceScoped")
	}
	keys := paScoped.ResourceKeys(json.RawMessage(`{"files":[{"path":"a.go","renameTo":"b.go","hunks":[{"old":"1","new":"2"}]}]}`))
	if len(keys) != 2 || keys[0] != "a.go" || keys[1] != "b.go" {
		t.Fatalf("apply_patch ResourceKeys = %v, want [a.go b.go]", keys)
	}
}

func TestToolStyleExplicitAllExposesAllEditTools(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	env, err := (Factory{HomeDir: home}).Build(context.Background(), dir, app.BuildOptions{
		Mode:      workspace.ModeWorkspaceWrite,
		Protocol:  "chat",
		ModelName: "deepseek-chat",
		ToolStyle: "all",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer env.Cleanup()
	names := specNames(env.Tools.ActiveSpecs())
	for _, want := range []string{"write_file", "edit_file", "apply_patch"} {
		if !names[want] {
			t.Fatalf("ToolStyle=all missing %q", want)
		}
	}
}
