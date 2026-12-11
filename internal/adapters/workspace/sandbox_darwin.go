package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const seatbeltExecutable = "/usr/bin/sandbox-exec"

func SandboxAvailable() bool {
	info, err := os.Stat(seatbeltExecutable)
	return err == nil && !info.IsDir()
}

var (
	darwinDevDirOnce    sync.Once
	darwinDevDirCached  string
	darwinUserTmpOnce   sync.Once
	darwinUserTmpCached string
)

// darwinDeveloperDir resolves the active macOS Developer / CommandLineTools
// directory once per process so sandboxed git/clang/make can bypass Apple's
// /usr/bin/xcrun shim (which triggers GUI CLT install dialogs under Seatbelt).
func darwinDeveloperDir() string {
	darwinDevDirOnce.Do(func() {
		candidates := []string{}
		if v := strings.TrimSpace(os.Getenv("DEVELOPER_DIR")); v != "" {
			candidates = append(candidates, v)
		}
		if target, err := filepath.EvalSymlinks("/private/var/db/xcode_select_link"); err == nil && target != "" {
			candidates = append(candidates, target)
		}
		candidates = append(candidates,
			"/Library/Developer/CommandLineTools",
			"/Applications/Xcode.app/Contents/Developer",
		)
		for _, dir := range candidates {
			if info, err := os.Stat(filepath.Join(dir, "usr", "bin", "git")); err == nil && !info.IsDir() {
				darwinDevDirCached = filepath.Clean(dir)
				return
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "/usr/bin/xcode-select", "-p").Output(); err == nil {
			dir := strings.TrimSpace(string(out))
			if dir != "" {
				if info, err := os.Stat(dir); err == nil && info.IsDir() {
					darwinDevDirCached = filepath.Clean(dir)
				}
			}
		}
	})
	return darwinDevDirCached
}

func darwinDeveloperDirs() []string {
	dir := darwinDeveloperDir()
	if dir == "" {
		return nil
	}
	out := []string{dir}
	// If pointing at <Something>.app/Contents/Developer, also allow Contents/
	// so Xcode shared frameworks/toolchains resolve cleanly.
	if filepath.Base(dir) == "Developer" && filepath.Base(filepath.Dir(dir)) == "Contents" {
		out = append(out, filepath.Dir(dir))
	}
	return out
}

// darwinUserTempDir returns the canonical per-user _CS_DARWIN_USER_TEMP_DIR
// (/private/var/folders/.../T) where Apple's xcrun stores its xcrun_db cache.
func darwinUserTempDir() string {
	darwinUserTmpOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		raw := ""
		if out, err := exec.CommandContext(ctx, "/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output(); err == nil {
			raw = strings.TrimSpace(string(out))
		}
		if raw == "" {
			if t := strings.TrimSpace(os.Getenv("TMPDIR")); strings.Contains(t, "/var/folders/") {
				raw = t
			}
		}
		if raw == "" {
			return
		}
		clean := filepath.Clean(raw)
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			clean = filepath.Clean(resolved)
		}
		if strings.HasPrefix(clean, "/private/var/folders/") {
			darwinUserTmpCached = clean
		}
	})
	return darwinUserTmpCached
}

// configureDarwinDeveloperToolchain injects <CLT>/usr/bin into PATH right
// before /usr/bin (preserving Homebrew /usr/local priority) and exports
// DEVELOPER_DIR so `git`, `clang`, and `make` execute real binaries directly
// without hitting Apple's /usr/bin/xcrun shim.
func configureDarwinDeveloperToolchain(c *toolCommand) {
	devDir := darwinDeveloperDir()
	if devDir == "" {
		return
	}
	c.env = withEnvOverride(c.env, "DEVELOPER_DIR", devDir)
	cltBin := filepath.Join(devDir, "usr", "bin")
	if info, err := os.Stat(cltBin); err != nil || !info.IsDir() {
		return
	}
	curPath := ""
	for _, entry := range c.env {
		if v, ok := strings.CutPrefix(entry, "PATH="); ok {
			curPath = v
			break
		}
	}
	parts := filepath.SplitList(curPath)
	for _, p := range parts {
		if filepath.Clean(p) == cltBin {
			return
		}
	}
	inserted := false
	next := make([]string, 0, len(parts)+1)
	for _, p := range parts {
		if !inserted && filepath.Clean(p) == "/usr/bin" {
			next = append(next, cltBin)
			inserted = true
		}
		next = append(next, p)
	}
	if !inserted {
		next = append(next, cltBin)
	}
	c.env = withEnvOverride(c.env, "PATH", strings.Join(next, string(os.PathListSeparator)))
}

func prepareSandbox(c *toolCommand, root, _ string, opts CommandOptions, _ bool) error {
	if !SandboxAvailable() {
		return fmt.Errorf("%w: macOS Seatbelt sandbox-exec is unavailable", errSandboxUnavailable)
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
		var err error
		c.tmpDir, err = os.MkdirTemp("/private/tmp", "cobo-cmd-*")
		if err != nil {
			return err
		}
		scratch = c.tmpDir
	}
	sandboxTempEnvironment(c, scratch, opts.Sandbox)
	policy, err := SeatbeltPolicyWithOptions(root, scratch, opts)
	if err != nil {
		return err
	}
	c.args = append([]string{"-p", policy, "--", c.program}, c.args...)
	c.program = seatbeltExecutable
	return nil
}
