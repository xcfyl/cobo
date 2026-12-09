package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTempWorkspace(t *testing.T, files map[string]string) (*Workspace, string) {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w, dir
}

func TestUnifiedPatchContextAnchoring(t *testing.T) {
	src := `package sample

func Foo(x int) error {
	return nil
}

func FooBar(x int) error {
	return nil
}

func Bar(x int) error {
	return nil
}
`
	w, dir := newTempWorkspace(t, map[string]string{"sample.go": src})

	// Prefix anchor "func Foo" must match Foo (respecting identifier boundary, NOT FooBar)
	// and narrow to Foo's block even though FooBar and Bar also contain "return nil".
	patch := `*** Begin Patch
*** Update File: sample.go
@@ func Foo
-	return nil
+	return errFoo
*** End Patch`
	files, err := ParseUnifiedPatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ApplyPatch(context.Background(), files); err != nil {
		t.Fatalf("ApplyPatch failed: %v", err)
	}
	gotBytes, err := os.ReadFile(filepath.Join(dir, "sample.go"))
	if err != nil {
		t.Fatal(err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, "func Foo(x int) error {\n\treturn errFoo\n}") {
		t.Fatalf("expected Foo updated, got:\n%s", got)
	}
	if !strings.Contains(got, "func FooBar(x int) error {\n\treturn nil\n}") || !strings.Contains(got, "func Bar(x int) error {\n\treturn nil\n}") {
		t.Fatalf("unexpected edit outside anchored scope:\n%s", got)
	}
}

func TestUnifiedPatchStackedPythonAnchorsAndDisambiguation(t *testing.T) {
	py := `class Client:
    def handle(self):
        return "old"

class Server:
    def handle(self):
        return "old"
`
	w, dir := newTempWorkspace(t, map[string]string{"svc.py": py})

	// Unstacked ambiguous anchor must fail cleanly and suggest stacking an outer @@ header.
	ambig := `*** Begin Patch
*** Update File: svc.py
@@ def handle(self):
-        return "old"
+        return "new"
*** End Patch`
	files, err := ParseUnifiedPatch(ambig)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ApplyPatch(context.Background(), files); err == nil || !strings.Contains(err.Error(), "stack an outer @@ header") {
		t.Fatalf("expected ambiguous anchor guidance, got %v", err)
	}

	// Stacked outer + inner anchors target Server.handle precisely.
	stacked := `*** Begin Patch
*** Update File: svc.py
@@ class Server:
@@ def handle(self):
-        return "old"
+        return "new"
*** End Patch`
	files, err = ParseUnifiedPatch(stacked)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ApplyPatch(context.Background(), files); err != nil {
		t.Fatalf("stacked anchor ApplyPatch failed: %v", err)
	}
	gotBytes, _ := os.ReadFile(filepath.Join(dir, "svc.py"))
	got := string(gotBytes)
	if !strings.Contains(got, "class Client:\n    def handle(self):\n        return \"old\"") ||
		!strings.Contains(got, "class Server:\n    def handle(self):\n        return \"new\"") {
		t.Fatalf("stacked anchor edited wrong block:\n%s", got)
	}
}

func TestUnifiedPatchHeaderWithLineNumbersAndEOFFallback(t *testing.T) {
	src := "alpha()\nrepeat()\nmiddle1()\nmiddle2()\nmiddle3()\nmiddle4()\nmiddle5()\nmiddle6()\nmiddle7()\nrepeat()\n"
	w, dir := newTempWorkspace(t, map[string]string{"lines.txt": src})

	// *** End of File targets the trailing occurrence uniquely.
	eofPatch := `*** Begin Patch
*** Update File: lines.txt
@@
-repeat()
+tail_once()
*** End of File
*** End Patch`
	files, err := ParseUnifiedPatch(eofPatch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ApplyPatch(context.Background(), files); err != nil {
		t.Fatalf("EOF patch failed: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "lines.txt"))
	if !strings.HasPrefix(string(got), "alpha()\nrepeat()\n") || !strings.HasSuffix(string(got), "tail_once()\n") {
		t.Fatalf("unexpected EOF patch result:\n%s", got)
	}

	// Standard unified diff header with line range disambiguates within ±5 lines.
	src2 := "dup()\n1\n2\n3\n4\n5\n6\n7\n8\n9\n10\ndup()\n"
	w2, dir2 := newTempWorkspace(t, map[string]string{"range.txt": src2})
	rangePatch := `*** Begin Patch
*** Update File: range.txt
@@ -12,1 +12,1 @@
-dup()
+second()
*** End Patch`
	files2, err := ParseUnifiedPatch(rangePatch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w2.ApplyPatch(context.Background(), files2); err != nil {
		t.Fatalf("line-hint patch failed: %v", err)
	}
	got2, _ := os.ReadFile(filepath.Join(dir2, "range.txt"))
	if !strings.HasPrefix(string(got2), "dup()\n") || !strings.HasSuffix(string(got2), "second()\n") {
		t.Fatalf("unexpected line-hint result:\n%s", got2)
	}
}

func TestUnifiedPatchMissingAnchorAndSameScopeDuplicateFailLoudly(t *testing.T) {
	src := `package p

func Dup() {
	step()
	step()
}
`
	w, _ := newTempWorkspace(t, map[string]string{"dup.go": src})

	sameScope := `*** Begin Patch
*** Update File: dup.go
@@ func Dup() {
-	step()
+	other()
*** End Patch`
	files, err := ParseUnifiedPatch(sameScope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ApplyPatch(context.Background(), files); err == nil || !strings.Contains(err.Error(), "lines 4, 5") {
		t.Fatalf("expected file-absolute lines 4, 5 hint, got %v", err)
	}

	missing := `*** Begin Patch
*** Update File: dup.go
@@ func DoesNotExist() {
-	step()
+	other()
*** End Patch`
	files, err = ParseUnifiedPatch(missing)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ApplyPatch(context.Background(), files); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected missing anchor error, got %v", err)
	}
}

func TestUnifiedPatchCommentAnchorFallback(t *testing.T) {
	src := `package p

// First section
var x = 1

// Second section
var y = 1
`
	w, dir := newTempWorkspace(t, map[string]string{"sec.go": src})
	patch := `*** Begin Patch
*** Update File: sec.go
@@ // Second section
-var y = 1
+var y = 2
*** End Patch`
	files, err := ParseUnifiedPatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.ApplyPatch(context.Background(), files); err != nil {
		t.Fatalf("comment anchor failed: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "sec.go"))
	if !strings.Contains(string(got), "var y = 2") {
		t.Fatalf("unexpected result:\n%s", got)
	}
}
