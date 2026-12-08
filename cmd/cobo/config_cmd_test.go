package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIConfigLifecycle(t *testing.T) {
	home := t.TempDir()
	ws := t.TempDir()

	var out, errBuf bytes.Buffer
	code := runConfig([]string{"path", "--home", home}, &out, &errBuf)
	if code != ExitCompleted {
		t.Fatalf("path exit=%d stderr=%s", code, errBuf.String())
	}
	wantPath := filepath.Join(home, "config.json")
	if strings.TrimSpace(out.String()) != wantPath {
		t.Fatalf("path=%q want %q", strings.TrimSpace(out.String()), wantPath)
	}

	out.Reset()
	errBuf.Reset()
	code = runConfig([]string{"set", "--home", home, "web.search.provider", "tavily"}, &out, &errBuf)
	if code != ExitCompleted {
		t.Fatalf("set exit=%d stderr=%s", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runConfig([]string{"get", "--home", home, "--workspace", ws, "web.search.provider"}, &out, &errBuf)
	if code != ExitCompleted || strings.TrimSpace(out.String()) != "tavily" {
		t.Fatalf("get exit=%d out=%q err=%q", code, out.String(), errBuf.String())
	}

	if err := os.MkdirAll(filepath.Join(ws, ".cobo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".cobo", "config.json"), []byte(`{
  // comment allowed
  "reasoningEffort": "high",
  "mode": "full-access",
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	errBuf.Reset()
	code = runConfig([]string{"list", "--home", home, "--workspace", ws}, &out, &errBuf)
	if code != ExitCompleted {
		t.Fatalf("list exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "reasoningEffort") || !strings.Contains(out.String(), "[project]") || !strings.Contains(out.String(), "ignored (untrusted project): mode") {
		t.Fatalf("unexpected list output:\n%s", out.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runConfig([]string{"validate", "--home", home, "--workspace", ws}, &out, &errBuf)
	if code != ExitCompleted || !strings.Contains(out.String(), "OK   global") || !strings.Contains(out.String(), "OK   project") {
		t.Fatalf("validate exit=%d out=%q err=%q", code, out.String(), errBuf.String())
	}
}
