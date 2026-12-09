package syntax

import (
	"strings"
	"sync"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

// Kind identifies a semantic token class mapped cleanly onto theme tokens.
type Kind uint8

const (
	KindPlain Kind = iota
	KindKeyword
	KindType
	KindString
	KindNumber
	KindComment
	KindPunct
	KindKey // JSON / YAML / TOML / CSS / HTML mapping key
	KindDiffAdd
	KindDiffDel
	KindDiffHunk
)

// Token is a contiguous byte slice of a single source line.
type Token struct {
	Text string
	Kind Kind
}

// LexState encodes cross-line lexer state as a compact value type.
// Zero represents the normal ground state at the start of a file.
//
// Bit layout for built-in highlighters:
//   - bits  0..7:  active mode (block comment, raw string, template string, etc.)
//   - bits  8..23: counter (nested comment depth, Rust raw hash count, fence length)
//   - bits 24..31: flags (quote kind, fence character, sub-mode)
//   - bits 32..63: reserved for custom Highlighter implementations
type LexState uint64

const (
	modeNormal uint8 = iota
	modeBlockComment
	modeHTMLComment
	modeRawString
	modeTemplateString
	modeTripleDouble
	modeTripleSingle
	modeTripleSingleLiteral
	modeHTMLTag
	modeHTMLCDATA
	modeMarkdownFence
)

func packState(mode uint8, count uint16, flags uint8) LexState {
	return LexState(mode) | LexState(count)<<8 | LexState(flags)<<24
}

func unpackState(s LexState) (mode uint8, count uint16, flags uint8) {
	return uint8(s & 0xff), uint16((s >> 8) & 0xffff), uint8((s >> 24) & 0xff)
}

// Highlighter tokenizes source code one line at a time while carrying cross-line LexState.
type Highlighter interface {
	Supports(lang string) bool
	TokenizeLine(line string, prev LexState) (tokens []Token, next LexState)
}

// Registry maps language names, file extensions, and special filenames to Highlighters.
// All methods are safe for concurrent use.
type Registry struct {
	mu    sync.RWMutex
	langs map[string]Highlighter
	exts  map[string]string // lowercased ".ext" -> canonical language key
	files map[string]string // lowercased basename -> canonical language key
}

// NewRegistry constructs an empty Registry with built-in extension and filename mappings.
func NewRegistry() *Registry {
	return &Registry{
		langs: make(map[string]Highlighter),
		exts:  defaultExtMap(),
		files: defaultFileMap(),
	}
}

var (
	defaultRegOnce sync.Once
	defaultReg     *Registry
)

// DefaultRegistry returns the shared process-wide Registry populated with all built-in grammars.
func DefaultRegistry() *Registry {
	defaultRegOnce.Do(func() {
		defaultReg = NewRegistry()
		registerBuiltinLanguages(defaultReg)
	})
	return defaultReg
}

// Register binds h to each language identifier in names (case-insensitive).
// Entries starting with '.' are also added as extension mappings.
func (r *Registry) Register(names []string, h Highlighter) {
	if r == nil || h == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, raw := range names {
		name := normalizeLang(raw)
		if name == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(raw), ".") {
			r.exts["."+name] = name
		}
		r.langs[name] = h
	}
}

// ForLang looks up a Highlighter by language identifier or alias. Returns nil if unsupported.
func (r *Registry) ForLang(lang string) Highlighter {
	if r == nil {
		return nil
	}
	key := normalizeLang(lang)
	if key == "" {
		return nil
	}
	r.mu.RLock()
	h := r.langs[key]
	if h == nil {
		if mapped, ok := r.exts["."+key]; ok {
			h = r.langs[mapped]
		}
	}
	r.mu.RUnlock()
	return h
}

// ForPath looks up a Highlighter from a file path's basename or extension. Returns nil if unsupported.
func (r *Registry) ForPath(path string) Highlighter {
	if r == nil {
		return nil
	}
	base := strings.ToLower(pathBase(strings.TrimSpace(path)))
	if base == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	if lang, ok := r.files[base]; ok {
		if h := r.langs[lang]; h != nil {
			return h
		}
	}
	// Support variant filenames like Dockerfile.prod, Containerfile.dev, Makefile.local.
	for _, prefix := range []string{"dockerfile.", "containerfile.", "makefile."} {
		if strings.HasPrefix(base, prefix) {
			lang := strings.TrimSuffix(prefix, ".")
			if mapped, ok := r.files[lang]; ok {
				if h := r.langs[mapped]; h != nil {
					return h
				}
			}
		}
	}
	if ext := pathExt(base); ext != "" {
		if lang, ok := r.exts[ext]; ok {
			if h := r.langs[lang]; h != nil {
				return h
			}
		}
		// Allow custom Highlighters registered by extension name without modifying exts.
		if h := r.langs[ext[1:]]; h != nil {
			return h
		}
	}
	return nil
}

