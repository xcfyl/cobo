package syntax

import (
	"strings"
	"unicode/utf8"
)

// langSpec configures the stateful table-driven line lexer for procedural,
// scripting, query, and data languages. Each language owns its own isolated
// keyword and builtin type maps.
type langSpec struct {
	aliases             map[string]bool
	keywords            map[string]bool
	types               map[string]bool
	caseInsensitive     bool
	slashComment        bool // // ...
	blockComment        bool // /* ... */
	nestedBlockComment  bool // /* /* ... */ */ (Rust)
	hashComment         bool // # ...
	dashComment         bool // -- ...
	doubleQuote         bool // "..."
	singleQuote         bool // '...'
	sqlSingleEscape     bool // '' inside '...'
	rawBacktick         bool // `...` multi-line, no escapes (Go)
	templateBacktick    bool // `...` multi-line, backslash escapes (JS/TS)
	inlineBacktick      bool // `...` single-line command substitution (Shell)
	tripleDouble        bool // """...""" multi-line (Python, Java)
	tripleSingle        bool // '''...''' multi-line (Python)
	pythonStringPrefix  bool // r/u/b/f prefixes before quotes
	rustRawString       bool // r#"..."#, br#"..."#, cr#"..."#
	rustCharOrLifetime  bool // 'a lifetime vs 'x' char literal
	jsonKeys            bool // "..." followed by :
	cPreprocessor       bool // #include, #define, ...
	atAnnotation        bool // @Decorator / @Override
	shellVars           bool // $VAR, ${VAR}
	numberDashSign      bool // leading - before digit (JSON)
}

func (s *langSpec) Supports(lang string) bool {
	return s.aliases[normalizeLang(lang)]
}

