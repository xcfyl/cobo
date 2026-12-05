package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscoverInstructionsHierarchyAndDedup(t *testing.T) {
	home := t.TempDir()
	repo := t.TempDir()
	sub := filepath.Join(repo, "services", "api")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".cobo"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(sub, ".cobo"), 0755); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, "AGENTS.md"), "global guidance")
	write(filepath.Join(repo, "AGENTS.md"), "repo root agents")
	// Identical content in CLAUDE.md should be deduplicated.
	write(filepath.Join(repo, "CLAUDE.md"), "repo root agents\n")
	write(filepath.Join(repo, ".cobo", "AGENTS.md"), "repo cobo agents")
	write(filepath.Join(repo, "services", "CLAUDE.md"), "services claude")
	write(filepath.Join(sub, "AGENTS.md"), "api agents")
	// Symlink CLAUDE.md -> AGENTS.md should be deduplicated.
	if err := os.Symlink(filepath.Join(sub, "AGENTS.md"), filepath.Join(sub, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(sub, ".cobo", "AGENTS.md"), "api cobo agents")

	got := DiscoverInstructions(sub, home)
	wantOrder := []string{
		"--- global/AGENTS.md ---\nglobal guidance",
		"--- AGENTS.md ---\nrepo root agents",
		"--- .cobo/AGENTS.md ---\nrepo cobo agents",
		"--- services/CLAUDE.md ---\nservices claude",
		"--- services/api/AGENTS.md ---\napi agents",
		"--- services/api/.cobo/AGENTS.md ---\napi cobo agents",
	}
	prev := -1
	for _, want := range wantOrder {
		idx := strings.Index(got, want)
		if idx <= prev {
			t.Fatalf("missing or out-of-order %q in:\n%s", want, got)
		}
		prev = idx
	}
	if strings.Count(got, "repo root agents") != 1 {
		t.Fatalf("identical CLAUDE.md was not deduplicated:\n%s", got)
	}
	if strings.Count(got, "api agents") != 1 {
		t.Fatalf("symlinked CLAUDE.md was not deduplicated:\n%s", got)
	}
}

func TestDiscoverInstructionsNonGitAndBudgets(t *testing.T) {
	t.Run("non-git workspace does not read parent directory", func(t *testing.T) {
		parent := t.TempDir()
		child := filepath.Join(parent, "work")
		if err := os.MkdirAll(child, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(parent, "AGENTS.md"), []byte("parent secret"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(child, "AGENTS.md"), []byte("child only"), 0644); err != nil {
			t.Fatal(err)
		}
		got := DiscoverInstructions(child, "")
		if !strings.Contains(got, "child only") || strings.Contains(got, "parent secret") {
			t.Fatalf("unexpected non-git discovery:\n%s", got)
		}
	})

	t.Run("enforces per-file and total byte limits", func(t *testing.T) {
		ws := t.TempDir()
		if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte(strings.Repeat("a", 20*1024)), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte(strings.Repeat("b", 20*1024)), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ws, ".cobo", "AGENTS.md"), []byte("overflow file"), 0644); err != nil {
			t.Fatal(err)
		}
		got := DiscoverInstructions(ws, "")
		if len(got) > maxInstructionTotalBytes+512 {
			t.Fatalf("instructions exceeded budget: len=%d", len(got))
		}
		if !strings.Contains(got, "[instructions truncated]") || !strings.Contains(got, "[additional project instructions omitted due to size limit]") {
			t.Fatalf("expected truncation markers in:\n%s", got[len(got)-200:])
		}
		if strings.Contains(got, "overflow file") {
			t.Fatal("third file should have been omitted after hitting total budget")
		}
	})
}
