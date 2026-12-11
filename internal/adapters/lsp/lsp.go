package lsp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
)

const (
	maxFileBytes       = 4 << 20  // 4 MiB file sync / snippet read cap
	maxMessageBytes    = 64 << 20 // 64 MiB JSON-RPC body safety cap
	maxStderrTailBytes = 8 << 10  // 8 KiB bounded stderr tail buffer
	maxDiagnostics     = 50
	maxReferences      = 80
	maxDefinitions     = 80
	maxSnippetRunes    = 200

	defaultInitTimeout     = 30 * time.Second
	defaultDiagWait        = 400 * time.Millisecond
	defaultShutdownTimeout = 500 * time.Millisecond
	defaultExitWait        = 500 * time.Millisecond
)

var errManagerClosed = errors.New("LSP manager is closed")

// ServerConfig specifies a language server executable and optional arguments.
type ServerConfig struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

type languageSpec struct {
	serverKey  string
	languageID string
	defaultCfg ServerConfig
}

var defaultLanguages = map[string]languageSpec{
	".go": {
		serverKey:  "go",
		languageID: "go",
		defaultCfg: ServerConfig{Command: "gopls"},
	},
	".ts": {
		serverKey:  "typescript",
		languageID: "typescript",
		defaultCfg: ServerConfig{Command: "typescript-language-server", Args: []string{"--stdio"}},
	},
	".tsx": {
		serverKey:  "typescript",
		languageID: "typescriptreact",
		defaultCfg: ServerConfig{Command: "typescript-language-server", Args: []string{"--stdio"}},
	},
	".js": {
		serverKey:  "typescript",
		languageID: "javascript",
		defaultCfg: ServerConfig{Command: "typescript-language-server", Args: []string{"--stdio"}},
	},
	".mjs": {
		serverKey:  "typescript",
		languageID: "javascript",
		defaultCfg: ServerConfig{Command: "typescript-language-server", Args: []string{"--stdio"}},
	},
	".cjs": {
		serverKey:  "typescript",
		languageID: "javascript",
		defaultCfg: ServerConfig{Command: "typescript-language-server", Args: []string{"--stdio"}},
	},
	".jsx": {
		serverKey:  "typescript",
		languageID: "javascriptreact",
		defaultCfg: ServerConfig{Command: "typescript-language-server", Args: []string{"--stdio"}},
	},
	".py": {
		serverKey:  "python",
		languageID: "python",
		defaultCfg: ServerConfig{Command: "pyright-langserver", Args: []string{"--stdio"}},
	},
	".pyi": {
		serverKey:  "python",
		languageID: "python",
		defaultCfg: ServerConfig{Command: "pyright-langserver", Args: []string{"--stdio"}},
	},
	".rs": {
		serverKey:  "rust",
		languageID: "rust",
		defaultCfg: ServerConfig{Command: "rust-analyzer"},
	},
}

type resolvedServer struct {
	instanceKey string
	languageID  string
	config      ServerConfig
}

// Manager manages lazily started stdio JSON-RPC LSP client sessions scoped to a workspace.
type Manager struct {
	workspace string
	env       []string
	overrides map[string]ServerConfig
	sandbox   *workspace.CommandOptions

	baseCtx    context.Context
	cancelBase context.CancelFunc

	mu          sync.Mutex
	closed      bool
	servers     map[string]*client
	starting    map[string]chan struct{}
	unavailable map[string]bool
	warmWG      sync.WaitGroup
}

// NewManager creates an LSP manager bound to workspace.
// If env is non-empty, spawned server processes use env; otherwise they inherit os.Environ().
// overrides may key by server key ("go", "typescript", "python", "rust"), languageID,
// or file extension with or without a leading dot (".py" or "py"). An override with an
// empty Command disables LSP support for that language.
func NewManager(workspace string, env []string, overrides map[string]ServerConfig) *Manager {
	ctx, cancel := context.WithCancel(context.Background())

	var envCopy []string
	if len(env) > 0 {
		envCopy = slices.Clone(env)
	}

	ovrCopy := make(map[string]ServerConfig, len(overrides))
	for k, v := range overrides {
		nk := strings.ToLower(strings.TrimSpace(k))
		if nk == "" {
			continue
		}
		ovrCopy[nk] = ServerConfig{
			Command: strings.TrimSpace(v.Command),
			Args:    slices.Clone(v.Args),
		}
	}

	return &Manager{
		workspace:   workspace,
		env:         envCopy,
		overrides:   ovrCopy,
		baseCtx:     ctx,
		cancelBase:  cancel,
		servers:     make(map[string]*client),
		starting:    make(map[string]chan struct{}),
		unavailable: make(map[string]bool),
	}
}

// NewSandboxedManager applies the run's subprocess policy to its language servers.
func NewSandboxedManager(dir string, overrides map[string]ServerConfig, opts workspace.CommandOptions) *Manager {
	m := NewManager(dir, workspace.Environment(), overrides)
	m.sandbox = &opts
	return m
}

// Close gracefully shuts down all running language server subprocesses.
func (m *Manager) Close() error {
	if m == nil {
		return nil
	}

	m.cancelBase()

	m.mu.Lock()
	if m.closed {
		waitChs := make([]chan struct{}, 0, len(m.starting))
		for _, ch := range m.starting {
			waitChs = append(waitChs, ch)
		}
		m.mu.Unlock()
		for _, ch := range waitChs {
			<-ch
		}
		m.warmWG.Wait()
		return nil
	}
	m.closed = true
	active := make([]*client, 0, len(m.servers))
	for k, c := range m.servers {
		active = append(active, c)
		delete(m.servers, k)
	}
	waitChs := make([]chan struct{}, 0, len(m.starting))
	for _, ch := range m.starting {
		waitChs = append(waitChs, ch)
	}
	m.mu.Unlock()

	var errs []error
	for _, c := range active {
		if err := c.close(); err != nil {
			errs = append(errs, err)
		}
	}
	for _, ch := range waitChs {
		<-ch
	}
	m.warmWG.Wait()
	return errors.Join(errs...)
}

