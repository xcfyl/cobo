package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

const (
	ModeReadOnly       = "read-only"
	ModeWorkspaceWrite = "workspace-write"
	ModeFullAccess     = "full-access"
)

// CommandOptions controls OS-level sandboxing and output spilling for subprocess execution.
type CommandOptions struct {
	Sandbox            string // "", "read-only", "workspace-write", "full-access"
	AllowNetwork       bool
	HomeDir            string            // Cobo data dir (~/.cobo) protected from sandboxed reads
	WritablePaths      []string          // optional additional writable paths in workspace-write mode
	SpillDir           string            // optional directory to spill full untruncated command logs
	CallID             string            // tool call ID used as spill filename
	GlobalExtensionDir string            // read-only code for one installed extension
	Env                map[string]string // command environment overrides applied inside the sandbox
}

func ValidMode(mode string) bool {
	return mode == ModeReadOnly || mode == ModeWorkspaceWrite || mode == ModeFullAccess
}

func sandboxed(mode string) bool { return mode == ModeReadOnly || mode == ModeWorkspaceWrite }

type toolCommand struct {
	program string
	args    []string
	env     []string
	tmpDir  string
}

func (c toolCommand) cleanup() {
	if c.tmpDir != "" {
		_ = os.RemoveAll(c.tmpDir)
	}
}

func prepareToolCommand(root, dir, program string, args []string, opts CommandOptions, hasPTY bool) (toolCommand, error) {
	c := toolCommand{program: program, args: args, env: Environment()}
	if opts.Sandbox == "" || opts.Sandbox == ModeFullAccess {
		for key, value := range opts.Env {
			c.env = withEnvOverride(c.env, key, value)
		}
		return c, nil
	}
	if !sandboxed(opts.Sandbox) {
		return toolCommand{}, fmt.Errorf("invalid sandbox mode %q", opts.Sandbox)
	}
	if err := addSandboxEnvironment(&c, opts.Env); err != nil {
		return toolCommand{}, err
	}
	var err error
	opts.GlobalExtensionDir, err = globalExtensionPath(opts.HomeDir, opts.GlobalExtensionDir)
	if err != nil {
		return toolCommand{}, err
	}
	if err := prepareSandbox(&c, root, dir, opts, hasPTY); err != nil {
		c.cleanup()
		return toolCommand{}, err
	}
	return c, nil
}

const sandboxEnvPrefix = "__COBO_SANDBOX_ENV_"

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// The shell resolves only numbered variables created by Cobo. User-supplied
// keys and values are exported after the sandbox has been entered.
const sandboxEnvScript = `
__COBO_SANDBOX_ENV_INDEX=0
while [ "$1" != -- ]; do
  eval '__COBO_SANDBOX_ENV_VALUE=${__COBO_SANDBOX_ENV_'"$__COBO_SANDBOX_ENV_INDEX"'}'
  unset "__COBO_SANDBOX_ENV_$__COBO_SANDBOX_ENV_INDEX"
  export "$1=$__COBO_SANDBOX_ENV_VALUE" || exit 1
  __COBO_SANDBOX_ENV_INDEX=$((__COBO_SANDBOX_ENV_INDEX + 1))
  shift
done
unset __COBO_SANDBOX_ENV_INDEX __COBO_SANDBOX_ENV_VALUE
shift
exec "$@"
`

