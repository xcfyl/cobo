package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

type SearchOptions struct {
	Path    string
	Pattern string
	Glob    string
	Context int
}

func (w *Workspace) SearchWithOptions(ctx context.Context, opts SearchOptions) (string, error) {
	dir := opts.Path
	if dir == "" {
		dir = "."
	}
	clean, err := CleanPath(dir)
	if err != nil {
		return "", err
	}
	if opts.Pattern == "" {
		return "", errors.New("provide a search pattern")
	}
	if opts.Context < 0 || opts.Context > 5 {
		return "", errors.New("context lines must be between 0 and 5")
	}
	glob := strings.TrimSpace(opts.Glob)
	if glob != "" {
		if strings.ContainsAny(glob, "\x00\r\n") || strings.Contains(glob, "..") {
			return "", errors.New("invalid glob pattern")
		}
		for _, part := range strings.Split(filepath.ToSlash(strings.TrimPrefix(glob, "!")), "/") {
			if part == ".git" {
				return "", errors.New("Git metadata is outside the search scope")
			}
		}
	}
	opts.Glob = glob

	if rgPath, err := exec.LookPath("rg"); err == nil {
		return w.searchRipgrep(ctx, rgPath, clean, opts)
	}
	return w.searchBuiltin(ctx, clean, opts)
}

func (w *Workspace) searchRipgrep(ctx context.Context, rgPath, clean string, opts SearchOptions) (string, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	args := []string{
		"--no-heading",
		"--line-number",
		"--with-filename",
		"--color=never",
		"--no-require-git",
		"--max-filesize=512K",
		"--max-count=100",
		"--glob=!.git/**",
		"--glob=!node_modules/**",
		"--glob=!.venv/**",
		"--glob=!vendor/**",
		"--glob=!dist/**",
		"--glob=!target/**",
	}
	if opts.Glob != "" {
		args = append(args, "--glob="+opts.Glob)
	}
	if opts.Context > 0 {
		args = append(args, "-C", strconv.Itoa(opts.Context))
	}
	args = append(args, "--", opts.Pattern, filepath.ToSlash(clean))

	cmd := NewCommand(runCtx, w.dir, rgPath, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	var stderr bounded
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return w.searchBuiltin(ctx, clean, opts)
	}

	var out strings.Builder
	lines := 0
	maxLines := 100
	if opts.Context > 0 {
		maxLines = 250
	}
	truncated := false
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 8192), 256<<10)
	for scanner.Scan() {
		line := strings.TrimPrefix(scanner.Text(), "./")
		if len(line) > 500 {
			line = strings.ToValidUTF8(line[:500], "") + "…"
		}
		if lines >= maxLines || out.Len()+len(line)+1 > 20000 {
			truncated = true
			cancel()
			break
		}
		out.WriteString(line)
		out.WriteByte('\n')
		lines++
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()

	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if truncated {
		out.WriteString("[search results truncated]\n")
		return out.String(), nil
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1 && out.Len() == 0 {
			return "No matching lines.", nil
		}
		detail := strings.TrimSpace(stderr.text())
		if detail != "" {
			return "", errors.New(detail)
		}
		return "", waitErr
	}
	if out.Len() == 0 {
		return "No matching lines.", nil
	}
	return out.String(), nil
}

type ignoreRule struct {
	pattern string
	dirOnly bool
	negate  bool
	hasSlash bool
}

func loadGitignore(w *Workspace) []ignoreRule {
	data, err := w.Read(".gitignore", 128<<10)
	if err != nil {
		return nil
	}
	var rules []ignoreRule
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		r := ignoreRule{}
		if strings.HasPrefix(line, "!") {
			r.negate = true
			line = strings.TrimPrefix(line, "!")
		}
		if strings.HasSuffix(line, "/") {
			r.dirOnly = true
			line = strings.TrimSuffix(line, "/")
		}
		line = strings.TrimPrefix(line, "/")
		if line == "" {
			continue
		}
		r.pattern = line
		r.hasSlash = strings.Contains(line, "/")
		rules = append(rules, r)
	}
	return rules
}

func matchGlobPattern(pattern, relPath string) bool {
	pattern = filepath.ToSlash(pattern)
	relPath = filepath.ToSlash(relPath)
	if strings.HasPrefix(pattern, "**/") {
		suffix := strings.TrimPrefix(pattern, "**/")
		if ok, _ := path.Match(suffix, relPath); ok {
			return true
		}
		if ok, _ := path.Match(suffix, path.Base(relPath)); ok {
			return true
		}
		parts := strings.Split(relPath, "/")
		for i := 1; i < len(parts); i++ {
			if ok, _ := path.Match(suffix, strings.Join(parts[i:], "/")); ok {
				return true
			}
		}
		return false
	}
	if strings.Contains(pattern, "/") {
		ok, _ := path.Match(pattern, relPath)
		return ok
	}
	ok, _ := path.Match(pattern, path.Base(relPath))
	return ok
}

func isIgnored(rules []ignoreRule, relPath string, isDir bool) bool {
	ignored := false
	for _, r := range rules {
		if r.dirOnly && !isDir {
			// Check if any parent directory matches a dirOnly rule.
			matched := false
			parts := strings.Split(filepath.ToSlash(relPath), "/")
			for i := 0; i < len(parts)-1; i++ {
				sub := strings.Join(parts[:i+1], "/")
				if matchGlobPattern(r.pattern, sub) {
					matched = true
					break
				}
			}
			if matched {
				ignored = !r.negate
			}
			continue
		}
		if matchGlobPattern(r.pattern, relPath) {
			ignored = !r.negate
		}
	}
	return ignored
}