// Diagnostics synchronizes relPath and returns formatted diagnostics reported by its language server.
func (m *Manager) Diagnostics(ctx context.Context, relPath string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}

	rootReal, absPath, displayRel, err := m.resolveFilePath(relPath)
	if err != nil {
		return "", err
	}
	srv, err := m.resolveServer(absPath, displayRel)
	if err != nil {
		return "", err
	}

	var result string
	err = m.withClient(ctx, rootReal, srv, func(c *client) error {
		synced, err := c.syncFile(absPath, displayRel, srv.languageID)
		if err != nil {
			return err
		}
		diags, err := c.waitDiagnostics(ctx, synced.normURI, synced.version, synced.prevSeq, defaultDiagWait)
		if err != nil {
			return err
		}
		result = formatDiagnostics(synced.relPath, synced.data, diags)
		return nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

// Definition synchronizes relPath and queries textDocument/definition at the 1-based line and col.
func (m *Manager) Definition(ctx context.Context, relPath string, line, col int) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if line < 1 || col < 1 {
		return "", fmt.Errorf("line and col must be >= 1 (got line=%d, col=%d)", line, col)
	}

	rootReal, absPath, displayRel, err := m.resolveFilePath(relPath)
	if err != nil {
		return "", err
	}
	srv, err := m.resolveServer(absPath, displayRel)
	if err != nil {
		return "", err
	}

	var result string
	err = m.withClient(ctx, rootReal, srv, func(c *client) error {
		synced, err := c.syncFile(absPath, displayRel, srv.languageID)
		if err != nil {
			return err
		}
		pos := toLSPPosition(synced.data, line, col)
		params := map[string]any{
			"textDocument": map[string]any{"uri": synced.uri},
			"position":     pos,
		}
		raw, err := c.call(ctx, "textDocument/definition", params)
		if err != nil {
			return err
		}
		locs, err := parseLocations(raw)
		if err != nil {
			return fmt.Errorf("parse definition response: %w", err)
		}
		if len(locs) == 0 {
			result = fmt.Sprintf("No definition found for %s:%d:%d.", synced.relPath, line, col)
			return nil
		}
		result = formatLocations(rootReal, locs, maxDefinitions)
		return nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

// References synchronizes relPath and queries textDocument/references at the 1-based line and col.
func (m *Manager) References(ctx context.Context, relPath string, line, col int, includeDecl bool) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if line < 1 || col < 1 {
		return "", fmt.Errorf("line and col must be >= 1 (got line=%d, col=%d)", line, col)
	}

	rootReal, absPath, displayRel, err := m.resolveFilePath(relPath)
	if err != nil {
		return "", err
	}
	srv, err := m.resolveServer(absPath, displayRel)
	if err != nil {
		return "", err
	}

	var result string
	err = m.withClient(ctx, rootReal, srv, func(c *client) error {
		synced, err := c.syncFile(absPath, displayRel, srv.languageID)
		if err != nil {
			return err
		}
		pos := toLSPPosition(synced.data, line, col)
		params := map[string]any{
			"textDocument": map[string]any{"uri": synced.uri},
			"position":     pos,
			"context": map[string]any{
				"includeDeclaration": includeDecl,
			},
		}
		raw, err := c.call(ctx, "textDocument/references", params)
		if err != nil {
			return err
		}
		locs, err := parseLocations(raw)
		if err != nil {
			return fmt.Errorf("parse references response: %w", err)
		}
		if len(locs) == 0 {
			result = fmt.Sprintf("No references found for %s:%d:%d.", synced.relPath, line, col)
			return nil
		}
		result = formatLocations(rootReal, locs, maxReferences)
		return nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

func (m *Manager) withClient(ctx context.Context, rootReal string, srv resolvedServer, fn func(*client) error) error {
	for attempt := range 2 {
		c, reused, err := m.getOrStartClient(ctx, rootReal, srv)
		if err != nil {
			return err
		}
		err = fn(c)
		if err == nil {
			return nil
		}
		var terr *transportError
		if errors.As(err, &terr) {
			m.evictClient(srv.instanceKey, c)
			if reused && attempt == 0 && ctx.Err() == nil && !m.isClosed() {
				continue
			}
		}
		return err
	}
	return nil
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

func (m *Manager) evictClient(key string, target *client) {
	m.mu.Lock()
	shouldClose := false
	if cur, ok := m.servers[key]; ok && cur == target {
		delete(m.servers, key)
		shouldClose = true
	}
	m.mu.Unlock()
	if shouldClose {
		_ = target.close()
	}
}

func (m *Manager) getOrStartClient(ctx context.Context, rootReal string, srv resolvedServer) (*client, bool, error) {
	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, false, errManagerClosed
		}
		if existing, ok := m.servers[srv.instanceKey]; ok {
			if !existing.isDead() {
				m.mu.Unlock()
				return existing, true, nil
			}
			delete(m.servers, srv.instanceKey)
			m.mu.Unlock()
			_ = existing.close()
			continue
		}
		if waitCh, ok := m.starting[srv.instanceKey]; ok {
			m.mu.Unlock()
			select {
			case <-waitCh:
				continue
			case <-ctx.Done():
				return nil, false, ctx.Err()
			case <-m.baseCtx.Done():
				return nil, false, errManagerClosed
			}
		}

		startCh := make(chan struct{})
		m.starting[srv.instanceKey] = startCh
		m.mu.Unlock()

		c, err := m.startAndInitialize(ctx, rootReal, srv.config)

		m.mu.Lock()
		delete(m.starting, srv.instanceKey)
		if err != nil {
			close(startCh)
			m.mu.Unlock()
			return nil, false, err
		}
		if m.closed {
			m.mu.Unlock()
			_ = c.close()
			close(startCh)
			return nil, false, errManagerClosed
		}
		c.srv = srv
		m.servers[srv.instanceKey] = c
		close(startCh)
		m.mu.Unlock()
		return c, false, nil
	}
}

func (m *Manager) serverCommand(program string, args []string, dir string) (*exec.Cmd, func(), error) {
	if m.sandbox != nil {
		return workspace.NewCommandWithOptions(context.Background(), m.workspace, dir, program, args, *m.sandbox)
	}
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	if len(m.env) > 0 {
		cmd.Env = slices.Clone(m.env)
	}
	return cmd, func() {}, nil
}

func (m *Manager) startAndInitialize(ctx context.Context, rootReal string, cfg ServerConfig) (*client, error) {
	binPath, err := lookPathWithEnv(cfg.Command, m.env)
	if err != nil {
		return nil, fmt.Errorf("LSP server binary %q not found in PATH (%w); install %q or configure lsp.servers in ~/.cobo/config.json", cfg.Command, err, cfg.Command)
	}

	initCtx := ctx
	var cancelTimeout context.CancelFunc
	if _, hasDeadline := initCtx.Deadline(); !hasDeadline {
		initCtx, cancelTimeout = context.WithTimeout(initCtx, defaultInitTimeout)
		defer cancelTimeout()
	}
	initCtx, cancelMerged := context.WithCancel(initCtx)
	defer cancelMerged()
	stopWatch := context.AfterFunc(m.baseCtx, cancelMerged)
	defer stopWatch()

	cmd, cleanup, err := m.serverCommand(binPath, cfg.Args, rootReal)
	if err != nil {
		return nil, fmt.Errorf("prepare LSP server %q: %w", cfg.Command, err)
	}
	c, err := spawnClient(cmd, cleanup)
	if err != nil {
		return nil, fmt.Errorf("start LSP server %q: %w", cfg.Command, err)
	}

	rootURI := pathToURI(rootReal)
	rootName := filepath.Base(rootReal)
	initParams := map[string]any{
		"processId": os.Getpid(),
		"clientInfo": map[string]any{
			"name":    "cobo",
			"version": "1.0.0",
		},
		"rootPath": rootReal,
		"rootUri":  rootURI,
		"workspaceFolders": []map[string]any{
			{
				"uri":  rootURI,
				"name": rootName,
			},
		},
		"capabilities": map[string]any{
			"workspace": map[string]any{
				"workspaceFolders": true,
				"symbol": map[string]any{
					"dynamicRegistration": false,
				},
			},
			"textDocument": map[string]any{
				"synchronization": map[string]any{
					"dynamicRegistration": false,
					"willSave":            false,
					"willSaveWaitUntil":   false,
					"didSave":             true,
				},
				"publishDiagnostics": map[string]any{
					"relatedInformation": true,
					"versionSupport":     true,
				},
				"definition": map[string]any{
					"dynamicRegistration": false,
					"linkSupport":         true,
				},
				"references": map[string]any{
					"dynamicRegistration": false,
				},
				"hover": map[string]any{
					"dynamicRegistration": false,
					"contentFormat":       []string{"markdown", "plaintext"},
				},
				"documentSymbol": map[string]any{
					"dynamicRegistration":               false,
					"hierarchicalDocumentSymbolSupport": true,
				},
			},
		},
	}

	if _, err := c.call(initCtx, "initialize", initParams); err != nil {
		_ = c.close()
		if m.baseCtx.Err() != nil {
			return nil, errManagerClosed
		}
		return nil, fmt.Errorf("initialize LSP server %q: %w", cfg.Command, err)
	}
	if err := c.notify("initialized", map[string]any{}); err != nil {
		_ = c.close()
		return nil, fmt.Errorf("send initialized notification to %q: %w", cfg.Command, err)
	}
	return c, nil
}

func (m *Manager) resolveServer(absPath, displayRel string) (resolvedServer, error) {
	ext := strings.ToLower(filepath.Ext(absPath))
	if ext == "" {
		return resolvedServer{}, fmt.Errorf("unsupported file %q (no file extension): no default LSP server; configure one under lsp.servers in ~/.cobo/config.json", displayRel)
	}
	bareExt := strings.TrimPrefix(ext, ".")

	if spec, ok := defaultLanguages[ext]; ok {
		cfg := ServerConfig{
			Command: spec.defaultCfg.Command,
			Args:    slices.Clone(spec.defaultCfg.Args),
		}
		// Match most specific override key first: ".ext", "ext", languageID, serverKey.
		for _, candidate := range []string{ext, bareExt, spec.languageID, spec.serverKey} {
			if ovr, found := m.overrides[candidate]; found {
				if ovr.Command == "" {
					return resolvedServer{}, fmt.Errorf("LSP server for %q is disabled via lsp.servers in ~/.cobo/config.json", ext)
				}
				cfg = ServerConfig{
					Command: ovr.Command,
					Args:    slices.Clone(ovr.Args),
				}
				break
			}
		}
		return resolvedServer{
			instanceKey: makeInstanceKey(spec.serverKey, cfg),
			languageID:  spec.languageID,
			config:      cfg,
		}, nil
	}

	// Support custom extension overrides keyed by ".ext" or "ext".
	for _, candidate := range []string{ext, bareExt} {
		if ovr, found := m.overrides[candidate]; found {
			if ovr.Command == "" {
				return resolvedServer{}, fmt.Errorf("LSP server for %q is disabled via lsp.servers in ~/.cobo/config.json", ext)
			}
			cfg := ServerConfig{
				Command: ovr.Command,
				Args:    slices.Clone(ovr.Args),
			}
			return resolvedServer{
				instanceKey: makeInstanceKey(bareExt, cfg),
				languageID:  bareExt,
				config:      cfg,
			}, nil
		}
	}

	return resolvedServer{}, fmt.Errorf("unsupported file extension %q: no default LSP server; configure one under lsp.servers in ~/.cobo/config.json", ext)
}

func makeInstanceKey(group string, cfg ServerConfig) string {
	var b strings.Builder
	b.WriteString(group)
	b.WriteByte(0)
	b.WriteString(cfg.Command)
	for _, arg := range cfg.Args {
		b.WriteByte(0)
		b.WriteString(arg)
	}
	return b.String()
}

func (m *Manager) resolveWorkspaceRoot() (string, error) {
	if strings.TrimSpace(m.workspace) == "" {
		return "", errors.New("workspace path is empty")
	}
	rootAbs, err := filepath.Abs(m.workspace)
	if err != nil {
		return "", fmt.Errorf("resolve workspace path: %w", err)
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("resolve workspace symlinks: %w", err)
	}
	rootInfo, err := os.Stat(rootReal)
	if err != nil {
		return "", fmt.Errorf("stat workspace: %w", err)
	}
	if !rootInfo.IsDir() {
		return "", fmt.Errorf("workspace %q is not a directory", m.workspace)
	}
	return rootReal, nil
}

func (m *Manager) resolveFilePath(relPath string) (rootReal, targetReal, displayRel string, err error) {
	if strings.TrimSpace(relPath) == "" {
		return "", "", "", errors.New("file path is empty")
	}
	if strings.ContainsRune(relPath, 0) {
		return "", "", "", errors.New("file path contains NUL byte")
	}
	rootAbs, err := filepath.Abs(m.workspace)
	if err != nil {
		return "", "", "", fmt.Errorf("resolve workspace path: %w", err)
	}
	rootReal, err = m.resolveWorkspaceRoot()
	if err != nil {
		return "", "", "", err
	}

	var candidateAbs string
	if filepath.IsAbs(relPath) {
		candidateAbs, err = filepath.Abs(relPath)
		if err != nil {
			return "", "", "", fmt.Errorf("resolve file path %q: %w", relPath, err)
		}
		if !isWithinDir(rootAbs, candidateAbs) && !isWithinDir(rootReal, candidateAbs) {
			return "", "", "", fmt.Errorf("path %q escapes workspace boundary", relPath)
		}
	} else {
		if escapesViaDotDot(relPath) {
			return "", "", "", fmt.Errorf("path %q escapes workspace boundary", relPath)
		}
		candidateAbs, err = filepath.Abs(filepath.Join(rootReal, relPath))
		if err != nil {
			return "", "", "", fmt.Errorf("resolve file path %q: %w", relPath, err)
		}
		if !isWithinDir(rootReal, candidateAbs) {
			return "", "", "", fmt.Errorf("path %q escapes workspace boundary", relPath)
		}
	}

	targetReal, err = filepath.EvalSymlinks(candidateAbs)
	if err != nil {
		if info, lerr := os.Lstat(candidateAbs); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
			if dest, rerr := os.Readlink(candidateAbs); rerr == nil {
				if !filepath.IsAbs(dest) {
					dest = filepath.Join(filepath.Dir(candidateAbs), dest)
				}
				destClean := filepath.Clean(dest)
				if !isWithinDir(rootReal, destClean) && !isWithinDir(rootAbs, destClean) {
					return "", "", "", fmt.Errorf("path %q escapes workspace boundary via symlink", relPath)
				}
			}
		}
		return "", "", "", fmt.Errorf("resolve file %q: %w", relPath, err)
	}

	if !isWithinDir(rootReal, targetReal) {
		return "", "", "", fmt.Errorf("path %q escapes workspace boundary via symlink", relPath)
	}

	info, err := os.Stat(targetReal)
	if err != nil {
		return "", "", "", fmt.Errorf("stat file %q: %w", relPath, err)
	}
	if info.IsDir() {
		return "", "", "", fmt.Errorf("path %q is a directory", relPath)
	}

	rel, err := filepath.Rel(rootReal, targetReal)
	if err != nil {
		return "", "", "", fmt.Errorf("compute relative path for %q: %w", relPath, err)
	}
	return rootReal, targetReal, filepath.ToSlash(rel), nil
}

func escapesViaDotDot(p string) bool {
	depth := 0
	parts := strings.FieldsFunc(p, func(r rune) bool {
		return r == '/' || r == filepath.Separator
	})
	for _, part := range parts {
		switch part {
		case "", ".":
		case "..":
			depth--
			if depth < 0 {
				return true
			}
		default:
			depth++
		}
	}
	return false
}

func isWithinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func lookPathWithEnv(command string, env []string) (string, error) {
	if command == "" {
		return "", errors.New("empty command")
	}
	if strings.ContainsRune(command, filepath.Separator) || strings.ContainsRune(command, '/') {
		return exec.LookPath(command)
	}
	if len(env) == 0 {
		return exec.LookPath(command)
	}

	pathVal, hasPath := lookupEnvSlice(env, "PATH")
	if !hasPath {
		return exec.LookPath(command)
	}
	if pathVal == "" {
		return "", exec.ErrNotFound
	}

	var exts []string
	if runtime.GOOS == "windows" {
		if pathext, ok := lookupEnvSlice(env, "PATHEXT"); ok && pathext != "" {
			for _, e := range strings.Split(pathext, ";") {
				e = strings.TrimSpace(e)
				if e != "" {
					if !strings.HasPrefix(e, ".") {
						e = "." + e
					}
					exts = append(exts, strings.ToLower(e))
				}
			}
		} else {
			exts = []string{".com", ".exe", ".bat", ".cmd"}
		}
	}

	for _, dir := range filepath.SplitList(pathVal) {
		if dir == "" {
			dir = "."
		}
		if runtime.GOOS == "windows" {
			if hasAnyExt(command, exts) {
				if p, ok := checkExecutable(filepath.Join(dir, command)); ok {
					return p, nil
				}
			}
			for _, ext := range exts {
				if p, ok := checkExecutable(filepath.Join(dir, command+ext)); ok {
					return p, nil
				}
			}
		} else {
			if p, ok := checkExecutable(filepath.Join(dir, command)); ok {
				return p, nil
			}
		}
	}
	return "", exec.ErrNotFound
}

func lookupEnvSlice(env []string, key string) (string, bool) {
	var foundVal string
	found := false
	for _, entry := range env {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if runtime.GOOS == "windows" {
			if strings.EqualFold(k, key) {
				foundVal = v
				found = true
			}
		} else if k == key {
			foundVal = v
			found = true
		}
	}
	return foundVal, found
}

func hasAnyExt(name string, exts []string) bool {
	lower := strings.ToLower(name)
	for _, ext := range exts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func checkExecutable(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false
	}
	if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
		return "", false
	}
	return path, true
}

// --- JSON-RPC stdio client ---

type transportError struct {
	err error
}

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

type rpcEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNullResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result"`
}

type rpcCallResult struct {
	result       json.RawMessage
	rpcErr       *rpcError
	transportErr error
}

type openDoc struct {
	version     int
	hash        [32]byte
	syncedAtSeq uint64
}

type syncedFile struct {
	absPath string
	relPath string
	uri     string
	normURI string
	data    []byte
	version int
	prevSeq uint64
}

type diagState struct {
	seq         uint64
	version     *int
	diagnostics []lspDiagnostic
}

type client struct {
	srv    resolvedServer
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *tailBuffer

	nextID atomic.Int64

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[int64]chan rpcCallResult
	dead      bool
	readErr   error

	docMu sync.Mutex
	docs  map[string]openDoc

	diagMu sync.Mutex
	diags  map[string]diagState
	diagCh chan struct{}

	doneOnce sync.Once
	done     chan struct{} // closed when readLoop terminates
	exited   chan struct{} // closed after cmd.Wait returns

	replyWG sync.WaitGroup

	closeOnce sync.Once
	closeErr  error
}

func spawnClient(cmd *exec.Cmd, cleanup func()) (*client, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cleanup()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cleanup()
		return nil, err
	}
	stderr := newTailBuffer(maxStderrTailBytes)
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		cleanup()
		return nil, err
	}

	c := &client{
		cmd:     cmd,
		stdin:   stdin,
		stdout:  bufio.NewReaderSize(stdout, 64<<10),
		stderr:  stderr,
		pending: make(map[int64]chan rpcCallResult),
		docs:    make(map[string]openDoc),
		diags:   make(map[string]diagState),
		diagCh:  make(chan struct{}),
		done:    make(chan struct{}),
		exited:  make(chan struct{}),
	}
	go c.readLoop(cleanup)
	return c, nil
}

