package workspace

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func initSnapshotTestRepo(t testing.TB) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "--quiet", dir).CombinedOutput(); err != nil {
		t.Fatalf("initialize repository: %s: %v", out, err)
	}
	return dir
}

func writeSnapshotFixture(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGitSnapshotRestoreUsesSessionScopeAndPreservesBytes(t *testing.T) {
	repo := initSnapshotTestRepo(t)
	scope := filepath.Join(repo, "pkg")
	if err := os.Mkdir(scope, 0700); err != nil {
		t.Fatal(err)
	}
	writeSnapshotFixture(t, filepath.Join(repo, ".gitattributes"), []byte("*.txt text eol=lf\n"))
	writeSnapshotFixture(t, filepath.Join(repo, ".gitignore"), []byte("secret.txt\n"))
	file := filepath.Join(scope, "file.txt")
	writeSnapshotFixture(t, file, []byte("before\r\n"))
	writeSnapshotFixture(t, filepath.Join(scope, "secret.txt"), []byte("untouched secret"))
	writeSnapshotFixture(t, filepath.Join(repo, "outside.txt"), []byte("outside"))
	cmd := exec.Command("git", "-C", repo, "add", "outside.txt")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stage unrelated change: %s: %v", out, err)
	}
	index := filepath.Join(repo, ".git", "index")
	beforeIndex, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := OpenGitSnapshots(t.Context(), scope, t.TempDir())
	if err != nil || snapshots == nil {
		t.Fatalf("open snapshots: %v", err)
	}
	before, err := snapshots.Capture(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	writeSnapshotFixture(t, file, []byte("after\r\n"))
	writeSnapshotFixture(t, filepath.Join(scope, "new.txt"), []byte("remove me"))
	writeSnapshotFixture(t, filepath.Join(scope, "secret.txt"), []byte("updated secret"))
	writeSnapshotFixture(t, filepath.Join(repo, "outside.txt"), []byte("updated outside"))
	after, err := snapshots.Capture(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := snapshots.Checkpoint(before, after)
	if err != nil || manifest == "" {
		t.Fatalf("build checkpoint: %q: %v", manifest, err)
	}
	restored, removed, err := snapshots.Restore(t.Context(), []string{manifest})
	if err != nil || !slices.Equal(restored, []string{"file.txt"}) || !slices.Equal(removed, []string{"new.txt"}) {
		t.Fatalf("restore: %v, %v, %v", restored, removed, err)
	}
	for path, want := range map[string][]byte{
		file:                               []byte("before\r\n"),
		filepath.Join(repo, "outside.txt"): []byte("updated outside"),
		filepath.Join(scope, "secret.txt"): []byte("updated secret"),
		index:                              beforeIndex,
	} {
		if actual, err := os.ReadFile(path); err != nil || !bytes.Equal(actual, want) {
			t.Fatalf("unexpected contents of %s: %v", path, err)
		}
	}
}

func BenchmarkGitSnapshots(b *testing.B) {
	for _, name := range []string{"first", "unchanged", "one-file-change"} {
		b.Run(name, func(b *testing.B) {
			repo, home := initSnapshotTestRepo(b), b.TempDir()
			for i := range 5000 {
				writeSnapshotFixture(b, filepath.Join(repo, fmt.Sprintf("file-%04d.txt", i)), []byte("benchmark content\n"))
			}
			snapshots, err := OpenGitSnapshots(b.Context(), repo, home)
			if err != nil || snapshots == nil {
				b.Fatalf("open snapshots: %v", err)
			}
			if name != "first" {
				if _, err := snapshots.Capture(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			iteration := 0
			for b.Loop() {
				iteration++
				if name == "first" {
					snapshots.dir = filepath.Join(home, fmt.Sprintf("capture-%d", iteration))
				} else if name == "one-file-change" {
					path := filepath.Join(repo, "file-0000.txt")
					writeSnapshotFixture(b, path, []byte(fmt.Sprintf("changed %d\n", iteration)))
				}
				if _, err := snapshots.Capture(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
