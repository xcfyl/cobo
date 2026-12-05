package workspace

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSearchGlobContextAndGitignoreBothEngines(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored_dir/\n*.log\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "ignored_dir"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ignored_dir", "secret.go"), []byte("NEEDLE ignored\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "debug.log"), []byte("NEEDLE in log\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "note.txt"), []byte("NEEDLE in txt\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pkg", "main.go"), []byte("before line\nNEEDLE in go\nafter line\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	check := func(name, out string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s error: %v", name, err)
		}
		if !strings.Contains(out, "pkg/main.go") || !strings.Contains(out, "NEEDLE in go") ||
			!strings.Contains(out, "before line") || !strings.Contains(out, "after line") {
			t.Fatalf("%s missing match/context:\n%s", name, out)
		}
		if strings.Contains(out, "ignored_dir") || strings.Contains(out, "debug.log") || strings.Contains(out, "note.txt") {
			t.Fatalf("%s leaked ignored or non-glob file:\n%s", name, out)
		}
	}

	opts := SearchOptions{Path: ".", Pattern: "NEEDLE", Glob: "*.go", Context: 1}
	out, err := ws.searchBuiltin(context.Background(), ".", opts)
	check("builtin", out, err)

	if rgPath, err := exec.LookPath("rg"); err == nil {
		out, err = ws.searchRipgrep(context.Background(), rgPath, ".", opts)
		check("ripgrep", out, err)
	}
}

func TestSearchTenThousandFilesUnder200ms(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored/\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "ignored"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ignored", "nope.go"), []byte("UNIQUE_M3_MARKER\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Create 10,000 files across 100 directories.
	for d := 0; d < 100; d++ {
		sub := filepath.Join(dir, fmt.Sprintf("dir_%03d", d))
		if err := os.MkdirAll(sub, 0755); err != nil {
			t.Fatal(err)
		}
		for f := 0; f < 100; f++ {
			ext := ".txt"
			if f%5 == 0 {
				ext = ".go"
			}
			body := "package p\n// filler line\n"
			if d == 73 && f == 50 {
				body = "package p\nconst Target = \"UNIQUE_M3_MARKER\"\n"
			}
			if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("f_%03d%s", f, ext)), []byte(body), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// Warm filesystem metadata cache once, then measure the search call.
	start := time.Now()
	out, err := ws.SearchWithOptions(context.Background(), SearchOptions{
		Path:    ".",
		Pattern: "UNIQUE_M3_MARKER",
		Glob:    "*.go",
	})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "dir_073/f_050.go") || strings.Contains(out, "ignored/") {
		t.Fatalf("unexpected 10k search result:\n%s", out)
	}
	if elapsed > 200*time.Millisecond {
		t.Fatalf("10k-file rg search took %v, want < 200ms", elapsed)
	}
	t.Logf("10,000-file rg search completed in %v", elapsed)
}
