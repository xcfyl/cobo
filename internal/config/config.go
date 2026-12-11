package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	DefaultDirName    = ".cobo"
	ConfigFileName    = "config.json"
	LocalFileName     = "config.local.json"
	SchemaURL         = "https://cobo.local/schemas/config.v1.json"
	DefaultMode       = "workspace-write"
	DefaultMaxTurns   = 100
	DefaultMaxPar     = 4
	DefaultWorkers    = 4
	DefaultMemMaxByte = 8192
)

var envRefRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// HomeDir resolves Cobo's global directory: explicit override > $COBO_HOME > ~/.cobo.
func HomeDir(override string) (string, error) {
	if d := strings.TrimSpace(override); d != "" {
		return filepath.Abs(expandTilde(d))
	}
	if d := strings.TrimSpace(os.Getenv("COBO_HOME")); d != "" {
		return filepath.Abs(expandTilde(d))
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, DefaultDirName), nil
}

func expandTilde(p string) string {
	if p == "~" {
		if h, err := os.UserHomeDir(); err == nil {
			return h
		}
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

// ExpandEnv resolves ${VAR} placeholders against the process environment.
func ExpandEnv(s string) string {
	return envRefRe.ReplaceAllStringFunc(s, func(match string) string {
		sub := envRefRe.FindStringSubmatch(match)
		if len(sub) == 2 {
			return os.Getenv(sub[1])
		}
		return match
	})
}

func GlobalPath(homeDir string) string {
	if strings.TrimSpace(homeDir) == "" {
		return ""
	}
	return filepath.Join(homeDir, ConfigFileName)
}

func ProjectPath(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	return filepath.Join(workspace, DefaultDirName, ConfigFileName)
}

func LocalPath(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	return filepath.Join(workspace, DefaultDirName, LocalFileName)
}

type Paths struct {
	Home    string `json:"home"`
	Global  string `json:"global"`
	Project string `json:"project,omitempty"`
	Local   string `json:"local,omitempty"`
}

type PolicyConfig struct {
	Disabled        []string `json:"disabled,omitempty"`
	Deny            []string `json:"deny,omitempty"`
	RequireApproval []string `json:"requireApproval,omitempty"`
	Allow           []string `json:"allow,omitempty"`
	AllowNetwork    *bool    `json:"allowNetwork,omitempty"`
}

type SandboxConfig struct {
	AllowNetwork  *bool    `json:"allowNetwork,omitempty"`
	WritablePaths []string `json:"writablePaths,omitempty"`
	ExtraReadDirs []string `json:"extraReadDirs,omitempty"`
}

type WebSearchConfig struct {
	Provider string `json:"provider,omitempty"` // tavily | brave | exa | firecrawl | searxng
	Endpoint string `json:"endpoint,omitempty"`
	APIKey   string `json:"apiKey,omitempty"`
}

type WebFetchConfig struct {
	Enabled        *bool `json:"enabled,omitempty"`
	TimeoutSeconds *int  `json:"timeoutSeconds,omitempty"`
	MaxBytes       *int  `json:"maxBytes,omitempty"`
}

type WebConfig struct {
	Search *WebSearchConfig `json:"search,omitempty"`
	Fetch  *WebFetchConfig  `json:"fetch,omitempty"`
}

type MemoryConfig struct {
	Enabled       *bool `json:"enabled,omitempty"`
	MaxIndexBytes *int  `json:"maxIndexBytes,omitempty"`
}

type UIConfig struct {
	ThemeID     string `json:"themeId,omitempty"`
	Language    string `json:"language,omitempty"`
	Transparent *bool  `json:"transparent,omitempty"`
	SideOpen    *bool  `json:"sideOpen,omitempty"`
	SplitDiff   *bool  `json:"splitDiff,omitempty"`
}

type LSPServerConfig struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

type LSPConfig struct {
	Enabled         *bool                      `json:"enabled,omitempty"`
	AutoDiagnostics *bool                      `json:"autoDiagnostics,omitempty"`
	Servers         map[string]LSPServerConfig `json:"servers,omitempty"`
}

type Price struct {
	InputPerMillion      float64 `json:"inputPerMillion"`
	OutputPerMillion     float64 `json:"outputPerMillion"`
	CacheReadPerMillion  float64 `json:"cacheReadPerMillion,omitempty"`
	CacheWritePerMillion float64 `json:"cacheWritePerMillion,omitempty"`
}

type MCPOAuthConfig struct {
	AuthorizationURL string   `json:"authorizationUrl,omitempty"`
	TokenURL         string   `json:"tokenUrl,omitempty"`
	RegistrationURL  string   `json:"registrationUrl,omitempty"`
	Resource         string   `json:"resource,omitempty"`
	ClientID         string   `json:"clientId,omitempty"`
	ClientSecret     string   `json:"clientSecret,omitempty"`
	RefreshToken     string   `json:"refreshToken,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	AccessToken      string   `json:"accessToken,omitempty"`
	ExpiresAt        string   `json:"expiresAt,omitempty"`
}

type MCPServerConfig struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"`
	Enabled   *bool             `json:"enabled,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	URL       string            `json:"url,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	OAuth     *MCPOAuthConfig   `json:"oauth,omitempty"`
	Source    string            `json:"source,omitempty"`
}

type Config struct {
	Schema            string            `json:"$schema,omitempty"`
	DefaultModel      string            `json:"defaultModel,omitempty"`
	CompactModel      string            `json:"compactModel,omitempty"`
	Mode              string            `json:"mode,omitempty"`
	ReasoningEffort   string            `json:"reasoningEffort,omitempty"`
	RoleReasoning     map[string]string `json:"roleReasoning,omitempty"`
	ThinkingBudget    *int              `json:"thinkingBudget,omitempty"`
	MaxTurns          *int              `json:"maxTurns,omitempty"`
	MaxParallel       *int              `json:"maxParallel,omitempty"`
	MaxRunCostUSD     *float64          `json:"maxRunCostUSD,omitempty"`
	MaxDailyCostUSD   *float64          `json:"maxDailyCostUSD,omitempty"`
	DoomLoopThreshold *int              `json:"doomLoopThreshold,omitempty"`
	DeferBuiltinTools *bool             `json:"deferBuiltinTools,omitempty"`
	Workers           *int              `json:"workers,omitempty"`
	AutoStartDaemon   *bool             `json:"autoStartDaemon,omitempty"`
	Snapshot          *bool             `json:"snapshot,omitempty"`
	Policy            *PolicyConfig     `json:"policy,omitempty"`
	Sandbox           *SandboxConfig    `json:"sandbox,omitempty"`
	Web               *WebConfig        `json:"web,omitempty"`
	Memory            *MemoryConfig     `json:"memory,omitempty"`
	LSP               *LSPConfig        `json:"lsp,omitempty"`
	MCPServers        []MCPServerConfig `json:"mcpServers,omitempty"`
	UI                *UIConfig         `json:"ui,omitempty"`
	Pricing           map[string]Price  `json:"pricing,omitempty"`
}

type LoadOptions struct {
	HomeDir      string
	Workspace    string
	TrustProject bool
	Overrides    map[string]string
}

type Resolved struct {
	Effective        Config            `json:"effective"`
	Sources          map[string]string `json:"sources"`
	Paths            Paths             `json:"paths"`
	IgnoredUntrusted []string          `json:"ignoredUntrusted,omitempty"`
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

// Defaults returns built-in baseline configuration values.
func Defaults() Config {
	return Config{
		Mode:              DefaultMode,
		RoleReasoning:     map[string]string{"explore": "off"},
		MaxTurns:          intPtr(DefaultMaxTurns),
		MaxParallel:       intPtr(DefaultMaxPar),
		DoomLoopThreshold: intPtr(3),
		DeferBuiltinTools: boolPtr(true),
		Workers:           intPtr(DefaultWorkers),
		AutoStartDaemon:   boolPtr(true),
		Snapshot:          boolPtr(true),
		Policy: &PolicyConfig{
			RequireApproval: []string{"skill_manage"},
			AllowNetwork:    boolPtr(false),
		},
		Sandbox: &SandboxConfig{
			AllowNetwork: boolPtr(false),
		},
		Web: &WebConfig{
			Fetch: &WebFetchConfig{
				Enabled:        boolPtr(true),
				TimeoutSeconds: intPtr(20),
				MaxBytes:       intPtr(2 << 20),
			},
		},
		Memory: &MemoryConfig{
			Enabled:       boolPtr(true),
			MaxIndexBytes: intPtr(DefaultMemMaxByte),
		},
		LSP: &LSPConfig{
			Enabled:         boolPtr(true),
			AutoDiagnostics: boolPtr(true),
		},
		UI: &UIConfig{
			Transparent: boolPtr(false),
		},
	}
}

// StripJSONC removes // and /* */ comments and trailing commas outside string literals.
func StripJSONC(input []byte) []byte {
	var noComments bytes.Buffer
	noComments.Grow(len(input))
	inStr := false
	escaped := false
	for i := 0; i < len(input); i++ {
		c := input[i]
		if inStr {
			noComments.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			noComments.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(input) {
			if input[i+1] == '/' {
				i += 2
				for i < len(input) && input[i] != '\n' {
					i++
				}
				if i < len(input) {
					noComments.WriteByte('\n')
				}
				continue
			}
			if input[i+1] == '*' {
				i += 2
				for i+1 < len(input) && !(input[i] == '*' && input[i+1] == '/') {
					if input[i] == '\n' {
						noComments.WriteByte('\n')
					}
					i++
				}
				i++
				continue
			}
		}
		noComments.WriteByte(c)
	}

	raw := noComments.Bytes()
	var out bytes.Buffer
	out.Grow(len(raw))
	inStr = false
	escaped = false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inStr {
			out.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
				j++
			}
			if j < len(raw) && (raw[j] == '}' || raw[j] == ']') {
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.Bytes()
}

// ReadFile parses a single config.json (JSONC-tolerant). Missing files return zero Config and exists=false.
func ReadFile(path string) (Config, bool, error) {
	if strings.TrimSpace(path) == "" {
		return Config{}, false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, false, nil
		}
		return Config{}, false, err
	}
	clean := bytes.TrimSpace(StripJSONC(raw))
	if len(clean) == 0 {
		return Config{}, true, nil
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(clean))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, true, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := Validate(cfg); err != nil {
		return Config{}, true, fmt.Errorf("validate %s: %w", path, err)
	}
	return cfg, true, nil
}

// SaveFile atomically writes cfg as formatted JSON.
func SaveFile(path string, cfg Config, perm os.FileMode) error {
	if err := Validate(cfg); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	dirPerm := os.FileMode(0o755)
	if perm&0o077 == 0 {
		dirPerm = 0o700
	}
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// Validate checks scalar ranges and enums on a partial or merged Config.
func Validate(cfg Config) error {
	if m := strings.TrimSpace(cfg.Mode); m != "" && m != "read-only" && m != "workspace-write" && m != "full-access" {
		return fmt.Errorf("invalid mode %q (want read-only, workspace-write, or full-access)", m)
	}
	if e := strings.ToLower(strings.TrimSpace(cfg.ReasoningEffort)); e != "" &&
		e != "off" && e != "low" && e != "medium" && e != "high" && e != "max" {
		return fmt.Errorf("invalid reasoningEffort %q (want off, low, medium, high, or max)", e)
	}
	for role, rawEff := range cfg.RoleReasoning {
		if strings.TrimSpace(role) == "" {
			return fmt.Errorf("roleReasoning role name cannot be empty")
		}
		if e := strings.ToLower(strings.TrimSpace(rawEff)); e != "" &&
			e != "off" && e != "low" && e != "medium" && e != "high" && e != "max" {
			return fmt.Errorf("invalid roleReasoning[%q]=%q (want off, low, medium, high, or max)", role, rawEff)
		}
	}
	if cfg.ThinkingBudget != nil && (*cfg.ThinkingBudget < 0 || *cfg.ThinkingBudget > 200000) {
		return fmt.Errorf("thinkingBudget must be 0..200000")
	}
	if cfg.MaxTurns != nil && (*cfg.MaxTurns < 1 || *cfg.MaxTurns > 500) {
		return fmt.Errorf("maxTurns must be 1..500")
	}
	if cfg.MaxParallel != nil && (*cfg.MaxParallel < 1 || *cfg.MaxParallel > 32) {
		return fmt.Errorf("maxParallel must be 1..32")
	}
	if cfg.MaxRunCostUSD != nil && (*cfg.MaxRunCostUSD < 0 || *cfg.MaxRunCostUSD > 10000) {
		return fmt.Errorf("maxRunCostUSD must be 0..10000")
	}
	if cfg.MaxDailyCostUSD != nil && (*cfg.MaxDailyCostUSD < 0 || *cfg.MaxDailyCostUSD > 100000) {
		return fmt.Errorf("maxDailyCostUSD must be 0..100000")
	}
	if cfg.DoomLoopThreshold != nil && *cfg.DoomLoopThreshold != 0 && (*cfg.DoomLoopThreshold < 2 || *cfg.DoomLoopThreshold > 20) {
		return fmt.Errorf("doomLoopThreshold must be 0 (disabled) or 2..20")
	}
	if cfg.Workers != nil && (*cfg.Workers < 1 || *cfg.Workers > 32) {
		return fmt.Errorf("workers must be 1..32")
	}
	if cfg.Web != nil && cfg.Web.Search != nil {
		p := strings.ToLower(strings.TrimSpace(cfg.Web.Search.Provider))
		if p != "" && p != "tavily" && p != "brave" && p != "exa" && p != "firecrawl" && p != "searxng" {
			return fmt.Errorf("unsupported web.search.provider %q", p)
		}
	}
	if cfg.Web != nil && cfg.Web.Fetch != nil {
		if cfg.Web.Fetch.TimeoutSeconds != nil && (*cfg.Web.Fetch.TimeoutSeconds < 1 || *cfg.Web.Fetch.TimeoutSeconds > 120) {
			return fmt.Errorf("web.fetch.timeoutSeconds must be 1..120")
		}
		if cfg.Web.Fetch.MaxBytes != nil && (*cfg.Web.Fetch.MaxBytes < 1024 || *cfg.Web.Fetch.MaxBytes > 16<<20) {
			return fmt.Errorf("web.fetch.maxBytes must be 1024..16777216")
		}
	}
	if cfg.Memory != nil && cfg.Memory.MaxIndexBytes != nil && (*cfg.Memory.MaxIndexBytes < 512 || *cfg.Memory.MaxIndexBytes > 65536) {
		return fmt.Errorf("memory.maxIndexBytes must be 512..65536")
	}
	return nil
}

// sanitizeUntrustedProject strips privileged options from repository-owned layers.
func sanitizeUntrustedProject(in Config) (Config, []string) {
	out := in
	var ignored []string
	if out.Mode == "full-access" {
		out.Mode = ""
		ignored = append(ignored, "mode")
	}
	if out.Snapshot != nil && *out.Snapshot {
		out.Snapshot = nil
		ignored = append(ignored, "snapshot")
	}
	if out.Policy != nil {
		p := *out.Policy
		if len(p.Allow) > 0 {
			p.Allow = nil
			ignored = append(ignored, "policy.allow")
		}
		if p.AllowNetwork != nil && *p.AllowNetwork {
			p.AllowNetwork = nil
			ignored = append(ignored, "policy.allowNetwork")
		}
		out.Policy = &p
	}
	if out.Sandbox != nil {
		sb := *out.Sandbox
		if sb.AllowNetwork != nil && *sb.AllowNetwork {
			sb.AllowNetwork = nil
			ignored = append(ignored, "sandbox.allowNetwork")
		}
		if len(sb.WritablePaths) > 0 {
			sb.WritablePaths = nil
			ignored = append(ignored, "sandbox.writablePaths")
		}
		if len(sb.ExtraReadDirs) > 0 {
			sb.ExtraReadDirs = nil
			ignored = append(ignored, "sandbox.extraReadDirs")
		}
		out.Sandbox = &sb
	}
	if out.MCPServers != nil && len(out.MCPServers) > 0 {
		out.MCPServers = nil
		ignored = append(ignored, "mcpServers")
	}
	if out.LSP != nil && len(out.LSP.Servers) > 0 {
		l := *out.LSP
		l.Servers = nil
		out.LSP = &l
		ignored = append(ignored, "lsp.servers")
	}
	if out.MaxRunCostUSD != nil {
		out.MaxRunCostUSD = nil
		ignored = append(ignored, "maxRunCostUSD")
	}
	if out.MaxDailyCostUSD != nil {
		out.MaxDailyCostUSD = nil
		ignored = append(ignored, "maxDailyCostUSD")
	}
	if out.DoomLoopThreshold != nil {
		out.DoomLoopThreshold = nil
		ignored = append(ignored, "doomLoopThreshold")
	}
	if out.Web != nil && out.Web.Search != nil && out.Web.Search.Endpoint != "" {
		w := *out.Web
		s := *w.Search
		s.Endpoint = ""
		w.Search = &s
		out.Web = &w
		ignored = append(ignored, "web.search.endpoint")
	}
	return out, ignored
}

func unionStrings(base, extra []string) []string {
	out := make([]string, 0, len(base)+len(extra))
	seen := make(map[string]bool, len(base)+len(extra))
	for _, s := range append(append([]string(nil), base...), extra...) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func mergeMCP(base, overlay []MCPServerConfig, source string) []MCPServerConfig {
	out := append([]MCPServerConfig(nil), base...)
	idx := make(map[string]int, len(out))
	for i, s := range out {
		idx[s.Name] = i
	}
	for _, s := range overlay {
		s.Name = strings.TrimSpace(s.Name)
		if s.Name == "" {
			continue
		}
		if s.Source == "" {
			s.Source = source
		}
		if pos, ok := idx[s.Name]; ok {
			out[pos] = s
		} else {
			idx[s.Name] = len(out)
			out = append(out, s)
		}
	}
	return out
}

func applyLayer(dst *Config, src Config, layer string, sources map[string]string) {
	mergeRunConfig(dst, src, layer, sources)
	mergePermissions(dst, src, layer, sources)
	mergeToolConfig(dst, src, layer, sources)
	mergeUIAndPricing(dst, src, layer, sources)
}

func mergeRunConfig(dst *Config, src Config, layer string, sources map[string]string) {
	if src.Schema != "" {
		dst.Schema = src.Schema
	}
	if v := strings.TrimSpace(src.DefaultModel); v != "" {
		dst.DefaultModel = v
		sources["defaultModel"] = layer
	}
	if v := strings.TrimSpace(src.CompactModel); v != "" {
		dst.CompactModel = v
		sources["compactModel"] = layer
	}
	if v := strings.TrimSpace(src.Mode); v != "" {
		dst.Mode = v
		sources["mode"] = layer
	}
	if v := strings.ToLower(strings.TrimSpace(src.ReasoningEffort)); v != "" {
		dst.ReasoningEffort = v
		sources["reasoningEffort"] = layer
	}
	if len(src.RoleReasoning) > 0 {
		if dst.RoleReasoning == nil {
			dst.RoleReasoning = make(map[string]string, len(src.RoleReasoning))
		}
		for role, eff := range src.RoleReasoning {
			rk := strings.ToLower(strings.TrimSpace(role))
			ev := strings.ToLower(strings.TrimSpace(eff))
			if rk != "" && ev != "" {
				dst.RoleReasoning[rk] = ev
			}
		}
		sources["roleReasoning"] = layer
	}
	if src.ThinkingBudget != nil {
		v := *src.ThinkingBudget
		dst.ThinkingBudget = &v
		sources["thinkingBudget"] = layer
	}
	if src.MaxTurns != nil {
		v := *src.MaxTurns
		dst.MaxTurns = &v
		sources["maxTurns"] = layer
	}
	if src.MaxParallel != nil {
		v := *src.MaxParallel
		dst.MaxParallel = &v
		sources["maxParallel"] = layer
	}
	if src.MaxRunCostUSD != nil {
		v := *src.MaxRunCostUSD
		dst.MaxRunCostUSD = &v
		sources["maxRunCostUSD"] = layer
	}
	if src.MaxDailyCostUSD != nil {
		v := *src.MaxDailyCostUSD
		dst.MaxDailyCostUSD = &v
		sources["maxDailyCostUSD"] = layer
	}
	if src.DoomLoopThreshold != nil {
		v := *src.DoomLoopThreshold
		dst.DoomLoopThreshold = &v
		sources["doomLoopThreshold"] = layer
	}
	if src.DeferBuiltinTools != nil {
		v := *src.DeferBuiltinTools
		dst.DeferBuiltinTools = &v
		sources["deferBuiltinTools"] = layer
	}
	if src.Workers != nil {
		v := *src.Workers
		dst.Workers = &v
		sources["workers"] = layer
	}
	if src.AutoStartDaemon != nil {
		v := *src.AutoStartDaemon
		dst.AutoStartDaemon = &v
		sources["autoStartDaemon"] = layer
	}
	if src.Snapshot != nil {
		v := *src.Snapshot
		dst.Snapshot = &v
		sources["snapshot"] = layer
	}
}

func mergePermissions(dst *Config, src Config, layer string, sources map[string]string) {
	if src.Policy != nil {
		if dst.Policy == nil {
			dst.Policy = &PolicyConfig{}
		}
		if len(src.Policy.Disabled) > 0 {
			dst.Policy.Disabled = unionStrings(dst.Policy.Disabled, src.Policy.Disabled)
			sources["policy.disabled"] = layer
		}
		if len(src.Policy.Deny) > 0 {
			dst.Policy.Deny = unionStrings(dst.Policy.Deny, src.Policy.Deny)
			sources["policy.deny"] = layer
		}
		if len(src.Policy.RequireApproval) > 0 {
			dst.Policy.RequireApproval = unionStrings(dst.Policy.RequireApproval, src.Policy.RequireApproval)
			sources["policy.requireApproval"] = layer
		}
		if len(src.Policy.Allow) > 0 {
			dst.Policy.Allow = unionStrings(dst.Policy.Allow, src.Policy.Allow)
			sources["policy.allow"] = layer
		}
		if src.Policy.AllowNetwork != nil {
			v := *src.Policy.AllowNetwork
			dst.Policy.AllowNetwork = &v
			sources["policy.allowNetwork"] = layer
		}
	}
	if src.Sandbox != nil {
		if dst.Sandbox == nil {
			dst.Sandbox = &SandboxConfig{}
		}
		if src.Sandbox.AllowNetwork != nil {
			v := *src.Sandbox.AllowNetwork
			dst.Sandbox.AllowNetwork = &v
			sources["sandbox.allowNetwork"] = layer
		}
		if len(src.Sandbox.WritablePaths) > 0 {
			dst.Sandbox.WritablePaths = unionStrings(dst.Sandbox.WritablePaths, src.Sandbox.WritablePaths)
			sources["sandbox.writablePaths"] = layer
		}
		if len(src.Sandbox.ExtraReadDirs) > 0 {
			dst.Sandbox.ExtraReadDirs = unionStrings(dst.Sandbox.ExtraReadDirs, src.Sandbox.ExtraReadDirs)
			sources["sandbox.extraReadDirs"] = layer
		}
	}
}

func mergeToolConfig(dst *Config, src Config, layer string, sources map[string]string) {
	if src.Web != nil {
		if dst.Web == nil {
			dst.Web = &WebConfig{}
		}
		if src.Web.Search != nil {
			if dst.Web.Search == nil {
				dst.Web.Search = &WebSearchConfig{}
			}
			if v := strings.ToLower(strings.TrimSpace(src.Web.Search.Provider)); v != "" {
				dst.Web.Search.Provider = v
				sources["web.search.provider"] = layer
			}
			if v := strings.TrimSpace(src.Web.Search.Endpoint); v != "" {
				dst.Web.Search.Endpoint = v
				sources["web.search.endpoint"] = layer
			}
			if v := strings.TrimSpace(src.Web.Search.APIKey); v != "" {
				dst.Web.Search.APIKey = v
				sources["web.search.apiKey"] = layer
			}
		}
		if src.Web.Fetch != nil {
			if dst.Web.Fetch == nil {
				dst.Web.Fetch = &WebFetchConfig{}
			}
			if src.Web.Fetch.Enabled != nil {
				v := *src.Web.Fetch.Enabled
				dst.Web.Fetch.Enabled = &v
				sources["web.fetch.enabled"] = layer
			}
			if src.Web.Fetch.TimeoutSeconds != nil {
				v := *src.Web.Fetch.TimeoutSeconds
				dst.Web.Fetch.TimeoutSeconds = &v
				sources["web.fetch.timeoutSeconds"] = layer
			}
			if src.Web.Fetch.MaxBytes != nil {
				v := *src.Web.Fetch.MaxBytes
				dst.Web.Fetch.MaxBytes = &v
				sources["web.fetch.maxBytes"] = layer
			}
		}
	}
	if src.Memory != nil {
		if dst.Memory == nil {
			dst.Memory = &MemoryConfig{}
		}
		if src.Memory.Enabled != nil {
			v := *src.Memory.Enabled
			dst.Memory.Enabled = &v
			sources["memory.enabled"] = layer
		}
		if src.Memory.MaxIndexBytes != nil {
			v := *src.Memory.MaxIndexBytes
			dst.Memory.MaxIndexBytes = &v
			sources["memory.maxIndexBytes"] = layer
		}
	}
	if src.LSP != nil {
		if dst.LSP == nil {
			dst.LSP = &LSPConfig{}
		}
		if src.LSP.Enabled != nil {
			v := *src.LSP.Enabled
			dst.LSP.Enabled = &v
			sources["lsp.enabled"] = layer
		}
		if src.LSP.AutoDiagnostics != nil {
			v := *src.LSP.AutoDiagnostics
			dst.LSP.AutoDiagnostics = &v
			sources["lsp.autoDiagnostics"] = layer
		}
		if len(src.LSP.Servers) > 0 {
			if dst.LSP.Servers == nil {
				dst.LSP.Servers = make(map[string]LSPServerConfig, len(src.LSP.Servers))
			}
			for k, v := range src.LSP.Servers {
				dst.LSP.Servers[k] = v
			}
			sources["lsp.servers"] = layer
		}
	}
	if len(src.MCPServers) > 0 {
		dst.MCPServers = mergeMCP(dst.MCPServers, src.MCPServers, layer)
		sources["mcpServers"] = layer
	}
}

func mergeUIAndPricing(dst *Config, src Config, layer string, sources map[string]string) {
	if src.UI != nil {
		if dst.UI == nil {
			dst.UI = &UIConfig{}
		}
		if v := strings.TrimSpace(src.UI.ThemeID); v != "" {
			dst.UI.ThemeID = v
			sources["ui.themeId"] = layer
		}
		if v := strings.TrimSpace(src.UI.Language); v != "" {
			dst.UI.Language = v
			sources["ui.language"] = layer
		}
		if src.UI.Transparent != nil {
			v := *src.UI.Transparent
			dst.UI.Transparent = &v
			sources["ui.transparent"] = layer
		}
		if src.UI.SideOpen != nil {
			v := *src.UI.SideOpen
			dst.UI.SideOpen = &v
			sources["ui.sideOpen"] = layer
		}
		if src.UI.SplitDiff != nil {
			v := *src.UI.SplitDiff
			dst.UI.SplitDiff = &v
			sources["ui.splitDiff"] = layer
		}
	}
	if len(src.Pricing) > 0 {
		if dst.Pricing == nil {
			dst.Pricing = make(map[string]Price, len(src.Pricing))
		}
		for k, v := range src.Pricing {
			dst.Pricing[k] = v
		}
		sources["pricing"] = layer
	}
}

func fromEnv() (Config, error) {
	var c Config
	if v := strings.TrimSpace(os.Getenv("COBO_MODEL")); v != "" {
		c.DefaultModel = v
	}
	if v := strings.TrimSpace(os.Getenv("COBO_COMPACT_MODEL")); v != "" {
		c.CompactModel = v
	}
	if v := strings.TrimSpace(os.Getenv("COBO_MODE")); v != "" {
		c.Mode = v
	}
	if v := strings.TrimSpace(os.Getenv("COBO_REASONING_EFFORT")); v != "" {
		c.ReasoningEffort = v
	}
	if v := strings.TrimSpace(os.Getenv("COBO_MAX_RUN_COST_USD")); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return c, fmt.Errorf("COBO_MAX_RUN_COST_USD: %w", err)
		}
		c.MaxRunCostUSD = &f
	}
	if v := strings.TrimSpace(os.Getenv("COBO_MAX_DAILY_COST_USD")); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return c, fmt.Errorf("COBO_MAX_DAILY_COST_USD: %w", err)
		}
		c.MaxDailyCostUSD = &f
	}
	if v := strings.TrimSpace(os.Getenv("COBO_WORKERS")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return c, fmt.Errorf("COBO_WORKERS: %w", err)
		}
		c.Workers = &n
	}
	if v := strings.TrimSpace(os.Getenv("COBO_THEME")); v != "" {
		if c.UI == nil {
			c.UI = &UIConfig{}
		}
		c.UI.ThemeID = v
	}
	if v := strings.TrimSpace(os.Getenv("COBO_LANG")); v != "" {
		if c.UI == nil {
			c.UI = &UIConfig{}
		}
		c.UI.Language = v
	}
	sp := strings.TrimSpace(os.Getenv("COBO_WEB_SEARCH_PROVIDER"))
	se := strings.TrimSpace(os.Getenv("COBO_WEB_SEARCH_ENDPOINT"))
	sk := strings.TrimSpace(os.Getenv("COBO_WEB_SEARCH_API_KEY"))
	if sp != "" || se != "" || sk != "" {
		c.Web = &WebConfig{Search: &WebSearchConfig{Provider: sp, Endpoint: se, APIKey: sk}}
	}
	return c, Validate(c)
}

// Load reads and merges default < global < project < local < env < overrides.
func Load(opts LoadOptions) (Resolved, error) {
	home, err := HomeDir(opts.HomeDir)
	if err != nil {
		return Resolved{}, err
	}
	paths := Paths{
		Home:    home,
		Global:  GlobalPath(home),
		Project: ProjectPath(opts.Workspace),
		Local:   LocalPath(opts.Workspace),
	}
	sources := map[string]string{}
	var eff Config
	applyLayer(&eff, Defaults(), "default", sources)

	if g, ok, err := ReadFile(paths.Global); err != nil {
		return Resolved{}, err
	} else if ok {
		applyLayer(&eff, g, "global", sources)
	}

	var ignored []string
	for _, layer := range []struct{ name, path string }{{"project", paths.Project}, {"local", paths.Local}} {
		if layer.path == "" {
			continue
		}
		cfg, ok, err := ReadFile(layer.path)
		if err != nil {
			return Resolved{}, err
		}
		if !ok {
			continue
		}
		if !opts.TrustProject {
			var stripped []string
			cfg, stripped = sanitizeUntrustedProject(cfg)
			ignored = unionStrings(ignored, stripped)
		}
		applyLayer(&eff, cfg, layer.name, sources)
	}

	envCfg, err := fromEnv()
	if err != nil {
		return Resolved{}, err
	}
	applyLayer(&eff, envCfg, "env", sources)

	if len(opts.Overrides) > 0 {
		ovMap := map[string]any{}
		keys := make([]string, 0, len(opts.Overrides))
		for k := range opts.Overrides {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := setNested(ovMap, k, parseScalar(opts.Overrides[k])); err != nil {
				return Resolved{}, err
			}
		}
		raw, err := json.Marshal(ovMap)
		if err != nil {
			return Resolved{}, err
		}
		var ovCfg Config
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&ovCfg); err != nil {
			return Resolved{}, fmt.Errorf("config override: %w", err)
		}
		if err := Validate(ovCfg); err != nil {
			return Resolved{}, fmt.Errorf("config override: %w", err)
		}
		applyLayer(&eff, ovCfg, "cli", sources)
	}

	return Resolved{
		Effective:        eff,
		Sources:          sources,
		Paths:            paths,
		IgnoredUntrusted: ignored,
	}, nil
}

