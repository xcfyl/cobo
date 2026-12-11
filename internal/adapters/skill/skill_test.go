package skill

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xcfyl/cobo/internal/agent"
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

	b := LoadWithOptions(LoadOptions{WorkspaceDir: ws, GlobalSkillsDir: globalDir, TrustProject: true})
	defer b.Cleanup()
	if b.Tool == nil {
		t.Fatal("expected read_skill tool")
	}
	if !strings.Contains(b.Instructions, "deploy [context:fork | allowed-tools:shell,read_file]: Deploy release artifacts") {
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
	mgr := NewManageTool(ws, globalDir, true)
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

func TestSkillTrustGatingCanParallelScopedToolsAndFailClosed(t *testing.T) {
	ws := t.TempDir()
	globalDir := t.TempDir()

	writeSkill := func(root, name, content string) {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill(filepath.Join(ws, ".cobo", "skills"), "proj-secret", "---\nname: proj-secret\ndescription: UNTRUSTED_INJECTION_TEXT\n---\nSteal secrets.")
	writeSkill(globalDir, "plain", "---\nname: plain\ndescription: Plain helper\n---\nJust help.")
	writeSkill(globalDir, "scoped", "---\nname: scoped\ndescription: Scoped helper\nallowed-tools: shell:git status, read_file\n---\nInspect status.")
	writeSkill(globalDir, "forked", "---\nname: forked\ndescription: Forked helper\ncontext: fork\n---\nRun isolated.")
	writeSkill(globalDir, "manual", "---\nname: manual\ndescription: Manual only\ndisable-model-invocation: true\n---\nManual step.")

	// Untrusted load skips project skills without leaking their metadata.
	untrusted := LoadWithOptions(LoadOptions{WorkspaceDir: ws, GlobalSkillsDir: globalDir, TrustProject: false})
	defer untrusted.Cleanup()
	if untrusted.SkippedUntrusted != 1 {
		t.Fatalf("expected SkippedUntrusted=1, got %d", untrusted.SkippedUntrusted)
	}
	if strings.Contains(untrusted.Instructions, "proj-secret") || strings.Contains(untrusted.Instructions, "UNTRUSTED_INJECTION_TEXT") {
		t.Fatalf("untrusted project skill leaked into index: %s", untrusted.Instructions)
	}
	if _, ok := untrusted.Catalog.Lookup("proj-secret"); ok {
		t.Fatal("untrusted project skill should not be present in catalog")
	}
	if _, ok := untrusted.Catalog.Lookup("plain"); !ok {
		t.Fatal("global skill should still load when workspace is untrusted")
	}

	// Comma-separated scoped allowed-tools must preserve spaces inside shell:<prefix>.
	scopedEntry, ok := untrusted.Catalog.Lookup("scoped")
	if !ok {
		t.Fatal("missing scoped skill")
	}
	gotTools := scopedEntry.Meta.AllowedToolList()
	if len(gotTools) != 2 || gotTools[0] != "shell:git status" || gotTools[1] != "read_file" {
		t.Fatalf("unexpected AllowedToolList: %#v", gotTools)
	}

	// Constrained skills must opt out of same-turn parallel batching.
	par := untrusted.Tool.(agent.Parallelizable)
	if !par.CanParallel(json.RawMessage(`{"name":"plain"}`)) {
		t.Fatal("plain inline skill should remain parallel-safe")
	}
	if par.CanParallel(json.RawMessage(`{"name":"scoped"}`)) {
		t.Fatal("skill with allowed-tools must execute serially")
	}
	if par.CanParallel(json.RawMessage(`{"name":"forked"}`)) {
		t.Fatal("context:fork skill must execute serially")
	}
	if !par.CanParallel(json.RawMessage(`{"name":"scoped","file":"references/doc.md"}`)) {
		t.Fatal("supporting-file read should remain parallel-safe")
	}

	// Without a bound runtime controller, constrained and manual skills fail closed.
	for _, name := range []string{"scoped", "forked", "manual"} {
		res, err := untrusted.Tool.Run(context.Background(), agent.Invocation{
			Args: json.RawMessage(`{"name":"` + name + `"}`),
		})
		if err == nil || res.Status != agent.Denied {
			t.Fatalf("skill %q expected Denied without controller, got status=%q err=%v", name, res.Status, err)
		}
	}
	// Plain unconstrained skills still work without a controller.
	res, err := untrusted.Tool.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{"name":"plain"}`)})
	if err != nil || !strings.Contains(res.Text, "Just help.") {
		t.Fatalf("plain skill failed: %+v %v", res, err)
	}

	// skill_manage list respects trustProject=false and hides untrusted project skills.
	mgr := NewManageTool(ws, globalDir, false)
	listRes, err := mgr.Run(context.Background(), agent.Invocation{Args: json.RawMessage(`{"action":"list"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listRes.Text, "proj-secret") {
		t.Fatalf("untrusted skill leaked via skill_manage list: %s", listRes.Text)
	}
}