func (s *langSpec) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	var out []Token
	emit := func(text string, kind Kind) {
		if text != "" {
			out = append(out, Token{Text: text, Kind: kind})
		}
	}

	n := len(line)
	i := 0
	mode, count, _ := unpackState(prev)

	// Resume any active multi-line state at column 0.
	switch mode {
	case modeBlockComment:
		end, depth := scanBlockComment(line, 0, int(max(1, count)), s.nestedBlockComment)
		emit(line[:end], KindComment)
		if depth > 0 {
			return out, packState(modeBlockComment, clampU16(depth), 0)
		}
		i = end
	case modeRawString:
		if s.rustRawString {
			end, closed := scanRustRawStringBody(line, 0, int(count))
			emit(line[:end], KindString)
			if !closed {
				return out, packState(modeRawString, count, 0)
			}
			i = end
		} else {
			end, closed := scanUntilByte(line, 0, '`', false)
			emit(line[:end], KindString)
			if !closed {
				return out, packState(modeRawString, 0, 0)
			}
			i = end
		}
	case modeTemplateString:
		end, closed := scanUntilByte(line, 0, '`', true)
		emit(line[:end], KindString)
		if !closed {
			return out, packState(modeTemplateString, 0, 0)
		}
		i = end
	case modeTripleDouble:
		end, closed := scanTripleQuoteBody(line, 0, '"', true)
		emit(line[:end], KindString)
		if !closed {
			return out, packState(modeTripleDouble, 0, 0)
		}
		i = end
	case modeTripleSingle:
		end, closed := scanTripleQuoteBody(line, 0, '\'', true)
		emit(line[:end], KindString)
		if !closed {
			return out, packState(modeTripleSingle, 0, 0)
		}
		i = end
	}

	// C/C++ preprocessor directive at leading non-whitespace '#'.
	if s.cPreprocessor && i == 0 {
		ws := skipSpaces(line, 0)
		if ws < n && line[ws] == '#' {
			if ws > 0 {
				emit(line[:ws], KindPlain)
			}
			j := skipSpaces(line, ws+1)
			dStart := j
			for j < n && isIdentChar(line[j]) {
				j++
			}
			if j > dStart {
				emit(line[ws:j], KindKeyword)
				i = j
			} else {
				emit(line[ws:ws+1], KindKeyword)
				i = ws + 1
			}
		}
	}

	for i < n {
		ch := line[i]

		// Line & block comments.
		if s.slashComment && ch == '/' && i+1 < n && line[i+1] == '/' {
			emit(line[i:], KindComment)
			return out, 0
		}
		if s.blockComment && ch == '/' && i+1 < n && line[i+1] == '*' {
			end, depth := scanBlockComment(line, i+2, 1, s.nestedBlockComment)
			emit(line[i:end], KindComment)
			if depth > 0 {
				return out, packState(modeBlockComment, clampU16(depth), 0)
			}
			i = end
			continue
		}
		if s.hashComment && ch == '#' {
			// In shell, $# and ${#var} are parameter expansions, not comments.
			if !(s.shellVars && i > 0 && (line[i-1] == '$' || line[i-1] == '{')) {
				emit(line[i:], KindComment)
				return out, 0
			}
		}
		if s.dashComment && ch == '-' && i+1 < n && line[i+1] == '-' {
			emit(line[i:], KindComment)
			return out, 0
		}

		// Rust raw string literals: r"...", r#"..."#, br#"..."#, cr#"..."#.
		if s.rustRawString && (i == 0 || !isIdentChar(line[i-1])) {
			if bodyStart, hashes, ok := matchRustRawPrefix(line, i); ok {
				end, closed := scanRustRawStringBody(line, bodyStart, hashes)
				emit(line[i:end], KindString)
				if !closed {
					return out, packState(modeRawString, clampU16(hashes), 0)
				}
				i = end
				continue
			}
		}

		// Python string prefixes (r, u, b, f, rb, br, rf, fr) before quotes.
		if s.pythonStringPrefix && (i == 0 || !isIdentChar(line[i-1])) {
			if qPos, ok := matchPythonStringPrefix(line, i); ok {
				q := line[qPos]
				if q == '"' && s.tripleDouble && qPos+2 < n && line[qPos+1] == '"' && line[qPos+2] == '"' {
					end, closed := scanTripleQuoteBody(line, qPos+3, '"', true)
					emit(line[i:end], KindString)
					if !closed {
						return out, packState(modeTripleDouble, 0, 0)
					}
					i = end
					continue
				}
				if q == '\'' && s.tripleSingle && qPos+2 < n && line[qPos+1] == '\'' && line[qPos+2] == '\'' {
					end, closed := scanTripleQuoteBody(line, qPos+3, '\'', true)
					emit(line[i:end], KindString)
					if !closed {
						return out, packState(modeTripleSingle, 0, 0)
					}
					i = end
					continue
				}
				end, _ := scanUntilByte(line, qPos+1, q, true)
				emit(line[i:end], KindString)
				i = end
				continue
			}
		}

		// Triple-quoted strings.
		if s.tripleDouble && ch == '"' && i+2 < n && line[i+1] == '"' && line[i+2] == '"' {
			end, closed := scanTripleQuoteBody(line, i+3, '"', true)
			emit(line[i:end], KindString)
			if !closed {
				return out, packState(modeTripleDouble, 0, 0)
			}
			i = end
			continue
		}
		if s.tripleSingle && ch == '\'' && i+2 < n && line[i+1] == '\'' && line[i+2] == '\'' {
			end, closed := scanTripleQuoteBody(line, i+3, '\'', true)
			emit(line[i:end], KindString)
			if !closed {
				return out, packState(modeTripleSingle, 0, 0)
			}
			i = end
			continue
		}

		// Backtick strings.
		if ch == '`' {
			if s.rawBacktick {
				end, closed := scanUntilByte(line, i+1, '`', false)
				emit(line[i:end], KindString)
				if !closed {
					return out, packState(modeRawString, 0, 0)
				}
				i = end
				continue
			}
			if s.templateBacktick {
				end, closed := scanUntilByte(line, i+1, '`', true)
				emit(line[i:end], KindString)
				if !closed {
					return out, packState(modeTemplateString, 0, 0)
				}
				i = end
				continue
			}
			if s.inlineBacktick {
				end, _ := scanUntilByte(line, i+1, '`', true)
				emit(line[i:end], KindString)
				i = end
				continue
			}
		}

		// Double-quoted strings (and JSON mapping keys).
		if s.doubleQuote && ch == '"' {
			end, _ := scanUntilByte(line, i+1, '"', true)
			kind := KindString
			if s.jsonKeys {
				k := skipSpaces(line, end)
				if k < n && line[k] == ':' {
					kind = KindKey
				}
			}
			emit(line[i:end], kind)
			i = end
			continue
		}

		// Single-quoted strings / Rust char literals vs lifetimes.
		if ch == '\'' {
			if s.rustCharOrLifetime {
				if end, isChar := scanRustCharLiteral(line, i); isChar {
					emit(line[i:end], KindString)
					i = end
					continue
				}
				if i+1 < n && isIdentStart(line[i+1]) {
					j := i + 2
					for j < n && isIdentChar(line[j]) {
						j++
					}
					emit(line[i:j], KindType)
					i = j
					continue
				}
			} else if s.singleQuote {
				var end int
				if s.sqlSingleEscape {
					end = scanSQLSingleString(line, i+1)
				} else {
					end, _ = scanUntilByte(line, i+1, '\'', true)
				}
				emit(line[i:end], KindString)
				i = end
				continue
			}
		}

		// Shell variables: $VAR, ${VAR}, $1, $?, $@, $#.
		if s.shellVars && ch == '$' && i+1 < n {
			next := line[i+1]
			if next == '{' {
				j := i + 2
				for j < n && line[j] != '}' {
					j++
				}
				if j < n {
					j++
				}
				emit(line[i:j], KindType)
				i = j
				continue
			}
			if isIdentStart(next) {
				j := i + 2
				for j < n && isIdentChar(line[j]) {
					j++
				}
				emit(line[i:j], KindType)
				i = j
				continue
			}
			if strings.IndexByte("0123456789?@#*$!-", next) >= 0 {
				emit(line[i:i+2], KindType)
				i += 2
				continue
			}
		}

		// Python decorators / Java annotations: @Ident.
		if s.atAnnotation && ch == '@' && i+1 < n && isIdentStart(line[i+1]) {
			j := i + 2
			for j < n && (isIdentChar(line[j]) || line[j] == '.') {
				j++
			}
			emit(line[i:j], KindType)
			i = j
			continue
		}

		// Numbers.
		if ((ch >= '0' && ch <= '9') || (s.numberDashSign && ch == '-' && i+1 < n && line[i+1] >= '0' && line[i+1] <= '9')) &&
			(i == 0 || !isIdentChar(line[i-1])) {
			j := scanNumber(line, i)
			emit(line[i:j], KindNumber)
			i = j
			continue
		}

		// Identifiers, keywords, and types.
		if isIdentStart(ch) {
			j := i + 1
			for j < n && isIdentChar(line[j]) {
				j++
			}
			word := line[i:j]
			lookup := word
			if s.caseInsensitive {
				lookup = strings.ToLower(word)
			}
			kind := KindPlain
			if s.keywords[lookup] {
				kind = KindKeyword
			} else if s.types[lookup] {
				kind = KindType
			}
			emit(word, kind)
			i = j
			continue
		}

		// Plain/punctuation run (handles multi-byte UTF-8 without splitting runes).
		j := i + 1
		for j < n {
			c := line[j]
			if c == '"' || c == '\'' || c == '`' || c == '#' || c == '/' || c == '-' ||
				c == '$' || c == '@' || (c >= '0' && c <= '9') || isIdentStart(c) {
				break
			}
			j++
		}
		emit(line[i:j], KindPlain)
		i = j
	}
	return out, 0
}