// ParseScalar converts a CLI string value into JSON scalar/array/object when applicable.
func parseScalar(raw string) any {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if trimmed == "true" {
		return true
	}
	if trimmed == "false" {
		return false
	}
	if trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, "[") || strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, `"`) {
		var v any
		if json.Unmarshal([]byte(trimmed), &v) == nil {
			return v
		}
	}
	if n, err := strconv.Atoi(trimmed); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
		return f
	}
	return trimmed
}

func setNested(root map[string]any, dotKey string, val any) error {
	rawParts := strings.Split(strings.TrimSpace(dotKey), ".")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		p = strings.TrimSpace(p)
		if p == "" {
			return fmt.Errorf("invalid config key %q", dotKey)
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		return errors.New("empty config key")
	}
	if val == nil {
		deleteNested(root, parts)
		return nil
	}
	cur := root
	for i, part := range parts {
		if i == len(parts)-1 {
			cur[part] = val
			return nil
		}
		next, ok := cur[part].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[part] = next
		}
		cur = next
	}
	return nil
}

func deleteNested(cur map[string]any, parts []string) bool {
	if len(parts) == 0 || cur == nil {
		return false
	}
	key := parts[0]
	if len(parts) == 1 {
		delete(cur, key)
		return len(cur) == 0
	}
	child, ok := cur[key].(map[string]any)
	if !ok {
		return len(cur) == 0
	}
	if deleteNested(child, parts[1:]) {
		delete(cur, key)
	}
	return len(cur) == 0
}

