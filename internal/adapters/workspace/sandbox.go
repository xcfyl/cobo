package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	ModeReadOnly       = "read-only"
	ModeWorkspaceWrite = "workspace-write"
	ModeFullAccess     = "full-access"
)

// CommandOptions controls OS-level sandboxing for subprocess execution.
type CommandOptions struct {
	Sandbox      string // "", "read-only", "workspace-write", "full-access"
	AllowNetwork bool
}

func ValidMode(mode string) bool {
	return mode == ModeReadOnly || mode == ModeWorkspaceWrite || mode == ModeFullAccess
}

func SandboxAvailable() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	info, err := os.Stat("/usr/bin/sandbox-exec")
	return err == nil && !info.IsDir()
}

func sbplString(path string) (string, error) {
	if path == "" || strings.ContainsAny(path, "\x00\r\n") {
		return "", fmt.Errorf("invalid sandbox path %q", path)
	}
	escaped := strings.ReplaceAll(path, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`, nil
}

func uniquePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		if !seen[clean] {
			seen[clean] = true
			out = append(out, clean)
		}
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			resolved = filepath.Clean(resolved)
			if !seen[resolved] {
				seen[resolved] = true
				out = append(out, resolved)
			}
		}
	}
	return out
}

func goCacheDir() string {
	if dir := strings.TrimSpace(os.Getenv("GOCACHE")); dir != "" && dir != "off" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "Library", "Caches", "go-build")
}

// SeatbeltPolicy builds a macOS sandbox-exec (SBPL) policy for mode.
// read-only denies all filesystem writes outside standard device nodes.
// workspace-write limits filesystem writes to workspaceDir, /tmp (/private/tmp),
// cmdTmpDir, and Go's build cache so workspace builds/tests succeed while host
// files outside workspace and /tmp remain kernel-protected.
func SeatbeltPolicy(workspaceDir, mode, cmdTmpDir string, allowNetwork bool) (string, error) {
	if mode != ModeReadOnly && mode != ModeWorkspaceWrite {
		return "", fmt.Errorf("unsupported seatbelt mode %q", mode)
	}
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	b.WriteString(`(allow file-write*
  (literal "/dev/null")
  (literal "/dev/zero")
  (literal "/dev/tty")
  (literal "/dev/ptmx")
  (literal "/dev/dtracehelper")
  (regex #"^/dev/ttys[0-9]+$")
  (regex #"^/dev/fd/"))` + "\n")

	if mode == ModeWorkspaceWrite {
		absWS, err := filepath.Abs(workspaceDir)
		if err != nil {
			return "", err
		}
		rawAllowed := []string{absWS, "/private/tmp", "/tmp"}
		if cmdTmpDir != "" {
			rawAllowed = append(rawAllowed, cmdTmpDir)
		}
		if cache := goCacheDir(); cache != "" {
			rawAllowed = append(rawAllowed, cache)
		}
		allowed := uniquePaths(rawAllowed)
		b.WriteString("(allow file-write*\n")
		for _, p := range allowed {
			quoted, err := sbplString(p)
			if err != nil {
				return "", err
			}
			b.WriteString("  (subpath " + quoted + ")\n")
		}
		b.WriteString(")\n")
	}

	if !allowNetwork {
		b.WriteString("(deny network*)\n")
		b.WriteString("(allow network* (local ip \"localhost:*\"))\n")
		b.WriteString("(allow network* (remote ip \"localhost:*\"))\n")
		b.WriteString("(allow network-inbound (local unix-socket))\n")
		b.WriteString("(allow network-outbound (remote unix-socket))\n")
	}
	return b.String(), nil
}

func withEnvOverride(env []string, key, value string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			out = append(out, prefix+value)
			replaced = true
		} else {
			out = append(out, entry)
		}
	}
	if !replaced {
		out = append(out, prefix+value)
	}
	return out
}

func detectSandboxDenial(mode, output string, err error) bool {
	if err == nil || (mode != ModeReadOnly && mode != ModeWorkspaceWrite) {
		return false
	}
	lower := strings.ToLower(output)
	if strings.Contains(lower, "sandbox_apply") {
		return false
	}
	return strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "read-only file system")
}

func sandboxErrorHint(mode string, allowNetwork bool) string {
	net := "and outbound network is disabled"
	if allowNetwork {
		net = "with network access enabled"
	}
	if mode == ModeReadOnly {
		return fmt.Sprintf("[sandbox: blocked by %s sandbox (all filesystem writes denied %s); switch session mode with /mode to grant write access]", mode, net)
	}
	return fmt.Sprintf("[sandbox: blocked by %s sandbox (writes restricted to workspace and /tmp %s); switch session mode with /mode to full-access if broader host access is required]", mode, net)
}

var errSandboxUnavailable = errors.New("macOS Seatbelt sandbox-exec is unavailable")
