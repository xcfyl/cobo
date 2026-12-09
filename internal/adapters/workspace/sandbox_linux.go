package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func bubblewrapExecutable() (string, error) {
	for _, path := range []string{"/usr/bin/bwrap", "/bin/bwrap", "/usr/local/bin/bwrap"} {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return path, nil
		}
	}
	return "", fmt.Errorf("%w: install Bubblewrap (bwrap) in a system bin directory", errSandboxUnavailable)
}

func SandboxAvailable() bool { return probeBubblewrap() == nil }

func probeBubblewrap() error {
	bwrap, err := bubblewrapExecutable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	args := append(bubblewrapBaseArgs(false, false), "--chdir", "/", "--", "/bin/true")
	if out, err := NewCommand(ctx, "/", bwrap, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%w: Bubblewrap probe: %v: %s", errSandboxUnavailable, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func bubblewrapBaseArgs(allowNetwork, hasPTY bool) []string {
	args := []string{"--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--cap-drop", "ALL"}
	if allowNetwork {
		args = append(args, "--share-net")
	}
	// A PTY child already has a dedicated session and controlling terminal.
	if !hasPTY {
		args = append(args, "--new-session")
	}
	args = append(args, "--ro-bind", "/", "/", "--proc", "/proc", "--remount-ro", "/proc",
		"--dev", "/dev", "--remount-ro", "/dev")
	if !allowNetwork {
		args = append(args, "--tmpfs", "/run", "--remount-ro", "/run")
	}
	return args
}

type linuxMount struct {
	path string
	kind linuxMountKind
}

type linuxMountKind int

const (
	linuxWritable linuxMountKind = iota
	linuxReadOnly
	linuxHiddenDir
	linuxHiddenFile
	linuxMaskedCoboRoot
)

func withinLinuxPath(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, strings.TrimRight(dir, "/")+"/")
}

func linuxSandboxPath(root, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return filepath.EvalSymlinks(path)
}

func linuxSystemPath(path string) bool {
	return path == "/" || withinLinuxPath(path, "/dev") || withinLinuxPath(path, "/proc") ||
		withinLinuxPath(path, "/sys") || withinLinuxPath(path, "/run")
}

