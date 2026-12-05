package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"cobo.local/agent/internal/agent"
)

// Workspace scopes file and command operations to one directory opened via os.Root.
type Workspace struct {
	root *os.Root
	dir  string
}

func Open(dir string) (*Workspace, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &Workspace{root: root, dir: dir}, nil
}

func (w *Workspace) Close() error   { return w.root.Close() }
func (w *Workspace) Dir() string    { return w.dir }
func (w *Workspace) Root() *os.Root { return w.root }

// CleanPath validates and normalizes a workspace-relative path, rejecting
// paths outside the workspace or inside .git metadata.
func CleanPath(name string) (string, error) {
	if name == "" || !filepath.IsLocal(name) {
		return "", errors.New("path must be relative to the workspace")
	}
	name = filepath.Clean(name)
	for _, part := range strings.Split(filepath.ToSlash(name), "/") {
		if part == ".git" {
			return "", errors.New("Git metadata is outside the file tool scope")
		}
	}
	return name, nil
}

func (w *Workspace) Read(name string, maxBytes int64) ([]byte, error) {
	clean, err := CleanPath(name)
	if err != nil {
		return nil, err
	}
	f, err := w.root.OpenFile(clean, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, errors.New("expected a regular file within the size limit")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if int64(len(data)) > maxBytes {
		return nil, errors.New("file exceeds size limit")
	}
	return data, err
}

func (w *Workspace) ReadLines(name string, start, end int) (string, error) {
	data, err := w.Read(name, 1<<20)
	if err != nil {
		return "", err
	}
	if bytes.Contains(data, []byte{0}) {
		return "", errors.New("file is not text")
	}
	lines := strings.Split(string(data), "\n")
	start = max(1, start)
	if end == 0 {
		end = start + 199
	}
	end = min(end, len(lines))
	if start > end {
		return "", errors.New("no lines in requested range")
	}
	var buf strings.Builder
	for i := start; i <= end && buf.Len() < 24000; i++ {
		fmt.Fprintf(&buf, "%d  %s\n", i, lines[i-1])
	}
	return buf.String(), nil
}

func (w *Workspace) ListFiles(ctx context.Context, dir string) (string, error) {
	if dir == "" {
		dir = "."
	}
	clean, err := CleanPath(dir)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	count := 0
	err = fs.WalkDir(w.root.FS(), filepath.ToSlash(clean), func(name string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if name == clean {
				return err
			}
			return nil
		}
		if e.IsDir() {
			switch e.Name() {
			case ".git", "node_modules", ".venv", "vendor", "dist", "target":
				return fs.SkipDir
			}
			return nil
		}
		if count >= 500 || out.Len() > 20000 {
			out.WriteString("[file list truncated]\n")
			return fs.SkipAll
		}
		out.WriteString(name)
		out.WriteByte('\n')
		count++
		return nil
	})
	if err != nil {
		return "", err
	}
	if out.Len() == 0 {
		return "No files found.", nil
	}
	return out.String(), nil
}

func (w *Workspace) Search(ctx context.Context, dir, pattern string) (string, error) {
	if dir == "" {
		dir = "."
	}
	clean, err := CleanPath(dir)
	if err != nil {
		return "", err
	}
	if pattern == "" {
		return "", errors.New("provide a search pattern")
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	count, visited := 0, 0
	err = fs.WalkDir(w.root.FS(), filepath.ToSlash(clean), func(name string, e fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if name == clean {
				return err
			}
			return nil
		}
		visited++
		if visited > 10000 || count >= 100 || out.Len() > 20000 {
			return fs.SkipAll
		}
		if e.IsDir() {
			switch e.Name() {
			case ".git", "node_modules", ".venv", "vendor", "dist", "target":
				return fs.SkipDir
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		data, err := w.Read(name, 512<<10)
		if err != nil || bytes.Contains(data, []byte{0}) {
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			if compiled.MatchString(line) {
				if len(line) > 500 {
					line = strings.ToValidUTF8(line[:500], "") + "…"
				}
				fmt.Fprintf(&out, "%s:%d: %s\n", name, i+1, line)
				count++
				if count >= 100 || out.Len() > 20000 {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if out.Len() == 0 {
		return "No matching lines.", nil
	}
	return out.String(), nil
}

func (w *Workspace) Edit(ctx context.Context, name, old, replacement string, create bool) (string, error) {
	name, err := CleanPath(name)
	if err != nil {
		return "", err
	}
	if len(replacement) > 1<<20 {
		return "", errors.New("replacement exceeds file size limit")
	}
	info, err := w.root.Lstat(name)
	if create {
		if !errors.Is(err, fs.ErrNotExist) || old != "" {
			return "", errors.New("create requires a missing file and an empty old value")
		}
		if err := w.root.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	} else if !info.Mode().IsRegular() || old == "" {
		return "", errors.New("edit requires a regular file and non-empty old text")
	}
	var before []byte
	perm := fs.FileMode(0644)
	if !create {
		perm = info.Mode().Perm()
		before, err = w.Read(name, 1<<20)
		if err != nil {
			return "", err
		}
		if bytes.Count(before, []byte(old)) != 1 {
			return "", errors.New("old text must match exactly once")
		}
		replacement = strings.Replace(string(before), old, replacement, 1)
		if len(replacement) > 1<<20 {
			return "", errors.New("edited file exceeds size limit")
		}
	}
	tmp := filepath.Join(filepath.Dir(name), ".cobo-"+agent.ID())
	f, err := w.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return "", err
	}
	defer w.root.Remove(tmp)
	if _, err := f.WriteString(replacement); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if create {
		if err := w.root.Link(tmp, name); err != nil {
			return "", err
		}
	} else {
		current, err := w.Read(name, 1<<20)
		if err != nil {
			return "", err
		}
		if !bytes.Equal(current, before) {
			return "", errors.New("file changed while preparing edit; reread it")
		}
		if err := w.root.Rename(tmp, name); err != nil {
			return "", err
		}
	}
	return "Updated " + name, nil
}

func Diff(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	status, err := RunCommand(ctx, dir, "git", "status", "--short", "--", ".")
	if err != nil {
		return status, err
	}
	changes, err := RunCommand(ctx, dir, "git", "diff", "--no-ext-diff", "--no-textconv", "HEAD", "--", ".")
	if err != nil {
		// A repository without a first commit has no HEAD.
		changes, err = RunCommand(ctx, dir, "git", "diff", "--no-ext-diff", "--no-textconv", "--", ".")
	}
	return status + "\n" + changes, err
}
