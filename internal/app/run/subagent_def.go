package run

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// CustomAgentDef represents a user-defined subagent role loaded from
// .cobo/agents/*.md, .claude/agents/*.md, ~/.cobo/agents/*.md, or ~/.claude/agents/*.md.
type CustomAgentDef struct {
	Name            string   `yaml:"name"`
	Description     string   `yaml:"description"`
	Mode            string   `yaml:"mode,omitempty"` // "read-only" | "workspace-write" | "full-access"
	ReadOnly        bool     `yaml:"readOnly,omitempty"`
	Tools           []string `yaml:"tools,omitempty"`
	DisallowedTools []string `yaml:"disallowedTools,omitempty"`
	Model           string   `yaml:"model,omitempty"`
	ReasoningEffort string   `yaml:"reasoningEffort,omitempty"`
	MaxTurns        int      `yaml:"maxTurns,omitempty"`
	Prompt          string   `yaml:"-"`
	Source          string   `yaml:"-"`
}

func (d CustomAgentDef) IsReadOnly() bool {
	return d.ReadOnly || strings.EqualFold(strings.TrimSpace(d.Mode), "read-only")
}

// DiscoverCustomAgents scans project and global agent definition folders.
// Project definitions override global ones with the same name.
func DiscoverCustomAgents(workspaceDir, homeDir string) map[string]CustomAgentDef {
	type root struct {
		dir    string
		source string
	}
	var roots []root
	if ws := strings.TrimSpace(workspaceDir); ws != "" {
		roots = append(roots,
			root{filepath.Join(ws, ".cobo", "agents"), "project"},
			root{filepath.Join(ws, ".claude", "agents"), "project"},
		)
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