func linuxSandboxMounts(root, scratch string, opts CommandOptions) ([]linuxMount, error) {
	mounts := make(map[string]linuxMountKind)
	var hiddenDirs []string
	var readOnlyPaths []string
	var maskedRoots []string
	coboRoots := coboDataPaths(opts.HomeDir)
	for _, rawPath := range sensitiveReadDenyPaths(opts.HomeDir) {
		path, err := linuxSandboxPath(root, rawPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if linuxSystemPath(path) {
			return nil, fmt.Errorf("cannot mask system path %q in the Linux sandbox", path)
		}
		kind := linuxHiddenFile
		if info.IsDir() {
			kind = linuxHiddenDir
			if withinLinuxPath(root, path) {
				worktrees := filepath.Join(path, "worktrees")
				if !slices.Contains(coboRoots, path) || root == worktrees || !withinLinuxPath(root, worktrees) {
					return nil, fmt.Errorf("workspace %q is inside protected path %q", root, path)
				}
				kind = linuxMaskedCoboRoot
			}
			if opts.GlobalExtensionDir != "" && slices.Contains(coboRoots, path) && withinLinuxPath(opts.GlobalExtensionDir, path) {
				kind = linuxMaskedCoboRoot
			}
			if kind == linuxMaskedCoboRoot {
				maskedRoots = append(maskedRoots, path)
			} else {
				hiddenDirs = append(hiddenDirs, path)
			}
		}
		mounts[path] = kind
	}

	if opts.Sandbox == ModeWorkspaceWrite {
		for _, rawPath := range append(commonCacheDirs(), opts.WritablePaths...) {
			if rawPath == "" {
				continue
			}
			path, err := linuxSandboxPath(root, rawPath)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if linuxSystemPath(path) {
				return nil, fmt.Errorf("cannot make system path %q writable in the Linux sandbox", path)
			}
			if _, protected := mounts[path]; !protected {
				mounts[path] = linuxWritable
			}
		}
		mounts[root] = linuxWritable
		mounts[scratch] = linuxWritable
		for _, name := range []string{".git", ".cobo"} {
			path, err := linuxSandboxPath(root, name)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if linuxSystemPath(path) || withinLinuxPath(root, path) {
				return nil, fmt.Errorf("cannot protect workspace metadata path %q", path)
			}
			if kind, exists := mounts[path]; !exists || kind == linuxWritable {
				mounts[path] = linuxReadOnly
			}
			readOnlyPaths = append(readOnlyPaths, path)
		}
	} else if slices.ContainsFunc(maskedRoots, func(parent string) bool { return withinLinuxPath(root, parent) }) {
		mounts[root] = linuxReadOnly
	}
	if opts.GlobalExtensionDir != "" {
		mounts[opts.GlobalExtensionDir] = linuxReadOnly
		readOnlyPaths = append(readOnlyPaths, opts.GlobalExtensionDir)
	}

	// Parents mount before children. Within a masked Cobo directory, expose only
	// the selected worktree and installed extension code.
	var result []linuxMount
	for path, kind := range mounts {
		masked := slices.ContainsFunc(hiddenDirs, func(parent string) bool {
			return parent != path && withinLinuxPath(path, parent)
		}) || slices.ContainsFunc(maskedRoots, func(parent string) bool {
			return parent != path && withinLinuxPath(path, parent) && !withinLinuxPath(path, root) && path != opts.GlobalExtensionDir
		})
		if kind == linuxWritable {
			masked = masked || slices.ContainsFunc(readOnlyPaths, func(parent string) bool {
				return withinLinuxPath(path, parent)
			})
		}
		if !masked {
			result = append(result, linuxMount{path, kind})
		}
	}
	slices.SortFunc(result, func(a, b linuxMount) int { return strings.Compare(a.path, b.path) })
	return result, nil
}

func prepareSandbox(c *toolCommand, root, dir string, opts CommandOptions, hasPTY bool) error {
	bwrap, err := bubblewrapExecutable()
	if err != nil {
		return err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if linuxSystemPath(root) {
		return fmt.Errorf("cannot sandbox system path %q as a workspace", root)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	if !withinLinuxPath(dir, root) {
		return fmt.Errorf("working directory %q is outside workspace %q", dir, root)
	}
	// Keep the credential mask on the host's read-only mount, separate from TMPDIR.
	c.tmpDir, err = os.MkdirTemp("/tmp", "cobo-cmd-*")
	if err != nil {
		return err
	}
	scratch := filepath.Join(c.tmpDir, "tmp")
	if opts.Sandbox == ModeWorkspaceWrite {
		if err := os.Mkdir(scratch, 0700); err != nil {
			return err
		}
		c.env = withEnvOverride(c.env, "TMPDIR", scratch)
		if os.Getenv("GOCACHE") == "" {
			if _, err := os.Stat(goCacheDir()); errors.Is(err, os.ErrNotExist) {
				c.env = withEnvOverride(c.env, "GOCACHE", filepath.Join(scratch, "go-build"))
			}
		}
	}
	mounts, err := linuxSandboxMounts(root, scratch, opts)
	if err != nil {
		return err
	}
	mask := filepath.Join(c.tmpDir, "masked")
	if err := os.WriteFile(mask, nil, 0000); err != nil {
		return err
	}
	args := bubblewrapBaseArgs(opts.AllowNetwork, hasPTY)
	var remount []string
	for _, m := range mounts {
		switch m.kind {
		case linuxWritable:
			args = append(args, "--bind", m.path, m.path)
		case linuxReadOnly:
			args = append(args, "--ro-bind", m.path, m.path)
		case linuxHiddenDir:
			args = append(args, "--perms", "0000", "--tmpfs", m.path, "--remount-ro", m.path)
		case linuxHiddenFile:
			args = append(args, "--ro-bind", mask, m.path)
		case linuxMaskedCoboRoot:
			args = append(args, "--tmpfs", m.path)
			remount = append(remount, "--remount-ro", m.path)
		}
	}
	args = append(args, remount...)
	args = append(args, "--chdir", dir, "--", c.program)
	c.program, c.args = bwrap, append(args, c.args...)
	return nil
}
