package workspace

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	maxInstructionFileBytes   = 24 * 1024
	maxInstructionTotalBytes  = 40 * 1024
	maxInstructionImportDepth = 3
	instructionTruncMarker    = "\n[instructions truncated]"
)

var instructionFileNames = []string{
	"AGENTS.md",
	"AGENTS.override.md",
	"CLAUDE.md",
	"CLAUDE.local.md",
	filepath.Join(".cobo", "AGENTS.md"),
}

// userHomeDir is overridden only in tests.
var userHomeDir = os.UserHomeDir

type instructionCandidate struct {
	label       string
	path        string
	boundaryDir string
}

// PathRule is a markdown instruction rule loaded from a rules/*.md directory.
// When Paths is empty, the rule applies globally and is included during initial
// instruction discovery; otherwise it is injected lazily by SubdirTracker when
// a matching workspace-relative file path is accessed.
type PathRule struct {
	Label string
	Path  string
	Paths []string
	Body  string
}

// Matches reports whether relPath matches at least one glob pattern in r.Paths.
// Unscoped rules (empty Paths) match every path.
func (r PathRule) Matches(relPath string) bool {
	if len(r.Paths) == 0 {
		return true
	}
	for _, pat := range r.Paths {
		if matchRulePattern(pat, relPath) {
			return true
		}
	}
	return false
}

type loadedRule struct {
	rule PathRule
	info os.FileInfo
	sum  [32]byte
}

// DiscoverInstructions reads global instruction files (<homeDir>/AGENTS.md and,
// when homeDir sits inside the OS home directory, ~/.agents/AGENTS.md,
// ~/.claude/CLAUDE.md, and ~/.codex/AGENTS.md), project instruction files from
// the Git repository root down to workspaceDir (AGENTS.md, AGENTS.override.md,
// CLAUDE.md, CLAUDE.local.md, .cobo/AGENTS.md), and unscoped rules/*.md files
// without a YAML frontmatter `paths` filter. Standalone @relative/path import
// lines inside workspace files are expanded recursively up to depth 3 with
// cycle detection. Duplicate files/symlinks and duplicate contents are skipped
// and total output size is bounded.
func DiscoverInstructions(workspaceDir, homeDir string) string {
	ws, ok := resolveExistingDir(workspaceDir)
	if !ok {
		return ""
	}

	gitRoot := findGitRoot(ws)
	dirs := dirChain(gitRoot, ws)
	base := ws
	if gitRoot != "" {
		base = gitRoot
	}

	var seenFiles []os.FileInfo
	seenContent := map[[32]byte]bool{}
	var sections []string
	totalBytes := 0
	omitted := false

	appendSection := func(label, text string, info os.FileInfo) bool {
		if info != nil {
			seenFiles = append(seenFiles, info)
		}
		sum := sha256.Sum256([]byte(text))
		if seenContent[sum] {
			return true
		}
		seenContent[sum] = true

		sec, trunc, fit := fitInstructionSection(label, text, maxInstructionTotalBytes-totalBytes)
		if !fit {
			omitted = true
			return false
		}
		sections = append(sections, sec)
		totalBytes += len(sec)
		if trunc {
			omitted = true
			return false
		}
		return true
	}

	for _, cand := range globalInstructionCandidates(homeDir) {
		text, info, ok := readAndExpandInstructionFile(cand.path, "", seenFiles)
		if !ok {
			continue
		}
		if !appendSection(cand.label, text, info) {
			break
		}
	}

	if !omitted && homeDir != "" {
		for _, lr := range loadRulesFromDir(filepath.Join(homeDir, "rules"), "global/rules/", "", seenFiles) {
			if len(lr.rule.Paths) > 0 {
				continue
			}
			if !appendSection(lr.rule.Label, lr.rule.Body, lr.info) {
				break
			}
		}
	}

	if !omitted {
		for _, cand := range projectInstructionCandidates(base, ws, dirs) {
			text, info, ok := readAndExpandInstructionFile(cand.path, cand.boundaryDir, seenFiles)
			if !ok {
				continue
			}
			if !appendSection(cand.label, text, info) {
				break
			}
		}
	}

	if !omitted {
		for _, spec := range workspaceRuleDirs(ws) {
			for _, lr := range loadRulesFromDir(spec.dir, spec.labelPrefix, ws, seenFiles) {
				if len(lr.rule.Paths) > 0 {
					continue
				}
				if !appendSection(lr.rule.Label, lr.rule.Body, lr.info) {
					break
				}
			}
			if omitted {
				break
			}
		}
	}

	if len(sections) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("Project and user instructions (workspace guidance):\n")
	for _, sec := range sections {
		out.WriteString(sec)
		out.WriteString("\n\n")
	}
	if omitted {
		out.WriteString("[additional project instructions omitted due to size limit]\n")
	}
	return strings.TrimRight(out.String(), "\n")
}

