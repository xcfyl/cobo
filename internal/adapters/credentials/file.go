package credentials

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const formatVersion = 1

// File stores provider secrets in a JSON file under the private data directory.
// The file is owner-only and replaced atomically on every write.
type File struct {
	path string
	mu   sync.Mutex
}

type fileData struct {
	Version int               `json:"version"`
	Secrets map[string]string `json:"secrets"`
}

func Open(path string) (*File, error) {
	if err := ensure(path); err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return nil, err
	}
	if _, err := readFile(path); err != nil {
		return nil, err
	}
	return &File{path: path}, nil
}

func ensure(path string) error {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return writeFile(path, fileData{Version: formatVersion, Secrets: map[string]string{}})
	default:
		return err
	}
}

func readFile(path string) (fileData, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fileData{}, err
	}
	var data fileData
	if err := json.Unmarshal(raw, &data); err != nil {
		return fileData{}, fmt.Errorf("parse credentials: %w", err)
	}
	if data.Version != formatVersion {
		return fileData{}, fmt.Errorf("unsupported credentials version %d", data.Version)
	}
	if data.Secrets == nil {
		data.Secrets = map[string]string{}
	}
	return data, nil
}

func writeFile(path string, data fileData) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".credentials-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	if dir, err := os.Open(filepath.Dir(path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}

func (f *File) Get(ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := readFile(f.path)
	if err != nil {
		return "", err
	}
	value, ok := data.Secrets[ref]
	if !ok {
		return "", errors.New("credential not found")
	}
	return value, nil
}

func (f *File) Set(ref, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := readFile(f.path)
	if err != nil {
		return err
	}
	data.Secrets[ref] = value
	return writeFile(f.path, data)
}