func (c *client) isDead() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *client) deadError() error {
	c.pendingMu.Lock()
	err := c.readErr
	c.pendingMu.Unlock()
	if err == nil {
		err = io.EOF
	}
	if tail := strings.TrimSpace(c.stderr.String()); tail != "" {
		return &transportError{err: fmt.Errorf("LSP server disconnected (%w); stderr: %s", err, tail)}
	}
	return &transportError{err: fmt.Errorf("LSP server disconnected (%w)", err)}
}

func (c *client) readLoop(cleanup func()) {
	var loopErr error
	for {
		body, err := readLSPMessage(c.stdout)
		if err != nil {
			loopErr = err
			break
		}
		c.handleIncoming(body)
	}

	c.pendingMu.Lock()
	c.dead = true
	c.readErr = loopErr
	pending := c.pending
	c.pending = make(map[int64]chan rpcCallResult)
	c.pendingMu.Unlock()

	c.doneOnce.Do(func() { close(c.done) })

	deadErr := c.deadError()
	for _, ch := range pending {
		ch <- rpcCallResult{transportErr: deadErr}
		close(ch)
	}

	_ = c.cmd.Wait()
	cleanup()
	close(c.exited)
}

func (c *client) handleIncoming(body []byte) {
	var env rpcEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return
	}

	idBytes := bytes.TrimSpace(env.ID)
	hasID := len(idBytes) > 0 && !bytes.Equal(idBytes, []byte("null"))

	if env.Method != "" {
		if hasID {
			// Server-to-client request: reply politely with {"jsonrpc":"2.0","id":<id>,"result":null}
			// on a tracked goroutine so readLoop cannot deadlock against full pipe buffers.
			idCopy := slices.Clone(idBytes)
			c.replyWG.Add(1)
			go func() {
				defer c.replyWG.Done()
				_ = c.writeMessage(rpcNullResponse{
					JSONRPC: "2.0",
					ID:      json.RawMessage(idCopy),
					Result:  nil,
				})
			}()
			return
		}
		if env.Method == "textDocument/publishDiagnostics" {
			var params publishDiagnosticsParams
			if err := json.Unmarshal(env.Params, &params); err == nil && params.URI != "" {
				c.recordDiagnostics(params)
			}
		}
		return
	}

	if !hasID {
		return
	}
	var id int64
	if err := json.Unmarshal(idBytes, &id); err != nil {
		return
	}

	c.pendingMu.Lock()
	ch, ok := c.pending[id]
	if ok {
		delete(c.pending, id)
	}
	c.pendingMu.Unlock()

	if ok {
		ch <- rpcCallResult{
			result: env.Result,
			rpcErr: env.Error,
		}
		close(ch)
	}
}

