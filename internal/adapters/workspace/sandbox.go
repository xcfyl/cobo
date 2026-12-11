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
	Sandbox            string            // "", "read-only", "workspace-write", "full-access"
	ModeFunc           func() string     `json:"-"` // optional live session-mode resolver overriding static Sandbox
	AllowNetwork       bool
	HomeDir            string            // Cobo data dir (~/.cobo) protected from sandboxed reads
	ExtraReadDirs      []string          // existing, read-only external directories
	WritablePaths      []string          // optional additional writable paths in workspace-write mode
	ScratchDir         string            // optional run-scoped persistent private $TMPDIR reused across commands
	SpillDir           string            // optional directory to spill full untruncated command logs
	CallID             string            // tool call ID used as spill filename
	GlobalExtensionDir string            // read-only code for one installed extension
	Env                map[string]string // command environment overrides applied inside the sandbox
}

// EffectiveSandbox returns the live sandbox mode, consulting ModeFunc when set.
func (o CommandOptions) EffectiveSandbox() string {
	if o.ModeFunc != nil {
		if m := strings.TrimSpace(o.ModeFunc()); ValidMode(m) {
			return m
		}
	}
	return o.Sandbox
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
	opts.Sandbox = opts.EffectiveSandbox()
	c := toolCommand{program: program, args: args, env: Environment()}
	if opts.Sandbox == "" || opts.Sandbox == ModeFullAccess {
		if opts.ScratchDir != "" {
			sandboxTempEnvironment(&c, opts.ScratchDir, opts.Sandbox)
		}
		for key, value := range opts.Env {
			c.env = withEnvOverride(c.env, key, value)
		}
		return c, nil
	}
	if !sandboxed(opts.Sandbox) {
		return toolCommand{}, fmt.Errorf("invalid sandbox mode %q", opts.Sandbox)
	}
	root, dir, err := sandboxWorkspace(root, dir, opts.HomeDir)
	if err != nil {
		return toolCommand{}, err
	}
	if err := addSandboxEnvironment(&c, opts.Env); err != nil {
		return toolCommand{}, err
	}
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
	dirs := []string{goCacheDir()}
	for _, envKey := range []string{"GOMODCACHE", "NPM_CONFIG_CACHE", "UV_CACHE_DIR", "PIP_CACHE_DIR"} {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			dirs = append(dirs, v)
		}
	}
	var optional []string
	if cache, err := os.UserCacheDir(); err == nil {
		optional = append(optional, filepath.Join(cache, "pip"), filepath.Join(cache, "uv"))
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".npm", "_cacache"), filepath.Join(home, ".npm", "_npx"))
		if os.Getenv("GOMODCACHE") == "" {
			goPath := filepath.Join(home, "go")
			if env := filepath.SplitList(os.Getenv("GOPATH")); len(env) > 0 && filepath.IsAbs(env[0]) {
				goPath = env[0]
			}
			dirs = append(dirs, filepath.Join(goPath, "pkg", "mod"))
		}
		cargo := os.Getenv("CARGO_HOME")
		if cargo == "" {
			cargo = filepath.Join(home, ".cargo")
		}
		dirs = append(dirs, filepath.Join(cargo, "registry"), filepath.Join(cargo, "git"))
	}
	for _, path := range optional {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			dirs = append(dirs, path)
		}
	}
	return dirs
}

func sandboxTempEnvironment(c *toolCommand, scratch, mode string) {
	if scratch != "" {
		c.env = withEnvOverride(c.env, "TMPDIR", scratch)
		c.env = withEnvOverride(c.env, "TMP", scratch)
		c.env = withEnvOverride(c.env, "TEMP", scratch)
		if runtime.GOOS == "darwin" {
			c.env = withEnvOverride(c.env, "TMPPREFIX", filepath.Join(scratch, "zsh"))
		}
	}
	configureDarwinDeveloperToolchain(c)
	if mode == ModeWorkspaceWrite && scratch != "" && os.Getenv("GOCACHE") == "" {
		if _, err := os.Stat(goCacheDir()); errors.Is(err, os.ErrNotExist) {
			c.env = withEnvOverride(c.env, "GOCACHE", filepath.Join(scratch, "go-build"))
		}
	}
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
			filepath.Join(home, ".git-credentials"),
		)
	}
	return uniquePaths(raw)
}

