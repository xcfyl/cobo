package edit

import (
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CompletionItem represents a single selectable popup entry returned by an AutocompleteProvider.
type CompletionItem struct {
	ID          string
	Label       string
	Description string
	RightHint   string
	Value       any
}

// CompletionMatch describes an active completion trigger inside an EditBuffer.
type CompletionMatch struct {
	TokenKey string
	Start    int // inclusive grapheme index
	End      int // exclusive grapheme index
	Items    []CompletionItem
}

// ApplyMode differentiates Tab completion from Enter confirmation.
type ApplyMode uint8

const (
	ApplyTab ApplyMode = iota
	ApplyEnter
)

// ApplyResult communicates how TextArea should proceed after applying a completion.
type ApplyResult struct {
	Handled bool
	Submit  string // non-empty triggers immediate submission (e.g. Enter on /model)
}

// AutocompleteProvider decouples inline completion triggers (/, @, #, custom extensions)
// from the TextArea editor widget.
type AutocompleteProvider interface {
	Match(buf *Buffer) *CompletionMatch
	Apply(buf *Buffer, match *CompletionMatch, item CompletionItem, mode ApplyMode) ApplyResult
}

// ChainProvider returns the first matching provider in priority order.
type ChainProvider []AutocompleteProvider

func (cp ChainProvider) Match(buf *Buffer) (*CompletionMatch, AutocompleteProvider) {
	for _, p := range cp {
		if p == nil {
			continue
		}
		if m := p.Match(buf); m != nil && len(m.Items) > 0 {
			return m, p
		}
	}
	return nil, nil
}

// SlashCommand describes a /command entry for SlashProvider.
type SlashCommand struct {
	Name        string
	Description string
	Hint        string
}

// SlashProvider triggers when the entire buffer starts with '/' followed by command characters.
// Prefix matches come first; if none match, it falls back to substring matching on command name.
type SlashProvider struct {
	Commands func() []SlashCommand
}

func (p *SlashProvider) Match(buf *Buffer) *CompletionMatch {
	if p == nil || p.Commands == nil {
		return nil
	}
	raw := buf.Text()
	if !strings.HasPrefix(raw, "/") || len(raw) == 0 {
		return nil
	}
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == ':'
		if !ok {
			return nil
		}
	}
	all := p.Commands()
	var exact, prefix, sub []CompletionItem
	q := raw[1:]
	for _, cmd := range all {
		it := CompletionItem{
			ID:          cmd.Name,
			Label:       cmd.Name,
			Description: cmd.Description,
			RightHint:   cmd.Hint,
			Value:       cmd,
		}
		if cmd.Name == raw {
			exact = append(exact, it)
		} else if strings.HasPrefix(cmd.Name, raw) {
			prefix = append(prefix, it)
		} else if q != "" && strings.Contains(strings.TrimPrefix(cmd.Name, "/"), q) {
			sub = append(sub, it)
		}
	}
	items := append(exact, prefix...)
	if len(items) == 0 {
		items = sub
	}
	if len(items) == 0 {
		return nil
	}
	return &CompletionMatch{
		TokenKey: "slash:" + raw,
		Start:    0,
		End:      buf.Len(),
		Items:    items,
	}
}

func (p *SlashProvider) Apply(buf *Buffer, match *CompletionMatch, item CompletionItem, mode ApplyMode) ApplyResult {
	if mode == ApplyEnter {
		return ApplyResult{Handled: true, Submit: item.Label}
	}
	buf.ReplaceRange(match.Start, match.End, item.Label, time.Now())
	return ApplyResult{Handled: true}
}

// AtFileProvider provides interactive @file and @folder/ path completion
// (with instant directory drill-down and fuzzy fallback) while ignoring emails.
type AtFileProvider struct {
	Files   func() []string
	RootDir func() string // optional local workspace directory for live ReadDir folder browsing
	Limit   int
}

