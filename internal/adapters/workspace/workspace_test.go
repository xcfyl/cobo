package workspace

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadFileHeaderPaginationAndByteCap(t *testing.T) {
	dir := t.TempDir()
	var lines strings.Builder
	for i := 1; i <= 850; i++ {
		fmt.Fprintf(&lines, "line-%03d content\n", i)
	}
	if err := os.WriteFile(filepath.Join(dir, "many.txt"), []byte(lines.String()), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.txt"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin.dat"), []byte("hello\x00world"), 0644); err != nil {
		t.Fatal(err)
	}
	// Long lines triggering 32,000-byte body cap before 100 lines.
	var wide strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&wide, "row-%03d %s\n", i, strings.Repeat("x", 500))
	}
	if err := os.WriteFile(filepath.Join(dir, "wide.txt"), []byte(wide.String()), 0644); err != nil {
		t.Fatal(err)
	}
	// Single line exceeding 32,000 bytes with multi-byte UTF-8.
	if err := os.WriteFile(filepath.Join(dir, "single.txt"), []byte(strings.Repeat("界", 15000)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// Default end=0 reads defaultReadLines (800) and emits truncation header + hint.
	res, err := ws.ReadFile("many.txt", 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Text, "[file: many.txt | lines 1-800 of 850 | truncated: yes]\n") {
		t.Fatalf("unexpected header:\n%s", res.Text[:min(120, len(res.Text))])
	}
	if !strings.Contains(res.Text, "[use read_file with start=801 to read more]\n") {
		t.Fatalf("missing continuation hint in:\n%s", res.Text[max(0, len(res.Text)-120):])
	}

	// Second page reaches EOF -> truncated: no, no hint.
	res2, err := ws.ReadFile("many.txt", 801, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res2.Text, "[file: many.txt | lines 801-850 of 850 | truncated: no]\n") {
		t.Fatalf("unexpected page 2 header:\n%s", res2.Text[:min(120, len(res2.Text))])
	}
	if strings.Contains(res2.Text, "use read_file") {
		t.Fatalf("unexpected continuation hint on final page")
	}

	// ReadLines delegates to ReadFile.
	rl, err := ws.ReadLines("many.txt", 10, 12)
	if err != nil || !strings.HasPrefix(rl, "[file: many.txt | lines 10-12 of 850 | truncated: yes]\n") || !strings.Contains(rl, "10|line-010 content") {
		t.Fatalf("ReadLines = %q, %v", rl, err)
	}

	// Byte cap stops before line 100 and provides resume start.
	wideRes, err := ws.ReadFile("wide.txt", 1, 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(wideRes.Text, "| truncated: yes]\n") || !strings.Contains(wideRes.Text, "[use read_file with start=") {
		t.Fatalf("expected byte-cap truncation header/hint:\n%s", wideRes.Text[:min(120, len(wideRes.Text))])
	}
	if len(wideRes.Text) > maxReadBodyBytes+256 {
		t.Fatalf("body exceeded byte cap: len=%d", len(wideRes.Text))
	}

	// Huge single line stays valid UTF-8 and reports truncated: yes.
	singleRes, err := ws.ReadFile("single.txt", 1, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(singleRes.Text) || !strings.Contains(singleRes.Text, "| truncated: yes]\n") || !strings.Contains(singleRes.Text, "…\n") {
		t.Fatalf("unexpected single-line truncation result (len=%d, valid=%v)", len(singleRes.Text), utf8.ValidString(singleRes.Text))
	}

	// Empty file succeeds and records stamp.
	emptyRes, err := ws.ReadFile("empty.txt", 1, 10, 0)
	if err != nil || emptyRes.Text != "[file: empty.txt | lines 0-0 of 0 | truncated: no]\n" {
		t.Fatalf("empty ReadFile = %q, %v", emptyRes.Text, err)
	}
	if !ws.hasStamp("empty.txt") {
		t.Fatal("expected stamp for empty file")
	}

	// Binary file rejected.
	if _, err := ws.ReadFile("bin.dat", 1, 10, 0); err == nil || !strings.Contains(err.Error(), "not text") {
		t.Fatalf("expected binary file error, got %v", err)
	}
}

func TestReadFileLargeOver1MiBStreamingAndTail(t *testing.T) {
	dir := t.TempDir()
	// ~1.5 MiB text file (exceeds legacy 1 MiB Read limit, within 4 MiB stamp limit).
	const total = 15000
	var b strings.Builder
	payload := strings.Repeat("a", 90)
	for i := 1; i <= total; i++ {
		fmt.Fprintf(&b, "L%05d %s\n", i, payload)
	}
	bigPath := filepath.Join(dir, "large.log")
	if err := os.WriteFile(bigPath, []byte(b.String()), 0644); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(bigPath)
	if info.Size() <= 1<<20 {
		t.Fatalf("fixture too small: %d bytes", info.Size())
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	mid, err := ws.ReadFile("large.log", 7500, 7502, 0)
	if err != nil {
		t.Fatalf("streaming large file failed: %v", err)
	}
	if !strings.HasPrefix(mid.Text, "[file: large.log | lines 7500-7502 of 15000 | truncated: yes]\n") ||
		!strings.Contains(mid.Text, "7500|L07500 ") || !strings.Contains(mid.Text, "7502|L07502 ") {
		t.Fatalf("unexpected middle slice:\n%s", mid.Text)
	}
	if !ws.hasStamp("large.log") {
		t.Fatal("expected read stamp for <=4 MiB workspace file")
	}

	tailRes, err := ws.ReadFile("large.log", 0, 0, 3)
	if err != nil {
		t.Fatalf("tail read failed: %v", err)
	}
	if !strings.HasPrefix(tailRes.Text, "[file: large.log | lines 14998-15000 of 15000 | truncated: no]\n") ||
		!strings.Contains(tailRes.Text, "14998|L14998 ") || !strings.Contains(tailRes.Text, "15000|L15000 ") {
		t.Fatalf("unexpected tail slice:\n%s", tailRes.Text)
	}
}

func TestReadFileSpillAndExtraReadDirs(t *testing.T) {
	wsDir := t.TempDir()
	spillDir := filepath.Join(t.TempDir(), "spill")
	extraDir := t.TempDir()
	outsideDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(extraDir, "plan.md"), []byte("# Plan\nstep 1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("nope\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(filepath.Join(outsideDir, "secret.txt"), filepath.Join(extraDir, "escape.txt"))

	ws, err := Open(wsDir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// Unconfigured spill dir fails.
	if _, err := ws.ReadFile("@spill/call_1.log", 1, 10, 0); err == nil {
		t.Fatal("expected error when spill dir is unset")
	}
	if err := ws.SetSpillDir(spillDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spillDir, "call_1.log"), []byte("alpha\nbeta\ngamma\n"), 0600); err != nil {
		t.Fatal(err)
	}

	spRes, err := ws.ReadFile("@spill/call_1.log", 0, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(spRes.Text, "lines 2-3 of 3") || !strings.Contains(spRes.Text, "beta") || !strings.Contains(spRes.Text, "gamma") {
		t.Fatalf("unexpected spill output:\n%s", spRes.Text)
	}
	if _, err := ws.ReadFile("@spill/../escape.log", 1, 10, 0); err == nil {
		t.Fatal("expected traversal rejection for @spill path")
	}

	// Extra read dirs (skipping non-existent entries gracefully).
	ws.SetExtraReadDirs([]string{filepath.Join(t.TempDir(), "does-not-exist"), extraDir}, "")
	extRes, err := ws.ReadFile(filepath.Join(extraDir, "plan.md"), 1, 10, 0)
	if err != nil || !strings.Contains(extRes.Text, "step 1") {
		t.Fatalf("extra dir read = %+v, %v", extRes, err)
	}
	if resolved, err := filepath.EvalSymlinks(extraDir); err == nil && resolved != extraDir {
		extRes2, err := ws.ReadFile(filepath.Join(resolved, "plan.md"), 1, 10, 0)
		if err != nil || !strings.Contains(extRes2.Text, "step 1") {
			t.Fatalf("resolved extra dir read = %+v, %v", extRes2, err)
		}
	}
	if _, err := ws.ReadFile(filepath.Join(outsideDir, "secret.txt"), 1, 10, 0); err == nil {
		t.Fatal("expected rejection for absolute path outside extraReadDirs")
	}
	if _, err := ws.ReadFile(filepath.Join(extraDir, "escape.txt"), 1, 10, 0); err == nil {
		t.Fatal("expected os.Root to block symlink escaping extraReadDir")
	}
}

func TestReadFileImages(t *testing.T) {
	dir := t.TempDir()
	raw := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x01}
	cases := map[string]string{
		"a.png":  "image/png",
		"b.jpg":  "image/jpeg",
		"c.JPEG": "image/jpeg",
		"d.webp": "image/webp",
		"e.gif":  "image/gif",
	}
	for name := range cases {
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	bigImg := make([]byte, maxImageReadBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "huge.png"), bigImg, 0644); err != nil {
		t.Fatal(err)
	}

	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	wantB64 := base64.StdEncoding.EncodeToString(raw)
	for name, wantMime := range cases {
		res, err := ws.ReadFile(name, 1, 10, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		wantText := fmt.Sprintf("[image: %s | %s | %d bytes]", name, wantMime, len(raw))
		if res.Text != wantText {
			t.Fatalf("%s text = %q, want %q", name, res.Text, wantText)
		}
		if len(res.Attachments) != 1 || res.Attachments[0].Kind != "image" ||
			res.Attachments[0].MimeType != wantMime || res.Attachments[0].Path != name ||
			res.Attachments[0].Data != wantB64 {
			t.Fatalf("%s attachment = %+v", name, res.Attachments)
		}
	}
	if _, err := ws.ReadFile("huge.png", 1, 10, 0); err == nil {
		t.Fatal("expected >5 MiB image to be rejected")
	}
}

func TestFindUniqueMatchThreeTiers(t *testing.T) {
	// Tier 1: exact match.
	s, e, tier, c := findUniqueMatch("alpha\nbeta\ngamma\n", "beta")
	if c != 1 || tier != "exact" || "alpha\nbeta\ngamma\n"[s:e] != "beta" {
		t.Fatalf("tier 1 = (%d,%d,%q,%d)", s, e, tier, c)
	}
	// Ambiguous exact must NOT fall through.
	_, _, tier, c = findUniqueMatch("dup\ndup\n", "dup")
	if c != 2 || tier != "exact" {
		t.Fatalf("ambiguous tier 1 = (%q,%d)", tier, c)
	}

	// Tier 2: CRLF + trailing horizontal whitespace, preserving CRLF.
	crlf := "func f() {  \r\n\treturn 1\t\r\n}\r\n"
	updated, tier, c := applyUniqueMatch(crlf, "func f() {\n\treturn 1\n}", "func f() {\n\treturn 2\n}")
	if c != 1 || tier != "whitespace" {
		t.Fatalf("tier 2 = (%q,%d)", tier, c)
	}
	if updated != "func f() {\r\n\treturn 2\r\n}\r\n" {
		t.Fatalf("tier 2 updated = %q", updated)
	}
	// Trailing space in old must NOT match mid-line word prefix.
	_, _, _, c = findUniqueMatch("apple pie\n", "app ")
	if c != 0 {
		t.Fatalf("expected no mid-line match for trailing-space old, got count=%d", c)
	}

	// Tier 3: indentation-agnostic block match adjusting replacement by indent delta.
	indented := "func outer() {\n\t\tif ok {\n\t\t\tx := 1\n\n\t\t\treturn x\n\t\t}\n}\n"
	oldBlock := "if ok {\n\tx := 1\n\n\treturn x\n}"
	newBlock := "if ok {\n\tx := 42\n\n\treturn x + 1\n}"
	updated, tier, c = applyUniqueMatch(indented, oldBlock, newBlock)
	if c != 1 || tier != "indent" {
		t.Fatalf("tier 3 = (%q,%d)", tier, c)
	}
	want := "func outer() {\n\t\tif ok {\n\t\t\tx := 42\n\n\t\t\treturn x + 1\n\t\t}\n}\n"
	if updated != want {
		t.Fatalf("tier 3 updated:\n%q\nwant:\n%q", updated, want)
	}

	// Blank-only old must NOT fuzzy-match in tier 2 or tier 3.
	if _, _, _, c = findUniqueMatch("a\nb", "  \n  "); c != 0 {
		t.Fatalf("blank-only old should not fuzzy-match single newline, got %d", c)
	}
	if _, _, _, c = findUniqueMatch("a\n\n\nb\n", "  \n  "); c != 0 {
		t.Fatalf("blank-only old should not match in tier 3, got %d", c)
	}

	// Tier 3 with spaces in old vs tabs in file.
	tabFile := "func g() {\n\t\tfoo()\n\t\tbar()\n}\n"
	updated, tier, c = applyUniqueMatch(tabFile, "    foo()\n    bar()", "    foo()\n    baz()")
	if c != 1 || tier != "indent" || updated != "func g() {\n\t\tfoo()\n\t\tbaz()\n}\n" {
		t.Fatalf("tier 3 spaces->tabs = (%q, %d, %q)", tier, c, updated)
	}
}

func TestEditWithOptionsRequireReadReplaceAllOverwriteAndDiff(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte("package app\n\nconst A = \"x\"\nconst B = \"x\"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	// RequireRead blocks edit before read_file.
	_, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path:        "app.go",
		Old:         "const A = \"x\"",
		New:         "const A = \"y\"",
		RequireRead: true,
	})
	if err == nil || !strings.Contains(err.Error(), "read before edit: call read_file on app.go") {
		t.Fatalf("expected read-before-edit error, got %v", err)
	}

	// Read then ReplaceAll succeeds and returns unified diff.
	if _, err := ws.ReadFile("app.go", 1, 50, 0); err != nil {
		t.Fatal(err)
	}
	out, err := ws.EditWithOptions(context.Background(), EditOptions{
		Path:        "app.go",
		Old:         "\"x\"",
		New:         "\"z\"",
		ReplaceAll:  true,
		RequireRead: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "Updated app.go\n") || !strings.Contains(out, "@@ ") || !strings.Contains(out, "-const A = \"x\"") || !strings.Contains(out, "+const B = \"z\"") {
		t.Fatalf("unexpected edit diff output:\n%s", out)
	}

	// Overwrite bypasses RequireRead and creates parent dirs for missing file.
	out, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path:        "nested/new.txt",
		New:         "fresh\n",
		Overwrite:   true,
		RequireRead: true,
	})
	if err != nil || !strings.Contains(out, "+fresh") {
		t.Fatalf("overwrite new = %q, %v", out, err)
	}
	// Overwrite existing file without reading.
	if err := os.WriteFile(filepath.Join(dir, "raw.txt"), []byte("old1\nold2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err = ws.EditWithOptions(context.Background(), EditOptions{
		Path:        "raw.txt",
		New:         "replaced\n",
		Overwrite:   true,
		RequireRead: true,
	})
	if err != nil || !strings.Contains(out, "-old1") || !strings.Contains(out, "+replaced") {
		t.Fatalf("overwrite existing = %q, %v", out, err)
	}

	// Diff capped at 40 lines for large edits.
	var bigBefore, bigAfter strings.Builder
	for i := 1; i <= 100; i++ {
		fmt.Fprintf(&bigBefore, "old line %d\n", i)
		fmt.Fprintf(&bigAfter, "new line %d\n", i)
	}
	diff := compactUnifiedDiff("big.txt", bigBefore.String(), bigAfter.String(), 40)
	diffLines := strings.Split(strings.TrimSuffix(diff, "\n"), "\n")
	if len(diffLines) > 40 || !strings.Contains(diff, "diff truncated") {
		t.Fatalf("expected diff capped at 40 lines, got %d:\n%s", len(diffLines), diff)
	}
}

func TestListFilesRespectsGitignoreAndMaxDepth(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		".gitignore":       "ignored_dir/\n*.tmp\n",
		"root.go":          "package r\n",
		"scratch.tmp":      "ignore\n",
		"ignored_dir/x.go": "package x\n",
		"sub/a.go":         "package sub\n",
		"sub/deep/b.go":    "package deep\n",
		"sub/deep/d/c.go":  "package d\n",
	}
	for rel, body := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	ws, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()

	all, err := ws.ListFiles(context.Background(), ".")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(all, "ignored_dir") || strings.Contains(all, "scratch.tmp") {
		t.Fatalf("ListFiles leaked gitignored entries:\n%s", all)
	}
	if !strings.Contains(all, "root.go") || !strings.Contains(all, "sub/deep/d/c.go") {
		t.Fatalf("ListFiles missing expected files:\n%s", all)
	}

	d1, err := ws.ListFilesWithDepth(context.Background(), ".", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d1, "root.go") || strings.Contains(d1, "sub/a.go") {
		t.Fatalf("maxDepth=1 unexpected:\n%s", d1)
	}

	d2, err := ws.ListFilesWithDepth(context.Background(), ".", 2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d2, "root.go") || !strings.Contains(d2, "sub/a.go") || strings.Contains(d2, "sub/deep/b.go") {
		t.Fatalf("maxDepth=2 unexpected:\n%s", d2)
	}

	subD1, err := ws.ListFilesWithDepth(context.Background(), "sub", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subD1, "sub/a.go") || strings.Contains(subD1, "sub/deep/b.go") {
		t.Fatalf("sub maxDepth=1 unexpected:\n%s", subD1)
	}
}
