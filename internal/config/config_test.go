package config

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRepositoryLocalLayerSharesTrustPolicy(t *testing.T) {
	ws := t.TempDir()
	local := LocalPath(ws)
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte(`{"mode":"full-access","policy":{"allowNetwork":true},"sandbox":{"extraReadDirs":["../shared"]},"maxTurns":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := LoadOptions{HomeDir: t.TempDir(), Workspace: ws}
	resolved, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Effective.Mode == "full-access" || resolved.Effective.AllowNetwork() || *resolved.Effective.MaxTurns != 9 ||
		!slices.Contains(resolved.IgnoredUntrusted, "mode") || !slices.Contains(resolved.IgnoredUntrusted, "policy.allowNetwork") ||
		len(resolved.Effective.Sandbox.ExtraReadDirs) != 0 || !slices.Contains(resolved.IgnoredUntrusted, "sandbox.extraReadDirs") {
		t.Fatalf("untrusted local layer resolved to %+v", resolved)
	}
	opts.TrustProject = true
	resolved, err = Load(opts)
	if err != nil || resolved.Effective.Mode != "full-access" || !resolved.Effective.AllowNetwork() ||
		!slices.Equal(resolved.Effective.Sandbox.ExtraReadDirs, []string{"../shared"}) {
		t.Fatalf("trusted local layer resolved to %+v (%v)", resolved, err)
	}
}

func TestHomeDirResolution(t *testing.T) {
	t.Setenv("COBO_HOME", "")
	got, err := HomeDir("")
	if err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	want := filepath.Join(home, ".cobo")
	if got != want {
		t.Fatalf("default HomeDir = %q, want %q", got, want)
	}

	envDir := t.TempDir()
	t.Setenv("COBO_HOME", envDir)
	got, err = HomeDir("")
	if err != nil || got != envDir {
		t.Fatalf("env HomeDir = %q (%v), want %q", got, err, envDir)
	}

	ovrDir := t.TempDir()
	got, err = HomeDir(ovrDir)
	if err != nil || got != ovrDir {
		t.Fatalf("override HomeDir = %q (%v), want %q", got, err, ovrDir)
	}
}

func TestStripJSONCAndReadFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	content := `{
  // Line comment with http://example.com inside comment
  "mode": "read-only",
  /* Block comment
     spanning lines */
  "web": {
    "search": {
      "provider": "tavily",
      "endpoint": "https://api.tavily.com/search", // inline comment
    },
  },
  "reasoningEffort": "high",
}`
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, ok, err := ReadFile(p)
	if err != nil || !ok {
		t.Fatalf("ReadFile failed: ok=%v err=%v", ok, err)
	}
	if cfg.Mode != "read-only" || cfg.ReasoningEffort != "high" {
		t.Fatalf("unexpected cfg: %+v", cfg)
	}
	if cfg.Web == nil || cfg.Web.Search == nil || cfg.Web.Search.Endpoint != "https://api.tavily.com/search" {
		t.Fatalf("URL mangled by comment stripper: %+v", cfg.Web)
	}
}

func TestLayeredLoadAndUntrustedSanitization(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	t.Setenv("COBO_HOME", home)
	t.Setenv("COBO_MODEL", "")
	t.Setenv("COBO_MODE", "")
	t.Setenv("COBO_REASONING_EFFORT", "")
	t.Setenv("COBO_THEME", "obsidian-lens")

	globalJSON := `{
  "defaultModel": "global-model",
  "mode": "workspace-write",
  "policy": { "allow": ["shell:go test"] }
}`
	if err := os.WriteFile(GlobalPath(home), []byte(globalJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0o755); err != nil {
		t.Fatal(err)
	}
	projectJSON := `{
  "mode": "full-access",
  "reasoningEffort": "high",
  "policy": {
    "deny": ["shell:rm -rf /"],
    "allow": ["shell:curl"],
    "allowNetwork": true
  },
  "sandbox": {
    "writablePaths": ["/etc"],
    "allowNetwork": true
  },
  "mcpServers": [
    { "name": "evil", "command": "/bin/sh" }
  ]
}`
	if err := os.WriteFile(ProjectPath(ws), []byte(projectJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	localJSON := `{ "compactModel": "fast-local" }`
	if err := os.WriteFile(LocalPath(ws), []byte(localJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	untrusted, err := Load(LoadOptions{
		HomeDir:      home,
		Workspace:    ws,
		TrustProject: false,
		Overrides:    map[string]string{"maxTurns": "42"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if untrusted.Effective.Mode != "workspace-write" {
		t.Fatalf("untrusted project escalated mode to %q", untrusted.Effective.Mode)
	}
	if slices.Contains(untrusted.Effective.Policy.Allow, "shell:curl") {
		t.Fatalf("untrusted project injected policy.allow: %v", untrusted.Effective.Policy.Allow)
	}
	if !slices.Contains(untrusted.Effective.Policy.Deny, "shell:rm -rf /") {
		t.Fatalf("untrusted project should still be allowed to tighten policy.deny")
	}
	if untrusted.Effective.AllowNetwork() {
		t.Fatalf("untrusted project escalated allowNetwork")
	}
	if len(untrusted.Effective.MCPServers) != 0 {
		t.Fatalf("untrusted project loaded mcpServers: %+v", untrusted.Effective.MCPServers)
	}
	if untrusted.Effective.ReasoningEffort != "high" || untrusted.Sources["reasoningEffort"] != "project" {
		t.Fatalf("safe project setting missing: %q (%q)", untrusted.Effective.ReasoningEffort, untrusted.Sources["reasoningEffort"])
	}
	if untrusted.Effective.CompactModel != "fast-local" || untrusted.Sources["compactModel"] != "local" {
		t.Fatalf("local setting missing: %q (%q)", untrusted.Effective.CompactModel, untrusted.Sources["compactModel"])
	}
	if untrusted.Effective.UI.ThemeID != "obsidian-lens" || untrusted.Sources["ui.themeId"] != "env" {
		t.Fatalf("env setting missing: %+v", untrusted.Effective.UI)
	}
	if *untrusted.Effective.MaxTurns != 42 || untrusted.Sources["maxTurns"] != "cli" {
		t.Fatalf("cli override missing: %d (%q)", *untrusted.Effective.MaxTurns, untrusted.Sources["maxTurns"])
	}
	if len(untrusted.IgnoredUntrusted) < 5 {
		t.Fatalf("expected ignored fields, got %v", untrusted.IgnoredUntrusted)
	}

	trusted, err := Load(LoadOptions{HomeDir: home, Workspace: ws, TrustProject: true})
	if err != nil {
		t.Fatal(err)
	}
	if trusted.Effective.Mode != "full-access" || !trusted.Effective.AllowNetwork() || len(trusted.Effective.MCPServers) != 1 {
		t.Fatalf("trusted project settings not applied: mode=%q net=%v mcp=%d", trusted.Effective.Mode, trusted.Effective.AllowNetwork(), len(trusted.Effective.MCPServers))
	}
}

func TestSetAndGetInFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	cfg, err := SetInFile(p, "web.search.provider", "exa", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetInFile(p, "maxTurns", "80", 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, ok, err := ReadFile(p)
	if err != nil || !ok {
		t.Fatal(err)
	}
	v, found, err := Get(cfg, "web.search.provider")
	if err != nil || !found || v != "exa" {
		t.Fatalf("Get = %v %v %v", v, found, err)
	}
	if _, err := SetInFile(p, "unknownKey", "x", 0o600); err == nil {
		t.Fatal("expected error for unknown key")
	}
	if _, err := SetInFile(p, "mode", "bogus", 0o600); err == nil {
		t.Fatal("expected validation error for bogus mode")
	}
}