func (p *AtFileProvider) Match(buf *Buffer) *CompletionMatch {
	if p == nil || (p.Files == nil && p.RootDir == nil) {
		return nil
	}
	cur := buf.Cursor()
	start := cur
	for start > 0 {
		g := buf.At(start - 1)
		if g == " " || g == "\t" || g == "\n" {
			break
		}
		start--
	}
	if start >= cur || buf.At(start) != "@" {
		return nil
	}
	// Do not trigger inside email-like tokens (non-space before @ already excluded above).
	rawQuery := buf.Slice(start+1, cur)
	query := strings.ToLower(rawQuery)

	type scored struct {
		path  string
		isDir bool
		score int
	}
	seen := make(map[string]int, 64) // path -> index in hits
	var hits []scored
	addHit := func(entry string, isDir bool, score int) {
		if idx, exists := seen[entry]; exists {
			if score < hits[idx].score {
				hits[idx].score = score
			}
			return
		}
		seen[entry] = len(hits)
		hits = append(hits, scored{path: entry, isDir: isDir, score: score})
	}

	// Split dir prefix and active name token for hierarchical directory browsing.
	dirPrefix := ""
	nameFilter := rawQuery
	if slash := strings.LastIndexByte(rawQuery, '/'); slash >= 0 {
		dirPrefix = rawQuery[:slash+1]
		nameFilter = rawQuery[slash+1:]
	}
	showHidden := strings.HasPrefix(nameFilter, ".")
	nameLower := strings.ToLower(nameFilter)
	isExternalPath := strings.HasPrefix(rawQuery, "~/") || strings.HasPrefix(rawQuery, "/") || strings.HasPrefix(rawQuery, "../") || rawQuery == "~" || rawQuery == ".."

	// 1. Live local ReadDir for instant folder + file browsing (works even in huge dirs like ~).
	rootDir := ""
	if p.RootDir != nil {
		rootDir = strings.TrimSpace(p.RootDir())
	}
	if rootDir != "" || isExternalPath {
		if rawQuery == "~" {
			addHit("~/", true, 0)
		} else if rawQuery == ".." {
			addHit("../", true, 0)
		} else if targetDir, ok := resolveBrowseDir(rootDir, dirPrefix); ok {
			if entries, err := os.ReadDir(targetDir); err == nil {
				for _, de := range entries {
					name := de.Name()
					if name == ".DS_Store" || strings.HasPrefix(name, "._") {
						if !strings.HasPrefix(nameLower, ".ds") && !strings.HasPrefix(nameLower, "._") {
							continue
						}
					}
					hidden := strings.HasPrefix(name, ".")
					if hidden && !showHidden {
						continue
					}
					if nameLower == "." && !hidden {
						continue
					}
					isDir := de.IsDir()
					if !isDir && de.Type()&os.ModeSymlink != 0 {
						if st, statErr := os.Stat(filepath.Join(targetDir, name)); statErr == nil && st.IsDir() {
							isDir = true
						}
					}
					display := dirPrefix + name
					if isDir {
						display += "/"
					}
					var sc int
					if nameLower == "" {
						// Direct children: directories first, then files.
						if isDir {
							sc = 1
						} else {
							sc = 5
						}
					} else {
						bsc := fuzzyBaseScore(strings.ToLower(name), nameLower)
						if bsc < 0 {
							continue
						}
						sc = bsc
						if isDir {
							sc++ // on exact tie with a file basename, keep file slightly above
						}
					}
					addHit(display, isDir, sc)
				}
			}
		}
	}

	// 2. Recursive cached workspace files + synthesized parent directories (skip for external paths like /tmp or ~/ or ../).
	if p.Files != nil && !isExternalPath {
		files := p.Files()
		dirSet := make(map[string]struct{}, 32)
		for _, f := range files {
			if f == "" {
				continue
			}
			clean := strings.TrimPrefix(f, "./")
			// Synthesize parent directories so folder completion works even without RootDir.
			for d := path.Dir(clean); d != "." && d != "/" && d != ""; d = path.Dir(d) {
				if _, ok := dirSet[d]; ok {
					break
				}
				dirSet[d] = struct{}{}
			}
			if !showHidden && hasHiddenSegment(clean) && !strings.Contains(query, ".") {
				continue
			}
			if nameLower == "." && !strings.HasPrefix(path.Base(clean), ".") {
				continue
			}
			if query == "" {
				// Avoid crowding root-level ReadDir view with deep nested files when live browsing is available.
				if rootDir != "" && strings.Contains(clean, "/") {
					continue
				}
				addHit(clean, false, 100)
				continue
			}
			sc := fuzzyFileScore(clean, query)
			if sc >= 0 {
				if dirPrefix != "" && !strings.HasPrefix(strings.ToLower(clean), strings.ToLower(dirPrefix)) {
					sc += 40
				}
				addHit(clean, false, sc)
			}
		}
		for d := range dirSet {
			if !showHidden && hasHiddenSegment(d) && !strings.Contains(query, ".") {
				continue
			}
			if nameLower == "." && !strings.HasPrefix(path.Base(d), ".") {
				continue
			}
			withSlash := d + "/"
			if query == "" {
				if rootDir != "" && strings.Contains(d, "/") {
					continue
				}
				addHit(withSlash, true, 90)
				continue
			}
			sc := fuzzyFileScore(d, strings.TrimSuffix(query, "/"))
			if sc >= 0 {
				if strings.HasSuffix(query, "/") && strings.HasPrefix(strings.ToLower(withSlash), query) && strings.ToLower(withSlash) == query {
					continue
				}
				addHit(withSlash, true, sc+2)
			}
		}
	}

	if len(hits) == 0 {
		return nil
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score < hits[j].score
		}
		if hits[i].isDir != hits[j].isDir && nameLower == "" {
			return hits[i].isDir
		}
		if len(hits[i].path) != len(hits[j].path) && query != "" {
			return len(hits[i].path) < len(hits[j].path)
		}
		return strings.ToLower(hits[i].path) < strings.ToLower(hits[j].path)
	})
	limit := p.Limit
	if limit <= 0 {
		limit = 60
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	items := make([]CompletionItem, len(hits))
	normPrefix := strings.ToLower(strings.TrimSuffix(dirPrefix, "/"))
	for i, h := range hits {
		label := h.path
		desc := ""
		hint := ""
		trimmed := strings.TrimSuffix(h.path, "/")
		if h.isDir {
			hint = "dir ▸"
			if h.path == "~/" || h.path == "../" || h.path == "/" {
				label = h.path
			} else {
				label = path.Base(trimmed) + "/"
				desc = formatRelativeParent(path.Dir(trimmed), dirPrefix, normPrefix)
			}
		} else {
			label = path.Base(h.path)
			desc = formatRelativeParent(path.Dir(h.path), dirPrefix, normPrefix)
		}
		items[i] = CompletionItem{
			ID:          h.path,
			Label:       label,
			Description: desc,
			RightHint:   hint,
			Value:       h.path,
		}
	}
	return &CompletionMatch{
		TokenKey: "at:" + strconv.Itoa(start) + ":" + rawQuery,
		Start:    start,
		End:      cur,
		Items:    items,
	}
}

