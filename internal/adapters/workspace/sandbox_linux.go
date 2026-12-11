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
	args := bubblewrapBaseArgs(false, false)
	args = append(args, "--ro-bind", "/usr", "/usr")
	args = append(args, "--ro-bind-try", "/bin", "/bin", "--ro-bind-try", "/lib", "/lib", "--ro-bind-try", "/lib64", "/lib64")
	args = append(args, "--remount-ro", "/", "--chdir", "/", "--", "/bin/true")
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
	return append(args, "--proc", "/proc", "--remount-ro", "/proc", "--dev", "/dev", "--remount-ro", "/dev")
}

var linuxRuntimePaths = []string{
	"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32",
	"/usr/bin", "/usr/sbin", "/usr/lib", "/usr/lib64", "/usr/libexec", "/usr/share", "/usr/include",
	"/usr/local/bin", "/usr/local/sbin", "/usr/local/lib", "/usr/local/share", "/usr/local/include", "/usr/local/go",
	"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/ssl/certs", "/etc/ssl/openssl.cnf", "/etc/pki/tls/certs",
	"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/passwd", "/etc/group", "/etc/localtime",
}

type linuxMount struct {
	path   string
	kind   linuxMountKind
	target string // symlink destination, otherwise empty
}

type linuxMountKind int

const (
	linuxWritable linuxMountKind = iota
	linuxReadOnly
	linuxHiddenDir
	linuxHiddenFile
	linuxMaskedCoboRoot
	linuxSymlink
)

func linuxSandboxPath(root, path string) (string, error) {
	return filepath.EvalSymlinks(absoluteSandboxPath(root, path))
}

func darwinDeveloperDirs() []string             { return nil }
func darwinUserTempDir() string                 { return "" }
func configureDarwinDeveloperToolchain(*toolCommand) {}

func linuxSandboxMounts(root, scratch string, opts CommandOptions) ([]linuxMount, error) {
	mounts := make(map[string]linuxMountKind)
	aliases := make(map[string]string)
	addGrant := func(raw string, kind linuxMountKind) {
		path, err := filepath.EvalSymlinks(raw)
		if err != nil || path == "/" {
			return
		}
		mounts[path] = kind
		if path != raw {
			aliases[raw] = path
		}
	}
	for _, path := range linuxRuntimePaths {
		addGrant(path, linuxReadOnly)
	}
	for _, path := range toolchainReadPaths(opts.HomeDir) {
		addGrant(path, linuxReadOnly)
	}
	for _, path := range sandboxExtraPaths(root, opts.HomeDir, opts.ExtraReadDirs, true) {
		addGrant(path, linuxReadOnly)
	}
	gitLiterals, gitSubpaths := gitReadConfigPaths(opts.HomeDir)
	for _, path := range append(gitLiterals, gitSubpaths...) {
		addGrant(path, linuxReadOnly)
	}
	cacheMode := linuxReadOnly
	if opts.Sandbox == ModeWorkspaceWrite {
		cacheMode = linuxWritable
		for _, path := range sandboxExtraPaths(root, opts.HomeDir, opts.WritablePaths, false) {
			addGrant(path, linuxWritable)
		}
	}
	for _, path := range sandboxExtraPaths(root, opts.HomeDir, commonCacheDirs(), true) {
		addGrant(path, cacheMode)
	}
	mounts[root] = cacheMode
	if scratch != "" {
		mounts[scratch] = linuxWritable
	}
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
		if !externalSandboxPath(path) {
			return nil, fmt.Errorf("cannot mask system path %q in the Linux sandbox", path)
		}
		kind := linuxHiddenFile
		if info.IsDir() {
			kind = linuxHiddenDir
			if pathWithin(root, path) {
				worktrees := filepath.Join(path, "worktrees")
				if !slices.Contains(coboRoots, path) || root == worktrees || !pathWithin(root, worktrees) {
					return nil, fmt.Errorf("workspace %q is inside protected path %q", root, path)
				}
				kind = linuxMaskedCoboRoot
			}
			if opts.GlobalExtensionDir != "" && slices.Contains(coboRoots, path) && pathWithin(opts.GlobalExtensionDir, path) {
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
		for _, name := range []string{".git", ".cobo"} {
			path := filepath.Join(root, name)
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("cannot protect workspace metadata path %q", path)
			}
			if kind, exists := mounts[path]; !exists || kind == linuxWritable {
				mounts[path] = linuxReadOnly
			}
			readOnlyPaths = append(readOnlyPaths, path)
		}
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
			return parent != path && pathWithin(path, parent)
		}) || slices.ContainsFunc(maskedRoots, func(parent string) bool {
			return parent != path && pathWithin(path, parent) && !pathWithin(path, root) && path != opts.GlobalExtensionDir
		})
		if kind == linuxWritable {
			masked = masked || slices.ContainsFunc(readOnlyPaths, func(parent string) bool {
				return pathWithin(path, parent)
			})
		}
		if !masked {
			result = append(result, linuxMount{path: path, kind: kind})
		}
	}
	physical := result
	for path, target := range aliases {
		// Bind mounts carry their own symlinks. Recreate only aliases in the
		// synthetic portion of the filesystem, without duplicating mounts.
		if !slices.ContainsFunc(physical, func(m linuxMount) bool { return pathWithin(path, m.path) }) {
			result = append(result, linuxMount{path: path, kind: linuxSymlink, target: target})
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
	// Keep the credential mask separate from the writable scratch directory.
	c.tmpDir, err = os.MkdirTemp("/tmp", "cobo-cmd-*")
	if err != nil {
		return err
	}
	scratch := strings.TrimSpace(opts.ScratchDir)
	if scratch != "" {
		if err := os.MkdirAll(scratch, 0700); err != nil {
			return err
		}
		if resolved, err := filepath.EvalSymlinks(scratch); err == nil {
			scratch = filepath.Clean(resolved)
		}
	} else {
		scratch = filepath.Join(c.tmpDir, "tmp")
		if err := os.Mkdir(scratch, 0700); err != nil {
			return err
		}
	}
	sandboxTempEnvironment(c, scratch, opts.Sandbox)
	mounts, err := linuxSandboxMounts(root, scratch, opts)
	if err != nil {
		return err
	}
	mask := filepath.Join(c.tmpDir, "masked")
	if err := os.WriteFile(mask, nil, 0000); err != nil {
		return err
	}
	tmpFlag := []string{"--dir", "/tmp"}
	if opts.Sandbox == ModeWorkspaceWrite {
		// Provide a private, isolated writable /tmp inside the mount namespace
		// (matching Codex / Claude Code) without exposing host /tmp contents.
		tmpFlag = []string{"--tmpfs", "/tmp"}
	}
	args := append(bubblewrapBaseArgs(opts.AllowNetwork, hasPTY), tmpFlag...)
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
		case linuxSymlink:
			args = append(args, "--symlink", m.target, m.path)
		}
	}
	args = append(args, remount...)
	args = append(args, "--remount-ro", "/", "--chdir", dir, "--", c.program)
	c.program, c.args = bwrap, append(args, c.args...)
	return nil
}