// --- Specialized highlighters ---

type diffHighlighter struct{}

func (diffHighlighter) Supports(lang string) bool {
	l := normalizeLang(lang)
	return l == "diff" || l == "patch"
}

func (diffHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	switch {
	case strings.HasPrefix(line, "@@"):
		return []Token{{line, KindDiffHunk}}, 0
	case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
		return []Token{{line, KindDiffAdd}}, 0
	case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
		return []Token{{line, KindDiffDel}}, 0
	default:
		return []Token{{line, KindPlain}}, 0
	}
}

type htmlHighlighter struct {
	aliases map[string]bool
}

func (h *htmlHighlighter) Supports(lang string) bool {
	return h.aliases[normalizeLang(lang)]
}

func (h *htmlHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	var out []Token
	emit := func(text string, kind Kind) {
		if text != "" {
			out = append(out, Token{Text: text, Kind: kind})
		}
	}
	n := len(line)
	i := 0
	mode, _, _ := unpackState(prev)

	for i < n {
		switch mode {
		case modeHTMLComment:
			idx := strings.Index(line[i:], "-->")
			if idx < 0 {
				emit(line[i:], KindComment)
				return out, packState(modeHTMLComment, 0, 0)
			}
			emit(line[i:i+idx+3], KindComment)
			i += idx + 3
			mode = modeNormal

		case modeHTMLCDATA:
			idx := strings.Index(line[i:], "]]>")
			if idx < 0 {
				emit(line[i:], KindString)
				return out, packState(modeHTMLCDATA, 0, 0)
			}
			emit(line[i:i+idx+3], KindString)
			i += idx + 3
			mode = modeNormal

		case modeHTMLTag:
			ch := line[i]
			if ch == '>' {
				emit(line[i:i+1], KindPlain)
				i++
				mode = modeNormal
			} else if (ch == '/' || ch == '?') && i+1 < n && line[i+1] == '>' {
				emit(line[i:i+2], KindPlain)
				i += 2
				mode = modeNormal
			} else if ch == '"' || ch == '\'' {
				end, _ := scanUntilByte(line, i+1, ch, false)
				emit(line[i:end], KindString)
				i = end
			} else if isIdentStart(ch) {
				j := i + 1
				for j < n && (isIdentChar(line[j]) || line[j] == '-' || line[j] == ':' || line[j] == '.') {
					j++
				}
				emit(line[i:j], KindKey)
				i = j
			} else {
				j := i + 1
				for j < n && line[j] != '>' && line[j] != '"' && line[j] != '\'' && line[j] != '/' && line[j] != '?' && !isIdentStart(line[j]) {
					j++
				}
				emit(line[i:j], KindPlain)
				i = j
			}

		default: // modeNormal
			lt := strings.IndexByte(line[i:], '<')
			if lt < 0 {
				emit(line[i:], KindPlain)
				return out, 0
			}
			if lt > 0 {
				emit(line[i:i+lt], KindPlain)
				i += lt
			}
			if strings.HasPrefix(line[i:], "<!--") {
				idx := strings.Index(line[i+4:], "-->")
				if idx < 0 {
					emit(line[i:], KindComment)
					return out, packState(modeHTMLComment, 0, 0)
				}
				emit(line[i:i+4+idx+3], KindComment)
				i += 4 + idx + 3
				continue
			}
			if strings.HasPrefix(line[i:], "<![CDATA[") {
				idx := strings.Index(line[i+9:], "]]>")
				if idx < 0 {
					emit(line[i:], KindString)
					return out, packState(modeHTMLCDATA, 0, 0)
				}
				emit(line[i:i+9+idx+3], KindString)
				i += 9 + idx + 3
				continue
			}
			// Opening, closing, doctype, or processing instruction tag.
			pEnd := i + 1
			if pEnd < n && (line[pEnd] == '/' || line[pEnd] == '!' || line[pEnd] == '?') {
				pEnd++
			}
			if pEnd < n && isIdentStart(line[pEnd]) {
				emit(line[i:pEnd], KindPlain)
				j := pEnd + 1
				for j < n && (isIdentChar(line[j]) || line[j] == '-' || line[j] == ':' || line[j] == '.') {
					j++
				}
				emit(line[pEnd:j], KindKeyword)
				i = j
				mode = modeHTMLTag
			} else {
				emit(line[i:i+1], KindPlain)
				i++
			}
		}
	}
	if mode != modeNormal {
		return out, packState(mode, 0, 0)
	}
	return out, 0
}

