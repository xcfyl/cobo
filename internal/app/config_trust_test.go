package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/xcfyl/cobo/internal/config"
)

func TestLocalConfigChangesWorkspaceFingerprint(t *testing.T) {
	workspace := t.TempDir()
	local := config.LocalPath(workspace)
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte(`{"maxTurns":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	first, hasProject := ProjectConfigHash(workspace)
	if !hasProject || first == "" {
		t.Fatalf("missing fingerprint for workspace local layer: %q", first)
	}
	if err := os.WriteFile(local, []byte(`{"maxTurns":10}`), 0o600); err != nil {
		t.Fatal(err)
	}
	second, hasProject := ProjectConfigHash(workspace)
	if !hasProject || second == first {
		t.Fatalf("workspace local edit did not change the fingerprint: %q", second)
	}
}