func (c *client) recordDiagnostics(params publishDiagnosticsParams) {
	normURI := normalizeURI(params.URI)
	var verCopy *int
	if params.Version != nil {
		v := *params.Version
		verCopy = &v
	}

	c.diagMu.Lock()
	st := c.diags[normURI]
	st.seq++
	st.version = verCopy
	st.diagnostics = slices.Clone(params.Diagnostics)
	c.diags[normURI] = st
	close(c.diagCh)
	c.diagCh = make(chan struct{})
	c.diagMu.Unlock()
}

func (c *client) diagSeq(normURI string) uint64 {
	c.diagMu.Lock()
	defer c.diagMu.Unlock()
	return c.diags[normURI].seq
}

func (c *client) waitDiagnostics(ctx context.Context, normURI string, version int, syncedAtSeq uint64, maxWait time.Duration) ([]lspDiagnostic, error) {
	diags, _, err := c.waitDiagnosticsFresh(ctx, normURI, version, syncedAtSeq, maxWait)
	return diags, err
}

func (c *client) waitDiagnosticsFresh(ctx context.Context, normURI string, version int, syncedAtSeq uint64, maxWait time.Duration) ([]lspDiagnostic, bool, error) {
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	for {
		c.diagMu.Lock()
		st := c.diags[normURI]
		ch := c.diagCh
		c.diagMu.Unlock()

		if isDiagFresh(st, version, syncedAtSeq) {
			return slices.Clone(st.diagnostics), true, nil
		}

		if timer == nil {
			timer = time.NewTimer(maxWait)
		}

		select {
		case <-ch:
		case <-timer.C:
			c.diagMu.Lock()
			latest := slices.Clone(c.diags[normURI].diagnostics)
			c.diagMu.Unlock()
			return latest, false, nil
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-c.done:
			return nil, false, c.deadError()
		}
	}
}