// gitReadConfigPaths returns system and user Git configuration paths that must
// be readable (or return ENOENT rather than EPERM when absent) so Apple CLT,
// Homebrew, MacPorts, and system git binaries do not abort with exit 128 under
// Seatbelt. Plaintext credentials (~/.git-credentials) are strictly excluded
// via sensitiveReadDenyPaths.
func gitReadConfigPaths(coboHome string) (literals []string, subpaths []string) {
	protected := sensitiveReadDenyPaths(coboHome)
	allowed := func(p string) bool {
		if strings.TrimSpace(p) == "" {
			return false
		}
		if pathIn(p, protected) {
			return false
		}
		if resolved, err := filepath.EvalSymlinks(p); err == nil && pathIn(filepath.Clean(resolved), protected) {
			return false
		}
		return true
	}
	sysCandidates := []string{
		"/etc/gitconfig",
		"/etc/gitattributes",
		"/opt/homebrew/etc/gitconfig",
		"/opt/homebrew/etc/gitattributes",
		"/usr/local/etc/gitconfig",
		"/usr/local/etc/gitattributes",
		"/opt/local/etc/gitconfig",
		"/opt/local/etc/gitattributes",
	}
	if prefix := strings.TrimSpace(os.Getenv("HOMEBREW_PREFIX")); prefix != "" && filepath.IsAbs(prefix) {
		sysCandidates = append(sysCandidates,
			filepath.Join(prefix, "etc", "gitconfig"),
			filepath.Join(prefix, "etc", "gitattributes"),
		)
	}
	for _, envKey := range []string{"GIT_CONFIG_SYSTEM", "GIT_CONFIG_GLOBAL"} {
		if p := strings.TrimSpace(os.Getenv(envKey)); p != "" && filepath.IsAbs(p) {
			sysCandidates = append(sysCandidates, p)
		}
	}
	for _, p := range sysCandidates {
		if allowed(p) {
			literals = append(literals, p)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, p := range []string{
			filepath.Join(home, ".gitconfig"),
			filepath.Join(home, ".gitignore_global"),
			filepath.Join(home, ".gitattributes"),
		} {
			if allowed(p) {
				literals = append(literals, p)
			}
		}
		cfgDir := filepath.Join(home, ".config", "git")
		if allowed(cfgDir) {
			subpaths = append(subpaths, cfgDir)
		}
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" && filepath.IsAbs(xdg) {
		xdgGit := filepath.Join(xdg, "git")
		if allowed(xdgGit) {
			subpaths = append(subpaths, xdgGit)
		}
	}
	return uniquePaths(literals), uniquePaths(subpaths)
}

func sbplRegexString(pattern string) (string, error) {
	if pattern == "" || strings.ContainsAny(pattern, "\x00\r\n") {
		return "", fmt.Errorf("invalid sandbox regex %q", pattern)
	}
	escaped := strings.ReplaceAll(pattern, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `#"` + escaped + `"`, nil
}

// SeatbeltPolicy builds a macOS sandbox-exec (SBPL) policy for mode.
func SeatbeltPolicy(workspaceDir, mode, cmdTmpDir string, allowNetwork bool) (string, error) {
	return SeatbeltPolicyWithOptions(workspaceDir, cmdTmpDir, CommandOptions{
		Sandbox:      mode,
		AllowNetwork: allowNetwork,
	})
}

var seatbeltRuntimePaths = []string{
	"/bin", "/sbin", "/usr/bin", "/usr/sbin", "/usr/lib", "/usr/libexec", "/usr/share",
	"/usr/local/bin", "/usr/local/lib", "/usr/local/share", "/usr/local/go", "/usr/local/Cellar", "/usr/local/opt",
	"/opt/homebrew/bin", "/opt/homebrew/sbin", "/opt/homebrew/lib", "/opt/homebrew/share", "/opt/homebrew/Cellar", "/opt/homebrew/opt",
	"/opt/homebrew/etc/openssl@3/openssl.cnf", "/usr/local/etc/openssl@3/openssl.cnf",
	"/System/Library", "/System/Cryptexes", "/System/Volumes/Preboot/Cryptexes/OS", "/Library/Apple", "/Library/Developer/CommandLineTools", "/Library/Frameworks",
	"/Library/Preferences", "/private/var/db/timezone",
	"/Applications/Xcode.app/Contents", "/private/var/select/sh", "/private/var/db/xcode_select_link",
	"/etc/ssl", "/etc/hosts", "/etc/resolv.conf", "/private/etc/localtime", "/etc/zshenv", "/etc/zshrc", "/etc/passwd", "/etc/group",
}

// SeatbeltPolicyWithOptions limits filesystem access while leaving unrelated
// Seatbelt operations at their defaults.
func SeatbeltPolicyWithOptions(workspaceDir, cmdTmpDir string, opts CommandOptions) (string, error) {
	mode := opts.EffectiveSandbox()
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

	extraReads := sandboxExtraPaths(absWS, opts.HomeDir, opts.ExtraReadDirs, true)
	readable := append([]string{absWS, cmdTmpDir}, seatbeltRuntimePaths...)
	readable = append(readable, darwinDeveloperDirs()...)
	readable = append(readable, toolchainReadPaths(opts.HomeDir)...)
	readable = append(readable, extraReads...)
	caches := sandboxExtraPaths(absWS, opts.HomeDir, commonCacheDirs(), true)
	readable = append(readable, caches...)

	var extraWrites []string
	writable := []string{absWS, cmdTmpDir}
	if mode == ModeWorkspaceWrite {
		scratchRoots := []string{"/private/tmp", "/private/var/tmp"}
		readable = append(readable, scratchRoots...)
		writable = append(writable, scratchRoots...)
		extraWrites = sandboxExtraPaths(absWS, opts.HomeDir, opts.WritablePaths, false)
		readable = append(readable, extraWrites...)
		writable = append(writable, caches...)
		writable = append(writable, extraWrites...)
	}
	protected := sensitiveReadDenyPaths(opts.HomeDir)
	var exceptions, nestedProtected []string
	for _, path := range protected {
		if pathWithin(path, absWS) {
			nestedProtected = append(nestedProtected, path)
		}
	}
	for _, home := range coboDataPaths(opts.HomeDir) {
		if parent := filepath.Join(home, "worktrees"); absWS != parent && pathWithin(absWS, parent) {
			exceptions = append(exceptions, absWS)
			break
		}
	}
	gitLiterals, gitSubpaths := gitReadConfigPaths(opts.HomeDir)
	userTmp := darwinUserTempDir()
	var xcrunRegex string
	if userTmp != "" {
		if q, qErr := sbplRegexString("^" + regexp.QuoteMeta(userTmp) + "/xcrun_db.*$"); qErr == nil {
			xcrunRegex = q
		}
	}

	readExceptions := append([]string{opts.GlobalExtensionDir}, exceptions...)
	readOps := "file-read* file-map-executable process-exec"
	b.WriteString("(deny " + readOps + ")\n")
	// The dynamic loader opens the root directory during startup.
	b.WriteString("(allow file-read-data (literal \"/\"))\n")
	if err := seatbeltPathRule(&b, "allow "+readOps, "subpath", append(readable, gitSubpaths...)); err != nil {
		return "", err
	}
	if err := seatbeltPathRule(&b, "allow file-read*", "literal", gitLiterals); err != nil {
		return "", err
	}
	if xcrunRegex != "" {
		b.WriteString("(allow file-read* (regex " + xcrunRegex + "))\n")
	}
	for _, rule := range []struct {
		action string
		paths  []string
	}{{"deny", protected}, {"allow", exceptions}, {"deny", nestedProtected}, {"allow", []string{opts.GlobalExtensionDir}}} {
		if err := seatbeltPathRule(&b, rule.action+" "+readOps, "subpath", rule.paths); err != nil {
			return "", err
		}
	}
	parents := []string{
		"/var", "/tmp", "/etc",
		"/System", "/System/Volumes", "/System/Volumes/Data",
		"/private/var/db", "/private/var/folders",
	}
	metaTargets := append(append([]string(nil), readable...), readExceptions...)
	metaTargets = append(metaTargets, gitLiterals...)
	metaTargets = append(metaTargets, gitSubpaths...)
	if userTmp != "" {
		parents = append(parents, userTmp)
		metaTargets = append(metaTargets, userTmp)
	}
	for _, path := range uniquePaths(metaTargets) {
		for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
			parents = append(parents, parent)
			if parent == "/" {
				break
			}
		}
	}
	if err := seatbeltPathRule(&b, "allow file-read-metadata", "literal", parents); err != nil {
		return "", err
	}

	b.WriteString("(deny file-write*)\n")
	b.WriteString(`(allow file-read* file-write*
  (literal "/dev/null")
  (literal "/dev/zero")
  (literal "/dev/tty")
  (literal "/dev/ptmx")
  (literal "/dev/dtracehelper")
  (regex #"^/dev/ttys[0-9]+$")
  (regex #"^/dev/fd/"))` + "\n")
	if xcrunRegex != "" {
		b.WriteString("(allow file-write* (regex " + xcrunRegex + "))\n")
	}

	switch mode {
	case ModeReadOnly:
		// Allow writing only to the command's private ephemeral $TMPDIR (never workspace or host /tmp)
		// so shells (zsh heredocs), pipes, and read-only tooling work cleanly.
		if cleanTmp := strings.TrimSpace(cmdTmpDir); cleanTmp != "" && !pathIn(cleanTmp, protected) && !pathWithin(cleanTmp, absWS) {
			if err := seatbeltPathRule(&b, "allow file-write*", "subpath", []string{cleanTmp}); err != nil {
				return "", err
			}
			if err := seatbeltPathRule(&b, "deny file-write*", "subpath", protected); err != nil {
				return "", err
			}
		}
	case ModeWorkspaceWrite:
		metadata := []string{
			filepath.Join(absWS, ".git"),
			filepath.Join(absWS, ".cobo"),
			opts.GlobalExtensionDir,
		}
		if resolvedWS, rErr := filepath.EvalSymlinks(absWS); rErr == nil {
			resolvedWS = filepath.Clean(resolvedWS)
			if resolvedWS != absWS {
				metadata = append(metadata,
					filepath.Join(resolvedWS, ".git"),
					filepath.Join(resolvedWS, ".cobo"),
				)
			}
		}
		metadata = append(metadata, nestedProtected...)
		// Keep explicit ExtraReadDirs strictly read-only even if located under /private/tmp.
		for _, roDir := range extraReads {
			if !pathWithin(roDir, absWS) && !pathIn(roDir, extraWrites) {
				metadata = append(metadata, roDir)
			}
		}
		for _, rule := range []struct {
			action string
			paths  []string
		}{{"allow", writable}, {"deny", protected}, {"allow", exceptions}, {"deny", metadata}} {
			if err := seatbeltPathRule(&b, rule.action+" file-write*", "subpath", rule.paths); err != nil {
				return "", err
			}
		}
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

func seatbeltPathRule(b *strings.Builder, operation, filter string, paths []string) error {
	paths = uniquePaths(paths)
	if len(paths) == 0 {
		return nil
	}
	b.WriteString("(" + operation + "\n")
	for _, path := range paths {
		quoted, err := sbplString(path)
		if err != nil {
			return err
		}
		b.WriteString("  (" + filter + " " + quoted + ")\n")
	}
	b.WriteString(")\n")
	return nil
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
		return fmt.Sprintf("[sandbox: blocked by %s sandbox (all filesystem writes denied %s); switch session permission with /permission to grant write access]", mode, net)
	}
	return fmt.Sprintf("[sandbox: blocked by %s sandbox (writes restricted to workspace, temporary files, and allowed paths %s); switch session permission with /permission to full-access if broader host access is required]", mode, net)
}

var errSandboxUnavailable = errors.New("OS sandbox unavailable")