type yamlHighlighter struct {
	keywords map[string]bool
}

func (y *yamlHighlighter) Supports(lang string) bool {
	l := normalizeLang(lang)
	return l == "yaml" || l == "yml"
}

func (y *yamlHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	trimmed := strings.TrimSpace(line)
	if trimmed == "---" || trimmed == "..." {
		return []Token{{line, KindKeyword}}, 0
	}
	var out []Token
	emit := func(text string, kind Kind) {
		if text != "" {
			out = append(out, Token{Text: text, Kind: kind})
		}
	}
	n := len(line)
	i := 0
	for i < n {
		ch := line[i]
		// Comments begin with '#' at column 0 or after whitespace.
		if ch == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			emit(line[i:], KindComment)
			break
		}
		if ch == '"' || ch == '\'' {
			end, _ := scanUntilByte(line, i+1, ch, ch == '"')
			kind := KindString
			if end < n && line[end] == ':' && (end+1 == n || line[end+1] == ' ' || line[end+1] == '\t') {
				kind = KindKey
			}
			emit(line[i:end], kind)
			i = end
			continue
		}
		// Anchors (&a), aliases (*a), tags (!tag).
		if (ch == '&' || ch == '*' || ch == '!') && i+1 < n && !isSpace(line[i+1]) {
			j := i + 1
			for j < n && !isSpace(line[j]) && line[j] != ',' && line[j] != ']' && line[j] != '}' {
				j++
			}
			emit(line[i:j], KindType)
			i = j
			continue
		}
		if ((ch >= '0' && ch <= '9') || (ch == '-' && i+1 < n && line[i+1] >= '0' && line[i+1] <= '9')) &&
			(i == 0 || isYAMLDelim(line[i-1])) {
			j := scanNumber(line, i)
			if j == n || isYAMLDelim(line[j]) || line[j] == '#' {
				emit(line[i:j], KindNumber)
				i = j
				continue
			}
		}
		if isIdentStart(ch) {
			j := i + 1
			for j < n && (isIdentChar(line[j]) || line[j] == '-' || line[j] == '.') {
				j++
			}
			word := line[i:j]
			if j < n && line[j] == ':' && (j+1 == n || line[j+1] == ' ' || line[j+1] == '\t') {
				emit(word, KindKey)
			} else if y.keywords[strings.ToLower(word)] && (i == 0 || isYAMLDelim(line[i-1])) && (j == n || isYAMLDelim(line[j])) {
				emit(word, KindKeyword)
			} else {
				emit(word, KindPlain)
			}
			i = j
			continue
		}
		j := i + 1
		for j < n {
			c := line[j]
			if c == '#' || c == '"' || c == '\'' || c == '&' || c == '*' || c == '!' || c == '-' || (c >= '0' && c <= '9') || isIdentStart(c) {
				break
			}
			j++
		}
		emit(line[i:j], KindPlain)
		i = j
	}
	return out, 0
}

type tomlHighlighter struct {
	keywords map[string]bool
}

func (t *tomlHighlighter) Supports(lang string) bool {
	return normalizeLang(lang) == "toml"
}