// InstructionFileInfo describes a discovered instruction or rule file for /memory inspection.
type InstructionFileInfo struct {
	Scope   string // "global" | "project"
	Label   string
	Path    string
	Bytes   int64
	Preview string
}

// ListInstructionFiles returns all active global/project instruction files and rules
// discovered for workspaceDir without modifying disk state.
func ListInstructionFiles(workspaceDir, homeDir string) []InstructionFileInfo {
	var out []InstructionFileInfo
	var seenFiles []os.FileInfo
	seenPaths := map[string]bool{}
	add := func(scope, label, fullPath, body string, info os.FileInfo) {
		cleanPath := filepath.Clean(fullPath)
		if seenPaths[cleanPath] {
			return
		}
		if info != nil {
			for _, prev := range seenFiles {
				if os.SameFile(prev, info) {
					return
				}
			}
			seenFiles = append(seenFiles, info)
		}
		seenPaths[cleanPath] = true
		var sz int64
		if info != nil {
			sz = info.Size()
		} else {
			sz = int64(len(body))
		}
		out = append(out, InstructionFileInfo{
			Scope:   scope,
			Label:   label,
			Path:    cleanPath,
			Bytes:   sz,
			Preview: previewSnippet(body, 220),
		})
	}

	for _, cand := range globalInstructionCandidates(homeDir) {
		if text, info, ok := readAndExpandInstructionFile(cand.path, "", seenFiles); ok {
			add("global", cand.label, cand.path, text, info)
		}
	}
	if homeDir != "" {
		for _, lr := range loadRulesFromDir(filepath.Join(homeDir, "rules"), "global/rules/", "", seenFiles) {
			add("global", lr.rule.Label, lr.rule.Path, lr.rule.Body, lr.info)
		}
	}
	if ws, ok := resolveExistingDir(workspaceDir); ok {
		gitRoot := findGitRoot(ws)
		dirs := dirChain(gitRoot, ws)
		base := ws
		if gitRoot != "" {
			base = gitRoot
		}
		for _, cand := range projectInstructionCandidates(base, ws, dirs) {
			if text, info, ok := readAndExpandInstructionFile(cand.path, cand.boundaryDir, seenFiles); ok {
				add("project", cand.label, cand.path, text, info)
			}
		}
		for _, spec := range workspaceRuleDirs(ws) {
			for _, lr := range loadRulesFromDir(spec.dir, spec.labelPrefix, ws, seenFiles) {
				add("project", lr.rule.Label, lr.rule.Path, lr.rule.Body, lr.info)
			}
		}
	}
	return out
}

func previewSnippet(raw string, maxBytes int) string {
	flat := strings.Join(strings.Fields(strings.ReplaceAll(raw, "\r\n", "\n")), " ")
	if len(flat) <= maxBytes {
		return flat
	}
	return strings.ToValidUTF8(flat[:maxBytes], "") + "…"
}

// LoadPathRules loads markdown rules from <homeDir>/rules/*.md,
// <workspaceDir>/.cobo/rules/*.md, and <workspaceDir>/.claude/rules/*.md,
// deduplicated by file identity and content SHA-256.
func LoadPathRules(workspaceDir, homeDir string) []PathRule {
	ws, _ := resolveExistingDir(workspaceDir)
	loaded := loadAllRules(ws, homeDir)
	out := make([]PathRule, 0, len(loaded))
	for _, lr := range loaded {
		out = append(out, lr.rule)
	}
	return out
}

