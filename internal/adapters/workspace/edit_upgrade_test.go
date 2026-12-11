package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEditMatchingUpgradesAndSelfHealingMissHint(t *testing.T) {
	dir := t.TempDir()
	src := strings.Join([]string{
		"package demo",
		"",
		"type Config struct {",
		"\tName        string",
		"\tTimeoutSecs int",
		"}",
		"",
		"// Note: “hello” — world",
		`const greeting = "say hi"`,
		"",
		"func alpha() int {",
		"\treturn 10",
		"}",
		"",
		"func beta() int {",
		"\treturn 20",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// 1. Unicode punctuation normalization (ASCII quotes/dash matching typographic file text).
	if _, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Old:  `// Note: "hello" - world`,
		New:  `// Note: updated`,
	}); err != nil {
		t.Fatalf("unicode normalization match failed: %v", err)
	}

	// 2. Internal horizontal whitespace alignment tolerance (gofmt struct padding).
	if _, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Old:  "type Config struct {\n\tName string\n\tTimeoutSecs int\n}",
		New:  "type Config struct {\n\tName        string\n\tTimeoutSecs int\n\tRetries     int\n}",
	}); err != nil {
		t.Fatalf("inner horizontal whitespace match failed: %v", err)
	}

	// 3. Accidental read_file line-number prefix stripping.
	if _, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Old:  "12|func alpha() int {\n13|\treturn 10\n14|}",
		New:  "func alpha() int {\n\treturn 11\n}",
	}); err != nil {
		t.Fatalf("accidental line-number prefix stripping failed: %v", err)
	}

	// 4. Conservative quote escape-drift auto-correction.
	out, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Old:  `const greeting = \"say hi\"`,
		New:  `const greeting = \"say hello\"`,
	})
	if err != nil {
		t.Fatalf("quote escape drift auto-correction failed: %v", err)
	}
	if !strings.Contains(out, "auto-corrected spurious quote escape drift") {
		t.Fatalf("expected drift correction note in output: %s", out)
	}

	// 5. Already-applied detection in missHint.
	_, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Old:  "func alpha() int {\n\treturn 999\n}",
		New:  "func alpha() int {\n\treturn 11\n}",
	})
	if err == nil || !strings.Contains(err.Error(), "already present in the file") {
		t.Fatalf("expected already-applied hint, got: %v", err)
	}

	// 6. Disjoint multi-edit matched against original snapshot + overlap rejection.
	if _, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Edits: []EditChange{
			{Old: "func alpha() int {\n\treturn 11\n}", New: "func alpha() int {\n\treturn 12\n}"},
			{Old: "func beta() int {\n\treturn 20\n}", New: "func beta() int {\n\treturn 21\n}"},
		},
	}); err != nil {
		t.Fatalf("disjoint multi-edit failed: %v", err)
	}
	_, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Edits: []EditChange{
			{Old: "func alpha() int {\n\treturn 12\n}", New: "func alpha() int {\n\treturn 13\n}"},
			{Old: "\treturn 12", New: "\treturn 14"},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("expected overlap error, got: %v", err)
	}

	// 7. In-process Go syntax delta warning.
	synOut, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path: "app.go",
		Old:  "func beta() int {\n\treturn 21\n}",
		New:  "func beta() int {\n\treturn 21",
	})
	if err != nil {
		t.Fatalf("edit introducing syntax error should still write and warn: %v", err)
	}
	if !strings.Contains(synOut, "[syntax check]") {
		t.Fatalf("expected in-process Go syntax warning, got:\n%s", synOut)
	}
}

func TestWriteFileReadDirectorySuggestionsAndConcurrentLocks(t *testing.T) {
	dir := t.TempDir()
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// WriteFile creates nested file and checks JSON syntax in-process.
	out, err := ws.WriteFile(context.Background(), WriteOptions{
		Path:        "sub/Config.json",
		Content:     "{\"ok\": true}\n",
		RequireRead: true,
	})
	if err != nil || !strings.HasPrefix(out, "Created sub/Config.json") {
		t.Fatalf("WriteFile create: out=%q err=%v", out, err)
	}

	// Overwrite existing file without reading fails when RequireRead=true on fresh workspace.
	ws2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws2.Close()
	if _, err := ws2.WriteFile(context.Background(), WriteOptions{
		Path:        "sub/Config.json",
		Content:     "{\"ok\": false}\n",
		RequireRead: true,
	}); err == nil || !strings.Contains(err.Error(), "read before overwrite") {
		t.Fatalf("expected read-before-overwrite error, got: %v", err)
	}

	// ReadFile on directory lists entries cleanly.
	dirRes, err := ws2.ReadFile("sub", 0, 0, 0)
	if err != nil || !strings.Contains(dirRes.Text, "[dir: sub |") || !strings.Contains(dirRes.Text, "Config.json") {
		t.Fatalf("directory read failed: res=%q err=%v", dirRes.Text, err)
	}

	// Missing path suggests close sibling name (case-variant).
	_, err = ws2.ReadFile("sub/config.json", 0, 0, 0)
	if err == nil || !strings.Contains(err.Error(), "did you mean: sub/Config.json") {
		// On case-insensitive macOS APFS, sub/config.json opens Config.json directly; test a typo too.
		_, typoErr := ws2.ReadFile("sub/Conf.json", 0, 0, 0)
		if typoErr == nil || !strings.Contains(typoErr.Error(), "sub/Config.json") {
			// Check substring match ("Config" contains "conf").
			_, subErr := ws2.ReadFile("sub/config", 0, 0, 0)
			if subErr == nil || !strings.Contains(subErr.Error(), "did you mean: sub/Config.json") {
				t.Fatalf("expected missing path suggestion, got %v / %v", err, subErr)
			}
		}
	}

	// Concurrent writes to disjoint files and edits to the same file stay race-free.
	if _, err := ws.WriteFile(context.Background(), WriteOptions{Path: "a.txt", Content: "a1\na2\n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.WriteFile(context.Background(), WriteOptions{Path: "b.txt", Content: "b1\nb2\n"}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = ws.EditWithOptions(context.Background(), EditOptions{Path: "a.txt", Old: "a1", New: "A1"})
	})
	wg.Go(func() {
		_, _ = ws.EditWithOptions(context.Background(), EditOptions{Path: "b.txt", Old: "b1", New: "B1"})
	})
	wg.Wait()
	gotA, _ := ws.Read("a.txt", 1024)
	gotB, _ := ws.Read("b.txt", 1024)
	if string(gotA) != "A1\na2\n" || string(gotB) != "B1\nb2\n" {
		t.Fatalf("unexpected concurrent edit results: a=%q b=%q", string(gotA), string(gotB))
	}
}
