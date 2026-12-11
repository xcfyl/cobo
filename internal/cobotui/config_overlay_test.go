package cobotui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/internal/daemonctl"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/term"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

func TestConfigOverlayInteractiveEditBilingualSyncAndLongValueInspector(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()
	globalPath := config.GlobalPath(home)

	root := NewRoot(nil, Options{HomeDir: home, Language: "en"})
	defer root.Close()

	co := newConfigOverlay(root, ws, "")
	load := func() config.Resolved {
		res, err := config.Load(config.LoadOptions{HomeDir: home, Workspace: ws, TrustProject: true})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	// Pre-seed a long extraReadDirs path to verify full wrapped display in the inspector band.
	longDir := "/opt/enterprise/toolchains/custom-cross-compiler/v2026.12/sysroot/usr/local/include"
	if _, err := config.PatchFile(globalPath, map[string]any{
		"sandbox.extraReadDirs": []string{longDir},
	}, 0o600); err != nil {
		t.Fatal(err)
	}
	co.setResolved(load())
	co.onPatch = func(scope string, patch map[string]any) (config.Resolved, error) {
		target := globalPath
		if scope == "project" {
			target = config.ProjectPath(ws)
		} else if scope == "local" {
			target = config.LocalPath(ws)
		}
		if _, err := config.PatchFile(target, patch, 0o600); err != nil {
			return config.Resolved{}, err
		}
		return load(), nil
	}

	mem := term.NewMemory(104, 28, term.Capabilities{TrueColor: true})
	_, _ = mem.Enter(term.DefaultOptions())
	appInst, err := scene.NewApp(mem, root, theme.Builtins[0], BuildKeymap())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	appInst.OpenOverlay(co, now)
	if _, err := appInst.StepFrame(now, true); err != nil {
		t.Fatal(err)
	}

	renderText := func() string {
		now = now.Add(20 * time.Millisecond)
		if _, err := appInst.StepFrame(now, true); err != nil {
			t.Fatal(err)
		}
		return strings.Join(appInst.Buffer().PlainLines(), "\n")
	}

	// 1) English description visible for highlighted `mode` setting.
	out := renderText()
	if !strings.Contains(out, "Execution Mode") || !strings.Contains(out, "Default OS sandbox mode") {
		t.Fatalf("expected English label & description in inspector:\n%s", out)
	}

	// 2) Cycle `mode` with Right arrow -> immediately writes to global config.json!
	appInst.Dispatch(input.KeyEvent{Code: input.KeyRight}, now)
	rawCfg, err := os.ReadFile(globalPath)
	if err != nil || !strings.Contains(string(rawCfg), `"mode": "full-access"`) {
		t.Fatalf("expected Right arrow to persist mode=full-access in config.json, got %q (%v)", string(rawCfg), err)
	}

	// 3) Filter to `extraReadDirs` via `/` -> verify long value renders COMPLETELY in bottom inspector without `…`!
	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "/"}, now)
	for _, ch := range "extraReadDirs" {
		appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)
	out = renderText()
	if !strings.Contains(out, "sysroot") || !strings.Contains(out, "/include") {
		t.Fatalf("expected bottom inspector to wrap full long extraReadDirs value:\n%s", out)
	}

	// 4) Switch filter to `ui.language` and press Enter -> flips live TUI & inspector to Chinese!
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEscape}, now) // clear filter
	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "/"}, now)
	for _, ch := range "ui.language" {
		appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now) // exit filter to list
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now) // cycle en -> zh
	outZH := renderText()
	if root.locale.ID != i18n.ZhCN.ID {
		t.Fatalf("expected live locale flip to zh-CN, got %q", root.locale.ID)
	}
	if !strings.Contains(outZH, "配置中心") || !strings.Contains(outZH, "界面语言") {
		t.Fatalf("expected ConfigOverlay to immediately re-render in Chinese:\n%s", outZH)
	}

	// 5) Inline edit `maxTurns` via Enter + typing + Enter -> persists integer to Project scope after Tab!
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEscape}, now) // clear filter
	appInst.Dispatch(input.KeyEvent{Code: input.KeyTab}, now)    // switch scope global -> project
	if co.scope != "project" {
		t.Fatalf("expected Tab to switch scope to project, got %q", co.scope)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "/"}, now)
	for _, ch := range "maxTurns" {
		appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)                                     // focus list
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)                                     // begin inline edit
	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "u", Mod: input.ModCtrl}, now)        // clear "100"
	for _, ch := range "64" {
		appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now) // commit
	projRaw, err := os.ReadFile(filepath.Join(ws, ".cobo", "config.json"))
	if err != nil || !strings.Contains(string(projRaw), `"maxTurns": 64`) {
		t.Fatalf("expected project config.json to persist maxTurns=64, got %q (%v)", string(projRaw), err)
	}

	// 6) Press `r` to reset maxTurns in project scope -> removes key cleanly from project config.json!
	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "r"}, now)
	projAfter, err := os.ReadFile(filepath.Join(ws, ".cobo", "config.json"))
	if err != nil || strings.Contains(string(projAfter), "maxTurns") {
		t.Fatalf("expected r reset to delete maxTurns from project config.json, got %q (%v)", string(projAfter), err)
	}
}