func normalizeLang(lang string) string {
	s := strings.ToLower(strings.TrimSpace(lang))
	s = strings.TrimPrefix(s, ".")
	return s
}

func pathBase(p string) string {
	i := strings.LastIndexAny(p, "/\\")
	if i >= 0 {
		return p[i+1:]
	}
	return p
}

func pathExt(base string) string {
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || i == len(base)-1 {
		return ""
	}
	return base[i:]
}

func defaultExtMap() map[string]string {
	return map[string]string{
		".go":       "go",
		".ts":       "typescript",
		".mts":      "typescript",
		".cts":      "typescript",
		".tsx":      "tsx",
		".js":       "javascript",
		".mjs":      "javascript",
		".cjs":      "javascript",
		".jsx":      "jsx",
		".py":       "python",
		".pyi":      "python",
		".rs":       "rust",
		".sh":       "shell",
		".bash":     "shell",
		".zsh":      "shell",
		".json":     "json",
		".jsonc":    "jsonc",
		".yaml":     "yaml",
		".yml":      "yaml",
		".toml":     "toml",
		".sql":      "sql",
		".c":        "c",
		".h":        "c",
		".cc":       "cpp",
		".cpp":      "cpp",
		".cxx":      "cpp",
		".hpp":      "cpp",
		".hxx":      "cpp",
		".hh":       "cpp",
		".java":     "java",
		".html":     "html",
		".htm":      "html",
		".xhtml":    "html",
		".xml":      "xml",
		".svg":      "xml",
		".css":      "css",
		".scss":     "scss",
		".less":     "scss",
		".md":       "markdown",
		".markdown": "markdown",
		".diff":     "diff",
		".patch":    "patch",
		".mk":       "makefile",
		".mak":      "makefile",
		".proto":    "protobuf",
	}
}

func defaultFileMap() map[string]string {
	return map[string]string{
		"dockerfile":    "dockerfile",
		"containerfile": "dockerfile",
		"makefile":      "makefile",
		"gnumakefile":   "makefile",
	}
}

// Tokenize splits a single source line into highlighted tokens for lang starting from ground state.
func Tokenize(line, lang string) []Token {
	toks, _ := TokenizeLine(line, lang, 0)
	return toks
}

// TokenizeLine splits a single source line for lang, resuming from prev and returning the next state.
func TokenizeLine(line, lang string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	h := DefaultRegistry().ForLang(lang)
	if h == nil {
		return []Token{{Text: line, Kind: KindPlain}}, 0
	}
	return h.TokenizeLine(line, prev)
}

// TokenizeLines tokenizes an ordered sequence of source lines for lang, threading LexState across lines.
func TokenizeLines(lines []string, lang string) [][]Token {
	if len(lines) == 0 {
		return nil
	}
	h := DefaultRegistry().ForLang(lang)
	out := make([][]Token, len(lines))
	var state LexState
	for i, line := range lines {
		if line == "" {
			continue
		}
		if h == nil {
			out[i] = []Token{{Text: line, Kind: KindPlain}}
			continue
		}
		out[i], state = h.TokenizeLine(line, state)
	}
	return out
}

// ColorFor maps a token Kind onto semantic Theme colors.
func ColorFor(k Kind, th theme.Theme) (fg, bg color.RGBA) {
	switch k {
	case KindKeyword:
		return th.SynKey, color.None
	case KindType, KindKey:
		return th.SynType, color.None
	case KindString:
		return th.SynStr, color.None
	case KindNumber:
		return th.SynNum, color.None
	case KindComment:
		return th.SynCom, color.None
	case KindDiffAdd:
		return th.DiffAddFG, th.DiffAddBG
	case KindDiffDel:
		return th.DiffDelFG, th.DiffDelBG
	case KindDiffHunk:
		return th.Accent, color.None
	default:
		return th.TextPrimary, color.None
	}
}

// PaintLine draws one syntax-highlighted source line directly into b.
func PaintLine(b *buffer.Buffer, x, y, maxW int, line, lang string, th theme.Theme) int {
	if maxW <= 0 || line == "" {
		return 0
	}
	used := 0
	for _, tok := range Tokenize(line, lang) {
		if used >= maxW {
			break
		}
		fg, bg := ColorFor(tok.Kind, th)
		used += b.DrawText(x+used, y, maxW-used, tok.Text, fg, bg, 0)
	}
	return used
}
