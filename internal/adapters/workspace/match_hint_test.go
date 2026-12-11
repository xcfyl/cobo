package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEditAndPatchMatchFailureHints(t *testing.T) {
	dir := t.TempDir()
	content := strings.Join([]string{
		"package demo",
		"func a() {",
		"\treturn 1",
		"}",
		"func b() {",
		"\treturn 1",
		"}",
		"// 这是一行非常长的中文注释用于验证截断锚点时不会把多字节UTF8字符切坏导致非法编码输出",
		"func c() {",
		"    x := 2  ",
		"}",
		"func d() {",
		"    x := 2",
		"}",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "demo.go"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// Multiple exact matches report exact line numbers and replaceAll hint.
	_, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path: "demo.go",
		Old:  "\treturn 1",
		New:  "\treturn 2",
	})
	if err == nil || !strings.Contains(err.Error(), "matched 2 times") || !strings.Contains(err.Error(), "lines 3, 6") || !strings.Contains(err.Error(), "replaceAll=true") {
		t.Fatalf("unexpected multi-match exact error: %v", err)
	}

	// Multiple indent/whitespace matches also report line numbers.
	_, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path: "demo.go",
		Old:  "x := 2",
		New:  "x := 3",
	})
	if err == nil || !strings.Contains(err.Error(), "lines 10, 13") {
		t.Fatalf("unexpected multi-match indent error: %v", err)
	}

	// Zero matches with matching line reports nearest line + actual file snippet and stays valid UTF-8.
	_, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path: "demo.go",
		Old:  "// 这是一行非常长的中文注释用于验证截断锚点时不会把多字节UTF8字符切坏导致非法编码输出\nmissing line",
		New:  "replacement",
	})
	if err == nil || !strings.Contains(err.Error(), "matched 0 times") || !strings.Contains(err.Error(), "line 8") || !strings.Contains(err.Error(), "Closest lines in file:") || !strings.Contains(err.Error(), "8|// 这是一行非常长的中文注释") {
		t.Fatalf("unexpected zero-match anchor error: %v", err)
	}
	if !utf8.ValidString(err.Error()) {
		t.Fatalf("error string split a UTF-8 rune: %q", err.Error())
	}

	// ApplyPatch multi-match reports line numbers without suggesting replaceAll.
	_, err = ws.ApplyPatch(context.Background(), []FilePatch{{
		Path:  "demo.go",
		Hunks: []PatchHunk{{Old: "\treturn 1", New: "\treturn 2"}},
	}})
	if err == nil || !strings.Contains(err.Error(), "lines 3, 6") || strings.Contains(err.Error(), "replaceAll") {
		t.Fatalf("unexpected ApplyPatch multi-match error: %v", err)
	}

	// Create on existing file gives actionable overwrite hint.
	_, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path:   "demo.go",
		Create: true,
		New:    "package demo\n",
	})
	if err == nil || !strings.Contains(err.Error(), "already exists") || !strings.Contains(err.Error(), "overwrite=true") {
		t.Fatalf("unexpected create-existing error: %v", err)
	}
}
