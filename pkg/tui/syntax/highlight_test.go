package syntax

import (
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
)

func findKind(toks []Token, substr string) (Kind, bool) {
	for _, tk := range toks {
		if tk.Text == substr || strings.Contains(tk.Text, substr) {
			return tk.Kind, true
		}
	}
	return KindPlain, false
}

func findExactKind(toks []Token, exact string) (Kind, bool) {
	for _, tk := range toks {
		if tk.Text == exact {
			return tk.Kind, true
		}
	}
	return KindPlain, false
}

func concatTokens(toks []Token) string {
	var b strings.Builder
	for _, tk := range toks {
		b.WriteString(tk.Text)
	}
	return b.String()
}

func TestTokenizeGo(t *testing.T) {
	src := `func render(n int) string { return "ok" } // fast`
	toks := Tokenize(src, "go")
	if got := concatTokens(toks); got != src {
		t.Fatalf("round-trip mismatch: %q != %q", got, src)
	}
	if k, ok := findKind(toks, "func"); !ok || k != KindKeyword {
		t.Fatalf("expected func keyword, got %v %v", k, ok)
	}
	if k, ok := findKind(toks, "int"); !ok || k != KindType {
		t.Fatalf("expected int type, got %v %v", k, ok)
	}
	if k, ok := findKind(toks, `"ok"`); !ok || k != KindString {
		t.Fatalf("expected string literal, got %v %v", k, ok)
	}
	if k, ok := findKind(toks, "// fast"); !ok || k != KindComment {
		t.Fatalf("expected comment, got %v %v", k, ok)
	}
}

func TestTokenizeJSONAndYAML(t *testing.T) {
	jt := Tokenize(`  "model": "sonnet", "temp": 0.2`, "json")
	if k, ok := findKind(jt, `"model"`); !ok || k != KindKey {
		t.Fatalf("expected JSON key, got %v %v", k, ok)
	}
	if k, ok := findKind(jt, `"sonnet"`); !ok || k != KindString {
		t.Fatalf("expected JSON string, got %v %v", k, ok)
	}
	if k, ok := findKind(jt, "0.2"); !ok || k != KindNumber {
		t.Fatalf("expected JSON number, got %v %v", k, ok)
	}
	// Strict JSON does not highlight // as comment, while JSONC does.
	if k, _ := findKind(Tokenize(`// note`, "json"), "//"); k == KindComment {
		t.Fatalf("strict json must not treat // as comment")
	}
	if k, _ := findKind(Tokenize(`// note`, "jsonc"), "// note"); k != KindComment {
		t.Fatalf("jsonc should treat // as comment, got %v", k)
	}

	yt := Tokenize(`timeout_ms: 450 # comment`, "yaml")
	if k, ok := findKind(yt, "timeout_ms"); !ok || k != KindKey {
		t.Fatalf("expected YAML key, got %v %v", k, ok)
	}
	if k, ok := findKind(yt, "# comment"); !ok || k != KindComment {
		t.Fatalf("expected YAML hash comment, got %v %v", k, ok)
	}
	yl := Tokenize(`  - content-type: "application/json"`, "yml")
	if k, ok := findExactKind(yl, "content-type"); !ok || k != KindKey {
		t.Fatalf("expected YAML hyphenated list key, got %v %v", k, ok)
	}
}

