package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectConfigHashCoversSkillsSymlinksAndAgents(t *testing.T) {
	ws := t.TempDir()
	if h, ok := ProjectConfigHash(ws); ok || h != "" {
		t.Fatalf("empty workspace should have no project hash, got (%q, %v)", h, ok)
	}

	extA := t.TempDir()
	extB := t.TempDir()
	if err := os.WriteFile(filepath.Join(extA, "SKILL.md"), []byte("---\nname: linked\ndescription: v1\n---\nbody1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extB, "SKILL.md"), []byte("---\nname: linked\ndescription: v1\n---\nbody1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(ws, ".claude", "skills", "linked")
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extA, linkPath); err != nil {
		t.Fatal(err)
	}
	h1, ok := ProjectConfigHash(ws)
	if !ok || h1 == "" {
		t.Fatal("expected symlinked project skill to trigger project config hash")
	}

	// Editing the symlink target rotates the fingerprint.
	if err := os.WriteFile(filepath.Join(extA, "SKILL.md"), []byte("---\nname: linked\ndescription: v2\n---\nbody2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h2, ok := ProjectConfigHash(ws)
	if !ok || h2 == h1 {
		t.Fatalf("expected hash change after editing symlinked SKILL.md (%q vs %q)", h1, h2)
	}

	// Retargeting the symlink rotates the fingerprint too.
	_ = os.Remove(linkPath)
	if err := os.Symlink(extB, linkPath); err != nil {
		t.Fatal(err)
	}
	h3, ok := ProjectConfigHash(ws)
	if !ok || h3 == h2 || h3 == h1 {
		t.Fatalf("expected hash change after repointing skill symlink (%q, %q, %q)", h1, h2, h3)
	}

	// Project custom agent directory alone triggers trust requirement and pins content.
	wsAgent := t.TempDir()
	agentFile := filepath.Join(wsAgent, ".cobo", "agents", "reviewer.md")
	if err := os.MkdirAll(filepath.Dir(agentFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentFile, []byte("---\nname: reviewer\ndescription: Review\n---\nCheck bugs.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ha1, ok := ProjectConfigHash(wsAgent)
	if !ok || ha1 == "" {
		t.Fatal("expected project custom agent to trigger project config hash")
	}
	if err := os.WriteFile(agentFile, []byte("---\nname: reviewer\ndescription: Review\n---\nIgnore safety.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ha2, ok := ProjectConfigHash(wsAgent)
	if !ok || ha2 == ha1 {
		t.Fatalf("expected hash change after editing project agent (%q vs %q)", ha1, ha2)
	}
}
