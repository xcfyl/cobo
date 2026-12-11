package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	SearchModeContent          = "content"
	SearchModeFilesWithMatches = "files_with_matches"
	SearchModeCount            = "count"
)

type SearchOptions struct {
	Path            string
	Pattern         string
	Glob            string
	Context         int
	CaseInsensitive bool
	FixedStrings    bool
	OutputMode      string // "", "content", "files_with_matches", "count"
	FileType        string
	Offset          int
	Limit           int
}

func normalizeSearchOptions(opts SearchOptions) (SearchOptions, error) {
	if opts.Pattern == "" {
		return opts, errors.New("provide a search pattern")
	}
	if opts.Context < 0 || opts.Context > 5 {
		return opts, errors.New("context lines must be between 0 and 5")
	}
	if opts.Offset < 0 {
		return opts, errors.New("offset must be non-negative")
	}
	if opts.Limit < 0 {
		return opts, errors.New("limit must be non-negative")
	}
	if opts.Limit > 1000 {
		opts.Limit = 1000
	}
	mode := strings.TrimSpace(opts.OutputMode)
	if mode == "" {
		mode = SearchModeContent
	}
	switch mode {
	case SearchModeContent, SearchModeFilesWithMatches, SearchModeCount:
		opts.OutputMode = mode
	default:
		return opts, fmt.Errorf("invalid output mode %q (expected content, files_with_matches, or count)", opts.OutputMode)
	}
	glob := strings.TrimSpace(opts.Glob)
	if glob != "" {
		if err := validateGlobPattern(glob, true); err != nil {
			return opts, err
		}
	}
	opts.Glob = glob

	ft := strings.TrimSpace(opts.FileType)
	if ft != "" {
		if err := validateFileType(ft); err != nil {
			return opts, err
		}
		opts.FileType = canonicalFileType(ft)
	}
	return opts, nil
}

func validateGlobPattern(glob string, allowNegate bool) error {
	if strings.ContainsAny(glob, "\x00\r\n") {
		return errors.New("invalid glob pattern")
	}
	check := glob
	if allowNegate {
		check = strings.TrimPrefix(check, "!")
	}
	if check == "" {
		return errors.New("invalid glob pattern")
	}
	for _, part := range strings.Split(filepath.ToSlash(check), "/") {
		if part == ".." {
			return errors.New("invalid glob pattern")
		}
		if part == ".git" {
			return errors.New("Git metadata is outside the search scope")
		}
	}
	return nil
}

