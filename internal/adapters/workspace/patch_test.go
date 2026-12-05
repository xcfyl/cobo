package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyPatchMultiFileMultiHunkAndAtomicity(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nconst X = 1\nconst Y = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "old.txt"), []byte("remove me\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// Invalid second file must abort before modifying the first file.
	_, err = ws.ApplyPatch(context.Background(), []FilePatch{
		{Path: "a.go", Hunks: []PatchHunk{{Old: "const X = 1", New: "const X = 10"}}},
		{Path: "missing.go", Hunks: []PatchHunk{{Old: "a", New: "b"}}},
	})
	if err == nil {
		t.Fatal("expected patch validation failure")
	}
	rawA, _ := os.ReadFile(filepath.Join(dir, "a.go"))
	if !strings.Contains(string(rawA), "const X = 1") {
		t.Fatalf("failed patch should not have modified a.go: %q", rawA)
	}

	// Valid multi-file, multi-hunk + create + delete patch.
	out, err := ws.ApplyPatch(context.Background(), []FilePatch{
		{
			Path: "a.go",
			Hunks: []PatchHunk{
				{Old: "const X = 1", New: "const X = 10"},
				{Old: "const Y = 2", New: "const Y = 20"},
			},
		},
		{Path: "sub/new.go", Create: true, Content: "package sub\n"},
		{Path: "old.txt", Delete: true},
	})
	if err != nil || !strings.Contains(out, "3 file(s)") {
		t.Fatalf("ApplyPatch = %q, %v", out, err)
	}
	rawA, _ = os.ReadFile(filepath.Join(dir, "a.go"))
	if string(rawA) != "package a\n\nconst X = 10\nconst Y = 20\n" {
		t.Fatalf("a.go = %q", rawA)
	}
	rawNew, err := os.ReadFile(filepath.Join(dir, "sub", "new.go"))
	if err != nil || string(rawNew) != "package sub\n" {
		t.Fatalf("sub/new.go = %q, %v", rawNew, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old.txt should have been deleted: %v", err)
	}
}

func TestStaleReadDetectionForEditAndApplyPatch(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "doc.txt")
	if err := os.WriteFile(target, []byte("line 1\nline 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// Read file (records content stamp).
	if _, err := ws.ReadLines("doc.txt", 1, 10); err != nil {
		t.Fatal(err)
	}
	// Agent's own edit succeeds and refreshes stamp.
	if _, err := ws.Edit(context.Background(), "doc.txt", "line 1", "line 1a", false); err != nil {
		t.Fatalf("first edit failed: %v", err)
	}
	// Second agent edit in same run also succeeds without false stale read.
	if _, err := ws.Edit(context.Background(), "doc.txt", "line 1a", "line 1b", false); err != nil {
		t.Fatalf("consecutive self edit failed: %v", err)
	}

	// Simulate external modification outside the agent!
	if err := os.WriteFile(target, []byte("line 1b\nline 2 external\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.Edit(context.Background(), "doc.txt", "line 1b", "line 1c", false); err == nil || !strings.Contains(err.Error(), "stale read") {
		t.Fatalf("expected stale read error on Edit, got %v", err)
	}
	if _, err := ws.ApplyPatch(context.Background(), []FilePatch{
		{Path: "doc.txt", Hunks: []PatchHunk{{Old: "line 1b", New: "line 1c"}}},
	}); err == nil || !strings.Contains(err.Error(), "stale read") {
		t.Fatalf("expected stale read error on ApplyPatch, got %v", err)
	}

	// Re-reading refreshes the stamp so ApplyPatch now succeeds.
	if _, err := ws.ReadLines("doc.txt", 1, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := ws.ApplyPatch(context.Background(), []FilePatch{
		{Path: "doc.txt", Hunks: []PatchHunk{{Old: "line 2 external", New: "line 2 updated"}}},
	}); err != nil {
		t.Fatalf("ApplyPatch after reread failed: %v", err)
	}
}
