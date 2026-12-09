package app

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"cobo.local/agent/internal/config"
)

type mcpSettingsDoc struct {
	Servers []MCPServer `json:"servers"`
}

func validateMCPServer(s MCPServer) (MCPServer, error) {
	s.Name = strings.TrimSpace(s.Name)
	s.Transport = strings.ToLower(strings.TrimSpace(s.Transport))
	s.Command = strings.TrimSpace(s.Command)
	s.URL = strings.TrimSpace(s.URL)
	if s.Name == "" {
		return s, InputError("give each MCP server a name")
	}
	if s.Transport == "" {
		if s.URL != "" {
			s.Transport = "http"
		} else {
			s.Transport = "stdio"
		}
	}
	if s.Transport == "streamable-http" || s.Transport == "streamable_http" {
		s.Transport = "http"
	}
	if s.Transport != "stdio" && s.Transport != "http" {
		return s, InputError("MCP transport must be stdio or http")
	}
	enabled := s.Enabled == nil || *s.Enabled
	if s.Transport == "http" {
		parsed, err := url.Parse(s.URL)
		if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return s, InputError("HTTP MCP server requires a valid http(s) URL")
		}
		if s.OAuth != nil {
			if strings.TrimSpace(s.OAuth.TokenURL) == "" || strings.TrimSpace(s.OAuth.ClientID) == "" {
				return s, InputError("MCP OAuth requires tokenUrl and clientId")
			}
		}
	} else if enabled && s.Command == "" {
		return s, InputError("enabled stdio MCP server requires a command")
	}
	return s, nil
}

// MCPServers returns global MCP server definitions, migrating legacy single-server
// JSON automatically on read.
func (s *Service) MCPServers() ([]MCPServer, error) {
	if s.homeDir != "" {
		cfg, ok, err := config.ReadFile(config.GlobalPath(s.homeDir))
		if err != nil {
			return nil, err
		}
		if !ok || len(cfg.MCPServers) == 0 {
			return []MCPServer{}, nil
		}
		out := fromConfigMCP(cfg.MCPServers)
		for i := range out {
			if out[i].Source == "" {
				out[i].Source = "global"
			}
		}
		return out, nil
	}
	raw, err := s.settings.Setting("mcp")
	if err != nil || raw == "" {
		return []MCPServer{}, err
	}
	var doc mcpSettingsDoc
	if err := json.Unmarshal([]byte(raw), &doc); err == nil && doc.Servers != nil {
		for i := range doc.Servers {
			if doc.Servers[i].Source == "" {
				doc.Servers[i].Source = "global"
			}
		}
		return doc.Servers, nil
	}
	var legacy MCPConfig
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		return nil, err
	}
	if strings.TrimSpace(legacy.Command) == "" {
		return []MCPServer{}, nil
	}
	return []MCPServer{{
		Name:      legacy.Name,
		Transport: "stdio",
		Command:   legacy.Command,
		Args:      legacy.Args,
		Source:    "global",
	}}, nil
}

// EffectiveMCP returns global MCP servers merged with optional project
// `.cobo/mcp.json` overrides when workspace or sessionID is supplied.
func (s *Service) EffectiveMCP(workspace, sessionID string) ([]MCPServer, error) {
	global, err := s.MCPServers()
	if err != nil {
		return nil, err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return nil, err
	}
	return s.tools.ListMCPServers(ws, global)
}

func (s *Service) SaveMCPServers(servers []MCPServer) error {
	clean := make([]MCPServer, 0, len(servers))
	seen := map[string]bool{}
	for _, srv := range servers {
		valid, err := validateMCPServer(srv)
		if err != nil {
			return err
		}
		if seen[valid.Name] {
			return InputError("duplicate MCP server name: " + valid.Name)
		}
		seen[valid.Name] = true
		valid.Source = ""
		clean = append(clean, valid)
	}
	if s.homeDir != "" {
		_, err := config.PatchFile(config.GlobalPath(s.homeDir), map[string]any{
			"mcpServers": toConfigMCP(clean),
		}, 0o600)
		return err
	}
	data, err := json.Marshal(mcpSettingsDoc{Servers: clean})
	if err != nil {
		return err
	}
	return s.settings.SetSetting("mcp", string(data))
}

func (s *Service) ToggleMCPServer(name string, enabled bool) (MCPServer, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return MCPServer{}, InputError("provide an MCP server name")
	}
	servers, err := s.MCPServers()
	if err != nil {
		return MCPServer{}, err
	}
	for i := range servers {
		if servers[i].Name == name {
			v := enabled
			servers[i].Enabled = &v
			if err := s.SaveMCPServers(servers); err != nil {
				return MCPServer{}, err
			}
			servers[i].Source = "global"
			return servers[i], nil
		}
	}
	return MCPServer{}, ErrNotFound
}

func (s *Service) MCPHealth(ctx context.Context, workspace, sessionID string) ([]MCPServerStatus, error) {
	global, err := s.MCPServers()
	if err != nil {
		return nil, err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return nil, err
	}
	trustProject := false
	if ws != "" {
		if st, tErr := s.WorkspaceTrustStatus(ws); tErr == nil {
			trustProject = st.Trusted
		}
	}
	return s.tools.MCPHealth(ctx, ws, global, trustProject)
}

func (s *Service) Extensions(workspace, sessionID string) ([]ExtensionInfo, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return nil, err
	}
	return s.tools.ListExtensions(ws)
}

func (s *Service) workspaceTrusted(ws string) bool {
	if ws == "" {
		return false
	}
	st, err := s.WorkspaceTrustStatus(ws)
	return err == nil && st.Trusted
}

func (s *Service) Skills(workspace, sessionID string) ([]SkillInfo, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return nil, err
	}
	return s.tools.ListSkills(ws, s.workspaceTrusted(ws))
}

func (s *Service) ExpandSkill(workspace, sessionID, name, args string) (ExpandedSkill, error) {
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return ExpandedSkill{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return ExpandedSkill{}, InputError("skill name is required")
	}
	return s.tools.ExpandSkill(ws, name, args, s.workspaceTrusted(ws))
}

func (s *Service) resolveWorkspace(workspace, sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID != "" {
		entry, err := s.sessions.Get(sessionID)
		if err != nil {
			return "", err
		}
		return entry.Workspace, nil
	}
	return strings.TrimSpace(workspace), nil
}

// Legacy single-server MCP endpoints preserved for backwards compatibility.
func (s *Service) MCP() (MCPConfig, error) {
	servers, err := s.MCPServers()
	if err != nil {
		return MCPConfig{}, err
	}
	for _, srv := range servers {
		if srv.Transport == "" || srv.Transport == "stdio" {
			return MCPConfig{Name: srv.Name, Command: srv.Command, Args: srv.Args}, nil
		}
	}
	return MCPConfig{}, nil
}

func (s *Service) SaveMCP(cfg MCPConfig) error {
	cfg.Name, cfg.Command = strings.TrimSpace(cfg.Name), strings.TrimSpace(cfg.Command)
	if cfg.Command != "" && cfg.Name == "" {
		return InputError("give the MCP server a name")
	}
	if cfg.Command == "" {
		return s.SaveMCPServers([]MCPServer{})
	}
	return s.SaveMCPServers([]MCPServer{{
		Name:      cfg.Name,
		Transport: "stdio",
		Command:   cfg.Command,
		Args:      cfg.Args,
	}})
}
