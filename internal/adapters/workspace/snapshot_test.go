package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

type memBlobs map[string][]byte

func (m memBlobs) PutBlob(hash string, data []byte) error {
	if _, ok := m[hash]; !ok {
		m[hash] = append([]byte(nil), data...)
	}
	return nil
}

func (m memBlobs) GetBlob(hash string) ([]byte, error) {
	data, ok := m[hash]
	if !ok {
		return nil, fmt.Errorf("missing blob %s", hash)
	}
	return data, nil
}

func TestSnapshotCaptureAndByteExactRestore(t *testing.T) {
	ws := t.TempDir()
	blobs := memBlobs{}
	if err := os.MkdirAll(filepath.Join(ws, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "keep.txt"), []byte("unchanged\n"), 0644); err != nil {
		t.Fatal(err)
	}

	snap1, err := CaptureSnapshot(ws, "", blobs)
	if err != nil {
		t.Fatal(err)
	}
	// Round 1: modify a.txt and add nested/new.txt.
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, "nested"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "nested", "new.txt"), []byte("created\n"), 0644); err != nil {
		t.Fatal(err)
	}
	snap2, err := CaptureSnapshot(ws, snap1, blobs)
	if err != nil {
		t.Fatal(err)
	}
	// Round 2: modify a.txt again and delete keep.txt.
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("v3\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(ws, "keep.txt")); err != nil {
		t.Fatal(err)
	}

	// Restore to snap2 first -> v2, keep.txt restored, nested/new.txt kept.
	restored, removed, err := RestoreSnapshot(ws, snap2, blobs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(restored, []string{"a.txt", "keep.txt"}) || len(removed) != 0 {
		t.Fatalf("restore snap2: restored=%v removed=%v", restored, removed)
	}
	gotA, _ := os.ReadFile(filepath.Join(ws, "a.txt"))
	if string(gotA) != "v2\n" {
		t.Fatalf("a.txt after snap2 = %q", gotA)
	}

	// Restore to snap1 -> v1, nested/new.txt removed, empty nested dir cleaned up, .git untouched.
	restored, removed, err = RestoreSnapshot(ws, snap1, blobs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(restored, []string{"a.txt"}) || !slices.Equal(removed, []string{"nested/new.txt"}) {
		t.Fatalf("restore snap1: restored=%v removed=%v", restored, removed)
	}
	gotA, _ = os.ReadFile(filepath.Join(ws, "a.txt"))
	if string(gotA) != "v1\n" {
		t.Fatalf("a.txt after snap1 = %q", gotA)
	}
	if _, err := os.Stat(filepath.Join(ws, "nested")); !os.IsNotExist(err) {
		t.Fatalf("empty created directory should be pruned: %v", err)
	}
	gitHead, err := os.ReadFile(filepath.Join(ws, ".git", "HEAD"))
	if err != nil || string(gitHead) != "ref: refs/heads/main\n" {
		t.Fatalf(".git metadata was modified: %q %v", gitHead, err)
	}
}