// SubdirTracker lazily emits subdirectory instruction files and path-scoped
// rules matching workspace-relative file paths accessed during a run. Each file
// and rule is emitted at most once across the lifetime of the tracker.
// SubdirTracker is safe for concurrent use.
type SubdirTracker struct {
	ws           string
	mu           sync.Mutex
	seenFiles    []os.FileInfo
	seenContent  map[[32]byte]bool
	rules        []loadedRule
	emittedRules []bool
	totalBytes   int
}

// NewSubdirTracker creates a tracker rooted at workspaceDir. Root-level and
// global instruction files already included by DiscoverInstructions are seeded
// for deduplication, and path-scoped rules from <homeDir>/rules/*.md,
// <ws>/.cobo/rules/*.md, and <ws>/.claude/rules/*.md are pre-loaded.
func NewSubdirTracker(workspaceDir, homeDir string) *SubdirTracker {
	ws, ok := resolveExistingDir(workspaceDir)
	if !ok {
		return &SubdirTracker{seenContent: map[[32]byte]bool{}}
	}
	t := &SubdirTracker{
		ws:          ws,
		seenContent: map[[32]byte]bool{},
	}

	// Seed already-loaded global and root-chain instruction files so symlinks
	// or exact copies in subdirectories are not emitted twice.
	gitRoot := findGitRoot(ws)
	dirs := dirChain(gitRoot, ws)
	base := ws
	if gitRoot != "" {
		base = gitRoot
	}
	for _, cand := range globalInstructionCandidates(homeDir) {
		if text, info, ok := readAndExpandInstructionFile(cand.path, "", t.seenFiles); ok {
			t.seenFiles = append(t.seenFiles, info)
			t.seenContent[sha256.Sum256([]byte(text))] = true
		}
	}
	for _, cand := range projectInstructionCandidates(base, ws, dirs) {
		if text, info, ok := readAndExpandInstructionFile(cand.path, cand.boundaryDir, t.seenFiles); ok {
			t.seenFiles = append(t.seenFiles, info)
			t.seenContent[sha256.Sum256([]byte(text))] = true
		}
	}

	for _, lr := range loadAllRules(ws, homeDir) {
		if len(lr.rule.Paths) == 0 {
			if lr.info != nil {
				t.seenFiles = append(t.seenFiles, lr.info)
			}
			t.seenContent[lr.sum] = true
			continue
		}
		t.rules = append(t.rules, lr)
	}
	t.emittedRules = make([]bool, len(t.rules))
	return t
}

// ForFile returns any previously unemitted subdirectory instruction files
// between the workspace root (exclusive) and filepath.Dir(relPath) (inclusive),
// plus any previously unemitted path-scoped rules matching relPath. Returns an
// empty string when nothing new applies.
func (t *SubdirTracker) ForFile(relPath string) string {
	if t == nil || t.ws == "" {
		return ""
	}
	clean, ok := normalizeTrackerRelPath(t.ws, relPath)
	if !ok {
		return ""
	}
	slashRel := filepath.ToSlash(clean)

	t.mu.Lock()
	defer t.mu.Unlock()

	var sections []string
	omitted := false

	appendSection := func(label, text string, info os.FileInfo, sum [32]byte) bool {
		if info != nil {
			t.seenFiles = append(t.seenFiles, info)
		}
		if t.seenContent[sum] {
			return true
		}
		t.seenContent[sum] = true
		sec, trunc, fit := fitInstructionSection(label, text, maxInstructionTotalBytes-t.totalBytes)
		if !fit {
			omitted = true
			return false
		}
		sections = append(sections, sec)
		t.totalBytes += len(sec)
		if trunc {
			omitted = true
			return false
		}
		return true
	}

	dirRel := filepath.Dir(clean)
	if dirRel != "." {
		parts := strings.Split(filepath.ToSlash(dirRel), "/")
		for i := range parts {
			subRel := strings.Join(parts[:i+1], "/")
			subAbs := filepath.Join(t.ws, filepath.FromSlash(subRel))
			if resolved, err := filepath.EvalSymlinks(subAbs); err == nil && !isWithinDir(t.ws, resolved) {
				break
			}
			for _, name := range instructionFileNames {
				candPath := filepath.Join(subAbs, name)
				text, info, ok := readAndExpandInstructionFile(candPath, t.ws, t.seenFiles)
				if !ok {
					continue
				}
				label := subRel + "/" + filepath.ToSlash(name)
				if !appendSection(label, text, info, sha256.Sum256([]byte(text))) {
					break
				}
			}
			if omitted {
				break
			}
		}
	}

	if !omitted {
		for i, lr := range t.rules {
			if t.emittedRules[i] {
				continue
			}
			if !lr.rule.Matches(slashRel) {
				continue
			}
			t.emittedRules[i] = true
			if lr.info != nil && containsSameFile(t.seenFiles, lr.info) {
				continue
			}
			if !appendSection(lr.rule.Label, lr.rule.Body, lr.info, lr.sum) {
				break
			}
		}
	}

	if len(sections) == 0 {
		return ""
	}
	var out strings.Builder
	for i, sec := range sections {
		if i > 0 {
			out.WriteString("\n\n")
		}
		out.WriteString(sec)
	}
	if omitted {
		out.WriteString("\n\n[additional project instructions omitted due to size limit]")
	}
	return out.String()
}

