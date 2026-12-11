package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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

func TestCatalogBilingualMetadataParsingAndPruneReset(t *testing.T) {
	seen := map[string]bool{}
	for _, spec := range Catalog() {
		if spec.Key == "" || seen[spec.Key] {
			t.Fatalf("duplicate or empty catalog key %q", spec.Key)
		}
		seen[spec.Key] = true
		if spec.LabelEN == "" || spec.LabelZH == "" || spec.DescEN == "" || spec.DescZH == "" {
			t.Fatalf("catalog key %q missing bilingual metadata: %+v", spec.Key, spec)
		}
		if _, ok := LookupSpec(spec.Key); !ok {
			t.Fatalf("LookupSpec(%q) failed", spec.Key)
		}
	}

	// Verify ParseSettingInput across bool, enum, int, float, stringList, and JSON.
	listSpec, _ := LookupSpec("sandbox.extraReadDirs")
	parsed, err := ParseSettingInput(listSpec, "/opt/sdk, /data/shared")
	if err != nil {
		t.Fatalf("ParseSettingInput stringList: %v", err)
	}
	arr, ok := parsed.([]string)
	if !ok || len(arr) != 2 || arr[0] != "/opt/sdk" || arr[1] != "/data/shared" {
		t.Fatalf("unexpected parsed list: %#v", parsed)
	}

	// Verify PatchFile persists to config.json and setting nil prunes empty parent objects cleanly.
	p := filepath.Join(t.TempDir(), "config.json")
	if _, err := PatchFile(p, map[string]any{"sandbox.extraReadDirs": arr}, 0o600); err != nil {
		t.Fatalf("PatchFile write: %v", err)
	}
	raw, err := os.ReadFile(p)
	if err != nil || !strings.Contains(string(raw), "/opt/sdk") {
		t.Fatalf("expected saved config.json to contain /opt/sdk, got %q (%v)", string(raw), err)
	}
	if _, err := PatchFile(p, map[string]any{"sandbox.extraReadDirs": nil}, 0o600); err != nil {
		t.Fatalf("PatchFile reset nil: %v", err)
	}
	rawAfter, err := os.ReadFile(p)
	if err != nil || strings.Contains(string(rawAfter), "sandbox") {
		t.Fatalf("expected reset to prune empty sandbox object from config.json, got %q (%v)", string(rawAfter), err)
	}
}

func TestEveryCatalogKeyRoundTripsWithPatchFileAndLoad(t *testing.T) {
	samples := map[string]string{
		"mode":                     "full-access",
		"reasoningEffort":          "high",
		"thinkingBudget":           "4096",
		"roleReasoning":            `{"explore":"off","review":"medium"}`,
		"defaultModel":             "deepseek-chat",
		"compactModel":             "deepseek-flash",
		"maxTurns":                 "80",
		"maxParallel":              "6",
		"workers":                  "6",
		"doomLoopThreshold":        "4",
		"deferBuiltinTools":        "false",
		"autoStartDaemon":          "false",
		"snapshot":                 "false",
		"maxRunCostUSD":            "1.5",
		"maxDailyCostUSD":          "10",
		"sandbox.allowNetwork":     "true",
		"sandbox.writablePaths":    "/tmp/a, /tmp/b",
		"sandbox.extraReadDirs":    "/opt/sdk",
		"policy.allowNetwork":      "true",
		"policy.requireApproval":   "shell:git push",
		"policy.allow":             "shell:go test",
		"policy.deny":              "shell:rm -rf",
		"policy.disabled":          "web_fetch",
		"memory.enabled":           "false",
		"memory.maxIndexBytes":     "4096",
		"lsp.enabled":              "false",
		"lsp.autoDiagnostics":      "false",
		"web.fetch.enabled":        "false",
		"web.fetch.timeoutSeconds": "30",
		"web.fetch.maxBytes":       "65536",
		"web.search.provider":      "tavily",
		"web.search.endpoint":      "https://search.example.com",
		"web.search.apiKey":        "tvly-test-key",
		"ui.themeId":               "paper-draft",
		"ui.language":              "zh",
		"ui.transparent":           "true",
		"ui.splitDiff":             "false",
		"ui.sideOpen":              "true",
	}
	home := t.TempDir()
	ws := t.TempDir()
	globalPath := GlobalPath(home)
	for _, spec := range Catalog() {
		raw, ok := samples[spec.Key]
		if !ok {
			t.Fatalf("missing test sample for catalog key %q", spec.Key)
		}
		val, err := ParseSettingInput(spec, raw)
		if err != nil {
			t.Fatalf("ParseSettingInput(%q, %q): %v", spec.Key, raw, err)
		}
		if _, err := PatchFile(globalPath, map[string]any{spec.Key: val}, 0o600); err != nil {
			t.Fatalf("PatchFile(%q = %#v): %v", spec.Key, val, err)
		}
		res, err := Load(LoadOptions{HomeDir: home, Workspace: ws, TrustProject: true})
		if err != nil {
			t.Fatalf("Load after patching %q: %v", spec.Key, err)
		}
		if got, found, err := Get(res.Effective, spec.Key); err != nil || !found || got == nil {
			t.Fatalf("Get(%q) after PatchFile+Load = (%#v, %v, %v)", spec.Key, got, found, err)
		}
		if src := res.Sources[spec.Key]; src != "global" {
			t.Fatalf("Sources[%q] = %q, want global", spec.Key, src)
		}
		if _, err := PatchFile(globalPath, map[string]any{spec.Key: nil}, 0o600); err != nil {
			t.Fatalf("PatchFile reset(%q): %v", spec.Key, err)
		}
	}
}