func (t *tomlHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	var out []Token
	emit := func(text string, kind Kind) {
		if text != "" {
			out = append(out, Token{Text: text, Kind: kind})
		}
	}
	n := len(line)
	i := 0
	mode, _, _ := unpackState(prev)

	switch mode {
	case modeTripleDouble:
		end, closed := scanTripleQuoteBody(line, 0, '"', true)
		emit(line[:end], KindString)
		if !closed {
			return out, packState(modeTripleDouble, 0, 0)
		}
		i = end
	case modeTripleSingleLiteral:
		end, closed := scanTripleQuoteBody(line, 0, '\'', false)
		emit(line[:end], KindString)
		if !closed {
			return out, packState(modeTripleSingleLiteral, 0, 0)
		}
		i = end
	}

	// Table headers: [section] or [[array.table]].
	if i == 0 {
		ws := skipSpaces(line, 0)
		if ws < n && line[ws] == '[' {
			emit(line[:ws], KindPlain)
			openEnd := ws + 1
			if openEnd < n && line[openEnd] == '[' {
				openEnd++
			}
			emit(line[ws:openEnd], KindPlain)
			j := openEnd
			for j < n && line[j] != ']' && line[j] != '#' {
				if line[j] == '"' || line[j] == '\'' {
					end, _ := scanUntilByte(line, j+1, line[j], line[j] == '"')
					emit(line[j:end], KindKey)
					j = end
				} else if line[j] == '.' || isSpace(line[j]) {
					emit(line[j:j+1], KindPlain)
					j++
				} else {
					k := j + 1
					for k < n && line[k] != ']' && line[k] != '.' && line[k] != '#' && !isSpace(line[k]) {
						k++
					}
					emit(line[j:k], KindKey)
					j = k
				}
			}
			i = j
		}
	}

	for i < n {
		ch := line[i]
		if ch == '#' {
			emit(line[i:], KindComment)
			return out, 0
		}
		if ch == '"' && i+2 < n && line[i+1] == '"' && line[i+2] == '"' {
			end, closed := scanTripleQuoteBody(line, i+3, '"', true)
			emit(line[i:end], KindString)
			if !closed {
				return out, packState(modeTripleDouble, 0, 0)
			}
			i = end
			continue
		}
		if ch == '\'' && i+2 < n && line[i+1] == '\'' && line[i+2] == '\'' {
			end, closed := scanTripleQuoteBody(line, i+3, '\'', false)
			emit(line[i:end], KindString)
			if !closed {
				return out, packState(modeTripleSingleLiteral, 0, 0)
			}
			i = end
			continue
		}
		if ch == '"' || ch == '\'' {
			end, _ := scanUntilByte(line, i+1, ch, ch == '"')
			kind := KindString
			if isTOMLKeyFollowed(line, end) {
				kind = KindKey
			}
			emit(line[i:end], kind)
			i = end
			continue
		}
		if isIdentStart(ch) {
			j := i + 1
			for j < n && (isIdentChar(line[j]) || line[j] == '-') {
				j++
			}
			word := line[i:j]
			if isTOMLKeyFollowed(line, j) {
				emit(word, KindKey)
			} else if t.keywords[word] {
				emit(word, KindKeyword)
			} else {
				emit(word, KindPlain)
			}
			i = j
			continue
		}
		if ((ch >= '0' && ch <= '9') || ((ch == '-' || ch == '+') && i+1 < n && line[i+1] >= '0' && line[i+1] <= '9')) &&
			(i == 0 || !isIdentChar(line[i-1])) {
			j := i + 1
			for j < n && (isHexOrNum(line[j]) || line[j] == '-' || line[j] == ':' || line[j] == 'T' || line[j] == 'Z' || line[j] == '+') {
				j++
			}
			emit(line[i:j], KindNumber)
			i = j
			continue
		}
		j := i + 1
		for j < n {
			c := line[j]
			if c == '#' || c == '"' || c == '\'' || c == '-' || c == '+' || (c >= '0' && c <= '9') || isIdentStart(c) {
				break
			}
			j++
		}
		emit(line[i:j], KindPlain)
		i = j
	}
	return out, 0
}

// isTOMLKeyFollowed reports whether a key ending at pos is followed by '=' (possibly via dotted keys).
func isTOMLKeyFollowed(line string, pos int) bool {
	n := len(line)
	k := skipSpaces(line, pos)
	if k < n && line[k] == '=' {
		return true
	}
	for k < n && line[k] == '.' {
		k = skipSpaces(line, k+1)
		if k >= n {
			return false
		}
		if line[k] == '"' || line[k] == '\'' {
			end, _ := scanUntilByte(line, k+1, line[k], line[k] == '"')
			k = skipSpaces(line, end)
		} else if isIdentChar(line[k]) || line[k] == '-' {
			for k < n && (isIdentChar(line[k]) || line[k] == '-') {
				k++
			}
			k = skipSpaces(line, k)
		} else {
			return false
		}
		if k < n && line[k] == '=' {
			return true
		}
	}
	return false
}

type cssHighlighter struct {
	aliases      map[string]bool
	slashComment bool
	keywords     map[string]bool
}

func (c *cssHighlighter) Supports(lang string) bool {
	return c.aliases[normalizeLang(lang)]
}