func addSandboxEnvironment(c *toolCommand, overrides map[string]string) error {
	if len(overrides) == 0 {
		return nil
	}
	if strings.HasPrefix(c.program, "-") {
		return errors.New("invalid program for sandbox environment setup")
	}
	keys := make([]string, 0, len(overrides))
	for key, value := range overrides {
		if !envName.MatchString(key) || strings.HasPrefix(key, sandboxEnvPrefix) || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid sandbox environment entry %q", key)
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for i, key := range keys {
		c.env = append(c.env, fmt.Sprintf("%s%d=%s", sandboxEnvPrefix, i, overrides[key]))
	}
	args := append([]string{"-c", sandboxEnvScript, "cobo-env"}, keys...)
	args = append(args, "--", c.program)
	c.program, c.args = "/bin/sh", append(args, c.args...)
	return nil
}

func globalExtensionPath(homeDir, dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if homeDir == "" {
		return "", errors.New("an installed extension requires a Cobo data directory")
	}
	home, err := filepath.EvalSymlinks(homeDir)
	if err != nil {
		return "", err
	}
	path, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) || filepath.Dir(path) != filepath.Join(home, "extensions") {
		return "", fmt.Errorf("installed extension %q must resolve inside the Cobo extensions directory", dir)
	}
	return path, nil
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
	if dir := strings.TrimSpace(os.Getenv("GOCACHE")); dir == "off" {
		return ""
	} else if dir != "" {
		return dir
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(cache, "go-build")
}

func commonCacheDirs() []string {
	var dirs []string
	if gc := goCacheDir(); gc != "" {
		dirs = append(dirs, gc)
	}
	for _, envKey := range []string{"GOMODCACHE", "NPM_CONFIG_CACHE", "UV_CACHE_DIR", "PIP_CACHE_DIR", "CARGO_HOME"} {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			dirs = append(dirs, v)
		}
	}
	var optional []string
	if cache, err := os.UserCacheDir(); err == nil {
		optional = append(optional, filepath.Join(cache, "pip"), filepath.Join(cache, "uv"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		optional = append(optional, filepath.Join(home, ".npm"))
	}
	for _, path := range optional {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			dirs = append(dirs, path)
		}
	}
	return dirs
}

func coboDataPaths(coboHome string) []string {
	var paths []string
	if strings.TrimSpace(coboHome) != "" {
		paths = append(paths, coboHome)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		paths = append(paths, filepath.Join(home, ".cobo"))
	}
	return uniquePaths(paths)
}

func sensitiveReadDenyPaths(coboHome string) []string {
	raw := coboDataPaths(coboHome)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		raw = append(raw,
			filepath.Join(home, ".ssh"),
			filepath.Join(home, ".aws"),
			filepath.Join(home, ".gnupg"),
			filepath.Join(home, ".config", "gh"),
			filepath.Join(home, ".netrc"),
		)
	}
	return uniquePaths(raw)
}

// SeatbeltPolicy builds a macOS sandbox-exec (SBPL) policy for mode.
func SeatbeltPolicy(workspaceDir, mode, cmdTmpDir string, allowNetwork bool) (string, error) {
	return SeatbeltPolicyWithOptions(workspaceDir, cmdTmpDir, CommandOptions{
		Sandbox:      mode,
		AllowNetwork: allowNetwork,
	})
}