type ruleDirSpec struct {
	dir         string
	labelPrefix string
}

func workspaceRuleDirs(ws string) []ruleDirSpec {
	if ws == "" {
		return nil
	}
	return []ruleDirSpec{
		{dir: filepath.Join(ws, ".cobo", "rules"), labelPrefix: ".cobo/rules/"},
		{dir: filepath.Join(ws, ".claude", "rules"), labelPrefix: ".claude/rules/"},
	}
}

func loadAllRules(ws, homeDir string) []loadedRule {
	var seenFiles []os.FileInfo
	seenContent := map[[32]byte]bool{}
	var out []loadedRule
	add := func(items []loadedRule) {
		for _, lr := range items {
			if lr.info != nil {
				seenFiles = append(seenFiles, lr.info)
			}
			if seenContent[lr.sum] {
				continue
			}
			seenContent[lr.sum] = true
			out = append(out, lr)
		}
	}
	if homeDir != "" {
		add(loadRulesFromDir(filepath.Join(homeDir, "rules"), "global/rules/", "", seenFiles))
	}
	for _, spec := range workspaceRuleDirs(ws) {
		add(loadRulesFromDir(spec.dir, spec.labelPrefix, ws, seenFiles))
	}
	return out
}

func loadRulesFromDir(dir, labelPrefix, boundaryDir string, seenFiles []os.FileInfo) []loadedRule {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	localSeen := append([]os.FileInfo(nil), seenFiles...)
	var out []loadedRule
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".md") {
			continue
		}
		fullPath := filepath.Join(dir, entry.Name())
		raw, info, truncated, ok := readRawInstructionFile(fullPath, localSeen)
		if !ok {
			continue
		}
		paths, body := parseRuleFrontmatter(raw)
		if body == "" {
			continue
		}
		if boundaryDir != "" {
			body, truncated = expandInstructionImports(fullPath, boundaryDir, body, info, truncated)
		}
		body = finalizeInstructionText(body, truncated)
		if body == "" {
			continue
		}
		localSeen = append(localSeen, info)
		out = append(out, loadedRule{
			rule: PathRule{
				Label: labelPrefix + entry.Name(),
				Path:  fullPath,
				Paths: paths,
				Body:  body,
			},
			info: info,
			sum:  sha256.Sum256([]byte(body)),
		})
	}
	return out
}

func globalInstructionCandidates(homeDir string) []instructionCandidate {
	if strings.TrimSpace(homeDir) == "" {
		return nil
	}
	candidates := []instructionCandidate{
		{
			label: "global/AGENTS.md",
			path:  filepath.Join(homeDir, "AGENTS.md"),
		},
	}
	if osHome, err := userHomeDir(); err == nil && strings.TrimSpace(osHome) != "" && shouldIncludeOSHomeCandidates(homeDir, osHome) {
		candidates = append(candidates,
			instructionCandidate{
				label: "~/.agents/AGENTS.md",
				path:  filepath.Join(osHome, ".agents", "AGENTS.md"),
			},
			instructionCandidate{
				label: "~/.claude/CLAUDE.md",
				path:  filepath.Join(osHome, ".claude", "CLAUDE.md"),
			},
			instructionCandidate{
				label: "~/.codex/AGENTS.md",
				path:  filepath.Join(osHome, ".codex", "AGENTS.md"),
			},
		)
	}
	return candidates
}