func TestTokenizeTOMLKeysAndMultilineStrings(t *testing.T) {
	lines := []string{
		`[tool.cobo]`,
		`server.host = "localhost" # bind`,
		`desc = """hello`,
		`world"""`,
		`lit = '''raw \'''`,
		`enabled = true`,
	}
	got := TokenizeLines(lines, "toml")
	for i, line := range lines {
		if concatTokens(got[i]) != line {
			t.Fatalf("line %d round-trip mismatch: %q", i, concatTokens(got[i]))
		}
	}
	if k, _ := findExactKind(got[0], "tool"); k != KindKey {
		t.Fatalf("expected TOML table segment key, got %v", k)
	}
	if k, _ := findExactKind(got[1], "server"); k != KindKey {
		t.Fatalf("expected TOML dotted key 'server', got %v", k)
	}
	if k, _ := findExactKind(got[1], "host"); k != KindKey {
		t.Fatalf("expected TOML dotted key 'host', got %v", k)
	}
	if k, _ := findKind(got[2], `"""hello`); k != KindString {
		t.Fatalf("expected TOML multiline start string, got %v", k)
	}
	if k, _ := findKind(got[3], `world"""`); k != KindString {
		t.Fatalf("expected TOML multiline end string, got %v", k)
	}
	if k, _ := findExactKind(got[4], `'''raw \'''`); k != KindString {
		t.Fatalf("expected TOML literal triple string ignoring backslash, got %v", k)
	}
	if k, _ := findExactKind(got[5], "enabled"); k != KindKey {
		t.Fatalf("expected TOML key 'enabled', got %v", k)
	}
	if k, _ := findExactKind(got[5], "true"); k != KindKeyword {
		t.Fatalf("expected TOML bool keyword, got %v", k)
	}
}

func TestTokenizePythonSQLAndDiff(t *testing.T) {
	pt := Tokenize(`def fib(n): # calc`, "python")
	if k, _ := findKind(pt, "def"); k != KindKeyword {
		t.Fatalf("python def got %v", k)
	}
	if k, _ := findKind(pt, "# calc"); k != KindComment {
		t.Fatalf("python comment got %v", k)
	}

	st := Tokenize(`SELECT id FROM runs -- latest`, "sql")
	if k, _ := findKind(st, "SELECT"); k != KindKeyword {
		t.Fatalf("sql SELECT got %v", k)
	}
	if k, _ := findKind(st, "-- latest"); k != KindComment {
		t.Fatalf("sql comment got %v", k)
	}

	if k := Tokenize("@@ -1,3 +1,4 @@", "diff")[0].Kind; k != KindDiffHunk {
		t.Fatalf("diff hunk got %v", k)
	}
	if k := Tokenize("+added", "patch")[0].Kind; k != KindDiffAdd {
		t.Fatalf("diff add got %v", k)
	}
	if k := Tokenize("-removed", "diff")[0].Kind; k != KindDiffDel {
		t.Fatalf("diff del got %v", k)
	}
	if k := Tokenize("+++ b/x.go", "diff")[0].Kind; k != KindPlain {
		t.Fatalf("diff header +++ should be plain, got %v", k)
	}
}