func isDiagFresh(st diagState, version int, syncedAtSeq uint64) bool {
	if st.seq == 0 {
		return false
	}
	if st.version != nil {
		return *st.version >= version
	}
	return st.seq > syncedAtSeq
}

func (c *client) syncFile(absPath, relPath, languageID string) (syncedFile, error) {
	data, err := readFileLimited(absPath, maxFileBytes)
	if err != nil {
		return syncedFile{}, fmt.Errorf("read %s: %w", relPath, err)
	}
	hash := sha256.Sum256(data)
	uri := pathToURI(absPath)
	normURI := uri

	c.docMu.Lock()
	defer c.docMu.Unlock()

	doc, opened := c.docs[normURI]
	if !opened {
		prevSeq := c.diagSeq(normURI)
		err := c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": languageID,
				"version":    1,
				"text":       string(data),
			},
		})
		if err != nil {
			return syncedFile{}, err
		}
		doc = openDoc{version: 1, hash: hash, syncedAtSeq: prevSeq}
		c.docs[normURI] = doc
	} else if doc.hash != hash {
		prevSeq := c.diagSeq(normURI)
		nextVersion := doc.version + 1
		err := c.notify("textDocument/didChange", map[string]any{
			"textDocument": map[string]any{
				"uri":     uri,
				"version": nextVersion,
			},
			"contentChanges": []map[string]any{
				{"text": string(data)},
			},
		})
		if err != nil {
			return syncedFile{}, err
		}
		doc = openDoc{version: nextVersion, hash: hash, syncedAtSeq: prevSeq}
		c.docs[normURI] = doc
	}

	return syncedFile{
		absPath: absPath,
		relPath: relPath,
		uri:     uri,
		normURI: normURI,
		data:    data,
		version: doc.version,
		prevSeq: doc.syncedAtSeq,
	}, nil
}