// shouldIncludeOSHomeCandidates prevents isolated temp home directories (such
// as COBO_HOME=/tmp/... or unit tests passing t.TempDir()) from pulling in the
// developer's real ~/.agents, ~/.claude, or ~/.codex files, while enabling them
// whenever homeDir is the OS home or a direct child of it (e.g. ~/.cobo).
func shouldIncludeOSHomeCandidates(homeDir, osHome string) bool {
	resHome := resolvePathAllowMissing(homeDir)
	resOS := resolvePathAllowMissing(osHome)
	if resHome == "" || resOS == "" {
		return false
	}
	return resHome == resOS || filepath.Dir(resHome) == resOS
}

func resolvePathAllowMissing(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	cur := abs
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved)
		}
	}
}

func projectInstructionCandidates(base, ws string, dirs []string) []instructionCandidate {
	var candidates []instructionCandidate
	for _, dir := range dirs {
		rel, err := filepath.Rel(base, dir)
		if err != nil {
			rel = "."
		}
		prefix := ""
		if rel != "." {
			prefix = filepath.ToSlash(rel) + "/"
		}
		boundary := base
		if isWithinDir(ws, dir) {
			boundary = ws
		}
		for _, name := range instructionFileNames {
			candidates = append(candidates, instructionCandidate{
				label:       prefix + filepath.ToSlash(name),
				path:        filepath.Join(dir, name),
				boundaryDir: boundary,
			})
		}
	}
	return candidates
}

func resolveExistingDir(dir string) (string, bool) {
	if strings.TrimSpace(dir) == "" {
		return "", false
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs), true
}

func normalizeTrackerRelPath(ws, relPath string) (string, bool) {
	relPath = strings.TrimSpace(relPath)
	if relPath == "" {
		return "", false
	}
	if filepath.IsAbs(relPath) {
		resolved := resolvePathAllowMissing(relPath)
		rel, err := filepath.Rel(ws, resolved)
		if err != nil {
			return "", false
		}
		relPath = rel
	} else {
		relPath = filepath.FromSlash(relPath)
	}
	clean := filepath.Clean(relPath)
	if !filepath.IsLocal(clean) || clean == "." || hasGitSegment(clean) {
		return "", false
	}
	return clean, true
}

func fitInstructionSection(label, text string, remaining int) (section string, truncated bool, fit bool) {
	header := fmt.Sprintf("--- %s ---\n", label)
	if remaining <= len(header)+64 {
		return "", false, false
	}
	if len(header)+len(text) > remaining {
		avail := remaining - len(header) - len(instructionTruncMarker)
		if avail <= 0 {
			return "", false, false
		}
		trimmed := strings.TrimSuffix(text, instructionTruncMarker)
		trimmed = trimUTF8Bytes(trimmed, avail)
		return header + trimmed + instructionTruncMarker, true, true
	}
	return header + text, false, true
}

func findGitRoot(start string) string {
	dir := start
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func dirChain(root, target string) []string {
	if root == "" {
		return []string{target}
	}
	var reversed []string
	dir := target
	for {
		reversed = append(reversed, dir)
		if dir == root {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return []string{target}
		}
		dir = parent
	}
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	return reversed
}

func isWithinDir(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func hasGitSegment(rel string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == ".git" {
			return true
		}
	}
	return false
}

func containsSameFile(seen []os.FileInfo, info os.FileInfo) bool {
	for _, prev := range seen {
		if os.SameFile(prev, info) {
			return true
		}
	}
	return false
}

func readAndExpandInstructionFile(path, boundaryDir string, seen []os.FileInfo) (string, os.FileInfo, bool) {
	text, info, truncated, ok := readRawInstructionFile(path, seen)
	if !ok {
		return "", nil, false
	}
	if boundaryDir != "" {
		text, truncated = expandInstructionImports(path, boundaryDir, text, info, truncated)
	}
	text = finalizeInstructionText(text, truncated)
	if text == "" {
		return "", nil, false
	}
	return text, info, true
}

func readRawInstructionFile(path string, seen []os.FileInfo) (string, os.FileInfo, bool, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, false, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return "", nil, false, false
	}
	if containsSameFile(seen, info) {
		return "", nil, false, false
	}
	data, err := io.ReadAll(io.LimitReader(f, maxInstructionFileBytes+1))
	if err != nil || len(data) == 0 || bytes.Contains(data, []byte{0}) {
		return "", nil, false, false
	}
	truncated := len(data) > maxInstructionFileBytes
	if truncated {
		data = data[:maxInstructionFileBytes]
	}
	text := strings.ToValidUTF8(string(data), "")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.TrimSpace(text)
	if text == "" {
		return "", nil, false, false
	}
	return text, info, truncated, true
}