func TestPerLanguageKeywordIsolation(t *testing.T) {
	cases := []struct {
		lang      string
		line      string
		mustPlain []string
		mustKey   []string
	}{
		{
			lang:      "go",
			line:      `func process(order, group, table, def, elif, fn, mut int) { defer close(c) }`,
			mustPlain: []string{"order", "group", "table", "def", "elif", "fn", "mut"},
			mustKey:   []string{"func", "defer"},
		},
		{
			lang:      "python",
			line:      `def run(func, chan, defer, table, true, false, null): return None`,
			mustPlain: []string{"func", "chan", "defer", "table", "true", "false", "null"},
			mustKey:   []string{"def", "return", "None"},
		},
		{
			lang:      "rust",
			line:      `fn run(def: i32, elif: i32, func: i32, defer: i32, order: i32, nil: i32) { let mut x = 1; }`,
			mustPlain: []string{"def", "elif", "func", "defer", "order", "nil"},
			mustKey:   []string{"fn", "let", "mut"},
		},
		{
			lang:      "js",
			line:      `const interface = type + readonly + func + def;`,
			mustPlain: []string{"interface", "type", "readonly", "func", "def"},
			mustKey:   []string{"const"},
		},
		{
			lang:      "ts",
			line:      `export interface Order { readonly table: string; func: number }`,
			mustPlain: []string{"table", "func"},
			mustKey:   []string{"export", "interface", "readonly"},
		},
		{
			lang:      "sql",
			line:      `SELECT id FROM orders GROUP BY kind ORDER BY id`,
			mustPlain: []string{"id", "orders", "kind"},
			mustKey:   []string{"SELECT", "FROM", "GROUP", "BY", "ORDER"},
		},
		{
			lang:      "c",
			line:      `static int class = template + func + def;`,
			mustPlain: []string{"class", "template", "func", "def"},
			mustKey:   []string{"static"},
		},
		{
			lang:      "cpp",
			line:      `template <typename T> class Box { constexpr int func = 0; };`,
			mustPlain: []string{"func"},
			mustKey:   []string{"template", "typename", "class", "constexpr"},
		},
		{
			lang:      "java",
			line:      `public record Item(int defer, String fn) {}`,
			mustPlain: []string{"defer", "fn"},
			mustKey:   []string{"public", "record"},
		},
		{
			lang:      "proto",
			line:      `message Order { repeated string func = 1; }`,
			mustPlain: []string{"func"},
			mustKey:   []string{"message", "repeated"},
		},
		{
			lang:      "sh",
			line:      `if true; then local func=1; fi`,
			mustPlain: []string{"func"},
			mustKey:   []string{"if", "true", "then", "local", "fi"},
		},
		{
			lang:      "unknown-lang",
			line:      `func def SELECT class`,
			mustPlain: []string{"func def SELECT class"},
		},
	}

	for _, tc := range cases {
		toks := Tokenize(tc.line, tc.lang)
		if concatTokens(toks) != tc.line {
			t.Errorf("[%s] round-trip mismatch: %q != %q", tc.lang, concatTokens(toks), tc.line)
		}
		for _, w := range tc.mustPlain {
			k, ok := findExactKind(toks, w)
			if !ok || k != KindPlain {
				t.Errorf("[%s] expected %q to be KindPlain, got %v (found=%v) in %+v", tc.lang, w, k, ok, toks)
			}
		}
		for _, w := range tc.mustKey {
			k, ok := findExactKind(toks, w)
			if !ok || k != KindKeyword {
				t.Errorf("[%s] expected %q to be KindKeyword, got %v (found=%v) in %+v", tc.lang, w, k, ok, toks)
			}
		}
	}
}

func TestMultiLineBlockComments(t *testing.T) {
	for _, lang := range []string{"go", "c", "cpp", "js", "ts", "java", "css", "proto", "jsonc"} {
		lines := []string{
			`/* line one`,
			``,
			`   line two with func return`,
			`   end */ 42`,
		}
		toks := TokenizeLines(lines, lang)
		if k, _ := findKind(toks[0], "/* line one"); k != KindComment {
			t.Errorf("[%s] line 0 expected comment, got %v", lang, k)
		}
		if toks[1] != nil {
			t.Errorf("[%s] empty line expected nil tokens, got %+v", lang, toks[1])
		}
		if k, _ := findKind(toks[2], "func"); k != KindComment {
			t.Errorf("[%s] line 2 inside block comment (after blank line) expected comment, got %v", lang, k)
		}
		if k, _ := findKind(toks[3], "end */"); k != KindComment {
			t.Errorf("[%s] line 3 comment close expected comment, got %v", lang, k)
		}
		if k, _ := findExactKind(toks[3], "42"); k != KindNumber {
			t.Errorf("[%s] line 3 trailing number expected KindNumber, got %v", lang, k)
		}
	}
}

