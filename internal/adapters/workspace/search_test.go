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

func TestSearchExtendedOptionsBothEngines(t *testing.T) {
	dir := t.TempDir()
	fixtures := map[string]string{
		"a.go": "package p\n// Foo.Bar[0]\n// foo.bar[0]\n// third foo.bar[0]\n",
		"b.go": "package p\n// FOO.BAR[0]\n",
		"c.py": "# foo.bar[0]\n",
		"d.ts": "// foo.bar[0]\n",
	}
	for name, body := range fixtures {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	runBoth := func(label string, opts SearchOptions, check func(engine, out string)) {
		t.Helper()
		out, err := ws.searchBuiltin(context.Background(), ".", opts)
		if err != nil {
			t.Fatalf("%s builtin error: %v", label, err)
		}
		check("builtin", out)
		if rgPath, err := exec.LookPath("rg"); err == nil {
			out, err = ws.searchRipgrep(context.Background(), rgPath, ".", opts)
			if err != nil {
				t.Fatalf("%s ripgrep error: %v", label, err)
			}
			check("ripgrep", out)
		}
	}

	// FixedStrings + CaseInsensitive + FileType.
	runBoth("fixed+ci+type", SearchOptions{
		Pattern:         "foo.bar[0]",
		FixedStrings:    true,
		CaseInsensitive: true,
		FileType:        "go",
	}, func(engine, out string) {
		if !strings.Contains(out, "a.go") || !strings.Contains(out, "b.go") || strings.Contains(out, "c.py") || strings.Contains(out, "d.ts") {
			t.Fatalf("%s fixed+ci+type unexpected:\n%s", engine, out)
		}
		if !strings.Contains(out, "Foo.Bar[0]") || !strings.Contains(out, "FOO.BAR[0]") {
			t.Fatalf("%s missed case-insensitive fixed match:\n%s", engine, out)
		}
	})

	// OutputMode: files_with_matches.
	runBoth("files_with_matches", SearchOptions{
		Pattern:         "foo.bar[0]",
		FixedStrings:    true,
		CaseInsensitive: true,
		OutputMode:      SearchModeFilesWithMatches,
	}, func(engine, out string) {
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if len(lines) != 4 {
			t.Fatalf("%s files_with_matches = %v", engine, lines)
		}
	})

	// OutputMode: count.
	runBoth("count", SearchOptions{
		Pattern:         "foo.bar[0]",
		FixedStrings:    true,
		CaseInsensitive: true,
		FileType:        "go",
		OutputMode:      SearchModeCount,
	}, func(engine, out string) {
		if !strings.Contains(out, "a.go:3") || !strings.Contains(out, "b.go:1") {
			t.Fatalf("%s count unexpected:\n%s", engine, out)
		}
	})

	// Offset + Limit pagination.
	runBoth("offset+limit", SearchOptions{
		Pattern:         "foo.bar[0]",
		FixedStrings:    true,
		CaseInsensitive: true,
		FileType:        "go",
		Offset:          1,
		Limit:           2,
	}, func(engine, out string) {
		if !strings.Contains(out, "a.go:3:") || !strings.Contains(out, "a.go:4:") ||
			strings.Contains(out, "a.go:2:") || strings.Contains(out, "b.go:") ||
			!strings.Contains(out, "[search results truncated]") {
			t.Fatalf("%s pagination unexpected:\n%s", engine, out)
		}
	})

	// Validation checks.
	if _, err := ws.SearchWithOptions(context.Background(), SearchOptions{Pattern: "x", OutputMode: "bogus"}); err == nil {
		t.Fatal("expected invalid output mode error")
	}
	if _, err := ws.SearchWithOptions(context.Background(), SearchOptions{Pattern: "x", Offset: -1}); err == nil {
		t.Fatal("expected negative offset error")
	}
	if _, err := ws.SearchWithOptions(context.Background(), SearchOptions{Pattern: "x", Limit: -1}); err == nil {
		t.Fatal("expected negative limit error")
	}
	if _, err := ws.SearchWithOptions(context.Background(), SearchOptions{Pattern: "x", FileType: "--bad"}); err == nil {
		t.Fatal("expected invalid file type error")
	}
}

func TestGlobDoublestarBracesGitignoreAndModTimeSort(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ignored/\n*.gen.go\n"), 0644); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	entries := []struct {
		rel string
		age time.Duration
	}{
		{"root.go", 1 * time.Hour},
		{"skip.gen.go", 5 * time.Hour},
		{"ignored/no.go", 5 * time.Hour},
		{"node_modules/pkg/index.ts", 5 * time.Hour},
		{"src/a.go", 3 * time.Hour},
		{"src/sub/b.go", 2 * time.Hour},
		{"src/app.ts", 4 * time.Hour},
		{"src/ui/btn.tsx", 6 * time.Hour},
		{"src/sub/test_1.py", 1 * time.Hour},
		{"src/sub/test_10.py", 1 * time.Hour},
		{"src/b/c/nested.go", 7 * time.Hour},
	}
	for _, e := range entries {
		full := filepath.Join(dir, e.rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x\n"), 0644); err != nil {
			t.Fatal(err)
		}
		mt := base.Add(e.age)
		if err := os.Chtimes(full, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// Single-segment *.go matches only root.go.
	rootOnly, err := ws.Glob(context.Background(), "*.go", ".", 0)
	if err != nil || strings.TrimSpace(rootOnly) != "root.go" {
		t.Fatalf("*.go = %q, %v", rootOnly, err)
	}

	// Recursive **/*.go sorted by ModTime descending, excluding .gitignore.
	rec, err := ws.Glob(context.Background(), "**/*.go", ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(rec), "\n")
	want := []string{"src/b/c/nested.go", "src/a.go", "src/sub/b.go", "root.go"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("**/*.go order = %v, want %v", got, want)
	}

	// Brace expansion {ts,tsx} + ** and node_modules ignored.
	tsOut, err := ws.Glob(context.Background(), "**/*.{ts,tsx}", ".", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(tsOut) != "src/ui/btn.tsx\nsrc/app.ts" {
		t.Fatalf("**/*.{ts,tsx} = %q", tsOut)
	}

	// Single-char ? wildcard + subdir dir="src".
	pyOut, err := ws.Glob(context.Background(), "**/test_?.py", "src", 0)
	if err != nil || strings.TrimSpace(pyOut) != "src/sub/test_1.py" {
		t.Fatalf("**/test_?.py in src = %q, %v", pyOut, err)
	}

	// Truncation indicator when maxResults < total.
	capped, err := ws.Glob(context.Background(), "**/*.go", ".", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(capped, "src/b/c/nested.go\nsrc/a.go\n[glob results truncated: showing 2 of 4 matches]\n") {
		t.Fatalf("capped glob = %q", capped)
	}
}

func TestListWorkspaceFilesLimitFix(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 260; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f_%03d.txt", i)), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got300, err := ListWorkspaceFiles(context.Background(), dir, "", 300)
	if err != nil {
		t.Fatal(err)
	}
	if len(got300) != 260 {
		t.Fatalf("limit=300 returned %d files (want 260; bug used to downgrade to 50)", len(got300))
	}
	gotDefault, err := ListWorkspaceFiles(context.Background(), dir, "", 0)
	if err != nil || len(gotDefault) != 50 {
		t.Fatalf("limit=0 returned %d files, err=%v", len(gotDefault), err)
	}
	gotMax, err := ListWorkspaceFiles(context.Background(), dir, "", 999)
	if err != nil || len(gotMax) != 260 {
		t.Fatalf("limit=999 returned %d files, err=%v", len(gotMax), err)
	}
}
