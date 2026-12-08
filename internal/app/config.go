package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"cobo.local/agent/internal/config"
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
// executable config surfaces (.cobo/config.json, .cobo/mcp.json, .mcp.json, and
// .cobo/extensions/**). Returns ("", false) when none exist.
func ProjectConfigHash(workspace string) (string, bool) {
	ws := canonicalDir(workspace)
	if ws == "" {
		return "", false
	}
	var files []string
	for _, rel := range []string{
		filepath.Join(".cobo", "config.json"),
		filepath.Join(".cobo", "mcp.json"),
		".mcp.json",
	} {
		p := filepath.Join(ws, rel)
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			files = append(files, p)
		}
	}
	extRoot := filepath.Join(ws, ".cobo", "extensions")
	if info, err := os.Stat(extRoot); err == nil && info.IsDir() {
		_ = filepath.WalkDir(extRoot, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if d.Type().IsRegular() {
				files = append(files, p)
			}
			return nil
		})
	}
	if len(files) == 0 {
		return "", false
	}
	sort.Strings(files)
	h := sha256.New()
	for _, p := range files {
		rel, _ := filepath.Rel(ws, p)
		h.Write([]byte(filepath.ToSlash(rel)))
		h.Write([]byte{0})
		data, err := os.ReadFile(p)
		if err == nil {
			h.Write(data)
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
	if _, err := config.PatchFile(target, patch, perm); err != nil {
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
				TokenURL:     m.OAuth.TokenURL,
				ClientID:     m.OAuth.ClientID,
				ClientSecret: m.OAuth.ClientSecret,
				RefreshToken: m.OAuth.RefreshToken,
				Scopes:       m.OAuth.Scopes,
				AccessToken:  m.OAuth.AccessToken,
				ExpiresAt:    m.OAuth.ExpiresAt,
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
				TokenURL:     m.OAuth.TokenURL,
				ClientID:     m.OAuth.ClientID,
				ClientSecret: m.OAuth.ClientSecret,
				RefreshToken: m.OAuth.RefreshToken,
				Scopes:       m.OAuth.Scopes,
				AccessToken:  m.OAuth.AccessToken,
				ExpiresAt:    m.OAuth.ExpiresAt,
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