func (c *client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	ch := make(chan rpcCallResult, 1)

	c.pendingMu.Lock()
	if c.dead {
		c.pendingMu.Unlock()
		return nil, c.deadError()
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()

	if err := c.writeMessage(rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}); err != nil {
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, &transportError{err: fmt.Errorf("send LSP %s: %w", method, err)}
	}

	select {
	case res, ok := <-ch:
		if !ok {
			return nil, c.deadError()
		}
		if res.transportErr != nil {
			return nil, res.transportErr
		}
		if res.rpcErr != nil {
			return nil, fmt.Errorf("LSP %s error (%d): %s", method, res.rpcErr.Code, res.rpcErr.Message)
		}
		return res.result, nil
	case <-ctx.Done():
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		c.pendingMu.Lock()
		delete(c.pending, id)
		c.pendingMu.Unlock()
		return nil, c.deadError()
	}
}

func (c *client) notify(method string, params any) error {
	if c.isDead() {
		return c.deadError()
	}
	if err := c.writeMessage(rpcNotification{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}); err != nil {
		return &transportError{err: fmt.Errorf("send LSP notification %s: %w", method, err)}
	}
	return nil
}

func (c *client) writeMessage(msg any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	frame := make([]byte, len(header)+len(body))
	copy(frame, header)
	copy(frame[len(header):], body)

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	for len(frame) > 0 {
		n, err := c.stdin.Write(frame)
		if err != nil {
			return err
		}
		frame = frame[n:]
	}
	return nil
}

