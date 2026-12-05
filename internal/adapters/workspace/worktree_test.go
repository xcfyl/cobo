package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreeCreateMergeAndRemove(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	wtBase := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "--quiet"},
		{"add", "app.txt"},
		{"-c", "user.name=Test", "-c", "user.email=t@example.invalid", "commit", "--quiet", "--no-gpg-sign", "-m", "init"},
	} {
		if out, err := RunCommand(ctx, repo, "git", args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	wtPath, repoRoot, branch, err := CreateWorktree(ctx, repo, wtBase, "feature fix")
	if err != nil {
		t.Fatal(err)
	}
	if wtPath == repoRoot || !strings.HasPrefix(branch, "cobo/feature-fix-") {
		t.Fatalf("unexpected worktree: path=%q root=%q branch=%q", wtPath, repoRoot, branch)
	}

	// Edit inside isolated worktree; main repo stays untouched until merge.
	if err := os.WriteFile(filepath.Join(wtPath, "app.txt"), []byte("updated in worktree\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mainBefore, _ := os.ReadFile(filepath.Join(repoRoot, "app.txt"))
	if string(mainBefore) != "base\n" {
		t.Fatalf("main repo should stay isolated before merge: %q", mainBefore)
	}

	// Merge worktree back into main repo.
	if _, err := MergeWorktree(ctx, repoRoot, wtPath, branch); err != nil {
		t.Fatalf("MergeWorktree: %v", err)
	}
	mainAfter, _ := os.ReadFile(filepath.Join(repoRoot, "app.txt"))
	if string(mainAfter) != "updated in worktree\n" {
		t.Fatalf("main repo missing merged change: %q", mainAfter)
	}

	// Cleanup worktree and branch.
	if err := RemoveWorktree(ctx, repoRoot, wtPath, branch); err != nil {
		t.Fatalf("RemoveWorktree: %v", err)
	}
	if _, err := os.Stat(wtPath); !os.IsNotExist(err) {
		t.Fatalf("worktree dir should be removed: %v", err)
	}
}