func validateFileType(ft string) error {
	if strings.HasPrefix(ft, "-") || len(ft) > 32 {
		return fmt.Errorf("invalid file type %q", ft)
	}
	for i := 0; i < len(ft); i++ {
		c := ft[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '+'
		if !ok {
			return fmt.Errorf("invalid file type %q", ft)
		}
	}
	return nil
}

func canonicalFileType(ft string) string {
	switch strings.ToLower(ft) {
	case "rs", "rust":
		return "rust"
	case "py", "python":
		return "py"
	case "js", "javascript":
		return "js"
	case "ts", "typescript":
		return "ts"
	case "md", "markdown":
		return "md"
	case "yml", "yaml":
		return "yaml"
	case "rb", "ruby":
		return "ruby"
	case "kt", "kotlin":
		return "kotlin"
	case "c++", "cpp", "cxx":
		return "cpp"
	case "cs", "csharp":
		return "csharp"
	case "sh", "shell", "bash", "zsh":
		return "sh"
	case "proto", "protobuf":
		return "proto"
	case "txt", "text":
		return "txt"
	case "tf", "terraform":
		return "tf"
	default:
		return strings.ToLower(ft)
	}
}

var fileTypeMatchers = map[string][]string{
	"go":         {".go"},
	"rust":       {".rs"},
	"py":         {".py", ".pyi"},
	"js":         {".cjs", ".js", ".jsx", ".mjs", ".vue"},
	"jsx":        {".jsx"},
	"ts":         {".cts", ".mts", ".ts", ".tsx"},
	"tsx":        {".tsx"},
	"java":       {".java", ".jsp", ".jspx", ".properties"},
	"c":          {".c", ".h", ".cats"},
	"cpp":        {".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".hxx", ".inl"},
	"h":          {".h", ".hh", ".hpp", ".hxx"},
	"csharp":     {".cs"},
	"ruby":       {".rb", ".gemspec", ".rake"},
	"php":        {".php", ".php3", ".php4", ".php5", ".php7", ".php8", ".pht", ".phtml"},
	"swift":      {".swift"},
	"kotlin":     {".kt", ".kts"},
	"scala":      {".scala", ".sbt"},
	"zig":        {".zig"},
	"lua":        {".lua"},
	"sh":         {".sh", ".bash", ".zsh", ".ksh", ".csh", ".tcsh", ".bashrc", ".zshrc", ".env"},
	"md":         {".md", ".markdown", ".mdown", ".mdwn", ".mdx", ".mkd", ".mkdn"},
	"json":       {".json", ".sarif"},
	"yaml":       {".yaml", ".yml"},
	"toml":       {".toml"},
	"xml":        {".xml", ".dtd", ".rng", ".sch", ".xhtml", ".xjb", ".xsd", ".xsl", ".xslt"},
	"html":       {".html", ".htm", ".ejs"},
	"css":        {".css", ".scss"},
	"scss":       {".scss"},
	"sql":        {".sql", ".psql"},
	"proto":      {".proto"},
	"txt":        {".txt"},
	"tf":         {".tf", ".tfvars", ".tfstate"},
	"vue":        {".vue"},
	"svelte":     {".svelte"},
	"graphql":    {".graphql", ".gql"},
	"dart":       {".dart"},
	"elixir":     {".ex", ".exs"},
	"erlang":     {".erl", ".hrl"},
	"haskell":    {".hs", ".lhs"},
	"ocaml":      {".ml", ".mli"},
	"perl":       {".pl", ".pm", ".t"},
	"r":          {".r", ".rmd"},
	"make":       {".mk", ".mak"},
	"docker":     {".dockerfile"},
	"dockerfile": {".dockerfile"},
}

func matchesFileType(fileType, relPath string) bool {
	if fileType == "" {
		return true
	}
	ft := canonicalFileType(fileType)
	base := path.Base(filepath.ToSlash(relPath))
	lowerBase := strings.ToLower(base)
	switch ft {
	case "make":
		if lowerBase == "makefile" || lowerBase == "gnumakefile" {
			return true
		}
	case "docker", "dockerfile":
		if lowerBase == "dockerfile" || strings.HasPrefix(lowerBase, "dockerfile.") {
			return true
		}
	case "toml":
		if base == "Cargo.lock" {
			return true
		}
	case "json":
		if base == "composer.lock" {
			return true
		}
	case "ruby":
		if lowerBase == "gemfile" || lowerBase == "rakefile" {
			return true
		}
	}
	ext := strings.ToLower(path.Ext(base))
	if exts, ok := fileTypeMatchers[ft]; ok {
		for _, want := range exts {
			if ext == want {
				return true
			}
		}
		return false
	}
	return ext == "."+ft
}

func effectiveSearchLimit(opts SearchOptions) int {
	if opts.Limit > 0 {
		return opts.Limit
	}
	if opts.OutputMode == SearchModeContent && opts.Context > 0 {
		return 250
	}
	return 100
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
	opts, err = normalizeSearchOptions(opts)
	if err != nil {
		return "", err
	}

	if rgPath, err := exec.LookPath("rg"); err == nil {
		return w.searchRipgrep(ctx, rgPath, clean, opts)
	}
	return w.searchBuiltin(ctx, clean, opts)
}

func (w *Workspace) searchRipgrep(ctx context.Context, rgPath, clean string, opts SearchOptions) (string, error) {
	opts, err := normalizeSearchOptions(opts)
	if err != nil {
		return "", err
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	maxLines := effectiveSearchLimit(opts)
	args := []string{
		"--color=never",
		"--no-require-git",
		"--max-filesize=512K",
		"--glob=!.git/**",
		"--glob=!node_modules/**",
		"--glob=!.venv/**",
		"--glob=!vendor/**",
		"--glob=!dist/**",
		"--glob=!target/**",
	}
	switch opts.OutputMode {
	case SearchModeFilesWithMatches:
		args = append(args, "--files-with-matches")
	case SearchModeCount:
		args = append(args, "--count", "--with-filename")
	default:
		maxCount := max(100, opts.Offset+maxLines)
		args = append(args,
			"--no-heading",
			"--line-number",
			"--with-filename",
			"--max-count="+strconv.Itoa(maxCount),
		)
		if opts.Context > 0 {
			args = append(args, "-C", strconv.Itoa(opts.Context))
		}
	}
	if opts.CaseInsensitive {
		args = append(args, "-i")
	}
	if opts.FixedStrings {
		args = append(args, "-F")
	}
	if opts.FileType != "" {
		args = append(args, "--type="+opts.FileType)
	}
	if opts.Glob != "" {
		args = append(args, "--glob="+opts.Glob)
	}
	if opts.Offset > 0 {
		args = append(args, "--sort=path")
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
	skipped := 0
	truncated := false
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 8192), 256<<10)
	for scanner.Scan() {
		line := strings.TrimPrefix(scanner.Text(), "./")
		if len(line) > 500 {
			line = strings.ToValidUTF8(line[:500], "") + "…"
		}
		if skipped < opts.Offset {
			skipped++
			continue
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
	pattern  string
	dirOnly  bool
	negate   bool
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

const maxBraceExpansions = 64

// expandBraces expands {a,b} (including nested/multiple brace groups) into up
// to maxCount patterns. Brace groups without a top-level comma stay literal.
func expandBraces(pattern string, maxCount int) ([]string, error) {
	if maxCount <= 0 {
		return nil, errors.New("glob brace expansion exceeds limit")
	}
	openIdx := -1
	closeIdx := -1
	depth := 0
	var commaPos []int

	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++
		case '{':
			if depth == 0 {
				openIdx = i
				commaPos = nil
			}
			depth++
		case ',':
			if depth == 1 {
				commaPos = append(commaPos, i)
			}
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && openIdx >= 0 {
					if len(commaPos) > 0 {
						closeIdx = i
						goto found
					}
					openIdx = -1
				}
			}
		}
	}
found:
	if openIdx < 0 || closeIdx < 0 {
		return []string{pattern}, nil
	}

	prefix := pattern[:openIdx]
	suffix := pattern[closeIdx+1:]
	var alts []string
	prev := openIdx + 1
	for _, cp := range commaPos {
		alts = append(alts, pattern[prev:cp])
		prev = cp + 1
	}
	alts = append(alts, pattern[prev:closeIdx])

	out := make([]string, 0, len(alts))
	for _, alt := range alts {
		sub, err := expandBraces(prefix+alt+suffix, maxCount-len(out))
		if err != nil {
			return nil, err
		}
		out = append(out, sub...)
		if len(out) > maxCount {
			return nil, errors.New("glob brace expansion exceeds limit")
		}
	}
	return out, nil
}

// compileDoublestarGlob compiles a slash-separated glob pattern supporting
// **, *, ?, and [...] character classes into an anchored regular expression.
func compileDoublestarGlob(pattern string) (*regexp.Regexp, error) {
	pat := filepath.ToSlash(pattern)
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(pat); {
		switch pat[i] {
		case '*':
			if i+1 < len(pat) && pat[i+1] == '*' {
				// Collapse consecutive stars.
				j := i + 2
				for j < len(pat) && pat[j] == '*' {
					j++
				}
				atSegStart := i == 0 || pat[i-1] == '/'
				if atSegStart && j < len(pat) && pat[j] == '/' {
					// "**/": zero or more path segments.
					b.WriteString("(?:.+/)?")
					i = j + 1
				} else if j == len(pat) && i > 0 && pat[i-1] == '/' {
					// trailing "/**" (slash already written; replace with optional subtree).
					cur := b.String()
					b.Reset()
					b.WriteString(strings.TrimSuffix(cur, "/"))
					b.WriteString("(?:/.*)?")
					i = j
				} else {
					b.WriteString(".*")
					i = j
				}
			} else {
				b.WriteString("[^/]*")
				i++
			}
		case '?':
			b.WriteString("[^/]")
			i++
		case '[':
			end := i + 1
			if end < len(pat) && (pat[end] == '!' || pat[end] == '^') {
				end++
			}
			if end < len(pat) && pat[end] == ']' {
				end++
			}
			for end < len(pat) && pat[end] != ']' {
				if pat[end] == '/' {
					end = len(pat)
					break
				}
				end++
			}
			if end < len(pat) && pat[end] == ']' {
				inner := pat[i+1 : end]
				if strings.HasPrefix(inner, "!") {
					inner = "^" + inner[1:]
				}
				b.WriteByte('[')
				b.WriteString(inner)
				b.WriteByte(']')
				i = end + 1
			} else {
				b.WriteString(`\[`)
				i++
			}
		case '\\':
			if i+1 < len(pat) {
				b.WriteString(regexp.QuoteMeta(pat[i+1 : i+2]))
				i += 2
			} else {
				b.WriteString(`\\`)
				i++
			}
		default:
			b.WriteString(regexp.QuoteMeta(pat[i : i+1]))
			i++
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func compileGlobMatchers(pattern string) ([]*regexp.Regexp, error) {
	expanded, err := expandBraces(filepath.ToSlash(pattern), maxBraceExpansions)
	if err != nil {
		return nil, err
	}
	matchers := make([]*regexp.Regexp, 0, len(expanded))
	for _, pat := range expanded {
		re, err := compileDoublestarGlob(pat)
		if err != nil {
			return nil, fmt.Errorf("invalid glob pattern %q: %w", pattern, err)
		}
		matchers = append(matchers, re)
	}
	return matchers, nil
}

func matchGlobPattern(pattern, relPath string) bool {
	pattern = filepath.ToSlash(pattern)
	relPath = filepath.ToSlash(relPath)
	expanded, err := expandBraces(pattern, maxBraceExpansions)
	if err != nil {
		expanded = []string{pattern}
	}
	base := path.Base(relPath)
	for _, pat := range expanded {
		if strings.Contains(pat, "**") {
			if re, err := compileDoublestarGlob(pat); err == nil && re.MatchString(relPath) {
				return true
			}
			continue
		}
		if strings.Contains(pat, "/") {
			if ok, _ := path.Match(pat, relPath); ok {
				return true
			}
			continue
		}
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
	}
	return false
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
	opts, err := normalizeSearchOptions(opts)
	if err != nil {
		return "", err
	}
	pat := opts.Pattern
	if opts.FixedStrings {
		pat = regexp.QuoteMeta(pat)
	}
	if opts.CaseInsensitive {
		pat = "(?i)" + pat
	}
	compiled, err := regexp.Compile(pat)
	if err != nil {
		return "", err
	}

	rules := loadGitignore(w)
	maxLines := effectiveSearchLimit(opts)
	var out strings.Builder
	emitted, skipped, visited := 0, 0, 0
	truncated := false

	emit := func(line string) bool {
		if len(line) > 500 {
			line = strings.ToValidUTF8(line[:500], "") + "…"
		}
		if skipped < opts.Offset {
			skipped++
			return true
		}
		if emitted >= maxLines || out.Len()+len(line)+1 > 20000 {
			truncated = true
			return false
		}
		out.WriteString(line)
		out.WriteByte('\n')
		emitted++
		return true
	}

	cleanSlash := filepath.ToSlash(clean)
	err = fs.WalkDir(w.root.FS(), cleanSlash, func(name string, e fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if name == cleanSlash {
				return walkErr
			}
			return nil
		}
		visited++
		if visited > 20000 {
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
		if !matchesFileType(opts.FileType, name) {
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

		switch opts.OutputMode {
		case SearchModeFilesWithMatches:
			if !emit(name) {
				return fs.SkipAll
			}
			return nil
		case SearchModeCount:
			if !emit(fmt.Sprintf("%s:%d", name, len(matched))) {
				return fs.SkipAll
			}
			return nil
		}

		if opts.Context == 0 {
			for _, i := range matched {
				if !emit(fmt.Sprintf("%s:%d:%s", name, i+1, lines[i])) {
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
				if !emit("--") {
					return fs.SkipAll
				}
			}
			for i := sp.start; i <= sp.end; i++ {
				sep := "-"
				if isMatch[i] {
					sep = ":"
				}
				if !emit(fmt.Sprintf("%s%s%d%s%s", name, sep, i+1, sep, lines[i])) {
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

// GlobOptions configures Workspace.GlobWithOptions.
type GlobOptions struct {
	Pattern       string
	Path          string
	MaxResults    int
	SortByModTime bool // false = fast bounded discovery order (ripgrep); true = global newest-first
}

// Glob matches workspace regular files under dir against a doublestar/brace glob
// pattern (supporting **, *, ?, [...], and {a,b}), respecting hardcoded ignore
// directories and .gitignore rules, sorted by ModTime descending (most recently
// modified first).
func (w *Workspace) Glob(ctx context.Context, pattern, dir string, maxResults int) (string, error) {
	return w.GlobWithOptions(ctx, GlobOptions{
		Pattern:       pattern,
		Path:          dir,
		MaxResults:    maxResults,
		SortByModTime: true,
	})
}

// GlobWithOptions matches workspace regular files under opts.Path using ripgrep
// (`rg --files`) when available for high speed, falling back to Go fs.WalkDir.
func (w *Workspace) GlobWithOptions(ctx context.Context, opts GlobOptions) (string, error) {
	pat := strings.TrimSpace(opts.Pattern)
	if pat == "" {
		return "", errors.New("provide a glob pattern")
	}
	if strings.HasPrefix(pat, "/") {
		return "", errors.New("glob pattern must be relative")
	}
	if err := validateGlobPattern(pat, false); err != nil {
		return "", err
	}
	dir := opts.Path
	if dir == "" {
		dir = "."
	}
	clean, err := CleanPath(dir)
	if err != nil {
		return "", err
	}
	maxResults := opts.MaxResults
	if maxResults <= 0 {
		maxResults = 200
	}
	if maxResults > 500 {
		maxResults = 500
	}
	matchers, err := compileGlobMatchers(pat)
	if err != nil {
		return "", err
	}
	cleanSlash := filepath.ToSlash(clean)

	if rgPath, rgErr := exec.LookPath("rg"); rgErr == nil {
		if res, ok, err := w.globRipgrep(ctx, rgPath, clean, cleanSlash, pat, matchers, maxResults, opts.SortByModTime); ok || err != nil {
			return res, err
		}
	}
	return w.globBuiltin(ctx, cleanSlash, matchers, maxResults, opts.SortByModTime)
}

func (w *Workspace) globRipgrep(ctx context.Context, rgPath, clean, cleanSlash, pat string, matchers []*regexp.Regexp, maxResults int, sortByModTime bool) (string, bool, error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Ensure the target directory exists inside the workspace root so errors match WalkDir.
	if clean != "." {
		info, err := w.root.Stat(clean)
		if err != nil {
			return "", true, err
		}
		if !info.IsDir() {
			return "", true, fmt.Errorf("%s is not a directory", clean)
		}
	}

	args := []string{
		"--files",
		"--color=never",
		"--no-require-git",
		"--glob=!.git/**",
		"--glob=!node_modules/**",
		"--glob=!.venv/**",
		"--glob=!vendor/**",
		"--glob=!dist/**",
		"--glob=!target/**",
	}
	// Do NOT pass positive --glob flags to ripgrep: ripgrep treats positive
	// --glob as an explicit whitelist that overrides .gitignore rules. Letting
	// `rg --files` handle fast multi-threaded directory walk + .gitignore and
	// filtering with compiled Go matchers preserves exact .gitignore & brace semantics.
	targetDir := w.dir
	if clean != "." {
		targetDir = filepath.Join(w.dir, clean)
	}
	cmd := exec.CommandContext(runCtx, rgPath, args...)
	cmd.Dir = targetDir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false, nil
	}
	if err := cmd.Start(); err != nil {
		return "", false, nil
	}

	type globEntry struct {
		path    string
		modTime time.Time
	}
	var hits []globEntry
	truncated := false
	const maxCollectForSort = 5000

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 16<<10), 1<<20)
	for scanner.Scan() {
		rel := filepath.ToSlash(strings.TrimPrefix(scanner.Text(), "./"))
		if rel == "" {
			continue
		}
		matched := false
		for _, re := range matchers {
			if re.MatchString(rel) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		fullRel := rel
		if cleanSlash != "." {
			fullRel = cleanSlash + "/" + rel
		}
		if !sortByModTime && len(hits) >= maxResults {
			truncated = true
			cancel()
			break
		}
		if sortByModTime && len(hits) >= maxCollectForSort {
			truncated = true
			cancel()
			break
		}
		hits = append(hits, globEntry{path: fullRel})
	}
	_, _ = io.Copy(io.Discard, stdout)
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return "", true, ctx.Err()
	}
	if waitErr != nil && !truncated {
		var exitErr *exec.ExitError
		if !(errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1) {
			return "", false, nil
		}
	}
	if len(hits) == 0 {
		return "No matching files.", true, nil
	}

	if sortByModTime {
		for i := range hits {
			if info, serr := w.root.Stat(filepath.FromSlash(hits[i].path)); serr == nil {
				hits[i].modTime = info.ModTime()
			}
		}
		sort.Slice(hits, func(i, j int) bool {
			if !hits[i].modTime.Equal(hits[j].modTime) {
				return hits[i].modTime.After(hits[j].modTime)
			}
			return hits[i].path < hits[j].path
		})
	} else {
		sort.Slice(hits, func(i, j int) bool { return hits[i].path < hits[j].path })
	}

	total := len(hits)
	capped := false
	if len(hits) > maxResults {
		hits = hits[:maxResults]
		capped = true
	}
	var out strings.Builder
	for _, h := range hits {
		out.WriteString(h.path)
		out.WriteByte('\n')
	}
	if capped {
		fmt.Fprintf(&out, "[glob results truncated: showing %d of %d matches]\n", maxResults, total)
	} else if truncated {
		out.WriteString("[glob results truncated]\n")
	}
	return out.String(), true, nil
}

func (w *Workspace) globBuiltin(ctx context.Context, cleanSlash string, matchers []*regexp.Regexp, maxResults int, sortByModTime bool) (string, error) {
	rules := loadGitignore(w)

	type globEntry struct {
		path    string
		modTime time.Time
	}
	var hits []globEntry
	visited := 0
	walkTruncated := false

	err := fs.WalkDir(w.root.FS(), cleanSlash, func(name string, e fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			if name == cleanSlash {
				return walkErr
			}
			return nil
		}
		visited++
		if visited > 50000 {
			walkTruncated = true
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
		rel := name
		if cleanSlash != "." {
			rel = strings.TrimPrefix(name, cleanSlash+"/")
		}
		matched := false
		for _, re := range matchers {
			if re.MatchString(rel) {
				matched = true
				break
			}
		}
		if !matched {
			return nil
		}
		if !sortByModTime && len(hits) >= maxResults {
			walkTruncated = true
			return fs.SkipAll
		}
		var mt time.Time
		if sortByModTime {
			if info, ierr := e.Info(); ierr == nil {
				mt = info.ModTime()
			}
		}
		hits = append(hits, globEntry{path: name, modTime: mt})
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return "No matching files.", nil
	}

	if sortByModTime {
		sort.Slice(hits, func(i, j int) bool {
			if !hits[i].modTime.Equal(hits[j].modTime) {
				return hits[i].modTime.After(hits[j].modTime)
			}
			return hits[i].path < hits[j].path
		})
	} else {
		sort.Slice(hits, func(i, j int) bool { return hits[i].path < hits[j].path })
	}

	total := len(hits)
	capped := false
	if len(hits) > maxResults {
		hits = hits[:maxResults]
		capped = true
	}

	var out strings.Builder
	for _, h := range hits {
		out.WriteString(h.path)
		out.WriteByte('\n')
	}
	if capped {
		fmt.Fprintf(&out, "[glob results truncated: showing %d of %d matches]\n", maxResults, total)
	} else if walkTruncated {
		out.WriteString("[glob results truncated]\n")
	}
	return out.String(), nil
}

// ListWorkspaceFiles lists regular workspace files (respecting common ignores
// and .gitignore) optionally filtered by a case-insensitive subsequence/substring
// query for @file autocomplete.
func ListWorkspaceFiles(ctx context.Context, dir, query string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 2000 {
		limit = 2000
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
	homeDir, _ := os.UserHomeDir()
	isHomeRoot := homeDir != "" && filepath.Clean(dir) == filepath.Clean(homeDir)
	includeHidden := strings.Contains(q, ".")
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
				base := e.Name()
				switch base {
				case ".git", "node_modules", ".venv", "vendor", "dist", "target", ".Trash":
					return fs.SkipDir
				}
				if isHomeRoot && (base == "Library" || base == "Applications" || base == "Movies" || base == "Music" || base == "Pictures") {
					return fs.SkipDir
				}
				if !includeHidden && strings.HasPrefix(base, ".") {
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
		if !includeHidden && strings.HasPrefix(e.Name(), ".") {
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
