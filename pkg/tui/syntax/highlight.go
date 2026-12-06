package syntax

import (
	"strings"

	"cobo.local/agent/pkg/tui/buffer"
	"cobo.local/agent/pkg/tui/color"
	"cobo.local/agent/pkg/tui/theme"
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
	KindKey // JSON / YAML mapping key
	KindDiffAdd
	KindDiffDel
	KindDiffHunk
)

// Token is a contiguous byte slice of a single source line.
type Token struct {
	Text string
	Kind Kind
}

var keywords = map[string]bool{
	"as": true, "async": true, "await": true, "break": true, "case": true, "catch": true,
	"chan": true, "class": true, "const": true, "continue": true, "crate": true, "def": true,
	"default": true, "defer": true, "elif": true, "else": true, "enum": true, "export": true,
	"extends": true, "fallthrough": true, "false": true, "finally": true, "fn": true, "for": true,
	"from": true, "func": true, "function": true, "go": true, "goto": true, "if": true,
	"impl": true, "import": true, "in": true, "interface": true, "lambda": true, "let": true,
	"loop": true, "make": true, "map": true, "match": true, "mod": true, "mut": true,
	"new": true, "nil": true, "none": true, "null": true, "package": true, "pass": true,
	"pub": true, "raise": true, "range": true, "ref": true, "return": true, "select": true,
	"self": true, "struct": true, "super": true, "switch": true, "throw": true, "trait": true,
	"true": true, "try": true, "type": true, "typeof": true, "undefined": true, "unsafe": true,
	"use": true, "var": true, "void": true, "where": true, "while": true, "with": true, "yield": true,
	// Shell
	"fi": true, "then": true, "do": true, "done": true, "esac": true, "local": true, "set": true,
	// SQL (lowercase checked)
	"from_sql": false, "and": true, "or": true, "not": true, "is": true, "into": true,
	"values": true, "update": true, "delete": true, "insert": true, "create": true, "table": true,
	"index": true, "join": true, "left": true, "right": true, "inner": true, "on": true,
	"group": true, "order": true, "by": true, "limit": true, "offset": true, "having": true,
}

var builtinTypes = map[string]bool{
	"any": true, "bool": true, "boolean": true, "byte": true, "char": true, "error": true,
	"f32": true, "f64": true, "float": true, "float32": true, "float64": true, "i8": true,
	"i16": true, "i32": true, "i64": true, "int": true, "int8": true, "int16": true,
	"int32": true, "int64": true, "isize": true, "never": true, "number": true, "object": true,
	"rune": true, "str": true, "string": true, "u8": true, "u16": true, "u32": true,
	"u64": true, "uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"uintptr": true, "unknown": true, "usize": true, "Option": true, "Result": true,
	"String": true, "Vec": true, "Promise": true, "Map": true, "Set": true, "Record": true,
}

// Tokenize splits a single source line into highlighted tokens for lang.
func Tokenize(line, lang string) []Token {
	if line == "" {
		return nil
	}
	l := strings.ToLower(strings.TrimSpace(lang))
	if l == "diff" || l == "patch" {
		switch {
		case strings.HasPrefix(line, "@@"):
			return []Token{{line, KindDiffHunk}}
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			return []Token{{line, KindDiffAdd}}
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			return []Token{{line, KindDiffDel}}
		default:
			return []Token{{line, KindPlain}}
		}
	}

	hashComment := l == "sh" || l == "bash" || l == "zsh" || l == "shell" ||
		l == "py" || l == "python" || l == "yaml" || l == "yml" || l == "toml" || l == "dockerfile" || l == "makefile"
	dashComment := l == "sql"
	slashComment := !hashComment && !dashComment
	isJSON := l == "json" || l == "jsonc"
	isYAML := l == "yaml" || l == "yml"
	isSQL := l == "sql"

	var out []Token
	n := len(line)
	for i := 0; i < n; {
		ch := line[i]
		// Comments
		if slashComment && ch == '/' && i+1 < n && line[i+1] == '/' {
			out = append(out, Token{line[i:], KindComment})
			break
		}
		if hashComment && ch == '#' {
			out = append(out, Token{line[i:], KindComment})
			break
		}
		if dashComment && ch == '-' && i+1 < n && line[i+1] == '-' {
			out = append(out, Token{line[i:], KindComment})
			break
		}
		// Strings
		if ch == '"' || ch == '\'' || (ch == '`' && !isSQL && !isJSON) {
			quote := ch
			j := i + 1
			for j < n {
				if line[j] == '\\' && quote != '`' && j+1 < n {
					j += 2
					continue
				}
				if line[j] == quote {
					j++
					break
				}
				j++
			}
			kind := KindString
			if isJSON && quote == '"' {
				k := j
				for k < n && (line[k] == ' ' || line[k] == '\t') {
					k++
				}
				if k < n && line[k] == ':' {
					kind = KindKey
				}
			}
			out = append(out, Token{line[i:j], kind})
			i = j
			continue
		}
		// Numbers
		if ch >= '0' && ch <= '9' && (i == 0 || !isIdentChar(line[i-1])) {
			j := i + 1
			for j < n && (isHexOrNum(line[j])) {
				j++
			}
			out = append(out, Token{line[i:j], KindNumber})
			i = j
			continue
		}
		// Identifiers / YAML keys / Keywords / Types
		if isIdentStart(ch) {
			j := i + 1
			for j < n && isIdentChar(line[j]) {
				j++
			}
			word := line[i:j]
			kind := KindPlain
			if isYAML && j < n && line[j] == ':' && (j+1 == n || line[j+1] == ' ') {
				kind = KindKey
			} else if keywords[word] || (isSQL && keywords[strings.ToLower(word)]) {
				kind = KindKeyword
			} else if builtinTypes[word] {
				kind = KindType
			}
			out = append(out, Token{word, kind})
			i = j
			continue
		}
		// Plain/punctuation run (keeps token count low and handles multi-byte UTF-8 cleanly).
		j := i + 1
		for j < n {
			c := line[j]
			if c == '"' || c == '\'' || c == '`' || c == '#' || c == '/' || c == '-' || (c >= '0' && c <= '9') || isIdentStart(c) {
				break
			}
			j++
		}
		out = append(out, Token{line[i:j], KindPlain})
		i = j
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

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

func isHexOrNum(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') ||
		b == '.' || b == '_' || b == 'x' || b == 'X' || b == 'o' || b == 'b'
}