func (c *cssHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	var out []Token
	emit := func(text string, kind Kind) {
		if text != "" {
			out = append(out, Token{Text: text, Kind: kind})
		}
	}
	n := len(line)
	i := 0
	mode, _, _ := unpackState(prev)
	if mode == modeBlockComment {
		end, depth := scanBlockComment(line, 0, 1, false)
		emit(line[:end], KindComment)
		if depth > 0 {
			return out, packState(modeBlockComment, 1, 0)
		}
		i = end
	}
	for i < n {
		ch := line[i]
		if c.slashComment && ch == '/' && i+1 < n && line[i+1] == '/' {
			emit(line[i:], KindComment)
			return out, 0
		}
		if ch == '/' && i+1 < n && line[i+1] == '*' {
			end, depth := scanBlockComment(line, i+2, 1, false)
			emit(line[i:end], KindComment)
			if depth > 0 {
				return out, packState(modeBlockComment, 1, 0)
			}
			i = end
			continue
		}
		if ch == '"' || ch == '\'' {
			end, _ := scanUntilByte(line, i+1, ch, true)
			emit(line[i:end], KindString)
			i = end
			continue
		}
		// At-rules (@media, @import, @keyframes) and !important.
		if (ch == '@' || ch == '!') && i+1 < n && isIdentStart(line[i+1]) {
			j := i + 2
			for j < n && (isIdentChar(line[j]) || line[j] == '-') {
				j++
			}
			emit(line[i:j], KindKeyword)
			i = j
			continue
		}
		// Hex color literal (#fff, #0e251a, #4ade9a36).
		if ch == '#' && i+1 < n && isHexDigit(line[i+1]) {
			j := i + 1
			for j < n && isHexDigit(line[j]) {
				j++
			}
			if (j-i-1 == 3 || j-i-1 == 4 || j-i-1 == 6 || j-i-1 == 8) && (j == n || !isIdentChar(line[j])) {
				emit(line[i:j], KindNumber)
				i = j
				continue
			}
		}
		// Numeric values with optional CSS unit (12px, 1.5rem, 100%).
		if ch >= '0' && ch <= '9' && (i == 0 || (!isIdentChar(line[i-1]) && line[i-1] != '-')) {
			j := i + 1
			for j < n && ((line[j] >= '0' && line[j] <= '9') || line[j] == '.') {
				j++
			}
			for j < n && ((line[j] >= 'a' && line[j] <= 'z') || (line[j] >= 'A' && line[j] <= 'Z') || line[j] == '%') {
				j++
			}
			emit(line[i:j], KindNumber)
			i = j
			continue
		}
		// Property names, custom properties (--var), or keywords.
		if isIdentStart(ch) || (ch == '-' && i+1 < n && (isIdentStart(line[i+1]) || line[i+1] == '-')) {
			j := i + 1
			for j < n && (isIdentChar(line[j]) || line[j] == '-') {
				j++
			}
			word := line[i:j]
			k := skipSpaces(line, j)
			if k < n && line[k] == ':' && (k+1 >= n || line[k+1] != ':') && !strings.Contains(line[k:], "{") {
				emit(word, KindKey)
			} else if c.keywords[strings.ToLower(word)] {
				emit(word, KindKeyword)
			} else if strings.HasPrefix(word, "--") {
				emit(word, KindType)
			} else {
				emit(word, KindPlain)
			}
			i = j
			continue
		}
		j := i + 1
		for j < n {
			b := line[j]
			if b == '/' || b == '"' || b == '\'' || b == '@' || b == '!' || b == '#' || b == '-' || (b >= '0' && b <= '9') || isIdentStart(b) {
				break
			}
			j++
		}
		emit(line[i:j], KindPlain)
		i = j
	}
	return out, 0
}

type markdownHighlighter struct{}

func (markdownHighlighter) Supports(lang string) bool {
	l := normalizeLang(lang)
	return l == "md" || l == "markdown"
}

func (markdownHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	mode, fenceLen, fenceChar := unpackState(prev)
	ws := skipSpaces(line, 0)
	if mode == modeMarkdownFence {
		if ws < len(line) && line[ws] == fenceChar {
			j := ws
			for j < len(line) && line[j] == fenceChar {
				j++
			}
			if uint16(j-ws) >= fenceLen && skipSpaces(line, j) == len(line) {
				return []Token{{line, KindKeyword}}, 0
			}
		}
		return []Token{{line, KindString}}, prev
	}
	// Fenced code block opening (``` or ~~~).
	if ws < len(line) && (line[ws] == '`' || line[ws] == '~') {
		fc := line[ws]
		j := ws
		for j < len(line) && line[j] == fc {
			j++
		}
		if j-ws >= 3 {
			return []Token{{line, KindKeyword}}, packState(modeMarkdownFence, clampU16(j-ws), fc)
		}
	}
	// ATX Heading.
	if ws < len(line) && line[ws] == '#' {
		j := ws
		for j < len(line) && line[j] == '#' {
			j++
		}
		if j-ws <= 6 && (j == len(line) || line[j] == ' ' || line[j] == '\t') {
			return []Token{{line, KindKeyword}}, 0
		}
	}
	// Blockquote.
	if ws < len(line) && line[ws] == '>' {
		return []Token{{line, KindComment}}, 0
	}
	// Inline code spans and list markers.
	var out []Token
	i := 0
	if ws < len(line) && (line[ws] == '-' || line[ws] == '*' || line[ws] == '+') && ws+1 < len(line) && line[ws+1] == ' ' {
		if ws > 0 {
			out = append(out, Token{line[:ws], KindPlain})
		}
		out = append(out, Token{line[ws : ws+1], KindKeyword})
		i = ws + 1
	}
	for i < len(line) {
		bt := strings.IndexByte(line[i:], '`')
		if bt < 0 {
			out = append(out, Token{line[i:], KindPlain})
			break
		}
		if bt > 0 {
			out = append(out, Token{line[i : i+bt], KindPlain})
			i += bt
		}
		end := strings.IndexByte(line[i+1:], '`')
		if end < 0 {
			out = append(out, Token{line[i:], KindPlain})
			break
		}
		out = append(out, Token{line[i : i+1+end+1], KindString})
		i += 1 + end + 1
	}
	return out, 0
}

type dockerfileHighlighter struct {
	instructions map[string]bool
}

func (d *dockerfileHighlighter) Supports(lang string) bool {
	l := normalizeLang(lang)
	return l == "dockerfile" || l == "containerfile"
}