func TestRustNestedCommentsRawStringsAndLifetimes(t *testing.T) {
	// Nested block comments.
	lines := []string{
		`/* outer /* inner`,
		`   still inner */ still outer fn`,
		`   close outer */ fn main() {}`,
	}
	toks := TokenizeLines(lines, "rust")
	if k, _ := findKind(toks[1], "still outer fn"); k != KindComment {
		t.Fatalf("expected outer Rust comment to remain open, got %+v", toks[1])
	}
	if k, _ := findKind(toks[2], "close outer */"); k != KindComment {
		t.Fatalf("expected close outer comment, got %+v", toks[2])
	}
	if k, _ := findExactKind(toks[2], "fn"); k != KindKeyword {
		t.Fatalf("expected fn keyword after nested comment close, got %+v", toks[2])
	}

	// Raw string r##"..."## across lines (ignores single "# and backslash).
	rawLines := []string{
		`let s = r##"first "# line \`,
		`second " line`,
		`third"##; let x = 9;`,
	}
	rt := TokenizeLines(rawLines, "rs")
	for i, l := range rawLines {
		if concatTokens(rt[i]) != l {
			t.Fatalf("raw line %d round-trip mismatch: %q", i, concatTokens(rt[i]))
		}
	}
	if k, _ := findKind(rt[0], `r##"first`); k != KindString {
		t.Fatalf("expected Rust raw string open, got %+v", rt[0])
	}
	if k, _ := findKind(rt[1], `second " line`); k != KindString {
		t.Fatalf("expected Rust raw string middle, got %+v", rt[1])
	}
	if k, _ := findKind(rt[2], `third"##`); k != KindString {
		t.Fatalf("expected Rust raw string close, got %+v", rt[2])
	}
	if k, _ := findExactKind(rt[2], "let"); k != KindKeyword {
		t.Fatalf("expected let after raw string, got %+v", rt[2])
	}

	// Lifetimes must not be lexed as unclosed char strings.
	lt := Tokenize(`fn pick<'a>(x: &'a str, c: 'z') -> &'a str`, "rust")
	if k, _ := findExactKind(lt, "'a"); k != KindType {
		t.Fatalf("expected Rust lifetime 'a as KindType, got %v in %+v", k, lt)
	}
	if k, _ := findExactKind(lt, "'z'"); k != KindString {
		t.Fatalf("expected Rust char literal 'z' as KindString, got %v in %+v", k, lt)
	}
	if k, _ := findExactKind(lt, "str"); k != KindType {
		t.Fatalf("expected str type after lifetime, got %v in %+v", k, lt)
	}
}

func TestGoRawStringsAndJSTemplateStrings(t *testing.T) {
	// Go raw backtick string does not escape backslashes.
	goLines := []string{
		"s := `line1",
		"func fake() {} \\` + return",
	}
	gt := TokenizeLines(goLines, "go")
	if k, _ := findKind(gt[0], "`line1"); k != KindString {
		t.Fatalf("go raw string start: %+v", gt[0])
	}
	if k, _ := findKind(gt[1], "func fake() {} \\`"); k != KindString {
		t.Fatalf("go raw string should end at backtick after backslash: %+v", gt[1])
	}
	if k, _ := findExactKind(gt[1], "return"); k != KindKeyword {
		t.Fatalf("go keyword after raw string close: %+v", gt[1])
	}

	// JS/TS template string escapes \` and spans lines.
	for _, lang := range []string{"js", "ts", "tsx", "jsx"} {
		jsLines := []string{
			"const s = `hello \\` still",
			"const inside",
			"done` + 7;",
		}
		jt := TokenizeLines(jsLines, lang)
		if k, _ := findKind(jt[0], "`hello"); k != KindString {
			t.Errorf("[%s] line 0 expected template string: %+v", lang, jt[0])
		}
		if k, _ := findKind(jt[1], "const inside"); k != KindString {
			t.Errorf("[%s] line 1 expected continued template string: %+v", lang, jt[1])
		}
		if k, _ := findKind(jt[2], "done`"); k != KindString {
			t.Errorf("[%s] line 2 expected closing template string: %+v", lang, jt[2])
		}
		if k, _ := findExactKind(jt[2], "7"); k != KindNumber {
			t.Errorf("[%s] line 2 expected trailing number: %+v", lang, jt[2])
		}
	}
}

