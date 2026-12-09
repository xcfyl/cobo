package workspace

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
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
