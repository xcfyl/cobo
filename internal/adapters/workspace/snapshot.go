package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"cobo.local/agent/internal/agent"
)

const maxSnapshotFileBytes = 4 << 20

type FileEntry struct {
	Hash string      `json:"hash"`
	Mode fs.FileMode `json:"mode"`
	Size int64       `json:"size"`
	Mod  int64       `json:"mod"`
}

type Manifest map[string]FileEntry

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

// CaptureSnapshot captures a lightweight content-addressed manifest of regular
// files in workspaceDir without touching Git metadata. Unchanged files matching
// prevManifest (size, mtime, mode) reuse their previous hash without rereading.
func CaptureSnapshot(workspaceDir, prevManifest string, blobs BlobStore) (string, error) {
	var prev Manifest
	if prevManifest != "" {
		_ = json.Unmarshal([]byte(prevManifest), &prev)
	}
	ws, err := Open(workspaceDir)
	if err != nil {
		return "", err
	}
	defer ws.Close()

	manifest := make(Manifest)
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
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".cobo-") {
			return nil
		}
		info, err := e.Info()
		if err != nil || info.Size() > maxSnapshotFileBytes {
			return nil
		}
		mode := info.Mode().Perm()
		mod := info.ModTime().UnixNano()
		if prev != nil {
			if old, ok := prev[name]; ok && old.Size == info.Size() && old.Mod == mod && old.Mode == mode && old.Hash != "" {
				manifest[name] = old
				return nil
			}
		}
		data, err := ws.Read(name, maxSnapshotFileBytes)
		if err != nil {
			return nil
		}
		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])
		if err := blobs.PutBlob(hash, data); err != nil {
			return err
		}
		manifest[name] = FileEntry{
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
	raw, err := json.Marshal(manifest)
	return string(raw), err
}

// RestoreSnapshot restores workspaceDir byte-for-byte to targetManifest,
// recreating or overwriting changed files and removing files added since the
// snapshot. Git metadata (.git) is never touched.
func RestoreSnapshot(workspaceDir, targetManifest string, blobs BlobStore) ([]string, []string, error) {
	var target Manifest
	if err := json.Unmarshal([]byte(targetManifest), &target); err != nil {
		return nil, nil, err
	}
	ws, err := Open(workspaceDir)
	if err != nil {
		return nil, nil, err
	}
	defer ws.Close()

	currentFiles := map[string]fs.FileMode{}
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
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".cobo-") {
			return nil
		}
		info, err := e.Info()
		if err != nil {
			return nil
		}
		currentFiles[name] = info.Mode().Perm()
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// 1. Remove files that did not exist in the target snapshot.
	var toRemove []string
	for name := range currentFiles {
		if _, exists := target[name]; !exists {
			toRemove = append(toRemove, name)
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

	// 2. Restore missing or modified files byte-for-byte.
	var targetNames []string
	for name := range target {
		targetNames = append(targetNames, name)
	}
	sort.Strings(targetNames)
	restored := make([]string, 0)
	for _, name := range targetNames {
		want := target[name]
		clean, err := CleanPath(name)
		if err != nil {
			continue
		}
		needsRestore := true
		if curMode, exists := currentFiles[name]; exists && curMode == want.Mode {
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

	// 3. Prune empty directories left behind by removed files.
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