func TestPythonTripleQuotedStrings(t *testing.T) {
	lines := []string{
		`doc = f"""first \"\"\" line`,
		`def not_a_keyword():`,
		`end""" + '''single`,
		`next''' + ""`,
		`return 1`,
	}
	toks := TokenizeLines(lines, "python")
	for i, l := range lines {
		if concatTokens(toks[i]) != l {
			t.Fatalf("line %d round-trip mismatch: %q", i, concatTokens(toks[i]))
		}
	}
	if k, _ := findKind(toks[1], "def not_a_keyword"); k != KindString {
		t.Fatalf("expected triple-double continuation string, got %+v", toks[1])
	}
	if k, _ := findKind(toks[2], "'''single"); k != KindString {
		t.Fatalf("expected triple-single start string, got %+v", toks[2])
	}
	if k, _ := findKind(toks[3], "next'''"); k != KindString {
		t.Fatalf("expected triple-single close string, got %+v", toks[3])
	}
	if k, _ := findExactKind(toks[4], "return"); k != KindKeyword {
		t.Fatalf("expected empty \"\" not to open triple string; return got %+v", toks[4])
	}
}

func TestHTMLMultilineCommentsAndTags(t *testing.T) {
	lines := []string{
		`<!-- comment start`,
		`<div class="ignored">`,
		`comment end --> <a href="https://example.com">link</a>`,
	}
	toks := TokenizeLines(lines, "html")
	for i, l := range lines {
		if concatTokens(toks[i]) != l {
			t.Fatalf("line %d round-trip mismatch: %q", i, concatTokens(toks[i]))
		}
	}
	if k, _ := findKind(toks[1], "div"); k != KindComment {
		t.Fatalf("expected HTML comment continuation, got %+v", toks[1])
	}
	if k, _ := findExactKind(toks[2], "a"); k != KindKeyword {
		t.Fatalf("expected HTML tag keyword 'a', got %+v", toks[2])
	}
	if k, _ := findExactKind(toks[2], "href"); k != KindKey {
		t.Fatalf("expected HTML attr key 'href', got %+v", toks[2])
	}
	if k, _ := findExactKind(toks[2], `"https://example.com"`); k != KindString {
		t.Fatalf("expected HTML attr value string, got %+v", toks[2])
	}
}

func TestOtherSpecializedLanguages(t *testing.T) {
	// CSS
	css := Tokenize(`  color: #4ade9a; padding: 12px !important;`, "css")
	if k, _ := findExactKind(css, "color"); k != KindKey {
		t.Fatalf("css property color got %v", k)
	}
	if k, _ := findExactKind(css, "#4ade9a"); k != KindNumber {
		t.Fatalf("css hex got %v", k)
	}
	if k, _ := findExactKind(css, "12px"); k != KindNumber {
		t.Fatalf("css unit got %v", k)
	}
	if k, _ := findExactKind(css, "!important"); k != KindKeyword {
		t.Fatalf("css !important got %v", k)
	}

	// Dockerfile
	df := Tokenize(`FROM golang:1.26 AS builder`, "dockerfile")
	if k, _ := findExactKind(df, "FROM"); k != KindKeyword {
		t.Fatalf("dockerfile FROM got %v", k)
	}
	if k, _ := findExactKind(df, "AS"); k != KindKeyword {
		t.Fatalf("dockerfile AS got %v", k)
	}

	// Makefile
	mkPhony := Tokenize(`.PHONY: build test`, "makefile")
	if k, _ := findExactKind(mkPhony, ".PHONY"); k != KindKey {
		t.Fatalf("makefile .PHONY got %v in %+v", k, mkPhony)
	}
	mkVar := Tokenize(`GO := go # toolchain`, "makefile")
	if k, _ := findExactKind(mkVar, "GO"); k != KindKey {
		t.Fatalf("makefile var got %v", k)
	}
	mkRec := Tokenize("\t$(GO) test ./...", "makefile")
	if k, _ := findExactKind(mkRec, "$(GO)"); k != KindType {
		t.Fatalf("makefile var ref got %v", k)
	}

	// Markdown fenced code across lines
	md := TokenizeLines([]string{"# Title", "```go", "code", "```", "use `fmt`"}, "markdown")
	if md[0][0].Kind != KindKeyword {
		t.Fatalf("md heading got %+v", md[0])
	}
	if md[2][0].Kind != KindString {
		t.Fatalf("md fenced body got %+v", md[2])
	}
	if k, _ := findExactKind(md[4], "`fmt`"); k != KindString {
		t.Fatalf("md inline code got %v", k)
	}
}

