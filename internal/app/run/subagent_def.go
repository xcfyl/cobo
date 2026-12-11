package run

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ruleList accepts either a YAML list of tool rules or a comma/space-delimited string.
type ruleList []string

func (r *ruleList) UnmarshalYAML(value *yaml.Node) error {
	var list []string
	if value.Kind == yaml.SequenceNode {
		if err := value.Decode(&list); err != nil {
			return err
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s := strings.TrimSpace(item); s != "" {
				out = append(out, s)
			}
		}
		*r = out
		return nil
	}
	var raw string
	if err := value.Decode(&raw); err != nil {
		return err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		*r = nil
		return nil
	}
	if strings.Contains(raw, ",") {
		parts := strings.Split(raw, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if s := strings.TrimSpace(p); s != "" {
				out = append(out, s)
			}
		}
		*r = out
		return nil
	}
	if strings.HasPrefix(raw, "shell:") || strings.HasPrefix(raw, "start_terminal:") {
		*r = []string{raw}
		return nil
	}
	*r = strings.Fields(raw)
	return nil
}

// CustomAgentDef represents a user-defined subagent role loaded from
// .cobo/agents/*.md, .claude/agents/*.md, ~/.cobo/agents/*.md, or ~/.claude/agents/*.md.
type CustomAgentDef struct {
	Name            string   `yaml:"name"`
	Description     string   `yaml:"description"`
	Mode            string   `yaml:"mode,omitempty"` // "read-only" | "workspace-write" | "full-access"
	ReadOnly        bool     `yaml:"readOnly,omitempty"`
	Tools           ruleList `yaml:"tools,omitempty"`
	DisallowedTools ruleList `yaml:"disallowedTools,omitempty"`
	Model           string   `yaml:"model,omitempty"`
	ReasoningEffort string   `yaml:"reasoningEffort,omitempty"`
	MaxTurns        int      `yaml:"maxTurns,omitempty"`
	Prompt          string   `yaml:"-"`
	Source          string   `yaml:"-"`
}

func (d CustomAgentDef) IsReadOnly() bool {
	return d.ReadOnly || strings.EqualFold(strings.TrimSpace(d.Mode), "read-only")
}

// DiscoverCustomAgents scans global agent definition folders and, only when
// trustProject is true, project-scoped .cobo/agents and .claude/agents folders.
// Trusted project definitions override global ones with the same name.
func DiscoverCustomAgents(workspaceDir, homeDir string, trustProject bool) map[string]CustomAgentDef {
	type root struct {
		dir    string
		source string
	}
	var roots []root
	if trustProject {
		if ws := strings.TrimSpace(workspaceDir); ws != "" {
			roots = append(roots,
				root{filepath.Join(ws, ".cobo", "agents"), "project"},
				root{filepath.Join(ws, ".claude", "agents"), "project"},
			)
		}
	}
	if h := strings.TrimSpace(homeDir); h != "" {
		roots = append(roots, root{filepath.Join(h, "agents"), "global"})
	}
	if uh, err := os.UserHomeDir(); err == nil && uh != "" {
		roots = append(roots, root{filepath.Join(uh, ".claude", "agents"), "global"})
	}

	out := map[string]CustomAgentDef{}
	for _, r := range roots {
		entries, err := os.ReadDir(r.dir)
		if err != nil {
			continue
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(r.dir, e.Name()))
			if err != nil || len(raw) > 64*1024 {
				continue
			}
			def, ok := parseAgentMarkdown(string(raw), strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())), r.source)
			if !ok {
				continue
			}
			if _, exists := out[def.Name]; !exists {
				out[def.Name] = def
			}
		}
	}
	return out
}

func parseAgentMarkdown(raw, fallbackName, source string) (CustomAgentDef, bool) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var def CustomAgentDef
	body := raw
	if strings.HasPrefix(raw, "---") {
		if nl := strings.IndexByte(raw, '\n'); nl >= 0 && strings.TrimSpace(raw[:nl]) == "---" {
			lines := strings.Split(raw[nl+1:], "\n")
			end := -1
			for i, l := range lines {
				if strings.TrimSpace(l) == "---" {
					end = i
					break
				}
			}
			if end >= 0 {
				header := strings.Join(lines[:end], "\n")
				body = strings.Join(lines[end+1:], "\n")
				_ = yaml.Unmarshal([]byte(header), &def)
			}
		}
	}
	def.Name = strings.TrimSpace(def.Name)
	if def.Name == "" {
		def.Name = strings.TrimSpace(fallbackName)
	}
	def.Prompt = strings.TrimSpace(body)
	def.Source = source
	if def.Name == "" || def.Prompt == "" {
		return CustomAgentDef{}, false
	}
	if def.Description == "" {
		def.Description = fmt.Sprintf("Custom %s agent", def.Name)
	}
	return def, true
}

// AgentRoleInfo describes a built-in or user-defined subagent role for /agents inspection.
type AgentRoleInfo struct {
	Name            string   `json:"name"`
	Description     string   `json:"description"`
	Source          string   `json:"source"` // "builtin" | "global" | "project"
	Mode            string   `json:"mode,omitempty"`
	ReadOnly        bool     `json:"readOnly,omitempty"`
	Tools           []string `json:"tools,omitempty"`
	DisallowedTools []string `json:"disallowedTools,omitempty"`
	Model           string   `json:"model,omitempty"`
	ReasoningEffort string   `json:"reasoningEffort,omitempty"`
	MaxTurns        int      `json:"maxTurns,omitempty"`
}

// ListAgentRoles returns built-in subagent roles followed by sorted discovered custom roles.
func ListAgentRoles(workspaceDir, homeDir string, trustProject bool) []AgentRoleInfo {
	out := []AgentRoleInfo{
		{
			Name:        "explore",
			Description: "Fast read-only codebase explorer for parallel search and analysis",
			Source:      "builtin",
			Mode:        "read-only",
			ReadOnly:    true,
		},
		{
			Name:        "review",
			Description: "Read-only code reviewer for bug hunting, security, and regression checks",
			Source:      "builtin",
			Mode:        "read-only",
			ReadOnly:    true,
		},
		{
			Name:        "worker",
			Description: "General-purpose implementation subagent (supports isolated Git worktrees)",
			Source:      "builtin",
			Mode:        "workspace-write",
		},
	}
	custom := DiscoverCustomAgents(workspaceDir, homeDir, trustProject)
	names := make([]string, 0, len(custom))
	for name := range custom {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		d := custom[name]
		mode := strings.TrimSpace(d.Mode)
		if mode == "" {
			if d.IsReadOnly() {
				mode = "read-only"
			} else {
				mode = "workspace-write"
			}
		}
		out = append(out, AgentRoleInfo{
			Name:            d.Name,
			Description:     d.Description,
			Source:          d.Source,
			Mode:            mode,
			ReadOnly:        d.IsReadOnly(),
			Tools:           append([]string(nil), d.Tools...),
			DisallowedTools: append([]string(nil), d.DisallowedTools...),
			Model:           d.Model,
			ReasoningEffort: d.ReasoningEffort,
			MaxTurns:        d.MaxTurns,
		})
	}
	return out
}