func TestConfigOwnershipTUIJSONIsolationPolicyConvergenceAndDemoNoDiskWrite(t *testing.T) {
	home := t.TempDir()
	root := NewRoot(nil, Options{HomeDir: home, Language: "en"})
	defer root.Close()

	// 1) In --demo preview (client == nil), switching language via palette MUST NOT touch disk.
	mem := term.NewMemory(104, 28, term.Capabilities{TrueColor: true})
	_, _ = mem.Enter(term.DefaultOptions())
	appInst, err := scene.NewApp(mem, root, theme.Builtins[0], BuildKeymap())
	if err != nil {
		t.Fatal(err)
	}
	appInst.OnAction(root.HandleAction)
	now := time.Unix(1_700_000_000, 0)
	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "p", Mod: input.ModCtrl}, now)
	for _, ch := range "Language" {
		appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)
	appInst.Dispatch(input.KeyEvent{Code: input.KeyDown}, now)
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)
	if _, err := os.Stat(config.GlobalPath(home)); !os.IsNotExist(err) {
		t.Fatalf("expected --demo language switch to write ZERO files to config.json, stat err=%v", err)
	}
	if _, err := os.Stat(TUILocalPath(home)); !os.IsNotExist(err) {
		t.Fatalf("expected --demo language switch to write ZERO files to tui.json, stat err=%v", err)
	}

	// 2) `/config policy` opens unified /config pre-filtered to policy settings.
	for _, ch := range "/config policy" {
		appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now)
	_, _ = appInst.StepFrame(now.Add(20*time.Millisecond), true)
	polOut := strings.Join(appInst.Buffer().PlainLines(), "\n")
	if !strings.Contains(polOut, "policy.requireApproval") || !strings.Contains(polOut, "policy.deny") {
		t.Fatalf("expected /config policy to open unified /config filtered to policy settings:\n%s", polOut)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEscape}, now) // clear filter
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEscape}, now) // close overlay

	// 3) Client-local setting `ui.transparent` writes ONLY to ~/.cobo/tui.json, NEVER invokes daemon onPatch!
	daemonPatches := 0
	co := newConfigOverlay(root, "", "")
	co.setResolved(config.Resolved{Effective: config.Defaults()})
	co.onPatch = func(_ string, _ map[string]any) (config.Resolved, error) {
		daemonPatches++
		return config.Resolved{Effective: config.Defaults()}, nil
	}
	appInst.OpenOverlay(co, now)
	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "/"}, now)
	for _, ch := range "ui.transparent" {
		appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: string(ch)}, now)
	}
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now) // exit filter
	appInst.Dispatch(input.KeyEvent{Code: input.KeyEnter}, now) // toggle transparent -> true
	if daemonPatches != 0 {
		t.Fatalf("expected ui.transparent to NOT call daemon PATCH /v1/config, got %d calls", daemonPatches)
	}
	local := LoadTUILocalState(home)
	if local.Transparent == nil || !*local.Transparent {
		t.Fatalf("expected ui.transparent=true persisted to tui.json, got %+v", local)
	}
	if _, err := os.Stat(config.GlobalPath(home)); !os.IsNotExist(err) {
		t.Fatalf("expected ui.transparent to NOT touch config.json, stat err=%v", err)
	}
}

func TestDaemonOverlayTelemetryAndRestartTrigger(t *testing.T) {
	root := NewRoot(nil, Options{Language: "en", ClientVersion: "v0.1.16"})
	defer root.Close()

	restarted := false
	do := newDaemonOverlay(root)
	do.onInspect = func() (daemonctl.Status, []string) {
		return daemonctl.Status{
			DataDir:         "/Users/dev/.cobo",
			LogPath:         "/Users/dev/.cobo/cobod.log",
			Running:         true,
			Healthy:         true,
			Stale:           true,
			StaleReason:     "cobod binary updated on disk",
			InstalledBinary: "/opt/homebrew/bin/cobod",
			Endpoint: daemonctl.Endpoint{
				URL:       "http://127.0.0.1:51234",
				PID:       4242,
				Version:   "v0.1.15",
				Commit:    "11223344",
				Binary:    "/old/cobod",
				StartedAt: time.Now().Add(-15 * time.Minute).UTC().Format(time.RFC3339),
			},
			Health: daemonctl.Health{Ready: true, ActiveRuns: 0},
		}, []string{`level=INFO msg="Cobo backend ready"`}
	}
	do.onRestart = func(force bool) (daemonctl.RestartResult, error) {
		restarted = true
		return daemonctl.RestartResult{
			Current: daemonctl.Status{
				Running: true,
				Healthy: true,
				Endpoint: daemonctl.Endpoint{
					URL:     "http://127.0.0.1:59999",
					PID:     5555,
					Version: "v0.1.16",
				},
			},
		}, nil
	}

	mem := term.NewMemory(104, 28, term.Capabilities{TrueColor: true})
	_, _ = mem.Enter(term.DefaultOptions())
	appInst, err := scene.NewApp(mem, root, theme.Builtins[0], BuildKeymap())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	do.refresh(nil)
	appInst.OpenOverlay(do, now)
	_, _ = appInst.StepFrame(now, true)
	rendered := strings.Join(appInst.Buffer().PlainLines(), "\n")
	if !strings.Contains(rendered, "OUTDATED") || !strings.Contains(rendered, "PID 4242") || !strings.Contains(rendered, "Cobo backend ready") {
		t.Fatalf("expected daemon overlay telemetry + stale pill + logs:\n%s", rendered)
	}

	appInst.Dispatch(input.KeyEvent{Code: input.KeyText, Text: "r"}, now)
	if !restarted {
		t.Fatal("expected pressing 'r' in /daemon overlay to trigger restart")
	}
	_, _ = appInst.StepFrame(now.Add(20*time.Millisecond), true)
	after := strings.Join(appInst.Buffer().PlainLines(), "\n")
	if !strings.Contains(after, "PID 5555") || !strings.Contains(after, "RUNNING") {
		t.Fatalf("expected refreshed running status after restart:\n%s", after)
	}
}