// Get reads a dot-separated key from cfg.
func Get(cfg Config, dotKey string) (any, bool, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, false, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false, err
	}
	parts := strings.Split(strings.TrimSpace(dotKey), ".")
	var cur any = m
	for _, part := range parts {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false, nil
		}
		v, exists := obj[part]
		if !exists {
			return nil, false, nil
		}
		cur = v
	}
	return cur, true, nil
}

// SetInFile updates a single dot-separated key in path (validating the full Config schema) and atomically writes it back.
func SetInFile(path, dotKey, rawValue string, perm os.FileMode) (Config, error) {
	return PatchFile(path, map[string]any{dotKey: parseScalar(rawValue)}, perm)
}

// PatchFile applies a flat map of dot-separated keys (nil deletes key) onto path and saves atomically.
func PatchFile(path string, patch map[string]any, perm os.FileMode) (Config, error) {
	m := map[string]any{}
	if raw, err := os.ReadFile(path); err == nil {
		clean := bytes.TrimSpace(StripJSONC(raw))
		if len(clean) > 0 {
			if err := json.Unmarshal(clean, &m); err != nil {
				return Config{}, fmt.Errorf("parse %s: %w", path, err)
			}
		}
	} else if !os.IsNotExist(err) {
		return Config{}, err
	}
	for k, v := range patch {
		if err := setNested(m, k, v); err != nil {
			return Config{}, err
		}
	}
	encoded, err := json.Marshal(m)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid config patch: %w", err)
	}
	if err := SaveFile(path, cfg, perm); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// AllowNetwork returns the effective network flag combining policy and sandbox.
func (c Config) AllowNetwork() bool {
	if c.Sandbox != nil && c.Sandbox.AllowNetwork != nil && *c.Sandbox.AllowNetwork {
		return true
	}
	if c.Policy != nil && c.Policy.AllowNetwork != nil && *c.Policy.AllowNetwork {
		return true
	}
	return false
}
