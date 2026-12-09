package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSnapshotExcludesCoboDataInWorkspace(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "cobo-home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"project.txt", "cobo-home/credentials.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	blobs := memBlobs{}
	raw, err := CaptureSnapshot(t.Context(), dir, "", blobs, home)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := decodeSnapshot(raw)
	if err != nil || len(snapshot.Files) != 1 || snapshot.Files["project.txt"].Hash == "" {
		t.Fatalf("expected only project content: %+v, %v", snapshot, err)
	}
	if _, removed, err := RestoreSnapshot(dir, raw, blobs, home); err != nil || len(removed) != 0 {
		t.Fatalf("restore removed private state: %v, %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(home, "credentials.json")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := CaptureSnapshot(ctx, dir, "", blobs, home); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected a cancelled snapshot, got %v", err)
	}
}

func TestSnapshotContentLimitPreventsRemovingUncapturedFiles(t *testing.T) {
	dir := t.TempDir()
	data := make([]byte, maxSnapshotFileBytes)
	for i := 0; i <= maxSnapshotContentBytes/maxSnapshotFileBytes; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file-%02d", i)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	blobs := memBlobs{}
	raw, err := CaptureSnapshot(t.Context(), dir, "", blobs, "")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := decodeSnapshot(raw)
	if err != nil || snapshot.Complete {
		t.Fatalf("expected a partial snapshot, complete=%v: %v", snapshot.Complete, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "unrecorded.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, removed, err := RestoreSnapshot(dir, raw, blobs, ""); err != nil || len(removed) != 0 {
		t.Fatalf("partial undo removed unrecorded files: %v, %v", removed, err)
	}
}

func TestSnapshotLeavesOversizedFilesInPlace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large.bin")
	data := make([]byte, maxSnapshotFileBytes+1)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	blobs := memBlobs{}
	snapshot, err := CaptureSnapshot(t.Context(), dir, "", blobs, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, filepath.Join(dir, "moved.bin")} {
		if name != path {
			if err := os.Rename(path, name); err != nil {
				t.Fatal(err)
			}
		}
		if _, removed, err := RestoreSnapshot(dir, snapshot, blobs, ""); err != nil || len(removed) != 0 {
			t.Fatalf("restore with %s: removed=%v error=%v", name, removed, err)
		}
		if info, err := os.Stat(name); err != nil || info.Size() != int64(len(data)) {
			t.Fatalf("restore changed oversized file %s: %v", name, err)
		}
	}
}

func TestLegacySnapshotRestoresCapturedFilesWithoutDeletingUnknownFiles(t *testing.T) {
	dir := t.TempDir()
	before := []byte("before")
	hash := fmt.Sprintf("%x", sha256.Sum256(before))
	raw, err := json.Marshal(Manifest{"captured.txt": {Hash: hash, Mode: 0600}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"captured.txt", "not-in-legacy-snapshot.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("after"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	restored, removed, err := RestoreSnapshot(dir, string(raw), memBlobs{hash: before}, "")
	if err != nil || !slices.Equal(restored, []string{"captured.txt"}) || len(removed) != 0 {
		t.Fatalf("legacy restore: restored=%v removed=%v error=%v", restored, removed, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "not-in-legacy-snapshot.txt")); err != nil || string(data) != "after" {
		t.Fatalf("legacy restore changed uncaptured file: %q, %v", data, err)
	}
}

func TestSnapshotWithWorktreeMarkerStillRemovesAddedFiles(t *testing.T) {
	dir := t.TempDir()
	gitFile := filepath.Join(dir, ".git")
	marker := []byte("gitdir: ../repository/.git/worktrees/test\n")
	if err := os.WriteFile(gitFile, marker, 0600); err != nil {
		t.Fatal(err)
	}
	blobs := memBlobs{}
	snapshot, err := CaptureSnapshot(t.Context(), dir, "", blobs, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "added.txt"), []byte("added"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, removed, err := RestoreSnapshot(dir, snapshot, blobs, ""); err != nil || !slices.Equal(removed, []string{"added.txt"}) {
		t.Fatalf("restore: removed=%v error=%v", removed, err)
	}
	if content, err := os.ReadFile(gitFile); err != nil || !slices.Equal(content, marker) {
		t.Fatalf("worktree marker changed during restore: %q, %v", content, err)
	}
}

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

	snap1, err := CaptureSnapshot(t.Context(), ws, "", blobs, "")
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
	snap2, err := CaptureSnapshot(t.Context(), ws, snap1, blobs, "")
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
	restored, removed, err := RestoreSnapshot(ws, snap2, blobs, "")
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
	restored, removed, err = RestoreSnapshot(ws, snap1, blobs, "")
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
