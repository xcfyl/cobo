package syntax

// registerBuiltinLanguages registers 20 independent per-language grammars
// with isolated keyword and type sets (no shared global bag-of-words map).
func registerBuiltinLanguages(r *Registry) {
	// 1. Go
	r.Register([]string{"go", "golang"}, &langSpec{
		aliases:      wordSet("go", "golang"),
		slashComment: true,
		blockComment: true,
		doubleQuote:  true,
		singleQuote:  true,
		rawBacktick:  true,
		keywords: wordSet(
			"break", "case", "chan", "const", "continue", "default", "defer", "else",
			"fallthrough", "for", "func", "go", "goto", "if", "import", "interface",
			"map", "package", "range", "return", "select", "struct", "switch", "type", "var",
			"true", "false", "iota", "nil",
		),
		types: wordSet(
			"any", "bool", "byte", "comparable", "complex64", "complex128", "error",
			"float32", "float64", "int", "int8", "int16", "int32", "int64",
			"rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
		),
	})

	// 2. TypeScript / TSX
	r.Register([]string{"ts", "typescript", "tsx", "mts", "cts"}, &langSpec{
		aliases:          wordSet("ts", "typescript", "tsx", "mts", "cts"),
		slashComment:     true,
		blockComment:     true,
		doubleQuote:      true,
		singleQuote:      true,
		templateBacktick: true,
		keywords: wordSet(
			"abstract", "as", "asserts", "async", "await", "break", "case", "catch",
			"class", "const", "continue", "debugger", "declare", "default", "delete", "do",
			"else", "enum", "export", "extends", "false", "finally", "for", "from",
			"function", "get", "if", "implements", "import", "in", "infer", "instanceof",
			"interface", "is", "keyof", "let", "module", "namespace", "new", "null", "of",
			"override", "private", "protected", "public", "readonly", "return", "satisfies",
			"set", "static", "super", "switch", "this", "throw", "true", "try", "type",
			"typeof", "undefined", "unique", "var", "void", "while", "with", "yield",
		),
		types: wordSet(
			"any", "bigint", "boolean", "never", "number", "object", "string", "symbol", "unknown",
			"Array", "Awaited", "Date", "Error", "Exclude", "Extract", "Map", "NonNullable",
			"Omit", "Partial", "Pick", "Promise", "Readonly", "Record", "RegExp", "Required",
			"ReturnType", "Set", "WeakMap", "WeakSet",
		),
	})

	// 3. JavaScript / JSX
	r.Register([]string{"js", "javascript", "jsx", "mjs", "cjs"}, &langSpec{
		aliases:          wordSet("js", "javascript", "jsx", "mjs", "cjs"),
		slashComment:     true,
		blockComment:     true,
		doubleQuote:      true,
		singleQuote:      true,
		templateBacktick: true,
		keywords: wordSet(
			"as", "async", "await", "break", "case", "catch", "class", "const", "continue",
			"debugger", "default", "delete", "do", "else", "export", "extends", "false",
			"finally", "for", "from", "function", "get", "if", "import", "in", "instanceof",
			"let", "new", "null", "of", "return", "set", "static", "super", "switch",
			"this", "throw", "true", "try", "typeof", "undefined", "var", "void", "while",
			"with", "yield",
		),
		types: wordSet(
			"Array", "BigInt", "Boolean", "Date", "Error", "Function", "Map", "Number",
			"Object", "Promise", "Proxy", "Reflect", "RegExp", "Set", "String", "Symbol",
			"WeakMap", "WeakSet",
		),
	})

	// 4. Python
	r.Register([]string{"py", "python", "python3", "pyi"}, &langSpec{
		aliases:            wordSet("py", "python", "python3", "pyi"),
		hashComment:        true,
		doubleQuote:        true,
		singleQuote:        true,
		tripleDouble:       true,
		tripleSingle:       true,
		pythonStringPrefix: true,
		atAnnotation:       true,
		keywords: wordSet(
			"False", "None", "True", "and", "as", "assert", "async", "await", "break",
			"case", "class", "continue", "def", "del", "elif", "else", "except", "finally",
			"for", "from", "global", "if", "import", "in", "is", "lambda", "match",
			"nonlocal", "not", "or", "pass", "raise", "return", "try", "while", "with", "yield",
		),
		types: wordSet(
			"bool", "bytearray", "bytes", "complex", "dict", "float", "frozenset", "int",
			"list", "memoryview", "object", "range", "set", "slice", "str", "tuple", "type",
			"Any", "Callable", "Dict", "Iterable", "Iterator", "List", "Mapping", "Optional",
			"Sequence", "Set", "Tuple", "Union",
		),
	})

	// 5. Rust
	r.Register([]string{"rs", "rust"}, &langSpec{
		aliases:            wordSet("rs", "rust"),
		slashComment:       true,
		blockComment:       true,
		nestedBlockComment: true,
		doubleQuote:        true,
		rustRawString:      true,
		rustCharOrLifetime: true,
		keywords: wordSet(
			"as", "async", "await", "break", "const", "continue", "crate", "dyn", "else",
			"enum", "extern", "false", "fn", "for", "if", "impl", "in", "let", "loop",
			"macro_rules", "match", "mod", "move", "mut", "pub", "ref", "return", "self",
			"Self", "static", "struct", "super", "trait", "true", "type", "unsafe", "use",
			"where", "while", "yield",
		),
		types: wordSet(
			"bool", "char", "f32", "f64", "i8", "i16", "i32", "i64", "i128", "isize",
			"str", "u8", "u16", "u32", "u64", "u128", "usize",
			"Arc", "BTreeMap", "BTreeSet", "Box", "Cow", "Err", "HashMap", "HashSet",
			"None", "Ok", "Option", "Pin", "Rc", "Result", "Some", "String", "Vec",
		),
	})

	// 6. Shell (sh / bash / zsh)
	r.Register([]string{"sh", "bash", "zsh", "shell"}, &langSpec{
		aliases:        wordSet("sh", "bash", "zsh", "shell"),
		hashComment:    true,
		doubleQuote:    true,
		singleQuote:    true,
		inlineBacktick: true,
		shellVars:      true,
		keywords: wordSet(
			"break", "case", "continue", "coproc", "declare", "do", "done", "elif", "else",
			"esac", "eval", "exec", "exit", "export", "false", "fi", "for", "function",
			"if", "in", "local", "readonly", "return", "select", "set", "shift", "source",
			"then", "time", "trap", "true", "typeset", "unset", "until", "while",
		),
		types: wordSet(),
	})

	// 7. JSON / JSONC (separate strict JSON and comment-enabled JSONC specs)
	r.Register([]string{"json"}, &langSpec{
		aliases:        wordSet("json"),
		doubleQuote:    true,
		jsonKeys:       true,
		numberDashSign: true,
		keywords:       wordSet("true", "false", "null"),
		types:          wordSet(),
	})
	r.Register([]string{"jsonc"}, &langSpec{
		aliases:        wordSet("jsonc"),
		slashComment:   true,
		blockComment:   true,
		doubleQuote:    true,
		jsonKeys:       true,
		numberDashSign: true,
		keywords:       wordSet("true", "false", "null"),
		types:          wordSet(),
	})

	// 8. YAML
	r.Register([]string{"yaml", "yml"}, &yamlHighlighter{
		keywords: wordSet("true", "false", "null", "yes", "no", "on", "off"),
	})

	// 9. TOML
	r.Register([]string{"toml"}, &tomlHighlighter{
		keywords: wordSet("true", "false", "inf", "nan"),
	})

	// 10. SQL
	r.Register([]string{"sql", "postgres", "postgresql", "sqlite", "mysql"}, &langSpec{
		aliases:         wordSet("sql", "postgres", "postgresql", "sqlite", "mysql"),
		caseInsensitive: true,
		dashComment:     true,
		blockComment:    true,
		singleQuote:     true,
		doubleQuote:     true,
		sqlSingleEscape: true,
		keywords: wordSet(
			"all", "alter", "analyze", "and", "as", "asc", "begin", "between", "by",
			"case", "cast", "check", "commit", "conflict", "constraint", "create", "cross",
			"database", "default", "delete", "desc", "distinct", "do", "drop", "else",
			"end", "except", "exists", "explain", "false", "fetch", "first", "foreign",
			"from", "full", "function", "grant", "group", "having", "if", "ilike", "in",
			"index", "inner", "insert", "intersect", "into", "is", "join", "key", "last",
			"left", "like", "limit", "natural", "next", "not", "nothing", "null", "nulls",
			"offset", "on", "only", "or", "order", "outer", "over", "partition", "primary",
			"procedure", "recursive", "references", "replace", "returning", "revoke", "right",
			"rollback", "rows", "schema", "select", "set", "table", "then", "transaction",
			"trigger", "true", "truncate", "union", "unique", "update", "using", "values",
			"view", "when", "where", "window", "with",
		),
		types: wordSet(
			"array", "bigint", "bigserial", "binary", "blob", "bool", "boolean", "bytea",
			"char", "character", "date", "decimal", "double", "float", "int", "integer",
			"interval", "json", "jsonb", "numeric", "precision", "real", "serial", "smallint",
			"text", "time", "timestamp", "timestamptz", "tinyint", "uuid", "varbinary",
			"varchar", "xml",
		),
	})

	// 11. C
	r.Register([]string{"c", "h"}, &langSpec{
		aliases:       wordSet("c", "h"),
		slashComment:  true,
		blockComment:  true,
		doubleQuote:   true,
		singleQuote:   true,
		cPreprocessor: true,
		keywords: wordSet(
			"auto", "break", "case", "const", "continue", "default", "do", "else", "enum",
			"extern", "false", "for", "goto", "if", "inline", "NULL", "nullptr", "register",
			"restrict", "return", "sizeof", "static", "struct", "switch", "true", "typedef",
			"union", "volatile", "while", "_Alignas", "_Alignof", "_Atomic", "_Generic",
			"_Noreturn", "_Static_assert", "_Thread_local",
		),
		types: wordSet(
			"bool", "char", "double", "FILE", "float", "int", "int8_t", "int16_t", "int32_t",
			"int64_t", "intptr_t", "long", "ptrdiff_t", "short", "signed", "size_t", "ssize_t",
			"uint8_t", "uint16_t", "uint32_t", "uint64_t", "uintptr_t", "unsigned", "void",
			"_Bool", "_Complex", "_Imaginary",
		),
	})

	// 12. C++
	r.Register([]string{"cpp", "c++", "cc", "cxx", "hpp", "hxx", "hh"}, &langSpec{
		aliases:       wordSet("cpp", "c++", "cc", "cxx", "hpp", "hxx", "hh"),
		slashComment:  true,
		blockComment:  true,
		doubleQuote:   true,
		singleQuote:   true,
		cPreprocessor: true,
		keywords: wordSet(
			"alignas", "alignof", "and", "asm", "auto", "break", "case", "catch", "class",
			"co_await", "co_return", "co_yield", "concept", "const", "const_cast", "consteval",
			"constexpr", "constinit", "continue", "decltype", "default", "delete", "do",
			"dynamic_cast", "else", "enum", "explicit", "export", "extern", "false", "final",
			"for", "friend", "goto", "if", "inline", "mutable", "namespace", "new", "noexcept",
			"not", "nullptr", "operator", "or", "override", "private", "protected", "public",
			"register", "reinterpret_cast", "requires", "return", "sizeof", "static",
			"static_assert", "static_cast", "struct", "switch", "template", "this",
			"thread_local", "throw", "true", "try", "typedef", "typeid", "typename", "union",
			"using", "virtual", "volatile", "while",
		),
		types: wordSet(
			"array", "bool", "char", "char8_t", "char16_t", "char32_t", "double", "expected",
			"float", "int", "int8_t", "int16_t", "int32_t", "int64_t", "long", "map", "optional",
			"pair", "ptrdiff_t", "set", "shared_ptr", "short", "signed", "size_t", "span",
			"ssize_t", "string", "string_view", "tuple", "uint8_t", "uint16_t", "uint32_t",
			"uint64_t", "unique_ptr", "unordered_map", "unordered_set", "unsigned", "variant",
			"vector", "void", "wchar_t", "weak_ptr",
		),
	})

	// 13. Java
	r.Register([]string{"java"}, &langSpec{
		aliases:      wordSet("java"),
		slashComment: true,
		blockComment: true,
		doubleQuote:  true,
		singleQuote:  true,
		tripleDouble: true,
		atAnnotation: true,
		keywords: wordSet(
			"abstract", "assert", "break", "case", "catch", "class", "const", "continue",
			"default", "do", "else", "enum", "extends", "false", "final", "finally", "for",
			"goto", "if", "implements", "import", "instanceof", "interface", "native", "new",
			"null", "package", "permits", "private", "protected", "public", "record", "return",
			"sealed", "static", "strictfp", "super", "switch", "synchronized", "this", "throw",
			"throws", "transient", "true", "try", "var", "void", "volatile", "while", "yield",
		),
		types: wordSet(
			"boolean", "byte", "char", "double", "float", "int", "long", "short",
			"Boolean", "Byte", "Character", "Class", "Double", "Enum", "Exception", "Float",
			"Integer", "Iterable", "List", "Long", "Map", "Number", "Object", "Optional",
			"RuntimeException", "Set", "Short", "Stream", "String", "StringBuilder", "Thread",
			"Throwable", "Void",
		),
	})

	// 14. HTML / XML
	r.Register([]string{"html", "htm", "xhtml", "xml", "svg"}, &htmlHighlighter{
		aliases: wordSet("html", "htm", "xhtml", "xml", "svg"),
	})

	// 15. CSS / SCSS
	r.Register([]string{"css"}, &cssHighlighter{
		aliases: wordSet("css"),
		keywords: wordSet(
			"and", "auto", "block", "bold", "flex", "from", "grid", "hidden", "inherit",
			"initial", "inline", "italic", "none", "normal", "not", "only", "relative",
			"absolute", "fixed", "sticky", "revert", "solid", "to", "transparent", "unset",
		),
	})
	r.Register([]string{"scss", "less"}, &cssHighlighter{
		aliases:      wordSet("scss", "less"),
		slashComment: true,
		keywords: wordSet(
			"and", "auto", "block", "bold", "flex", "from", "grid", "hidden", "inherit",
			"initial", "inline", "italic", "none", "normal", "not", "only", "relative",
			"absolute", "fixed", "sticky", "revert", "solid", "to", "transparent", "unset",
			"through", "in", "true", "false", "null",
		),
	})

	// 16. Markdown
	r.Register([]string{"md", "markdown"}, markdownHighlighter{})

	// 17. Diff / Patch
	r.Register([]string{"diff", "patch"}, diffHighlighter{})

	// 18. Dockerfile
	r.Register([]string{"dockerfile", "containerfile"}, &dockerfileHighlighter{
		instructions: wordSet(
			"ADD", "ARG", "CMD", "COPY", "ENTRYPOINT", "ENV", "EXPOSE", "FROM",
			"HEALTHCHECK", "LABEL", "MAINTAINER", "ONBUILD", "RUN", "SHELL",
			"STOPSIGNAL", "USER", "VOLUME", "WORKDIR",
		),
	})

	// 19. Makefile
	r.Register([]string{"makefile", "make", "mk", "gnumakefile"}, &makefileHighlighter{
		directives: wordSet(
			"define", "else", "endef", "endif", "export", "ifdef", "ifeq", "ifndef",
			"ifneq", "include", "-include", "override", "private", "sinclude", "unexport", "vpath",
		),
	})

	// 20. Protobuf
	r.Register([]string{"proto", "protobuf"}, &langSpec{
		aliases:      wordSet("proto", "protobuf"),
		slashComment: true,
		blockComment: true,
		doubleQuote:  true,
		singleQuote:  true,
		keywords: wordSet(
			"edition", "enum", "extend", "extensions", "false", "group", "import", "map",
			"max", "message", "oneof", "option", "optional", "package", "public", "repeated",
			"required", "reserved", "returns", "rpc", "service", "stream", "syntax", "to",
			"true", "weak",
		),
		types: wordSet(
			"bool", "bytes", "double", "fixed32", "fixed64", "float", "int32", "int64",
			"sfixed32", "sfixed64", "sint32", "sint64", "string", "uint32", "uint64",
			"Any", "Duration", "Empty", "FieldMask", "Struct", "Timestamp",
		),
	})
}
