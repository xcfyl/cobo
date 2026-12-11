package localtool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xcfyl/cobo/internal/adapters/workspace"
	"github.com/xcfyl/cobo/internal/app"
)

func TestPreflightHonorsExecutionMode(t *testing.T) {
	if !workspace.SandboxAvailable() {
		t.Skip("OS sandbox unavailable")
	}
	dir := t.TempDir()
	factory := Factory{HomeDir: t.TempDir()}
	opts := app.TriggerPreflightOptions{Mode: workspace.ModeReadOnly}
	if out, fired, err := factory.RunPreflight(t.Context(), dir, "test -s missing", opts); err != nil || fired || out != "" {
		t.Fatalf("empty preflight: %q, %v, %v", out, fired, err)
	}
	script := "printf payload > result && cat result"
	if out, fired, err := factory.RunPreflight(t.Context(), dir, script, opts); err == nil || fired || out != "" {
		t.Fatalf("read-only preflight: %q, %v, %v", out, fired, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "result")); !os.IsNotExist(err) {
		t.Fatalf("read-only preflight modified the workspace: %v", err)
	}
	opts.Mode = workspace.ModeWorkspaceWrite
	if out, fired, err := factory.RunPreflight(t.Context(), dir, script, opts); err != nil || !fired || out != "payload" {
		t.Fatalf("workspace-write preflight: %q, %v, %v", out, fired, err)
	}
}
