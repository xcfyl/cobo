package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltPolicyGeneration(t *testing.T) {
	ws := t.TempDir()
	ro, err := SeatbeltPolicy(ws, ModeReadOnly, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ro, "(deny file-write*)") || strings.Contains(ro, ws) || !strings.Contains(ro, "(deny network*)") {
		t.Fatalf("unexpected read-only policy:\n%s", ro)
	}

	ww, err := SeatbeltPolicy(ws, ModeWorkspaceWrite, "/private/tmp/cobo-test", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ww, "(deny file-write*)") || !strings.Contains(ww, "(subpath \"/private/tmp\")") ||
		!strings.Contains(ww, "(subpath \"/private/tmp/cobo-test\")") || !strings.Contains(ww, "(deny network*)") {
		t.Fatalf("unexpected workspace-write policy:\n%s", ww)
	}

	netOn, err := SeatbeltPolicy(ws, ModeWorkspaceWrite, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(netOn, "(deny network*)") {
		t.Fatalf("network-enabled policy should not deny network:\n%s", netOn)
	}
}

func TestSeatbeltBlocksHostWriteAndAllowsWorkspaceBuild(t *testing.T) {
	if !SandboxAvailable() {
		t.Skip("sandbox-exec unavailable")
	}
	// Put workspace and an outside target in distinct directories outside /tmp.
	ws := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "blocked.txt")

	// 1) Attempting to write outside workspace and /tmp must be denied by Seatbelt.
	out, info, err := StreamCommandWithOptions(context.Background(), ws, "sh", []string{"-c", "echo evil > " + outsideFile}, CommandOptions{
		Sandbox: ModeWorkspaceWrite,
	}, nil)
	if strings.Contains(out, "sandbox_apply") {
		t.Skip("nested sandbox-exec disallowed by parent sandbox")
	}
	if err == nil || info == nil || info.Sandbox != ModeWorkspaceWrite || !info.SandboxDenied || !strings.Contains(out, "[sandbox:") {
		t.Fatalf("expected sandbox denial: out=%q info=%+v err=%v", out, info, err)
	}
	if _, statErr := os.Stat(outsideFile); !os.IsNotExist(statErr) {
		t.Fatalf("host file outside workspace should not have been created: %v", statErr)
	}

	// 2) Writing inside workspace and running `go test ./...` must succeed under workspace-write.
	for name, body := range map[string]string{
		"go.mod":     "module example.org/sbtest\n\ngo 1.25.0\n",
		"sum.go":     "package sbtest\n\nfunc Sum(a, b int) int { return a + b }\n",
		"sum_test.go": "package sbtest\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) { if Sum(2, 3) != 5 { t.Fatal(\"bad\") } }\n",
	} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	out, info, err = StreamCommandWithOptions(context.Background(), ws, "go", []string{"test", "./..."}, CommandOptions{
		Sandbox: ModeWorkspaceWrite,
	}, nil)
	if err != nil || info == nil || info.Sandbox != ModeWorkspaceWrite || info.SandboxDenied || !strings.Contains(out, "ok") {
		t.Fatalf("workspace go test failed under sandbox: out=%q info=%+v err=%v", out, info, err)
	}

	// 3) read-only mode denies writing even inside the workspace.
	out, info, err = StreamCommandWithOptions(context.Background(), ws, "sh", []string{"-c", "echo no > inside.txt"}, CommandOptions{
		Sandbox: ModeReadOnly,
	}, nil)
	if err == nil || info == nil || info.Sandbox != ModeReadOnly || !info.SandboxDenied {
		t.Fatalf("read-only mode should block workspace writes: out=%q info=%+v err=%v", out, info, err)
	}
}
