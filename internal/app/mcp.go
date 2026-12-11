package app

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/config"
)

type mcpSettingsDoc struct {
	Servers []MCPServer `json:"servers"`
}

type MCPReadOptions struct {
	TrustProject  bool
	ExtraReadDirs []string
}

func (s *Service) mcpReadOptions(workspace string) (MCPReadOptions, error) {
	opts := MCPReadOptions{TrustProject: s.workspaceTrusted(workspace)}
	if s.homeDir == "" {
		return opts, nil
	}
	resolved, err := config.Load(config.LoadOptions{HomeDir: s.homeDir, Workspace: workspace, TrustProject: opts.TrustProject})
	if err == nil && resolved.Effective.Sandbox != nil {
		opts.ExtraReadDirs = resolved.Effective.Sandbox.ExtraReadDirs
	}
	return opts, err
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
			for _, pair := range []struct {
				label string
				raw   string
			}{
				{"authorizationUrl", s.OAuth.AuthorizationURL},
				{"tokenUrl", s.OAuth.TokenURL},
				{"registrationUrl", s.OAuth.RegistrationURL},
			} {
				v := strings.TrimSpace(pair.raw)
				if v == "" {
					continue
				}
				u, uErr := url.Parse(v)
				host := ""
				if u != nil {
					host = strings.ToLower(strings.Trim(u.Hostname(), "[]"))
				}
				loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
				if uErr != nil || host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && loopback)) {
					return s, InputError("MCP OAuth " + pair.label + " must use https (or loopback http)")
				}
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
	opts, err := s.mcpReadOptions(ws)
	if err != nil {
		return nil, err
	}
	return s.tools.MCPHealth(ctx, ws, global, opts)
}

func (s *Service) MCPResources(ctx context.Context, workspace, sessionID, serverFilter string) (MCPResourceList, error) {
	global, err := s.MCPServers()
	if err != nil {
		return MCPResourceList{}, err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return MCPResourceList{}, err
	}
	opts, err := s.mcpReadOptions(ws)
	if err != nil {
		return MCPResourceList{}, err
	}
	return s.tools.ListMCPResources(ctx, ws, global, opts, serverFilter)
}

func (s *Service) ReadMCPResource(ctx context.Context, workspace, sessionID, serverName, uri string) (MCPResourceContent, error) {
	if strings.TrimSpace(serverName) == "" || strings.TrimSpace(uri) == "" {
		return MCPResourceContent{}, InputError("server and uri are required")
	}
	global, err := s.MCPServers()
	if err != nil {
		return MCPResourceContent{}, err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return MCPResourceContent{}, err
	}
	opts, err := s.mcpReadOptions(ws)
	if err != nil {
		return MCPResourceContent{}, err
	}
	return s.tools.ReadMCPResource(ctx, ws, global, opts, serverName, uri)
}

func (s *Service) MCPPrompts(ctx context.Context, workspace, sessionID, serverFilter string) (MCPPromptList, error) {
	global, err := s.MCPServers()
	if err != nil {
		return MCPPromptList{}, err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return MCPPromptList{}, err
	}
	opts, err := s.mcpReadOptions(ws)
	if err != nil {
		return MCPPromptList{}, err
	}
	return s.tools.ListMCPPrompts(ctx, ws, global, opts, serverFilter)
}

func (s *Service) ExpandMCPPrompt(ctx context.Context, workspace, sessionID, serverName, promptName string, args map[string]string, rawArgs string) (ExpandedMCPPrompt, error) {
	if strings.TrimSpace(serverName) == "" || strings.TrimSpace(promptName) == "" {
		return ExpandedMCPPrompt{}, InputError("server and name are required")
	}
	global, err := s.MCPServers()
	if err != nil {
		return ExpandedMCPPrompt{}, err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return ExpandedMCPPrompt{}, err
	}
	opts, err := s.mcpReadOptions(ws)
	if err != nil {
		return ExpandedMCPPrompt{}, err
	}
	return s.tools.ExpandMCPPrompt(ctx, ws, global, opts, serverName, promptName, args, rawArgs)
}

func (s *Service) StartMCPOAuth(ctx context.Context, workspace, sessionID, name string) (MCPOAuthStart, error) {
	if strings.TrimSpace(name) == "" {
		return MCPOAuthStart{}, InputError("provide an MCP server name")
	}
	global, err := s.MCPServers()
	if err != nil {
		return MCPOAuthStart{}, err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return MCPOAuthStart{}, err
	}
	return s.tools.StartMCPOAuth(ctx, ws, global, s.workspaceTrusted(ws), name)
}

func (s *Service) WaitMCPOAuth(ctx context.Context, name, state string) (MCPOAuthStatus, error) {
	if strings.TrimSpace(state) == "" {
		return MCPOAuthStatus{}, InputError("oauth state is required")
	}
	st, err := s.tools.WaitMCPOAuth(ctx, name, state)
	if err != nil && st.Status == "" {
		return st, InputError(err.Error())
	}
	return st, err
}

func (s *Service) LogoutMCPOAuth(workspace, sessionID, name string) error {
	if strings.TrimSpace(name) == "" {
		return InputError("provide an MCP server name")
	}
	global, err := s.MCPServers()
	if err != nil {
		return err
	}
	ws, err := s.resolveWorkspace(workspace, sessionID)
	if err != nil {
		return err
	}
	return s.tools.LogoutMCPOAuth(ws, global, s.workspaceTrusted(ws), name)
}

func (s *Service) expandSlashMCPPrompt(ws, sessionID, input string) (string, bool, error) {
	trimmed := strings.TrimSpace(input)
	rest, ok := strings.CutPrefix(trimmed, "/mcp:")
	if !ok || rest == "" {
		return "", false, nil
	}
	head, rawArgs, _ := strings.Cut(rest, " ")
	serverName, promptName, hasColon := strings.Cut(head, ":")
	serverName = strings.TrimSpace(serverName)
	promptName = strings.TrimSpace(promptName)
	if !hasColon || serverName == "" || promptName == "" {
		return "", true, InputError("usage: /mcp:<server>:<prompt> [args]")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	exp, err := s.ExpandMCPPrompt(ctx, ws, sessionID, serverName, promptName, nil, strings.TrimSpace(rawArgs))
	if err != nil {
		return "", true, err
	}
	if strings.TrimSpace(exp.Text) == "" {
		return "", true, InputError("MCP prompt returned empty content")
	}
	return exp.Text, true, nil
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