func matchesSearchGlob(glob, relPath string) bool {
	if glob == "" {
		return true
	}
	if strings.HasPrefix(glob, "!") {
		return !matchGlobPattern(strings.TrimPrefix(glob, "!"), relPath)
	}
	return matchGlobPattern(glob, relPath)
}

func (w *Workspace) searchBuiltin(ctx context.Context, clean string, opts SearchOptions) (string, error) {
	compiled, err := regexp.Compile(opts.Pattern)
	if err != nil {
		return "", err
	}
	rules := loadGitignore(w)
	var out strings.Builder
	count, visited := 0, 0
	truncated := false
	err = fs.WalkDir(w.root.FS(), filepath.ToSlash(clean), func(name string, e fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if name == clean {
				return walkErr
			}
			return nil
		}
		visited++
		if visited > 20000 || count >= 100 || out.Len() > 20000 {
			truncated = true
			return fs.SkipAll
		}
		if e.IsDir() {
			if name != "." {
				switch e.Name() {
				case ".git", "node_modules", ".venv", "vendor", "dist", "target":
					return fs.SkipDir
				}
				if isIgnored(rules, name, true) {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		if isIgnored(rules, name, false) {
			return nil
		}
		if !matchesSearchGlob(opts.Glob, name) {
			return nil
		}
		data, err := w.Read(name, 512<<10)
		if err != nil || bytes.Contains(data, []byte{0}) {
			return nil
		}
		lines := strings.Split(string(data), "\n")
		var matched []int
		for i, line := range lines {
			if compiled.MatchString(line) {
				matched = append(matched, i)
			}
		}
		if len(matched) == 0 {
			return nil
		}
		if opts.Context == 0 {
			for _, i := range matched {
				line := lines[i]
				if len(line) > 500 {
					line = strings.ToValidUTF8(line[:500], "") + "…"
				}
				fmt.Fprintf(&out, "%s:%d: %s\n", name, i+1, line)
				count++
				if count >= 100 || out.Len() > 20000 {
					truncated = true
					return fs.SkipAll
				}
			}
			return nil
		}
		// Render context ranges for matched lines.
		isMatch := make(map[int]bool, len(matched))
		for _, idx := range matched {
			isMatch[idx] = true
		}
		type span struct{ start, end int }
		var spans []span
		for _, idx := range matched {
			s := max(0, idx-opts.Context)
			e := min(len(lines)-1, idx+opts.Context)
			if len(spans) > 0 && s <= spans[len(spans)-1].end+1 {
				if e > spans[len(spans)-1].end {
					spans[len(spans)-1].end = e
				}
			} else {
				spans = append(spans, span{s, e})
			}
		}
		for si, sp := range spans {
			if si > 0 {
				out.WriteString("--\n")
			}
			for i := sp.start; i <= sp.end; i++ {
				line := lines[i]
				if len(line) > 500 {
					line = strings.ToValidUTF8(line[:500], "") + "…"
				}
				sep := "-"
				if isMatch[i] {
					sep = ":"
					count++
				}
				fmt.Fprintf(&out, "%s%s%d%s%s\n", name, sep, i+1, sep, line)
				if count >= 100 || out.Len() > 20000 {
					truncated = true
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
	if truncated {
		out.WriteString("[search results truncated]\n")
	}
	return out.String(), nil
}

// ListWorkspaceFiles lists regular workspace files (respecting common ignores
// and .gitignore) optionally filtered by a case-insensitive subsequence/substring
// query for @file autocomplete.
func ListWorkspaceFiles(ctx context.Context, dir, query string, limit int) ([]string, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	ws, err := Open(dir)
	if err != nil {
		return nil, err
	}
	defer ws.Close()

	rules := loadGitignore(ws)
	q := strings.ToLower(strings.TrimSpace(query))
	type scored struct {
		path  string
		score int
	}
	var hits []scored
	visited := 0
	err = fs.WalkDir(ws.Root().FS(), ".", func(name string, e fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if name == "." {
				return walkErr
			}
			return nil
		}
		visited++
		if visited > 15000 {
			return fs.SkipAll
		}
		if e.IsDir() {
			if name != "." {
				switch e.Name() {
				case ".git", "node_modules", ".venv", "vendor", "dist", "target":
					return fs.SkipDir
				}
				if isIgnored(rules, name, true) {
					return fs.SkipDir
				}
			}
			return nil
		}
		if !e.Type().IsRegular() || isIgnored(rules, name, false) {
			return nil
		}
		score, ok := fuzzyScore(name, q)
		if ok {
			hits = append(hits, scored{path: name, score: score})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].path < hits[j].path
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.path
	}
	return out, nil
}

func fuzzyScore(candidate, query string) (int, bool) {
	if query == "" {
		return 0, true
	}
	lower := strings.ToLower(candidate)
	base := strings.ToLower(path.Base(candidate))
	if base == query {
		return 1000, true
	}
	if strings.HasPrefix(base, query) {
		return 800 - len(candidate), true
	}
	if strings.Contains(base, query) {
		return 600 - len(candidate), true
	}
	if strings.Contains(lower, query) {
		return 400 - len(candidate), true
	}
	// Subsequence match.
	qi := 0
	for i := 0; i < len(lower) && qi < len(query); i++ {
		if lower[i] == query[qi] {
			qi++
		}
	}
	if qi == len(query) {
		return 200 - len(candidate), true
	}
	return 0, false
}