func (d *dockerfileHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	var out []Token
	emit := func(text string, kind Kind) {
		if text != "" {
			out = append(out, Token{Text: text, Kind: kind})
		}
	}
	n := len(line)
	ws := skipSpaces(line, 0)
	if ws > 0 {
		emit(line[:ws], KindPlain)
	}
	if ws < n && line[ws] == '#' {
		emit(line[ws:], KindComment)
		return out, 0
	}
	i := ws
	if i < n && isIdentStart(line[i]) {
		j := i + 1
		for j < n && isIdentChar(line[j]) {
			j++
		}
		word := line[i:j]
		if d.instructions[strings.ToUpper(word)] && (j == n || isSpace(line[j])) {
			emit(word, KindKeyword)
			i = j
		}
	}
	for i < n {
		ch := line[i]
		if ch == '#' && (i == 0 || isSpace(line[i-1])) {
			emit(line[i:], KindComment)
			break
		}
		if ch == '"' || ch == '\'' {
			end, _ := scanUntilByte(line, i+1, ch, ch == '"')
			emit(line[i:end], KindString)
			i = end
			continue
		}
		if ch == '$' && i+1 < n {
			if line[i+1] == '{' {
				j := i + 2
				for j < n && line[j] != '}' {
					j++
				}
				if j < n {
					j++
				}
				emit(line[i:j], KindType)
				i = j
				continue
			}
			if isIdentStart(line[i+1]) {
				j := i + 2
				for j < n && isIdentChar(line[j]) {
					j++
				}
				emit(line[i:j], KindType)
				i = j
				continue
			}
		}
		if isIdentStart(ch) {
			j := i + 1
			for j < n && isIdentChar(line[j]) {
				j++
			}
			word := line[i:j]
			if strings.EqualFold(word, "AS") && i > 0 && isSpace(line[i-1]) && (j == n || isSpace(line[j])) {
				emit(word, KindKeyword)
			} else {
				emit(word, KindPlain)
			}
			i = j
			continue
		}
		if ch >= '0' && ch <= '9' && (i == 0 || isSpace(line[i-1]) || line[i-1] == '=') {
			j := scanNumber(line, i)
			emit(line[i:j], KindNumber)
			i = j
			continue
		}
		j := i + 1
		for j < n && line[j] != '#' && line[j] != '"' && line[j] != '\'' && line[j] != '$' && !(line[j] >= '0' && line[j] <= '9') && !isIdentStart(line[j]) {
			j++
		}
		emit(line[i:j], KindPlain)
		i = j
	}
	return out, 0
}

type makefileHighlighter struct {
	directives map[string]bool
}

func (m *makefileHighlighter) Supports(lang string) bool {
	l := normalizeLang(lang)
	return l == "makefile" || l == "make" || l == "mk" || l == "gnumakefile"
}

func (m *makefileHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if line == "" {
		return nil, prev
	}
	var out []Token
	emit := func(text string, kind Kind) {
		if text != "" {
			out = append(out, Token{Text: text, Kind: kind})
		}
	}
	n := len(line)
	i := 0
	isRecipe := line[0] == '\t'
	if !isRecipe {
		ws := skipSpaces(line, 0)
		if ws < n && line[ws] == '#' {
			emit(line[:ws], KindPlain)
			emit(line[ws:], KindComment)
			return out, 0
		}
		// Directive check (ifeq, include, export, ...).
		if ws < n && (isIdentStart(line[ws]) || line[ws] == '-') {
			j := ws + 1
			for j < n && (isIdentChar(line[j]) || line[j] == '-') {
				j++
			}
			word := line[ws:j]
			if m.directives[word] && (j == n || isSpace(line[j]) || line[j] == '(') {
				emit(line[:ws], KindPlain)
				emit(word, KindKeyword)
				i = j
			} else {
				// Target (`build:`) or variable assignment (`CC := gcc`).
				k := skipSpaces(line, j)
				if k < n && (line[k] == '=' || (strings.IndexByte(":?+!", line[k]) >= 0 && k+1 < n && line[k+1] == '=')) {
					emit(line[:ws], KindPlain)
					emit(word, KindKey)
					i = j
				} else if k < n && line[k] == ':' && (k+1 == n || line[k+1] != '=') {
					emit(line[:ws], KindPlain)
					emit(word, KindKey)
					i = j
				}
			}
		} else if ws < n && line[ws] == '.' {
			// Special target like .PHONY:
			tEnd := ws + 1
			for tEnd < n && (isIdentChar(line[tEnd]) || line[tEnd] == '-' || line[tEnd] == '.') {
				tEnd++
			}
			if tEnd < n && line[tEnd] == ':' {
				emit(line[:ws], KindPlain)
				emit(line[ws:tEnd], KindKey)
				i = tEnd
			}
		}
	}

	for i < n {
		ch := line[i]
		if ch == '#' {
			emit(line[i:], KindComment)
			break
		}
		if ch == '"' || ch == '\'' {
			end, _ := scanUntilByte(line, i+1, ch, true)
			emit(line[i:end], KindString)
			i = end
			continue
		}
		if ch == '$' && i+1 < n {
			next := line[i+1]
			if next == '(' || next == '{' {
				closeCh := byte(')')
				if next == '{' {
					closeCh = '}'
				}
				j := i + 2
				depth := 1
				for j < n && depth > 0 {
					if line[j] == next {
						depth++
					} else if line[j] == closeCh {
						depth--
					}
					j++
				}
				emit(line[i:j], KindType)
				i = j
				continue
			}
			emit(line[i:i+2], KindType)
			i += 2
			continue
		}
		j := i + 1
		for j < n && line[j] != '#' && line[j] != '"' && line[j] != '\'' && line[j] != '$' {
			j++
		}
		emit(line[i:j], KindPlain)
		i = j
	}
	return out, 0
}

