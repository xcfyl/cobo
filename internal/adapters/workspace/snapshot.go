package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"cobo.local/agent/internal/agent"
)

const maxSnapshotFileBytes = 4 << 20
const snapshotManifestVersion = 1

type FileEntry struct {
	Hash string      `json:"hash"`
	Mode fs.FileMode `json:"mode"`
	Size int64       `json:"size"`
	Mod  int64       `json:"mod"`
}

type Manifest map[string]FileEntry

type snapshotManifest struct {
	Version  int      `json:"version"`
	Files    Manifest `json:"files"`
	Complete bool     `json:"complete"`
}

func decodeSnapshot(raw string) (snapshotManifest, error) {
	var legacy Manifest
	if err := json.Unmarshal([]byte(raw), &legacy); err == nil && legacy != nil {
		// Old snapshots omitted files they could not store. An absent file
		// is not evidence that it was added after the snapshot.
		return snapshotManifest{Files: legacy}, nil
	}
	var snapshot snapshotManifest
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		return snapshotManifest{}, err
	}
	if snapshot.Version != snapshotManifestVersion || snapshot.Files == nil {
		return snapshotManifest{}, errors.New("invalid workspace snapshot manifest")
	}
	return snapshot, nil
}

type BlobStore interface {
	PutBlob(hash string, data []byte) error
	GetBlob(hash string) ([]byte, error)
}

func skipSnapshotDir(name string) bool {
	switch name {
	case ".git", "node_modules", ".venv", "vendor", "dist", "target":
		return true
	}
	return false
}

func snapshotFile(entry fs.DirEntry) bool {
	return entry.Type().IsRegular() && entry.Name() != ".git" && !strings.HasPrefix(entry.Name(), ".cobo-")
}

// CaptureSnapshot captures a lightweight content-addressed manifest of regular
// files in workspaceDir without touching Git metadata. Unchanged files matching
// prevManifest (size, mtime, mode) reuse their previous hash without rereading.
func CaptureSnapshot(workspaceDir, prevManifest string, blobs BlobStore) (string, error) {
	var prev snapshotManifest
	if prevManifest != "" {
		prev, _ = decodeSnapshot(prevManifest)
	}
	ws, err := Open(workspaceDir)
	if err != nil {
		return "", err
	}
	defer ws.Close()

	snapshot := snapshotManifest{Version: snapshotManifestVersion, Files: make(Manifest), Complete: true}
	err = fs.WalkDir(ws.Root().FS(), ".", func(name string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if name == "." {
				return walkErr
			}
			snapshot.Complete = false
			return nil
		}
		if e.IsDir() {
			if name != "." && skipSnapshotDir(e.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !snapshotFile(e) {
			return nil
		}
		info, err := e.Info()
		// Record existence even when the bytes are too large or unreadable.
		snapshot.Files[name] = FileEntry{}
		if err != nil {
			snapshot.Complete = false
			return nil
		}
		if info.Size() > maxSnapshotFileBytes {
			return nil
		}
		mode := info.Mode().Perm()
		mod := info.ModTime().UnixNano()
		if old, ok := prev.Files[name]; ok && old.Size == info.Size() && old.Mod == mod && old.Mode == mode && old.Hash != "" {
			snapshot.Files[name] = old
			return nil
		}
		data, err := ws.Read(name, maxSnapshotFileBytes)
		if err != nil {
			snapshot.Complete = false
			return nil
		}
		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])
		if err := blobs.PutBlob(hash, data); err != nil {
			return err
		}
		snapshot.Files[name] = FileEntry{
			Hash: hash,
			Mode: mode,
			Size: int64(len(data)),
			Mod:  mod,
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(snapshot)
	return string(raw), err
}

// RestoreSnapshot restores captured files and removes newly added files when
// the snapshot contains a complete inventory. It skips files without content.
func RestoreSnapshot(workspaceDir, targetManifest string, blobs BlobStore) ([]string, []string, error) {
	snapshot, err := decodeSnapshot(targetManifest)
	if err != nil {
		return nil, nil, err
	}
	target := snapshot.Files
	ws, err := Open(workspaceDir)
	if err != nil {
		return nil, nil, err
	}
	defer ws.Close()

	currentFiles := map[string]fs.FileInfo{}
	err = fs.WalkDir(ws.Root().FS(), ".", func(name string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if name == "." {
				return walkErr
			}
			return nil
		}
		if e.IsDir() {
			if name != "." && skipSnapshotDir(e.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !snapshotFile(e) {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return nil
		}
		currentFiles[name] = info
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// Keep oversized files, including files that may have been moved since
	// capture. Their content cannot be recovered from the snapshot.
	var toRemove []string
	if snapshot.Complete {
		for name, info := range currentFiles {
			if _, exists := target[name]; !exists && info.Size() <= maxSnapshotFileBytes {
				toRemove = append(toRemove, name)
			}
		}
	}
	sort.Strings(toRemove)
	removed := make([]string, 0, len(toRemove))
	for _, name := range toRemove {
		clean, err := CleanPath(name)
		if err != nil {
			continue
		}
		if err := ws.Root().Remove(clean); err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
		removed = append(removed, name)
	}

	var targetNames []string
	for name := range target {
		targetNames = append(targetNames, name)
	}
	sort.Strings(targetNames)
	restored := make([]string, 0)
	for _, name := range targetNames {
		want := target[name]
		if want.Hash == "" {
			continue
		}
		clean, err := CleanPath(name)
		if err != nil {
			continue
		}
		needsRestore := true
		if current, exists := currentFiles[name]; exists && current.Mode().Perm() == want.Mode {
			if curData, err := ws.Read(clean, maxSnapshotFileBytes); err == nil {
				sum := sha256.Sum256(curData)
				if hex.EncodeToString(sum[:]) == want.Hash {
					needsRestore = false
				}
			}
		}
		if !needsRestore {
			continue
		}
		data, err := blobs.GetBlob(want.Hash)
		if err != nil {
			return nil, nil, err
		}
		dir := filepath.Dir(clean)
		if dir != "." {
			if err := ws.Root().MkdirAll(dir, 0755); err != nil {
				return nil, nil, err
			}
		}
		perm := want.Mode
		if perm == 0 {
			perm = 0644
		}
		tmp := filepath.Join(dir, ".cobo-"+agent.ID())
		f, err := ws.Root().OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return nil, nil, err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			_ = ws.Root().Remove(tmp)
			return nil, nil, err
		}
		if err := f.Close(); err != nil {
			_ = ws.Root().Remove(tmp)
			return nil, nil, err
		}
		if err := ws.Root().Rename(tmp, clean); err != nil {
			_ = ws.Root().Remove(tmp)
			return nil, nil, err
		}
		restored = append(restored, name)
	}

	// Prune empty directories left behind by removed files.
	for _, name := range removed {
		for dir := filepath.Dir(name); dir != "." && dir != "/"; dir = filepath.Dir(dir) {
			cleanDir, err := CleanPath(dir)
			if err != nil {
				break
			}
			if err := ws.Root().Remove(cleanDir); err != nil {
				break
			}
		}
	}

	return restored, removed, nil
}