func TestRegistryForPath(t *testing.T) {
	reg := DefaultRegistry()
	paths := []string{
		"Dockerfile",
		"deploy/Dockerfile.prod",
		"Makefile",
		"build/GNUmakefile",
		"main.go",
		"app.ts",
		"view.tsx",
		"index.js",
		"comp.jsx",
		"mod.mjs",
		"script.py",
		"lib.rs",
		"run.sh",
		"env.bash",
		"rc.zsh",
		"cfg.json",
		"tsconfig.jsonc",
		"ci.yaml",
		"ci.yml",
		"Cargo.toml",
		"schema.sql",
		"core.c",
		"core.h",
		"engine.cc",
		"engine.cpp",
		"engine.hpp",
		"Main.java",
		"index.html",
		"legacy.htm",
		"pom.xml",
		"site.css",
		"theme.scss",
		"README.md",
		"notes.markdown",
		"change.diff",
		"fix.patch",
		"api.proto",
	}
	for _, p := range paths {
		if h := reg.ForPath(p); h == nil {
			t.Errorf("expected ForPath(%q) to match a highlighter", p)
		}
	}
	if h := reg.ForPath("notes.unknownext"); h != nil {
		t.Errorf("expected nil for unknown extension, got %T", h)
	}
	if h := reg.ForPath(""); h != nil {
		t.Errorf("expected nil for empty path, got %T", h)
	}
}

type customHighlighter struct{}

func (customHighlighter) Supports(lang string) bool {
	return normalizeLang(lang) == "zig"
}

func (customHighlighter) TokenizeLine(line string, prev LexState) ([]Token, LexState) {
	if strings.HasPrefix(line, "pub ") {
		return []Token{{Text: "pub", Kind: KindKeyword}, {Text: line[3:], Kind: KindPlain}}, prev + 1
	}
	return []Token{{Text: line, Kind: KindPlain}}, prev + 1
}

func TestCustomHighlighterRegistration(t *testing.T) {
	reg := NewRegistry()
	if reg.ForLang("zig") != nil {
		t.Fatal("empty registry should not match zig")
	}
	reg.Register([]string{"zig", ".zon"}, customHighlighter{})
	h := reg.ForLang("ZIG")
	if h == nil || !h.Supports("zig") {
		t.Fatal("expected registered custom highlighter for ZIG")
	}
	if reg.ForPath("src/main.zig") == nil {
		t.Fatal("expected ForPath to resolve custom .zig extension")
	}
	if reg.ForPath("build.zon") == nil {
		t.Fatal("expected ForPath to resolve registered .zon extension")
	}
	toks, next := h.TokenizeLine("pub fn main() void {}", 0)
	if len(toks) != 2 || toks[0].Kind != KindKeyword || next != 1 {
		t.Fatalf("unexpected custom tokenize result: %+v next=%d", toks, next)
	}
}

func TestPaintLineRoundTrip(t *testing.T) {
	pool := text.NewGraphemePool()
	buf := buffer.New(40, 2, pool)
	th := theme.Default(false)
	n := PaintLine(buf, 0, 0, 40, `return 42 // 注释`, "go", th)
	if n == 0 {
		t.Fatal("expected non-zero columns painted")
	}
	line := strings.TrimRight(buf.PlainLines()[0], " ")
	if line != `return 42 // 注释` {
		t.Fatalf("got %q", line)
	}
}
