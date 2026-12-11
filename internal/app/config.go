package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/config"
)

type ConfigResolved = config.Resolved

type WorkspaceTrust struct {
	Workspace  string `json:"workspace"`
	Trusted    bool   `json:"trusted"`
	HasProject bool   `json:"hasProject"`
	ConfigHash string `json:"configHash,omitempty"`
	TrustedAt  string `json:"trustedAt,omitempty"`
}

func (s *Service) SetHomeDir(dir string) {
	s.homeDir = strings.TrimSpace(dir)
}

func (s *Service) HomeDir() string {
	return s.homeDir
}

func canonicalDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return filepath.Clean(dir)
}

// ProjectConfigHash computes a deterministic SHA-256 fingerprint over project
// executable and prompt-privileged config surfaces: workspace config layers,
// project MCP manifests, extensions, skills, and custom subagent definitions.
// Symlinked skill/agent entries are traversed with cycle detection and pinned
// by target path plus bounded file contents so upstream edits or symlink retargets
// revoke prior trust automatically. Returns ("", false) when none exist.
func ProjectConfigHash(workspace string) (string, bool) {
	ws := canonicalDir(workspace)
	if ws == "" {
		return "", false
	}
	type hashEntry struct {
		key        string
		filePath   string
		linkTarget string
	}
	var entries []hashEntry
	for _, p := range []string{
		config.ProjectPath(ws),
		config.LocalPath(ws),
		filepath.Join(ws, ".cobo", "mcp.json"),
		filepath.Join(ws, ".mcp.json"),
	} {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			rel, _ := filepath.Rel(ws, p)
			entries = append(entries, hashEntry{key: filepath.ToSlash(rel), filePath: p})
		}
	}
	const maxHashedFileBytes = 1 << 20
	const maxHashedEntries = 2048
	var walkSurface func(dir, keyPrefix string, followSymlinks bool, stack map[string]bool)
	walkSurface = func(dir, keyPrefix string, followSymlinks bool, stack map[string]bool) {
		if len(entries) >= maxHashedEntries {
			return
		}
		resolvedDir := dir
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			resolvedDir = r
		}
		if stack[resolvedDir] {
			return
		}
		dirEntries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		stack[resolvedDir] = true
		defer delete(stack, resolvedDir)
		for _, d := range dirEntries {
			if len(entries) >= maxHashedEntries {
				return
			}
			full := filepath.Join(dir, d.Name())
			key := keyPrefix + "/" + d.Name()
			if d.Type()&fs.ModeSymlink != 0 {
				if !followSymlinks {
					continue
				}
				target, _ := filepath.EvalSymlinks(full)
				if target == "" {
					target, _ = os.Readlink(full)
				}
				entries = append(entries, hashEntry{key: key, linkTarget: filepath.ToSlash(target)})
				info, err := os.Stat(full)
				if err != nil {
					continue
				}
				if info.IsDir() {
					walkSurface(full, key, true, stack)
				} else if info.Mode().IsRegular() {
					entries = append(entries, hashEntry{key: key + "#content", filePath: full})
				}
				continue
			}
			if d.IsDir() {
				walkSurface(full, key, followSymlinks, stack)
				continue
			}
			if d.Type().IsRegular() {
				entries = append(entries, hashEntry{key: key, filePath: full})
			}
		}
	}
	surfaceDirs := []struct {
		rel            string
		followSymlinks bool
	}{
		{filepath.Join(".cobo", "extensions"), false},
		{filepath.Join(".cobo", "skills"), true},
		{filepath.Join(".agents", "skills"), true},
		{filepath.Join(".claude", "skills"), true},
		{filepath.Join(".codex", "skills"), true},
		{filepath.Join(".cobo", "agents"), true},
		{filepath.Join(".claude", "agents"), true},
	}
	for _, sd := range surfaceDirs {
		root := filepath.Join(ws, sd.rel)
		if info, err := os.Stat(root); err == nil && info.IsDir() {
			walkSurface(root, filepath.ToSlash(sd.rel), sd.followSymlinks, map[string]bool{})
		}
	}
	if len(entries) == 0 {
		return "", false
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].key != entries[j].key {
			return entries[i].key < entries[j].key
		}
		return entries[i].linkTarget < entries[j].linkTarget
	})
	h := sha256.New()
	for _, e := range entries {
		h.Write([]byte(e.key))
		h.Write([]byte{0})
		if e.linkTarget != "" {
			h.Write([]byte("symlink:"))
			h.Write([]byte(e.linkTarget))
		} else if f, err := os.Open(e.filePath); err == nil {
			_, _ = io.Copy(h, io.LimitReader(f, maxHashedFileBytes))
			_ = f.Close()
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:24], true
}

type trustRecord struct {
	Hash      string `json:"hash"`
	TrustedAt string `json:"trustedAt"`
}

func (s *Service) loadTrustMap() (map[string]trustRecord, error) {
	raw, err := s.settings.Setting("workspaceTrust")
	if err != nil || strings.TrimSpace(raw) == "" {
		return map[string]trustRecord{}, err
	}
	out := map[string]trustRecord{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]trustRecord{}, nil
	}
	return out, nil
}

func (s *Service) WorkspaceTrustStatus(workspace string) (WorkspaceTrust, error) {
	ws := canonicalDir(workspace)
	hash, hasProj := ProjectConfigHash(ws)
	st := WorkspaceTrust{
		Workspace:  ws,
		HasProject: hasProj,
		ConfigHash: hash,
	}
	if !hasProj || ws == "" {
		st.Trusted = true
		return st, nil
	}
	m, err := s.loadTrustMap()
	if err != nil {
		return st, err
	}
	if rec, ok := m[ws]; ok && rec.Hash == hash {
		st.Trusted = true
		st.TrustedAt = rec.TrustedAt
	}
	return st, nil
}