func (c *client) close() error {
	c.closeOnce.Do(func() {
		if !c.isDead() {
			shutCtx, cancel := context.WithTimeout(context.Background(), defaultShutdownTimeout)
			_, _ = c.call(shutCtx, "shutdown", nil)
			cancel()
			_ = c.notify("exit", nil)
		}

		// Close stdin without holding writeMu so any writer blocked on a full pipe unblocks.
		_ = c.stdin.Close()

		timer := time.NewTimer(defaultExitWait)
		defer timer.Stop()

		select {
		case <-c.exited:
		case <-timer.C:
			if c.cmd.Process != nil {
				kill := c.cmd.Process.Kill
				if c.cmd.Cancel != nil {
					kill = c.cmd.Cancel
				}
				if err := kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
					c.closeErr = err
				}
			}
			<-c.exited
		}

		c.replyWG.Wait()
	})
	return c.closeErr
}

func readLSPMessage(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSuffix(line, "\n")
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			if contentLength < 0 {
				return nil, errors.New("missing Content-Length header")
			}
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("malformed LSP header %q", line)
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("invalid Content-Length header %q", value)
			}
			if n > maxMessageBytes {
				return nil, fmt.Errorf("LSP message size %d exceeds limit %d", n, maxMessageBytes)
			}
			contentLength = n
		}
	}

	body := make([]byte, contentLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, err
	}
	return body, nil
}

// --- LSP protocol types & formatting ---

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type lspDiagnostic struct {
	Range    lspRange `json:"range"`
	Severity int      `json:"severity,omitempty"`
	Source   string   `json:"source,omitempty"`
	Message  string   `json:"message"`
}

type publishDiagnosticsParams struct {
	URI         string          `json:"uri"`
	Version     *int            `json:"version,omitempty"`
	Diagnostics []lspDiagnostic `json:"diagnostics"`
}

type lspLocation struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

type lspLocationLink struct {
	TargetURI            string    `json:"targetUri"`
	TargetRange          lspRange  `json:"targetRange"`
	TargetSelectionRange *lspRange `json:"targetSelectionRange,omitempty"`
}

func parseLocations(raw json.RawMessage) ([]lspLocation, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}

	switch trimmed[0] {
	case '{':
		loc, ok, err := parseOneLocation(trimmed)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		return []lspLocation{loc}, nil
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, err
		}
		locs := make([]lspLocation, 0, len(items))
		for _, item := range items {
			loc, ok, err := parseOneLocation(item)
			if err != nil {
				return nil, err
			}
			if ok {
				locs = append(locs, loc)
			}
		}
		return locs, nil
	default:
		return nil, fmt.Errorf("unexpected JSON token %q in location response", string(trimmed[:1]))
	}
}

func parseOneLocation(raw json.RawMessage) (lspLocation, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return lspLocation{}, false, nil
	}
	var link lspLocationLink
	if err := json.Unmarshal(trimmed, &link); err != nil {
		return lspLocation{}, false, err
	}
	if link.TargetURI != "" {
		rng := link.TargetRange
		if link.TargetSelectionRange != nil {
			rng = *link.TargetSelectionRange
		}
		return lspLocation{URI: link.TargetURI, Range: rng}, true, nil
	}
	var loc lspLocation
	if err := json.Unmarshal(trimmed, &loc); err != nil {
		return lspLocation{}, false, err
	}
	if loc.URI == "" {
		return lspLocation{}, false, nil
	}
	return loc, true, nil
}

func formatDiagnostics(relPath string, fileData []byte, diags []lspDiagnostic) string {
	if len(diags) == 0 {
		return fmt.Sprintf("No diagnostics reported for %s.", relPath)
	}

	sorted := slices.Clone(diags)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Range.Start.Line != sorted[j].Range.Start.Line {
			return sorted[i].Range.Start.Line < sorted[j].Range.Start.Line
		}
		return sorted[i].Range.Start.Character < sorted[j].Range.Start.Character
	})

	lines := splitLines(fileData)
	limit := len(sorted)
	extra := 0
	if limit > maxDiagnostics {
		extra = limit - maxDiagnostics
		limit = maxDiagnostics
	}

	var b strings.Builder
	for i := range limit {
		d := sorted[i]
		lineNum := d.Range.Start.Line + 1
		colNum := d.Range.Start.Character + 1
		if d.Range.Start.Line >= 0 && d.Range.Start.Line < len(lines) {
			colNum = utf16ToCol(lines[d.Range.Start.Line], d.Range.Start.Character)
		}
		sev := severityLabel(d.Severity)
		src := strings.TrimSpace(d.Source)
		msg := normalizeInlineText(d.Message)

		if i > 0 {
			b.WriteByte('\n')
		}
		if src != "" {
			fmt.Fprintf(&b, "%s:%d:%d [%s] (%s) %s", relPath, lineNum, colNum, sev, src, msg)
		} else {
			fmt.Fprintf(&b, "%s:%d:%d [%s] %s", relPath, lineNum, colNum, sev, msg)
		}
	}
	if extra > 0 {
		fmt.Fprintf(&b, "\n... and %d more", extra)
	}
	return b.String()
}

