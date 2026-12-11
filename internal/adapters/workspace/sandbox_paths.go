package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

func pathWithin(path, parent string) bool {
	return path == parent || strings.HasPrefix(path, strings.TrimRight(parent, "/")+"/")
}

func pathIn(path string, parents []string) bool {
	return slices.ContainsFunc(parents, func(parent string) bool { return pathWithin(path, parent) })
}

func absoluteSandboxPath(root, path string) string {
	if !filepath.IsAbs(path) {
		return filepath.Join(root, path)
	}
	return filepath.Clean(path)
}

// Grants use workspace-relative or absolute paths. Resolving the host path
// before granting access keeps both sandbox backends on the same boundary.
func sandboxExtraPaths(root, home string, paths []string, directoriesOnly bool) []string {
	protected := sensitiveReadDenyPaths(home)
	var grants []string
	for _, raw := range paths {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		path := absoluteSandboxPath(root, raw)
		target, err := filepath.EvalSymlinks(path)
		if err != nil || !externalSandboxPath(target) || pathIn(path, protected) ||
			pathIn(target, protected) || slices.ContainsFunc(protected, func(p string) bool { return pathWithin(p, target) }) {
			continue
		}
		if info, err := os.Stat(target); err == nil && (info.IsDir() || !directoriesOnly && info.Mode().IsRegular()) {
			grants = append(grants, path)
		}
	}
	return grants
}

func externalSandboxPath(path string) bool {
	return filepath.IsAbs(path) && path != "/" && !pathIn(path, []string{
		"/dev", "/proc", "/sys", "/run", "/private/var/run",
	})
}

func sandboxWorkspace(root, dir, home string) (string, string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", err
	}
	if !externalSandboxPath(root) || !pathWithin(dir, root) {
		return "", "", fmt.Errorf("invalid working directory %q for sandbox workspace %q", dir, root)
	}
	cobo := coboDataPaths(home)
	for _, protected := range sensitiveReadDenyPaths(home) {
		if !pathWithin(root, protected) {
			continue
		}
		worktrees := filepath.Join(protected, "worktrees")
		if !slices.Contains(cobo, protected) || root == worktrees || !pathWithin(root, worktrees) {
			return "", "", fmt.Errorf("workspace %q is inside protected path %q", root, protected)
		}
	}
	return root, dir, nil
}

// Include individual toolchains, not the directories named in PATH. PATH can
// point into application data and other unrelated directories.
func toolchainReadPaths(home string) []string {
	goDirs := []string{runtime.GOROOT()}
	if executable, err := exec.LookPath("go"); err == nil {
		if target, err := filepath.EvalSymlinks(executable); err == nil {
			goDirs = append(goDirs, filepath.Dir(filepath.Dir(target)))
		}
	}
	var paths []string
	for _, dir := range goDirs {
		if info, err := os.Stat(filepath.Join(dir, "src", "runtime")); dir != "" && err == nil && info.IsDir() {
			paths = append(paths, dir)
		}
	}
	if cache := os.Getenv("RUNNER_TOOL_CACHE"); filepath.IsAbs(cache) {
		paths = append(paths, filepath.Join(cache, "node"))
	}
	return sandboxExtraPaths("", home, paths, true)
}

func containsGitPathSegment(p string) bool {
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(p)), "/") {
		if part == ".git" {
			return true
		}
	}
	return false
}

func resolveHostPath(workspaceDir, raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("invalid path %q", raw)
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", fmt.Errorf("resolve home directory for %q: %w", raw, err)
		}
		if p == "~" {
			p = home
		} else {
			p = filepath.Join(home, p[2:])
		}
	}
	if !filepath.IsAbs(p) {
		if strings.TrimSpace(workspaceDir) == "" {
			return "", fmt.Errorf("relative path %q requires a workspace directory", raw)
		}
		p = filepath.Join(workspaceDir, p)
	}
	return filepath.Clean(p), nil
}

func resolveExistingAncestor(abs string) string {
	cur := filepath.Clean(abs)
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			out := filepath.Clean(resolved)
			for i := len(tail) - 1; i >= 0; i-- {
				out = filepath.Join(out, tail[i])
			}
			return out
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isProtectedCoboDataPath(abs, coboHome string) bool {
	for _, root := range coboDataPaths(coboHome) {
		if !pathWithin(abs, root) {
			continue
		}
		worktrees := filepath.Join(root, "worktrees")
		if abs != worktrees && pathWithin(abs, worktrees) {
			continue
		}
		return true
	}
	return false
}

func validateExternalFilePath(workspaceDir, coboHome, raw string) (string, error) {
	abs, err := resolveHostPath(workspaceDir, raw)
	if err != nil {
		return "", err
	}
	for _, candidate := range []string{abs, resolveExistingAncestor(abs)} {
		if containsGitPathSegment(candidate) {
			return "", fmt.Errorf("Git metadata is outside the file tool scope")
		}
		if isProtectedCoboDataPath(candidate, coboHome) {
			return "", fmt.Errorf("Cobo data directory is outside the file tool scope")
		}
	}
	return abs, nil
}

// PruneOldDirs removes direct child entries under dir whose name starts with
// prefix (empty matches all entries) and whose modification time is older than
// maxAge. Errors are ignored because cleanup is strictly best-effort.
func PruneOldDirs(dir, prefix string, maxAge time.Duration) {
	if strings.TrimSpace(dir) == "" || maxAge <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-maxAge)
	for _, entry := range entries {
		name := entry.Name()
		if prefix != "" && !strings.HasPrefix(name, prefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, name))
	}
}
