package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
)

type Factory struct{ SkillsDir string }

type tool struct {
	spec agent.Spec
	fn   func(context.Context, json.RawMessage) (string, error)
}

func (t tool) Spec() agent.Spec                                              { return t.spec }
func (t tool) Run(ctx context.Context, data json.RawMessage) (string, error) { return t.fn(ctx, data) }

func define[T any](name, descr, properties, required string, fn func(context.Context, T) (string, error)) agent.Tool {
	schema := fmt.Sprintf(`{"type":"object","properties":%s,"required":%s,"additionalProperties":false}`, properties, required)
	return tool{agent.Spec{Name: name, Description: descr, Schema: json.RawMessage(schema)}, func(ctx context.Context, data json.RawMessage) (string, error) {
		var args T
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&args); err != nil {
			return "", fmt.Errorf("arguments: %w", err)
		}
		return fn(ctx, args)
	}}
}

type workspace struct {
	root *os.Root
	dir  string
}

func (f Factory) Build(ctx context.Context, dir string, cfg app.MCPConfig) ([]agent.Tool, string, func(), error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, "", nil, err
	}
	w := workspace{root, dir}
	all := w.core()
	instructions, skill, closeSkills := loadSkills(root, f.SkillsDir)
	if skill != nil {
		all = append(all, skill)
	}
	external, closeMCP, err := connectMCP(ctx, dir, cfg)
	cleanup := func() {
		if closeMCP != nil {
			closeMCP()
		}
		closeSkills()
		root.Close()
	}
	if err != nil {
		cleanup()
		return nil, "", nil, err
	}
	return append(all, external...), "Workspace: " + dir + "\n" + instructions, cleanup, nil
}
func (f Factory) Diff(ctx context.Context, dir string) (string, error) {
	return diff(ctx, dir)
}
func (w workspace) core() []agent.Tool {
	return []agent.Tool{
		define("search", "Search text in the current workspace with a Go regular expression.", `{"pattern":{"type":"string"},"path":{"type":"string","description":"Directory relative to workspace, defaults to ."}}`, `["pattern"]`,
			func(ctx context.Context, a struct{ Pattern, Path string }) (string, error) {
				return w.search(ctx, a.Path, a.Pattern)
			}),
		define("read_file", "Read lines of a text file relative to the workspace.", `{"path":{"type":"string"},"start":{"type":"integer","minimum":1},"end":{"type":"integer","minimum":1}}`, `["path"]`,
			func(_ context.Context, a struct {
				Path       string
				Start, End int
			}) (string, error) {
				data, err := w.read(a.Path, 1<<20)
				if err != nil {
					return "", err
				}
				if bytes.Contains(data, []byte{0}) {
					return "", errors.New("file is not text")
				}
				lines := strings.Split(string(data), "\n")
				start := max(1, a.Start)
				end := a.End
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
			}),
		define("edit_file", "Apply an exact replacement in a workspace file. To create a new file, set create=true and leave old empty.", `{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"create":{"type":"boolean"}}`, `["path","new"]`,
			func(ctx context.Context, a struct {
				Path, Old, New string
				Create         bool
			}) (string, error) {
				return w.edit(ctx, a.Path, a.Old, a.New, a.Create)
			}),
		commandTool{dir: w.dir},
		define("git_diff", "Show changes and untracked file names in the selected workspace.", `{}`, `[]`,
			func(ctx context.Context, _ struct{}) (string, error) { return diff(ctx, w.dir) }),
	}
}

func path(name string) (string, error) {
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

func (w workspace) read(name string, maxBytes int64) ([]byte, error) {
	clean, err := path(name)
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
func (w workspace) search(ctx context.Context, dir, pattern string) (string, error) {
	if dir == "" {
		dir = "."
	}
	clean, err := path(dir)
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
		data, err := w.read(name, 512<<10)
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

func (w workspace) edit(ctx context.Context, name, old, replacement string, create bool) (string, error) {
	name, err := path(name)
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
		before, err = w.read(name, 1<<20)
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
		current, err := w.read(name, 1<<20)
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

type bounded struct {
	data      []byte
	discarded bool
}

func (b *bounded) Write(p []byte) (int, error) {
	n := min(len(p), 48000-len(b.data))
	b.data = append(b.data, p[:n]...)
	b.discarded = b.discarded || n < len(p)
	return len(p), nil
}
func (b *bounded) text() string {
	text := strings.ToValidUTF8(string(b.data), "")
	if b.discarded {
		text += "\n[output truncated]"
	}
	return text
}
func environment() []string {
	allowed := []string{"HOME", "USER", "PATH", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "TERM", "JAVA_HOME", "GOROOT", "GOPATH", "GOCACHE", "GOMODCACHE", "XDG_CACHE_HOME"}
	env := make([]string, 0, len(allowed))
	for _, key := range allowed {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat")
}

func newCommand(ctx context.Context, dir, program string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = dir, environment()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}
func command(ctx context.Context, dir, program string, args ...string) (string, error) {
	cmd := newCommand(ctx, dir, program, args...)
	var output bounded
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return output.text(), err
}
func diff(ctx context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	status, err := command(ctx, dir, "git", "status", "--short", "--", ".")
	if err != nil {
		return status, err
	}
	changes, err := command(ctx, dir, "git", "diff", "--no-ext-diff", "--no-textconv", "HEAD", "--", ".")
	if err != nil {
		// A repository without a first commit has no HEAD.
		changes, err = command(ctx, dir, "git", "diff", "--no-ext-diff", "--no-textconv", "--", ".")
	}
	return status + "\n" + changes, err
}
