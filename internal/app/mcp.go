package app

import (
	"encoding/json"
	"strings"
)

func (s *Service) MCP() (MCPConfig, error) {
	var config MCPConfig
	raw, err := s.settings.Setting("mcp")
	if err != nil || raw == "" {
		return config, err
	}
	return config, json.Unmarshal([]byte(raw), &config)
}
func (s *Service) SaveMCP(cfg MCPConfig) error {
	cfg.Name, cfg.Command = strings.TrimSpace(cfg.Name), strings.TrimSpace(cfg.Command)
	if cfg.Command != "" && cfg.Name == "" {
		return InputError("give the MCP server a name")
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.settings.SetSetting("mcp", string(data))
}
