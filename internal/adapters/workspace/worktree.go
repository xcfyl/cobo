package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
)

var slugInvalid = regexp.MustCompile(`[^a-zA-Z0-9-]+`)

func slugify(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = slugInvalid.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		return "task"
	}
	if len(s) > 24 {
		s = strings.TrimRight(s[:24], "-")
	}
	return s
}

// CreateWorktree creates an isolated Git worktree branched from HEAD of repoDir.
// Returns the canonical worktree path, canonical main repo root, and new branch name.
func CreateWorktree(ctx context.Context, repoDir, baseDir, label string) (worktreePath, repoRoot, branch string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	top, err := RunCommand(ctx, repoDir, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", "", errors.New("workspace is not inside a Git repository")
	}
	repoRoot = strings.TrimSpace(top)
	if resolved, err := filepath.EvalSymlinks(repoRoot); err == nil {
		repoRoot = resolved
	}
	if _, err := RunCommand(ctx, repoRoot, "git", "rev-parse", "--verify", "HEAD"); err != nil {
		return "", "", "", errors.New("Git repository needs at least one commit before creating a worktree")
	}

	shortID := agent.ID()[:8]
	slug := slugify(label)
	if label == "" {
		slug = slugify(filepath.Base(repoRoot))
	}
	branch = "cobo/" + slug + "-" + shortID

	root := strings.TrimSpace(baseDir)
	if root == "" {
		root = filepath.Join(filepath.Dir(repoRoot), ".cobo-worktrees")
	}
	if err := os.MkdirAll(root, 0755); err != nil {
		return "", "", "", err
	}
	target := filepath.Join(root, slug+"-"+shortID)
	if out, err := RunCommand(ctx, repoRoot, "git", "worktree", "add", "-b", branch, target, "HEAD"); err != nil {
		return "", "", "", fmt.Errorf("create git worktree: %s (%w)", strings.TrimSpace(out), err)
	}
	if resolved, err := filepath.EvalSymlinks(target); err == nil {
		target = resolved
	}
	return target, repoRoot, branch, nil
}

// MergeWorktree commits any pending worktree edits onto branch and merges
// branch into the main repository's current branch.
func MergeWorktree(ctx context.Context, repoRoot, worktreePath, branch string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	wtStatus, err := RunCommand(ctx, worktreePath, "git", "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("inspect worktree status: %s (%w)", strings.TrimSpace(wtStatus), err)
	}
	if strings.TrimSpace(wtStatus) != "" {
		if out, err := RunCommand(ctx, worktreePath, "git", "add", "-A"); err != nil {
			return "", fmt.Errorf("stage worktree changes: %s (%w)", strings.TrimSpace(out), err)
		}
		if out, err := RunCommand(ctx, worktreePath, "git", "-c", "user.name=Cobo", "-c", "user.email=cobo@local", "commit", "--no-gpg-sign", "-m", "Cobo worktree changes ("+branch+")"); err != nil {
			return "", fmt.Errorf("commit worktree changes: %s (%w)", strings.TrimSpace(out), err)
		}
	}

	mainStatus, err := RunCommand(ctx, repoRoot, "git", "status", "--porcelain")
	if err != nil {
		return "", fmt.Errorf("inspect main repository status: %s (%w)", strings.TrimSpace(mainStatus), err)
	}
	if strings.TrimSpace(mainStatus) != "" {
		return "", errors.New("main repository has uncommitted changes; commit or stash them before merging worktree")
	}

	out, err := RunCommand(ctx, repoRoot, "git", "-c", "user.name=Cobo", "-c", "user.email=cobo@local", "merge", "--no-edit", branch)
	if err != nil {
		_, _ = RunCommand(ctx, repoRoot, "git", "merge", "--abort")
		return "", fmt.Errorf("merge conflict or error: %s", strings.TrimSpace(out))
	}
	summary := strings.TrimSpace(out)
	if summary == "" {
		summary = "Merged " + branch
	}
	return summary, nil
}

// RemoveWorktree removes the worktree directory and deletes its branch.
func RemoveWorktree(ctx context.Context, repoRoot, worktreePath, branch string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	if worktreePath != "" {
		if _, err := RunCommand(ctx, repoRoot, "git", "worktree", "remove", "--force", worktreePath); err != nil {
			_ = os.RemoveAll(worktreePath)
			_, _ = RunCommand(ctx, repoRoot, "git", "worktree", "prune")
		}
	}
	if branch != "" {
		_, _ = RunCommand(ctx, repoRoot, "git", "branch", "-D", branch)
	}
	return nil
}