func finalizeInstructionText(text string, truncated bool) string {
	text = strings.TrimSpace(text)
	if len(text) > maxInstructionFileBytes {
		text = trimUTF8Bytes(text, maxInstructionFileBytes)
		truncated = true
	}
	if text == "" {
		return ""
	}
	if truncated {
		text += instructionTruncMarker
	}
	return text
}

func expandInstructionImports(filePath, boundaryDir, text string, rootInfo os.FileInfo, alreadyTruncated bool) (string, bool) {
	if !strings.Contains(text, "@") {
		return text, alreadyTruncated
	}
	resolvedFile, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return text, alreadyTruncated
	}
	relFile, err := filepath.Rel(boundaryDir, resolvedFile)
	if err != nil || !filepath.IsLocal(relFile) {
		return text, alreadyTruncated
	}
	root, err := os.OpenRoot(boundaryDir)
	if err != nil {
		return text, alreadyTruncated
	}
	defer root.Close()

	expanded := []os.FileInfo{rootInfo}
	var out strings.Builder
	truncated := alreadyTruncated
	expandImportLines(root, filepath.Dir(relFile), text, 0, &expanded, &out, &truncated)
	return out.String(), truncated
}

func expandImportLines(root *os.Root, curDirRel, text string, depth int, expanded *[]os.FileInfo, out *strings.Builder, truncated *bool) {
	lines := strings.Split(text, "\n")
	var fenceChar byte
	fenceLen := 0
	wroteAny := false

	writeLine := func(s string) bool {
		need := len(s)
		if wroteAny {
			need++
		}
		if out.Len()+need > maxInstructionFileBytes {
			avail := maxInstructionFileBytes - out.Len()
			if wroteAny {
				if avail <= 1 {
					*truncated = true
					return false
				}
				out.WriteByte('\n')
				avail--
			}
			out.WriteString(trimUTF8Bytes(s, avail))
			*truncated = true
			return false
		}
		if wroteAny {
			out.WriteByte('\n')
		}
		out.WriteString(s)
		wroteAny = true
		return true
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if fc, fl := parseFenceDelimiter(trimmed); fl >= 3 {
			if fenceLen == 0 {
				fenceChar, fenceLen = fc, fl
			} else if fc == fenceChar && fl >= fenceLen && strings.Trim(trimmed, string(fc)) == "" {
				fenceChar, fenceLen = 0, 0
			}
			if !writeLine(line) {
				return
			}
			continue
		}
		if fenceLen == 0 && depth < maxInstructionImportDepth {
			if ref, ok := parseImportRef(trimmed); ok {
				joined := filepath.Clean(filepath.Join(curDirRel, filepath.FromSlash(ref)))
				if filepath.IsLocal(joined) && joined != "." && !hasGitSegment(joined) {
					impText, impInfo, impTrunc, status := readImportFile(root, joined, *expanded)
					switch status {
					case importDuplicate:
						continue
					case importLoaded:
						*expanded = append(*expanded, impInfo)
						if impTrunc {
							*truncated = true
						}
						if impText != "" {
							var sub strings.Builder
							expandImportLines(root, filepath.Dir(joined), impText, depth+1, expanded, &sub, truncated)
							if sub.Len() > 0 && !writeLine(sub.String()) {
								return
							}
						}
						if *truncated && out.Len() >= maxInstructionFileBytes {
							return
						}
						continue
					}
				}
			}
		}
		if !writeLine(line) {
			return
		}
	}
}

type importStatus int

const (
	importNotFound importStatus = iota
	importDuplicate
	importLoaded
)