// SeatbeltPolicyWithOptions builds a hardened macOS Seatbelt (SBPL) profile:
//   - denies reads of sensitive credential directories (~/.cobo, COBO_HOME, ~/.ssh, ~/.aws, ~/.gnupg, ~/.config/gh, ~/.netrc)
//   - read-only denies all filesystem writes outside standard device nodes
//   - workspace-write limits writes to workspaceDir, /tmp, cmdTmpDir, build caches, and configured WritablePaths,
//     while explicitly denying writes into <workspace>/.git and <workspace>/.cobo
//   - when !AllowNetwork, denies outbound network except localhost and unix sockets.
func SeatbeltPolicyWithOptions(workspaceDir, cmdTmpDir string, opts CommandOptions) (string, error) {
	mode := opts.Sandbox
	if mode != ModeReadOnly && mode != ModeWorkspaceWrite {
		return "", fmt.Errorf("unsupported seatbelt mode %q", mode)
	}
	absWS, err := filepath.Abs(workspaceDir)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")

	// Protect sensitive credential stores from reads. Even when a managed Git
	// worktree lives under <coboHome>/worktrees/..., always deny reading
	// credential/database/token files inside coboHome.
	var denyReadSubpaths []string
	var denyReadLiterals []string
	wsPaths := uniquePaths([]string{absWS})
	isInside := func(parent string) bool {
		for _, wp := range wsPaths {
			if wp == parent || strings.HasPrefix(wp, parent+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	coboRoots := coboDataPaths(opts.HomeDir)
	for _, p := range sensitiveReadDenyPaths(opts.HomeDir) {
		if !isInside(p) {
			denyReadSubpaths = append(denyReadSubpaths, p)
		}
	}
	for _, cr := range coboRoots {
		if isInside(cr) {
			for _, f := range []string{"credentials.json", "state.sqlite", "state.sqlite-wal", "state.sqlite-shm", "endpoint.json", "daemon.lock"} {
				denyReadLiterals = append(denyReadLiterals, filepath.Join(cr, f))
			}
		}
	}
	if len(denyReadSubpaths) > 0 || len(denyReadLiterals) > 0 {
		b.WriteString("(deny file-read*\n")
		for _, p := range denyReadSubpaths {
			quoted, err := sbplString(p)
			if err != nil {
				return "", err
			}
			b.WriteString("  (subpath " + quoted + ")\n")
		}
		for _, p := range uniquePaths(denyReadLiterals) {
			quoted, err := sbplString(p)
			if err != nil {
				return "", err
			}
			b.WriteString("  (literal " + quoted + ")\n")
		}
		b.WriteString(")\n")
	}
	if opts.GlobalExtensionDir != "" {
		code, err := sbplString(opts.GlobalExtensionDir)
		if err != nil {
			return "", err
		}
		b.WriteString("(allow file-read* (subpath " + code + "))\n")
		for _, parent := range []string{filepath.Dir(opts.GlobalExtensionDir), filepath.Dir(filepath.Dir(opts.GlobalExtensionDir))} {
			path, err := sbplString(parent)
			if err != nil {
				return "", err
			}
			b.WriteString("(allow file-read-metadata (literal " + path + "))\n")
		}
	}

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
		rawAllowed := []string{absWS, "/private/tmp", "/tmp"}
		if cmdTmpDir != "" {
			rawAllowed = append(rawAllowed, cmdTmpDir)
		}
		rawAllowed = append(rawAllowed, commonCacheDirs()...)
		rawAllowed = append(rawAllowed, opts.WritablePaths...)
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

		// Protect Git metadata (.git) and project agent config (.cobo) inside the workspace.
		protected := uniquePaths([]string{
			filepath.Join(absWS, ".git"),
			filepath.Join(absWS, ".cobo"),
			opts.GlobalExtensionDir,
		})
		b.WriteString("(deny file-write*\n")
		for _, p := range protected {
			quoted, err := sbplString(p)
			if err != nil {
				return "", err
			}
			b.WriteString("  (subpath " + quoted + ")\n")
		}
		b.WriteString(")\n")
	}

	if !opts.AllowNetwork {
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
	if err == nil || !sandboxed(mode) {
		return false
	}
	lower := strings.ToLower(output)
	if strings.Contains(lower, "sandbox_apply") || strings.HasPrefix(lower, "bwrap:") {
		return false
	}
	return strings.Contains(lower, "operation not permitted") || strings.Contains(lower, "read-only file system") ||
		(runtime.GOOS == "linux" && strings.Contains(lower, "permission denied"))
}

func sandboxErrorHint(mode string, allowNetwork bool) string {
	net := "and outbound network is disabled"
	if allowNetwork {
		net = "with network access enabled"
	}
	if mode == ModeReadOnly {
		return fmt.Sprintf("[sandbox: blocked by %s sandbox (all filesystem writes denied %s); switch session mode with /mode to grant write access]", mode, net)
	}
	return fmt.Sprintf("[sandbox: blocked by %s sandbox (writes restricted to workspace, temporary files, and allowed paths %s); switch session mode with /mode to full-access if broader host access is required]", mode, net)
}

var errSandboxUnavailable = errors.New("OS sandbox unavailable")
