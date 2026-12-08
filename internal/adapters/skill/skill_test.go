package skill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cobo.local/agent/internal/agent"
)

func TestCrossEcosystemSymlinkFrontmatterAndManage(t *testing.T) {
	ws := t.TempDir()
	globalDir := t.TempDir()
	external := t.TempDir()

	// Create a symlinked skill under .claude/skills/deploy
	realSkill := filepath.Join(external, "deploy")
	if err := os.MkdirAll(filepath.Join(realSkill, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---  \nname: deploy\ndescription: Deploy release artifacts\nallowed-tools: shell, read_file\ncontext: fork\n---\nDeploy target: $ARGUMENTS\n"
	if err := os.WriteFile(filepath.Join(realSkill, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realSkill, "references", "checklist.md"), []byte("1. Run tests\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeSkills := filepath.Join(ws, ".claude", "skills")
	if err := os.MkdirAll(claudeSkills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realSkill, filepath.Join(claudeSkills, "deploy")); err != nil {
		t.Fatal(err)
	}

	// Hidden from model auto-invocation skill under .agents/skills/manual-only
	manualDir := filepath.Join(ws, ".agents", "skills", "manual-only")
	if err := os.MkdirAll(manualDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manualDir, "SKILL.md"), []byte("---\nname: manual-only\ndescription: Manual workflow\ndisable-model-invocation: true\n---\nDo manual thing."), 0o644); err != nil {
		t.Fatal(err)
	}

	b := LoadWithOptions(LoadOptions{WorkspaceDir: ws, GlobalSkillsDir: globalDir})
	defer b.Cleanup()
	if b.Tool == nil {
		t.Fatal("expected read_skill tool")
	}
	if !strings.Contains(b.Instructions, "deploy [context:fork]: Deploy release artifacts") {
		t.Fatalf("missing symlinked .claude/skills/deploy in index:\n%s", b.Instructions)
	}
	if strings.Contains(b.Instructions, "manual-only") {
		t.Fatalf("disable-model-invocation skill leaked into index:\n%s", b.Instructions)
	}

	// listFiles works through symlinked skill root
	res, err := b.Tool.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{"name":"deploy","listFiles":true}`)})
	if err != nil || !strings.Contains(res.Text, "references/checklist.md") {
		t.Fatalf("listFiles failed: %q %v", res.Text, err)
	}

	// ExpandInvocation substitutes $ARGUMENTS
	var deployEntry Entry
	for _, e := range b.Entries {
		if e.Meta.Name == "deploy" {
			deployEntry = e
		}
	}
	expanded, err := ExpandInvocation(deployEntry, "prod-us")
	if err != nil || !strings.Contains(expanded, "Deploy target: prod-us") {
		t.Fatalf("expand failed: %q %v", expanded, err)
	}

	// skill_manage create + patch
	mgr := NewManageTool(ws, globalDir)
	if _, err := mgr.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"create","scope":"project","name":"triage","description":"Triage flaky tests","body":"Step 1: reproduce with -count=5"}`),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Run(context.Background(), agent.Invocation{
		Args: json.RawMessage(`{"action":"patch","scope":"project","name":"triage","old":"-count=5","new":"-race -count=10"}`),
	}); err != nil {
		t.Fatal(err)
	}
	patched, err := os.ReadFile(filepath.Join(ws, ".cobo", "skills", "triage", "SKILL.md"))
	if err != nil || !strings.Contains(string(patched), "-race -count=10") {
		t.Fatalf("unexpected patched content: %q (%v)", string(patched), err)
	}
}