func (s *Service) SetWorkspaceTrust(workspace string, trusted bool) (WorkspaceTrust, error) {
	ws := canonicalDir(workspace)
	if ws == "" {
		return WorkspaceTrust{}, InputError("provide a workspace path")
	}
	m, err := s.loadTrustMap()
	if err != nil {
		return WorkspaceTrust{}, err
	}
	hash, hasProj := ProjectConfigHash(ws)
	now := time.Now().UTC().Format(time.RFC3339)
	if trusted {
		m[ws] = trustRecord{Hash: hash, TrustedAt: now}
	} else {
		delete(m, ws)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return WorkspaceTrust{}, err
	}
	if err := s.settings.SetSetting("workspaceTrust", string(data)); err != nil {
		return WorkspaceTrust{}, err
	}
	return WorkspaceTrust{
		Workspace:  ws,
		Trusted:    trusted || !hasProj,
		HasProject: hasProj,
		ConfigHash: hash,
		TrustedAt:  now,
	}, nil
}

// Config loads and merges default < global < project < local < env configuration.
func (s *Service) Config(workspace, sessionID string) (config.Resolved, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return config.Resolved{}, err
	}
	trusted := false
	if ws != "" {
		if st, err := s.WorkspaceTrustStatus(ws); err == nil {
			trusted = st.Trusted
		}
	}
	return config.Load(config.LoadOptions{
		HomeDir:      s.homeDir,
		Workspace:    ws,
		TrustProject: trusted,
	})
}

// PatchConfig updates global (~/.cobo/config.json), project (<ws>/.cobo/config.json),
// or local (<ws>/.cobo/config.local.json) atomically and returns the new effective config.
func (s *Service) PatchConfig(scope, workspace, sessionID string, patch map[string]any) (config.Resolved, error) {
	if len(patch) == 0 {
		return config.Resolved{}, InputError("provide at least one config key to update")
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return config.Resolved{}, err
	}
	home, err := config.HomeDir(s.homeDir)
	if err != nil {
		return config.Resolved{}, err
	}
	var target string
	perm := os.FileMode(0o600)
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", "global":
		target = config.GlobalPath(home)
	case "project":
		if ws == "" {
			return config.Resolved{}, InputError("workspace or session is required for project config scope")
		}
		target = config.ProjectPath(ws)
		perm = 0o644
	case "local":
		if ws == "" {
			return config.Resolved{}, InputError("workspace or session is required for local config scope")
		}
		target = config.LocalPath(ws)
	default:
		return config.Resolved{}, InputError("scope must be global, project, or local")
	}
	s.configMu.Lock()
	_, err = config.PatchFile(target, patch, perm)
	s.configMu.Unlock()
	if err != nil {
		return config.Resolved{}, InputError(err.Error())
	}
	return s.Config(ws, "")
}

func toConfigMCP(list []MCPServer) []config.MCPServerConfig {
	out := make([]config.MCPServerConfig, 0, len(list))
	for _, m := range list {
		var oauth *config.MCPOAuthConfig
		if m.OAuth != nil {
			oauth = &config.MCPOAuthConfig{
				AuthorizationURL: m.OAuth.AuthorizationURL,
				TokenURL:         m.OAuth.TokenURL,
				RegistrationURL:  m.OAuth.RegistrationURL,
				Resource:         m.OAuth.Resource,
				ClientID:         m.OAuth.ClientID,
				ClientSecret:     m.OAuth.ClientSecret,
				RefreshToken:     m.OAuth.RefreshToken,
				Scopes:           m.OAuth.Scopes,
				AccessToken:      m.OAuth.AccessToken,
				ExpiresAt:        m.OAuth.ExpiresAt,
			}
		}
		out = append(out, config.MCPServerConfig{
			Name:      m.Name,
			Transport: m.Transport,
			Enabled:   m.Enabled,
			Command:   m.Command,
			Args:      m.Args,
			Env:       m.Env,
			URL:       m.URL,
			Headers:   m.Headers,
			OAuth:     oauth,
			Source:    m.Source,
		})
	}
	return out
}

func fromConfigMCP(list []config.MCPServerConfig) []MCPServer {
	out := make([]MCPServer, 0, len(list))
	for _, m := range list {
		var oauth *MCPOAuth
		if m.OAuth != nil {
			oauth = &MCPOAuth{
				AuthorizationURL: m.OAuth.AuthorizationURL,
				TokenURL:         m.OAuth.TokenURL,
				RegistrationURL:  m.OAuth.RegistrationURL,
				Resource:         m.OAuth.Resource,
				ClientID:         m.OAuth.ClientID,
				ClientSecret:     m.OAuth.ClientSecret,
				RefreshToken:     m.OAuth.RefreshToken,
				Scopes:           m.OAuth.Scopes,
				AccessToken:      m.OAuth.AccessToken,
				ExpiresAt:        m.OAuth.ExpiresAt,
			}
		}
		out = append(out, MCPServer{
			Name:      m.Name,
			Transport: m.Transport,
			Enabled:   m.Enabled,
			Command:   m.Command,
			Args:      m.Args,
			Env:       m.Env,
			URL:       m.URL,
			Headers:   m.Headers,
			OAuth:     oauth,
			Source:    m.Source,
		})
	}
	return out
}
