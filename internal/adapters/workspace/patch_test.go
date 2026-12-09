package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type cancelBetweenPatchWrites struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (ctx *cancelBetweenPatchWrites) Err() error {
	ctx.checks++
	if ctx.checks == 3 {
		ctx.cancel()
	}
	return ctx.Context.Err()
}

func TestApplyPatchReportsPartialWritesOnCancellation(t *testing.T) {
	dir := t.TempDir()
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	text, err := ws.ApplyPatch(&cancelBetweenPatchWrites{Context: ctx, cancel: cancel}, []FilePatch{
		{Path: "first.txt", Create: true, Content: "first"},
		{Path: "second.txt", Create: true, Content: "second"},
	})
	var stopped *PatchProgressError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &stopped) ||
		len(stopped.Applied) != 1 || stopped.Applied[0] != "first.txt" ||
		len(stopped.Remaining) != 1 || stopped.Remaining[0] != "second.txt" {
		t.Fatalf("wrong partial progress: %+v (%v)", stopped, err)
	}
	if !strings.Contains(text, "created first.txt") || !strings.Contains(text, "second.txt") {
		t.Fatalf("missing tool summary: %q", text)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "first.txt")); err != nil || string(data) != "first" {
		t.Fatalf("first file = %q (%v)", data, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "second.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second file should be absent: %v", err)
	}
}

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

func TestApplyPatchRenameOverwriteThreeTierAndRequireRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "src.go"), []byte("package p\n\nfunc F() {\n\t\tx := 1  \n\t\treturn\n}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "taken.go"), []byte("package p\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rep.txt"), []byte("before\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// requireRead rejects editing an unread file.
	if _, err := ws.ApplyPatchWithOptions(context.Background(), []FilePatch{
		{Path: "src.go", Hunks: []PatchHunk{{Old: "x := 1", New: "x := 2"}}},
	}, true); err == nil || !strings.Contains(err.Error(), "read before edit") {
		t.Fatalf("expected read-before-edit error, got %v", err)
	}

	// Rename to existing file fails preflight without modifying anything.
	if _, err := ws.ApplyPatch(context.Background(), []FilePatch{
		{Path: "src.go", RenameTo: "taken.go"},
	}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected rename destination exists error, got %v", err)
	}

	// Overwrite works without prior read (both existing and missing with nested dir).
	out, err := ws.ApplyPatchWithOptions(context.Background(), []FilePatch{
		{Path: "rep.txt", Overwrite: true, Content: "after\n"},
		{Path: "fresh/dir/file.txt", Overwrite: true, Content: "created\n"},
	}, true)
	if err != nil || !strings.Contains(out, "- overwritten rep.txt") || !strings.Contains(out, "+after") {
		t.Fatalf("overwrite patch = %q, %v", out, err)
	}

	// Read src.go, then apply Tier-3 indentation-agnostic hunk + RenameTo across subdirs.
	if _, err := ws.ReadFile("src.go", 1, 50, 0); err != nil {
		t.Fatal(err)
	}
	out, err = ws.ApplyPatchWithOptions(context.Background(), []FilePatch{
		{
			Path:     "src.go",
			RenameTo: "moved/dst.go",
			Hunks: []PatchHunk{{
				Old: "x := 1\nreturn",
				New: "x := 99\nreturn",
			}},
		},
	}, true)
	if err != nil {
		t.Fatalf("edit+rename failed: %v", err)
	}
	if !strings.Contains(out, "- renamed src.go -> moved/dst.go (1 hunk(s))") || !strings.Contains(out, "+		x := 99") {
		t.Fatalf("unexpected rename summary/diff:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "src.go")); !os.IsNotExist(err) {
		t.Fatalf("old path src.go still exists: %v", err)
	}
	rawDst, err := os.ReadFile(filepath.Join(dir, "moved", "dst.go"))
	if err != nil || string(rawDst) != "package p\n\nfunc F() {\n\t\tx := 99\n\t\treturn\n}\n" {
		t.Fatalf("moved/dst.go = %q, %v", rawDst, err)
	}
	// Stamp moved to new path, so a follow-up requireRead edit succeeds immediately.
	if _, err := ws.ApplyPatchWithOptions(context.Background(), []FilePatch{
		{Path: "moved/dst.go", Hunks: []PatchHunk{{Old: "x := 99", New: "x := 100"}}},
	}, true); err != nil {
		t.Fatalf("follow-up edit after rename failed: %v", err)
	}
}

func TestParseUnifiedPatchAndApply(t *testing.T) {
	raw := `*** Begin Patch
*** Add File: added/hello.txt
+hello
+world
*** Update File: main.go
@@ func greet
 package main
 
 func greet() string {
-	return "old"
+	return "new"
 }
@@ second hunk
 const A = 1
-const B = 2
+const B = 20
*** Update File: legacy.txt
*** Move to: modern/renamed.txt
@@
 line1
-line2
+line2-updated
*** Delete File: remove.txt
*** Add File: noeol.txt
+no newline
*** End of File
*** End Patch`

	patches, err := ParseUnifiedPatch(raw)
	if err != nil {
		t.Fatalf("ParseUnifiedPatch failed: %v", err)
	}
	if len(patches) != 5 {
		t.Fatalf("expected 5 file patches, got %d: %+v", len(patches), patches)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc greet() string {\n\treturn \"old\"\n}\n\nconst A = 1\nconst B = 2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "legacy.txt"), []byte("line1\nline2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "remove.txt"), []byte("bye\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	out, err := ws.ApplyPatch(context.Background(), patches)
	if err != nil {
		t.Fatalf("ApplyPatch(parsed) failed: %v", err)
	}
	if !strings.Contains(out, "5 file(s)") {
		t.Fatalf("unexpected summary:\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "added", "hello.txt")); string(got) != "hello\nworld\n" {
		t.Fatalf("added/hello.txt = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "noeol.txt")); string(got) != "no newline" {
		t.Fatalf("noeol.txt = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "main.go")); !strings.Contains(string(got), `return "new"`) || !strings.Contains(string(got), "const B = 20") {
		t.Fatalf("main.go = %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "modern", "renamed.txt")); string(got) != "line1\nline2-updated\n" {
		t.Fatalf("modern/renamed.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "remove.txt")); !os.IsNotExist(err) {
		t.Fatalf("remove.txt should be deleted")
	}

	// Pure deletion hunk removes trailing newline cleanly.
	delRaw := "*** Begin Patch\n*** Update File: modern/renamed.txt\n@@\n-line1\n*** End Patch\n"
	delPatches, err := ParseUnifiedPatch(delRaw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.ApplyPatch(context.Background(), delPatches); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "modern", "renamed.txt")); string(got) != "line2-updated\n" {
		t.Fatalf("after pure deletion hunk = %q", got)
	}

	// Malformed inputs fail cleanly.
	for name, bad := range map[string]string{
		"missing_begin": "*** End Patch",
		"missing_end":   "*** Begin Patch\n*** Delete File: a.txt",
		"empty":         "*** Begin Patch\n*** End Patch",
		"bad_directive": "*** Begin Patch\n*** Explode File: a.txt\n*** End Patch",
		"bad_add_line":  "*** Begin Patch\n*** Add File: a.txt\nno-plus\n*** End Patch",
		"pure_add_hunk": "*** Begin Patch\n*** Update File: a.txt\n@@\n+only added\n*** End Patch",
		"delete_body":   "*** Begin Patch\n*** Delete File: a.txt\n-stray\n*** End Patch",
	} {
		if _, err := ParseUnifiedPatch(bad); err == nil {
			t.Fatalf("expected error for malformed patch %s", name)
		}
	}
}