// --- Scanning primitives ---

func scanBlockComment(line string, start, depth int, nested bool) (end, nextDepth int) {
	n := len(line)
	i := start
	for i < n {
		if nested && line[i] == '/' && i+1 < n && line[i+1] == '*' {
			depth++
			i += 2
			continue
		}
		if line[i] == '*' && i+1 < n && line[i+1] == '/' {
			depth--
			i += 2
			if depth <= 0 {
				return i, 0
			}
			continue
		}
		i++
	}
	return n, depth
}

func scanUntilByte(line string, start int, quote byte, escape bool) (end int, closed bool) {
	n := len(line)
	for j := start; j < n; j++ {
		if escape && line[j] == '\\' && j+1 < n {
			j++
			continue
		}
		if line[j] == quote {
			return j + 1, true
		}
	}
	return n, false
}

func scanSQLSingleString(line string, start int) int {
	n := len(line)
	for j := start; j < n; j++ {
		if line[j] == '\'' {
			if j+1 < n && line[j+1] == '\'' {
				j++
				continue
			}
			return j + 1
		}
	}
	return n
}

func scanTripleQuoteBody(line string, start int, quote byte, escape bool) (end int, closed bool) {
	n := len(line)
	for j := start; j < n; {
		if escape && line[j] == '\\' && j+1 < n {
			j += 2
			continue
		}
		if line[j] == quote && j+2 < n && line[j+1] == quote && line[j+2] == quote {
			return j + 3, true
		}
		j++
	}
	return n, false
}

func matchRustRawPrefix(line string, i int) (bodyStart, hashes int, ok bool) {
	n := len(line)
	j := i
	if line[j] == 'b' || line[j] == 'c' {
		j++
	}
	if j >= n || line[j] != 'r' {
		return 0, 0, false
	}
	j++
	h := 0
	for j < n && line[j] == '#' {
		h++
		j++
	}
	if j < n && line[j] == '"' {
		return j + 1, h, true
	}
	return 0, 0, false
}

func scanRustRawStringBody(line string, start, hashes int) (end int, closed bool) {
	n := len(line)
	for j := start; j < n; j++ {
		if line[j] != '"' {
			continue
		}
		if j+1+hashes <= n {
			matched := true
			for k := 0; k < hashes; k++ {
				if line[j+1+k] != '#' {
					matched = false
					break
				}
			}
			if matched {
				return j + 1 + hashes, true
			}
		}
	}
	return n, false
}

func scanRustCharLiteral(line string, i int) (end int, ok bool) {
	n := len(line)
	if i+2 >= n || line[i] != '\'' {
		return 0, false
	}
	if line[i+1] == '\\' {
		for j := i + 2; j < n && j <= i+12; j++ {
			if line[j] == '\'' {
				return j + 1, true
			}
		}
		return 0, false
	}
	_, sz := utf8.DecodeRuneInString(line[i+1:])
	if sz > 0 && i+1+sz < n && line[i+1+sz] == '\'' {
		return i + 2 + sz, true
	}
	return 0, false
}

func matchPythonStringPrefix(line string, i int) (quotePos int, ok bool) {
	n := len(line)
	if i+1 >= n {
		return 0, false
	}
	c0 := toLowerASCII(line[i])
	if c0 != 'r' && c0 != 'u' && c0 != 'b' && c0 != 'f' {
		return 0, false
	}
	if line[i+1] == '"' || line[i+1] == '\'' {
		return i + 1, true
	}
	if i+2 < n && (line[i+2] == '"' || line[i+2] == '\'') {
		c1 := toLowerASCII(line[i+1])
		if (c0 == 'r' && (c1 == 'b' || c1 == 'f')) ||
			(c1 == 'r' && (c0 == 'b' || c0 == 'f')) {
			return i + 2, true
		}
	}
	return 0, false
}

func scanNumber(line string, start int) int {
	n := len(line)
	j := start + 1
	for j < n {
		c := line[j]
		if isHexOrNum(c) {
			j++
			continue
		}
		if (c == '+' || c == '-') && j > start && (line[j-1] == 'e' || line[j-1] == 'E' || line[j-1] == 'p' || line[j-1] == 'P') {
			j++
			continue
		}
		// Optional integer/float suffix characters (e.g. u32, i64, f64, UL, n).
		if (c == 'u' || c == 'U' || c == 'l' || c == 'L' || c == 'n' || c == 'i') && j > start {
			j++
			continue
		}
		break
	}
	return j
}

func skipSpaces(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return i
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t'
}

func isYAMLDelim(b byte) bool {
	return b == ' ' || b == '\t' || b == ',' || b == '[' || b == ']' || b == '{' || b == '}' || b == ':'
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isHexOrNum(b byte) bool {
	return isHexDigit(b) || b == '.' || b == '_' || b == 'x' || b == 'X' || b == 'o' || b == 'O' || b == 'p' || b == 'P'
}

func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func clampU16(v int) uint16 {
	if v <= 0 {
		return 0
	}
	if v > 0xffff {
		return 0xffff
	}
	return uint16(v)
}

func wordSet(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}