func severityLabel(sev int) string {
	switch sev {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	case 4:
		return "hint"
	default:
		return "info"
	}
}

func formatLocations(rootReal string, locs []lspLocation, capLimit int) string {
	fileCache := make(map[string][]string)
	loadLines := func(path string) []string {
		if path == "" {
			return nil
		}
		if cached, ok := fileCache[path]; ok {
			return cached
		}
		info, err := os.Stat(path)
		if err != nil || info.IsDir() || !info.Mode().IsRegular() {
			fileCache[path] = nil
			return nil
		}
		data, err := readFileLimited(path, maxFileBytes)
		if err != nil {
			fileCache[path] = nil
			return nil
		}
		lines := splitLines(data)
		fileCache[path] = lines
		return lines
	}

	limit := len(locs)
	extra := 0
	if limit > capLimit {
		extra = limit - capLimit
		limit = capLimit
	}

	var b strings.Builder
	for i := range limit {
		loc := locs[i]
		displayPath := loc.URI
		var diskPath string
		if p, ok := uriToPath(loc.URI); ok {
			resolved := p
			if r, err := filepath.EvalSymlinks(p); err == nil {
				resolved = r
			} else {
				resolved = filepath.Clean(p)
			}
			diskPath = resolved
			if isWithinDir(rootReal, resolved) {
				if rel, err := filepath.Rel(rootReal, resolved); err == nil {
					displayPath = filepath.ToSlash(rel)
				} else {
					displayPath = filepath.ToSlash(resolved)
				}
			} else {
				displayPath = filepath.ToSlash(resolved)
			}
		}

		lineNum := loc.Range.Start.Line + 1
		colNum := loc.Range.Start.Character + 1
		var snippet string
		if lines := loadLines(diskPath); loc.Range.Start.Line >= 0 && loc.Range.Start.Line < len(lines) {
			rawLine := strings.TrimSuffix(lines[loc.Range.Start.Line], "\r")
			colNum = utf16ToCol(rawLine, loc.Range.Start.Character)
			snippet = truncateRunes(strings.TrimSpace(rawLine), maxSnippetRunes)
		}

		if i > 0 {
			b.WriteByte('\n')
		}
		if snippet != "" {
			fmt.Fprintf(&b, "%s:%d:%d: %s", displayPath, lineNum, colNum, snippet)
		} else {
			fmt.Fprintf(&b, "%s:%d:%d", displayPath, lineNum, colNum)
		}
	}
	if extra > 0 {
		fmt.Fprintf(&b, "\n... and %d more", extra)
	}
	return b.String()
}

// --- Position, URI, file & buffer helpers ---

func splitLines(data []byte) []string {
	return strings.Split(string(data), "\n")
}

func toLSPPosition(data []byte, line, col int) lspPosition {
	lspLine := line - 1
	lines := splitLines(data)
	if lspLine >= 0 && lspLine < len(lines) {
		return lspPosition{
			Line:      lspLine,
			Character: colToUTF16(lines[lspLine], col),
		}
	}
	return lspPosition{
		Line:      lspLine,
		Character: col - 1,
	}
}

// colToUTF16 converts a 1-based Unicode rune column on line to a 0-based UTF-16 code-unit offset.
func colToUTF16(line string, col int) int {
	target := col - 1
	if target <= 0 {
		return 0
	}
	line = strings.TrimSuffix(line, "\r")
	offset := 0
	runeIdx := 0
	for _, r := range line {
		if runeIdx >= target {
			break
		}
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		offset += n
		runeIdx++
	}
	return offset
}

// utf16ToCol converts a 0-based LSP UTF-16 code-unit offset on line to a 1-based Unicode rune column.
func utf16ToCol(line string, utf16Offset int) int {
	if utf16Offset <= 0 {
		return 1
	}
	line = strings.TrimSuffix(line, "\r")
	offset := 0
	runeIdx := 0
	for _, r := range line {
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		if offset+n > utf16Offset {
			break
		}
		offset += n
		runeIdx++
	}
	return runeIdx + 1
}

func pathToURI(absPath string) string {
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{
		Scheme: "file",
		Path:   slashed,
	}).String()
}

func uriToPath(rawURI string) (string, bool) {
	u, err := url.Parse(rawURI)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", false
	}
	p := u.Path
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		p = "//" + u.Host + p
	}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && isASCIIAlpha(p[1]) && p[2] == ':' {
		p = p[1:]
	}
	if p == "" {
		return "", false
	}
	return filepath.FromSlash(p), true
}

func normalizeURI(rawURI string) string {
	p, ok := uriToPath(rawURI)
	if !ok {
		return rawURI
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return pathToURI(r)
	}
	return pathToURI(filepath.Clean(p))
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func readFileLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	if info, err := f.Stat(); err == nil && info.Size() > limit {
		return nil, fmt.Errorf("file size %d bytes exceeds limit of %d bytes (4 MiB)", info.Size(), limit)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds limit of %d bytes (4 MiB)", limit)
	}
	return data, nil
}

func normalizeInlineText(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	count := 0
	for idx := range s {
		if count == max {
			return s[:idx] + "..."
		}
		count++
	}
	return s
}

func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// tailBuffer keeps the last max bytes written to it without ever blocking writers.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func newTailBuffer(max int) *tailBuffer {
	return &tailBuffer{max: max}
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.max <= 0 {
		return len(p), nil
	}
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return len(p), nil
	}
	if overflow := len(t.buf) + len(p) - t.max; overflow > 0 {
		copy(t.buf, t.buf[overflow:])
		t.buf = t.buf[:len(t.buf)-overflow]
	}
	t.buf = append(t.buf, p...)
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