// formatRelativeParent omits the directory prefix already visible in the user's
// @dir/ input so left and right columns never duplicate the same path segments.
func formatRelativeParent(parent, dirPrefix, normPrefix string) string {
	if parent == "." || parent == "" {
		return ""
	}
	if dirPrefix == "" {
		if parent == "/" {
			return "/"
		}
		return parent
	}
	if strings.ToLower(parent) == normPrefix {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(parent+"/"), strings.ToLower(dirPrefix)) {
		return strings.TrimPrefix(parent[len(dirPrefix):], "/")
	}
	return parent
}

func (p *AtFileProvider) Apply(buf *Buffer, match *CompletionMatch, item CompletionItem, _ ApplyMode) ApplyResult {
	pathVal, _ := item.Value.(string)
	if pathVal == "" {
		pathVal = strings.TrimPrefix(item.Label, "@")
	}
	// Directories omit the trailing space so syncCompletion immediately drills into the folder.
	// Users can press Space at any @dir/ to reference the folder itself.
	suffix := " "
	if strings.HasSuffix(pathVal, "/") {
		suffix = ""
	}
	buf.ReplaceRange(match.Start, match.End, "@"+pathVal+suffix, time.Now())
	return ApplyResult{Handled: true}
}

func resolveBrowseDir(rootDir, dirPrefix string) (string, bool) {
	switch {
	case strings.HasPrefix(dirPrefix, "~/"):
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", false
		}
		return filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(dirPrefix, "~/"))), true
	case strings.HasPrefix(dirPrefix, "/"):
		return filepath.FromSlash(dirPrefix), true
	case rootDir == "":
		return "", false
	case dirPrefix == "":
		return rootDir, true
	default:
		return filepath.Join(rootDir, filepath.FromSlash(dirPrefix)), true
	}
}

func hasHiddenSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if len(seg) > 1 && seg[0] == '.' && seg != ".." {
			return true
		}
	}
	return false
}

func fuzzyBaseScore(baseLower, queryLower string) int {
	if baseLower == queryLower {
		return 0
	}
	if strings.HasPrefix(baseLower, queryLower) {
		return 8
	}
	if idx := strings.Index(baseLower, queryLower); idx >= 0 {
		return 18 + idx
	}
	qi := 0
	for i := 0; i < len(baseLower) && qi < len(queryLower); i++ {
		if baseLower[i] == queryLower[qi] {
			qi++
		}
	}
	if qi == len(queryLower) {
		return 120
	}
	return -1
}

func fuzzyFileScore(filePath, query string) int {
	if query == "" {
		return 100
	}
	lower := strings.ToLower(filePath)
	base := strings.ToLower(path.Base(filePath))
	if base == query {
		return 0
	}
	if strings.HasPrefix(base, query) {
		return 10
	}
	if idx := strings.Index(base, query); idx >= 0 {
		return 20 + idx
	}
	if strings.HasPrefix(lower, query) {
		return 35
	}
	if idx := strings.Index(lower, query); idx >= 0 {
		return 50 + idx
	}
	// Subsequence match across full path.
	qi := 0
	for i := 0; i < len(lower) && qi < len(query); i++ {
		if lower[i] == query[qi] {
			qi++
		}
	}
	if qi == len(query) {
		return 200
	}
	return -1
}