func readImportFile(root *os.Root, relPath string, expanded []os.FileInfo) (string, os.FileInfo, bool, importStatus) {
	f, err := root.OpenFile(relPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", nil, false, importNotFound
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, false, importNotFound
	}
	if containsSameFile(expanded, info) {
		return "", nil, false, importDuplicate
	}
	if info.Size() == 0 {
		return "", info, false, importLoaded
	}
	data, err := io.ReadAll(io.LimitReader(f, maxInstructionFileBytes+1))
	if err != nil || bytes.Contains(data, []byte{0}) {
		return "", nil, false, importNotFound
	}
	truncated := len(data) > maxInstructionFileBytes
	if truncated {
		data = trimUTF8Slice(data[:maxInstructionFileBytes])
	}
	if !utf8.Valid(data) {
		return "", nil, false, importNotFound
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.TrimSpace(text)
	return text, info, truncated, importLoaded
}

func parseImportRef(trimmed string) (string, bool) {
	if len(trimmed) < 2 || trimmed[0] != '@' {
		return "", false
	}
	ref := trimmed[1:]
	if strings.ContainsAny(ref, " \t\x00\r\n") {
		return "", false
	}
	if strings.HasPrefix(ref, "~") || strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "\\") || filepath.IsAbs(ref) {
		return "", false
	}
	return ref, true
}

func parseFenceDelimiter(trimmed string) (byte, int) {
	if len(trimmed) < 3 {
		return 0, 0
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0
	}
	if ch == '`' && strings.ContainsRune(trimmed[n:], '`') {
		return 0, 0
	}
	return ch, n
}

type ruleFrontmatter struct {
	Paths stringOrSlice `yaml:"paths"`
}

type stringOrSlice []string

func (s *stringOrSlice) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		var single string
		if err := value.Decode(&single); err != nil {
			return err
		}
		if single != "" {
			*s = []string{single}
		}
		return nil
	case yaml.SequenceNode:
		var list []string
		if err := value.Decode(&list); err != nil {
			return err
		}
		*s = list
		return nil
	default:
		return nil
	}
}

func parseRuleFrontmatter(raw string) ([]string, string) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(raw, "---\n") {
		return nil, strings.TrimSpace(raw)
	}
	rest := raw[4:]
	lines := strings.Split(rest, "\n")
	closeIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			closeIdx = i
			break
		}
	}
	if closeIdx < 0 {
		return nil, strings.TrimSpace(raw)
	}
	header := strings.Join(lines[:closeIdx], "\n")
	body := strings.Join(lines[closeIdx+1:], "\n")
	var meta ruleFrontmatter
	if err := yaml.Unmarshal([]byte(header), &meta); err != nil {
		return nil, strings.TrimSpace(raw)
	}
	var paths []string
	for _, p := range meta.Paths {
		p = strings.TrimSpace(p)
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, strings.TrimSpace(body)
}

func matchRulePattern(pattern, relPath string) bool {
	pattern = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pattern)), "./")
	relPath = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "./")
	if pattern == "" || relPath == "" {
		return false
	}
	if !strings.Contains(pattern, "**") || (strings.HasPrefix(pattern, "**/") && !strings.Contains(pattern[3:], "**")) {
		return matchGlobPattern(pattern, relPath)
	}
	if pattern == "**" {
		return true
	}
	pSegs := strings.Split(pattern, "/")
	rSegs := strings.Split(relPath, "/")
	dp := make([][]bool, len(pSegs)+1)
	for i := range dp {
		dp[i] = make([]bool, len(rSegs)+1)
	}
	dp[0][0] = true
	for i := 1; i <= len(pSegs); i++ {
		if pSegs[i-1] == "**" {
			dp[i][0] = dp[i-1][0]
		}
	}
	for i := 1; i <= len(pSegs); i++ {
		pat := pSegs[i-1]
		for j := 1; j <= len(rSegs); j++ {
			if pat == "**" {
				dp[i][j] = dp[i-1][j] || dp[i][j-1]
			} else if ok, _ := path.Match(pat, rSegs[j-1]); ok {
				dp[i][j] = dp[i-1][j-1]
			}
		}
	}
	return dp[len(pSegs)][len(rSegs)]
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return strings.ToValidUTF8(s[:end], "")
}

func trimUTF8Slice(b []byte) []byte {
	start := len(b)
	for start > 0 && !utf8.RuneStart(b[start-1]) && len(b)-start < 3 {
		start--
	}
	if start > 0 && !utf8.FullRune(b[start-1:]) {
		return b[:start-1]
	}
	return b
}
