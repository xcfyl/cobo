package toolrender

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

// ShellKind classifies a shell command into one of three semantic tiers for
// Chronicle Tape's Evidence Pyramid:
//   - ShellRecon: pure read-only inspection/exploration (Tier 2 — coalesces into WorkBeat)
//   - ShellVerify: build, test, lint, vet, typecheck (Tier 3 Evidence with Outcome Echo)
//   - ShellMutate: explicit write, side-effect, or unrecognized script (Tier 3 visible)
type ShellKind uint8

const (
	ShellMutate ShellKind = iota
	ShellRecon
	ShellVerify
)

// ShellInfo captures the deterministic semantic classification of a shell command.
type ShellInfo struct {
	Kind    ShellKind
	CoreCmd string // Scaffolding-stripped core command (no `cd &&`, `echo "== ... ==";`, `2>&1 | head`)
	Verb    string // "test" | "build" | "lint" | "recon" | "run"
}

// ClassifyShell analyzes a raw shell command string without executing anything,
// stripping common wrapper scaffolding (`cd <dir> &&`, divider `echo`, trailing
// `2>&1 | head/tail`) and classifying its semantic tier conservatively.
// Any unrecognized command or non-null file redirection defaults to ShellMutate
// so state-changing operations are never silently hidden inside a recon beat.
func ClassifyShell(raw string) ShellInfo {
	compact := compactShellScript(raw)
	if compact == "" {
		return ShellInfo{Kind: ShellMutate, Verb: "run"}
	}
	if hasUnsafeRedirection(compact) {
		return ShellInfo{Kind: ShellMutate, CoreCmd: stripScaffolding(compact), Verb: "run"}
	}

	segs := splitShellSegments(compact)
	if len(segs) == 0 {
		return ShellInfo{Kind: ShellMutate, CoreCmd: compact, Verb: "run"}
	}

	var (
		hasVerify  bool
		hasMutate  bool
		hasRecon   bool
		verifyCmd  string
		verifyVerb string
		reconCmd   string
		mutateCmd  string
	)

	for _, seg := range segs {
		s := strings.TrimSpace(seg)
		if s == "" {
			continue
		}
		if isScaffoldingSegment(s) {
			continue
		}
		cleaned := stripDisplayTail(s)
		if cleaned == "" {
			continue
		}
		kind, verb := classifyPipeline(cleaned)
		switch kind {
		case ShellMutate:
			hasMutate = true
			if mutateCmd == "" {
				mutateCmd = cleaned
			}
		case ShellVerify:
			hasVerify = true
			verifyCmd = cleaned
			verifyVerb = verb
		case ShellRecon:
			hasRecon = true
			reconCmd = cleaned
		}
	}

	switch {
	case hasMutate:
		core := mutateCmd
		if core == "" {
			core = stripScaffolding(compact)
		}
		return ShellInfo{Kind: ShellMutate, CoreCmd: core, Verb: "run"}
	case hasVerify:
		return ShellInfo{Kind: ShellVerify, CoreCmd: verifyCmd, Verb: verifyVerb}
	case hasRecon:
		return ShellInfo{Kind: ShellRecon, CoreCmd: reconCmd, Verb: "recon"}
	default:
		// Pure scaffolding (e.g., `cd foo` or `echo hi`) is read-only recon.
		return ShellInfo{Kind: ShellRecon, CoreCmd: stripScaffolding(compact), Verb: "recon"}
	}
}

// ClassifyCall returns the ShellInfo for command-category tool calls, or reports ok=false.
func (r *Registry) ClassifyCall(c CallInfo) (ShellInfo, bool) {
	if r.Lookup(c.Name).Category() != CatCommand {
		return ShellInfo{}, false
	}
	raw := strArg(c.Args, "command")
	if raw == "" {
		raw = (cmdRenderer{}).DescribeLocalized(c, i18n.EnUS)
	}
	return ClassifyShell(raw), true
}

// IsReconCall reports whether c belongs to Tier 2 read-only reconnaissance
// (file reads, searches, directory listings, todo meta-updates, or ShellRecon).
func (r *Registry) IsReconCall(c CallInfo) bool {
	if c.Name == "todo" {
		return true
	}
	switch r.Lookup(c.Name).Category() {
	case CatRead, CatSearch, CatList:
		return true
	case CatCommand:
		if info, ok := r.ClassifyCall(c); ok {
			return info.Kind == ShellRecon
		}
	}
	return false
}

// OutcomeEcho distills a concise, single-line human-readable outcome summary for
// Tier 3 evidence blocks (and any failed call) so users know what happened at a
// glance without opening raw logs.
func (r *Registry) OutcomeEcho(c CallInfo) string {
	loc := r.Locale()
	if c.Failed {
		if line := extractErrorLine(c.Result); line != "" {
			return line
		}
		return loc.T(i18n.KeyToolFailed)
	}

	switch r.Lookup(c.Name).Category() {
	case CatEdit:
		if c.Name == "edit_file" {
			if _, ok := c.Args["new"].(string); ok {
				d := diffview.Compute("", strArg(c.Args, "old"), strArg(c.Args, "new"), boolArg(c.Args, "create"))
				if d.Removed > 0 {
					return fmt.Sprintf("+%d -%d", d.Added, d.Removed)
				}
				return fmt.Sprintf("+%d", d.Added)
			}
		}
		return firstMeaningfulLine(c.Result)

	case CatCommand:
		info, _ := r.ClassifyCall(c)
		if info.Kind == ShellVerify {
			return extractVerifyOutcome(info.Verb, c.Result, loc)
		}
		return extractCommandOutcome(c.Result, loc)

	default:
		return ""
	}
}

func normalizeLineBreaks(s string) string {
	if strings.IndexByte(s, '\r') < 0 {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func extractVerifyOutcome(verb, result string, loc i18n.Bundle) string {
	norm := normalizeLineBreaks(result)
	lines := strings.Split(norm, "\n")
	if verb == "test" {
		okPkgs := 0
		failLine := ""
		passLine := ""
		for _, raw := range lines {
			t := strings.TrimSpace(raw)
			if t == "" {
				continue
			}
			if strings.HasPrefix(t, "FAIL") || strings.HasPrefix(t, "--- FAIL") {
				if failLine == "" {
					failLine = t
				}
			}
			if strings.HasPrefix(t, "ok  ") || strings.HasPrefix(t, "ok\t") {
				okPkgs++
			}
			if strings.Contains(t, "passed") || t == "PASS" {
				passLine = t
			}
		}
		if failLine != "" {
			return failLine
		}
		if okPkgs > 0 {
			return loc.T(i18n.KeyOutcomePkgsPassed, "n", okPkgs)
		}
		if passLine != "" {
			return passLine
		}
		if strings.TrimSpace(result) == "" {
			return loc.T(i18n.KeyOutcomeTestsPassed)
		}
	}
	if verb == "build" && strings.TrimSpace(result) == "" {
		return loc.T(i18n.KeyOutcomeBuildPassed)
	}
	if verb == "lint" && strings.TrimSpace(result) == "" {
		return loc.T(i18n.KeyOutcomeCheckPassed)
	}
	if tail := lastMeaningfulLine(lines); tail != "" {
		return tail
	}
	return loc.T(i18n.KeyOutcomeCheckPassed)
}

func extractCommandOutcome(result string, loc i18n.Bundle) string {
	norm := normalizeLineBreaks(result)
	lines := strings.Split(norm, "\n")
	nonEmpty := 0
	last := ""
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "@spill/") {
			continue
		}
		nonEmpty++
		last = t
	}
	if nonEmpty == 0 {
		return ""
	}
	if nonEmpty == 1 {
		return last
	}
	return fmt.Sprintf("%s (%s)", last, lineCountBadge(result, loc, i18n.KeyToolBadgeLine, i18n.KeyToolBadgeLines))
}

func extractErrorLine(result string) string {
	norm := normalizeLineBreaks(result)
	lines := strings.Split(norm, "\n")
	var fallback string
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "@spill/") {
			continue
		}
		if fallback == "" {
			fallback = t
		}
		low := strings.ToLower(t)
		if strings.Contains(low, "error:") ||
			strings.Contains(low, "panic:") ||
			strings.HasPrefix(t, "--- FAIL") ||
			strings.HasPrefix(t, "FAIL") ||
			strings.Contains(low, "permission denied") ||
			strings.Contains(low, "operation not permitted") ||
			strings.Contains(low, "no such file") ||
			strings.Contains(low, "not found") ||
			strings.Contains(low, "denied") ||
			strings.Contains(low, "failed") {
			return t
		}
	}
	return fallback
}

func firstMeaningfulLine(s string) string {
	for _, raw := range strings.Split(normalizeLineBreaks(s), "\n") {
		if t := strings.TrimSpace(raw); t != "" && !strings.HasPrefix(t, "@spill/") {
			return t
		}
	}
	return ""
}

func lastMeaningfulLine(lines []string) string {
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" && !strings.HasPrefix(t, "@spill/") {
			return t
		}
	}
	return ""
}

// --- Shell tokenizer & classifier internals (pure, zero-dependency) ---

func splitShellSegments(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	escaped := false
	parenDepth := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == '(' {
			parenDepth++
			cur.WriteByte(ch)
			continue
		}
		if ch == ')' && parenDepth > 0 {
			parenDepth--
			cur.WriteByte(ch)
			continue
		}
		if parenDepth == 0 {
			if ch == ';' || ch == '\n' {
				out = append(out, cur.String())
				cur.Reset()
				continue
			}
			if (ch == '&' || ch == '|') && i+1 < len(s) && s[i+1] == ch {
				out = append(out, cur.String())
				cur.Reset()
				i++
				continue
			}
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func splitPipes(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	escaped := false
	parenDepth := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == '(' {
			parenDepth++
		} else if ch == ')' && parenDepth > 0 {
			parenDepth--
		}
		if parenDepth == 0 && ch == '|' {
			out = append(out, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func hasUnsafeRedirection(s string) bool {
	var quote byte
	escaped := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == '>' {
			// Allow fd-duplication (`2>&1`, `1>&2`) and `/dev/null` sinks (`2>/dev/null`, `>/dev/null`).
			rest := s[i+1:]
			if strings.HasPrefix(rest, ">") {
				rest = rest[1:]
			}
			rest = strings.TrimSpace(rest)
			if strings.HasPrefix(rest, "&") || strings.HasPrefix(rest, "/dev/null") {
				continue
			}
			return true
		}
	}
	return false
}

func isScaffoldingSegment(s string) bool {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return true
	}
	first := fields[0]
	switch first {
	case "cd", "pushd", "popd", "export", "set", "unset", "true", "false":
		return true
	case "echo", "printf":
		// Pure banner/divider echos (`echo "== go.mod =="`, `echo "---"`, `echo`, `echo "exit: $?"`).
		if len(fields) == 1 {
			return true
		}
		rest := strings.TrimSpace(strings.TrimPrefix(s, first))
		unq := strings.Trim(rest, `"' `)
		if strings.HasPrefix(unq, "==") || strings.HasPrefix(unq, "---") ||
			strings.HasPrefix(unq, "exit:") || strings.HasPrefix(unq, "status:") {
			return true
		}
		// Echoing a captured variable after a read-only assignment.
		if strings.HasPrefix(unq, "$") && !strings.Contains(unq, " ") {
			return true
		}
		return false
	}
	// Pure env assignment without a command (`D=/tmp/foo`, `FOO=bar`), unless it has `$(...)`.
	if len(fields) == 1 && isEnvAssign(first) && !strings.Contains(first, "$(") {
		return true
	}
	return false
}

func isEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if !(isAlpha || (i > 0 && isDigit)) {
			return false
		}
	}
	return true
}

func stripDisplayTail(seg string) string {
	pipes := splitPipes(seg)
	// Trim trailing pure-display / pagination filters (`| head -20`, `| tail -40`, `| cat`, `| wc -l`).
	for len(pipes) > 1 {
		last := strings.TrimSpace(pipes[len(pipes)-1])
		if isDisplayFilter(last) {
			pipes = pipes[:len(pipes)-1]
			continue
		}
		break
	}
	out := strings.TrimSpace(strings.Join(pipes, " | "))
	// Strip harmless stderr/null redirections (`2>&1`, `2>/dev/null`, `>/dev/null`).
	for _, suf := range []string{" 2>&1", " 2>/dev/null", " >/dev/null"} {
		if strings.Contains(out, suf) {
			out = strings.TrimSpace(strings.ReplaceAll(out, suf, ""))
		}
	}
	return out
}

func isDisplayFilter(s string) bool {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return true
	}
	switch baseName(fields[0]) {
	case "head", "tail", "cat", "wc", "sort", "uniq", "cut", "tr", "nl", "column", "fold", "less", "more", "awk", "gawk", "mawk", "jq", "yq", "rev", "paste", "expand", "unexpand", "fmt":
		return true
	case "sed":
		for _, f := range fields[1:] {
			if f == "-i" || strings.HasPrefix(f, "-i") {
				return false
			}
		}
		return true
	}
	return false
}

func stripScaffolding(compact string) string {
	segs := splitShellSegments(compact)
	var kept []string
	for _, seg := range segs {
		s := strings.TrimSpace(seg)
		if s == "" || isScaffoldingSegment(s) {
			continue
		}
		if c := stripDisplayTail(s); c != "" {
			kept = append(kept, c)
		}
	}
	if len(kept) == 0 {
		return compact
	}
	return strings.Join(kept, " && ")
}

func classifyPipeline(pipeline string) (ShellKind, string) {
	// Unwrap `var=$(cmd)` capture assignments to inspect the inner command.
	if eq := strings.Index(pipeline, "=$("); eq > 0 && isEnvAssign(pipeline[:eq+1]) && strings.HasSuffix(pipeline, ")") {
		inner := strings.TrimSpace(pipeline[eq+3 : len(pipeline)-1])
		if inner != "" {
			return classifyPipeline(stripDisplayTail(inner))
		}
	}

	stages := splitPipes(pipeline)
	bestKind := ShellRecon
	bestVerb := "recon"
	for _, st := range stages {
		k, v := classifySingleCommand(strings.TrimSpace(st))
		if k == ShellMutate {
			return ShellMutate, "run"
		}
		if k == ShellVerify {
			bestKind = ShellVerify
			bestVerb = v
		}
	}
	return bestKind, bestVerb
}

func unwrapShellControlKeywords(cmd string) string {
	for {
		cmd = strings.TrimSpace(cmd)
		cmd = strings.TrimLeft(cmd, "({ ")
		cmd = strings.TrimRight(cmd, ")} ")
		cmd = strings.TrimSpace(cmd)
		if cmd == "" {
			return ""
		}
		fields := strings.Fields(cmd)
		if len(fields) == 0 {
			return ""
		}
		switch fields[0] {
		case "done", "fi", "else", "then", "do":
			if len(fields) == 1 {
				return ""
			}
			cmd = strings.TrimSpace(strings.TrimPrefix(cmd, fields[0]))
			continue
		case "if", "elif", "while", "until", "!":
			if len(fields) == 1 {
				return ""
			}
			cmd = strings.TrimSpace(strings.TrimPrefix(cmd, fields[0]))
			continue
		case "for":
			// Pure loop header `for f in a b c` is read-only control scaffolding;
			// the actual command in the `do <cmd>` segment will be classified separately.
			return ""
		}
		return cmd
	}
}

func classifySingleCommand(cmd string) (ShellKind, string) {
	cmd = unwrapShellControlKeywords(cmd)
	if cmd == "" {
		return ShellRecon, "recon"
	}
	fields := strings.Fields(cmd)
	// Skip leading inline env assignments (`CGO_ENABLED=0 go test ./...`).
	for len(fields) > 0 && isEnvAssign(fields[0]) {
		fields = fields[1:]
	}
	if len(fields) == 0 {
		return ShellRecon, "recon"
	}

	prog := baseName(fields[0])
	args := fields[1:]

	// Inspect the inner command executed by `xargs` (e.g. `find . | xargs wc -l` -> recon; `xargs rm` -> mutate).
	if prog == "xargs" {
		i := 0
		for i < len(args) && strings.HasPrefix(args[i], "-") {
			switch args[i] {
			case "-I", "-L", "-n", "-P", "-d", "-E", "-s":
				i += 2
			default:
				i++
			}
		}
		if i >= len(args) {
			return ShellRecon, "recon"
		}
		return classifySingleCommand(strings.Join(args[i:], " "))
	}

	// Explicit verify/build/test/lint commands.
	switch prog {
	case "go":
		if len(args) > 0 {
			switch args[0] {
			case "test":
				return ShellVerify, "test"
			case "build":
				return ShellVerify, "build"
			case "vet":
				return ShellVerify, "lint"
			case "version", "env", "list", "doc", "tool":
				return ShellRecon, "recon"
			case "mod":
				if len(args) > 1 && (args[1] == "graph" || args[1] == "why") {
					return ShellRecon, "recon"
				}
			}
		}
		return ShellMutate, "run"

	case "make":
		if len(args) == 0 {
			return ShellVerify, "build"
		}
		for _, a := range args {
			if strings.HasPrefix(a, "-") || strings.Contains(a, "=") {
				continue
			}
			switch a {
			case "test", "unit", "e2e", "check":
				return ShellVerify, "test"
			case "build", "all", "compile", "binary":
				return ShellVerify, "build"
			case "lint", "vet", "fmt-check":
				return ShellVerify, "lint"
			default:
				return ShellMutate, "run"
			}
		}
		return ShellVerify, "build"

	case "pytest", "vitest", "jest", "rspec", "phpunit":
		return ShellVerify, "test"

	case "golangci-lint", "eslint", "tsc", "mypy", "flake8", "shellcheck", "staticcheck":
		return ShellVerify, "lint"

	case "ruff":
		if len(args) > 0 && args[0] == "check" {
			return ShellVerify, "lint"
		}
		return ShellMutate, "run"

	case "cargo":
		if len(args) > 0 {
			switch args[0] {
			case "test":
				return ShellVerify, "test"
			case "build", "check":
				return ShellVerify, "build"
			case "clippy":
				return ShellVerify, "lint"
			case "metadata", "tree":
				return ShellRecon, "recon"
			}
		}
		return ShellMutate, "run"

	case "npm", "pnpm", "yarn", "bun":
		if len(args) > 0 {
			sub := args[0]
			if sub == "run" && len(args) > 1 {
				sub = args[1]
			}
			switch sub {
			case "test", "test:unit", "test:e2e":
				return ShellVerify, "test"
			case "build", "typecheck", "check":
				return ShellVerify, "build"
			case "lint":
				return ShellVerify, "lint"
			case "ls", "list", "outdated", "view", "info", "why", "-v", "--version":
				return ShellRecon, "recon"
			}
		}
		return ShellMutate, "run"

	case "pip", "pip3", "uv":
		if len(args) > 0 {
			switch args[0] {
			case "list", "show", "freeze", "check", "-V", "--version":
				return ShellRecon, "recon"
			}
		}
		return ShellMutate, "run"

	case "gh":
		if len(args) > 0 {
			switch args[0] {
			case "status", "--version":
				return ShellRecon, "recon"
			case "pr", "issue", "repo", "run", "release", "workflow", "secret", "variable", "auth":
				if len(args) > 1 {
					switch args[1] {
					case "view", "list", "diff", "checks", "status":
						return ShellRecon, "recon"
					}
				}
			}
		}
		return ShellMutate, "run"

	case "brew":
		if len(args) > 0 {
			switch args[0] {
			case "list", "ls", "info", "search", "outdated", "deps", "uses", "leaves", "config", "doctor", "--prefix", "--version", "--cellar", "--repository":
				return ShellRecon, "recon"
			case "tap":
				if len(args) == 1 {
					return ShellRecon, "recon"
				}
			case "services":
				if len(args) > 1 && (args[1] == "list" || args[1] == "info") {
					return ShellRecon, "recon"
				}
			}
		}
		return ShellMutate, "run"

	case "docker", "podman":
		if len(args) > 0 {
			switch args[0] {
			case "ps", "images", "logs", "inspect", "stats", "version", "info", "top", "port", "diff", "history":
				return ShellRecon, "recon"
			case "network", "volume":
				if len(args) > 1 && (args[1] == "ls" || args[1] == "inspect") {
					return ShellRecon, "recon"
				}
			}
		}
		return ShellMutate, "run"

	case "kubectl":
		if len(args) > 0 {
			switch args[0] {
			case "get", "describe", "logs", "explain", "version", "api-resources", "api-versions", "cluster-info", "top", "config":
				return ShellRecon, "recon"
			}
		}
		return ShellMutate, "run"

	case "defaults":
		if len(args) > 0 && (args[0] == "read" || args[0] == "domains") {
			return ShellRecon, "recon"
		}
		return ShellMutate, "run"

	case "launchctl":
		if len(args) > 0 && (args[0] == "list" || args[0] == "print") {
			return ShellRecon, "recon"
		}
		return ShellMutate, "run"

	case "plutil":
		for _, a := range args {
			if a == "-p" || a == "-lint" {
				return ShellRecon, "recon"
			}
		}
		return ShellMutate, "run"

	case "git":
		if len(args) > 0 {
			// Skip global git flags like `-C dir`, `--no-pager`.
			i := 0
			for i < len(args) && strings.HasPrefix(args[i], "-") {
				if args[i] == "-C" || args[i] == "-c" {
					i += 2
				} else {
					i++
				}
			}
			if i < len(args) {
				switch args[i] {
				case "status", "log", "diff", "show", "rev-parse", "rev-list", "ls-files", "ls-tree",
					"blame", "describe", "shortlog", "cat-file", "for-each-ref", "name-rev",
					"merge-base", "show-ref", "grep", "reflog", "count-objects", "check-ignore":
					return ShellRecon, "recon"
				case "worktree", "stash":
					if i+1 < len(args) && args[i+1] == "list" {
						return ShellRecon, "recon"
					}
				case "submodule":
					if i+1 < len(args) && args[i+1] == "status" {
						return ShellRecon, "recon"
					}
				case "config":
					for _, a := range args[i+1:] {
						if a == "--get" || a == "--get-all" || a == "--list" || a == "-l" {
							return ShellRecon, "recon"
						}
					}
				case "branch", "tag", "remote":
					// Safe only when read-only (no -d/-D/-m/-f/add/remove/set-url).
					for _, a := range args[i+1:] {
						if a == "-d" || a == "-D" || a == "-m" || a == "-M" || a == "-f" || a == "add" || a == "remove" || a == "set-url" {
							return ShellMutate, "run"
						}
					}
					return ShellRecon, "recon"
				}
			}
		}
		return ShellMutate, "run"

	case "sed":
		for _, a := range args {
			if a == "-i" || strings.HasPrefix(a, "-i") {
				return ShellMutate, "run"
			}
		}
		return ShellRecon, "recon"

	case "find":
		for _, a := range args {
			if a == "-delete" || a == "-exec" || a == "-execdir" || a == "-ok" {
				return ShellMutate, "run"
			}
		}
		return ShellRecon, "recon"

	case "ls", "ll", "la", "dir", "fd", "tree",
		"rg", "grep", "egrep", "fgrep", "ag", "ack",
		"cat", "head", "tail", "bat", "wc", "nl", "cut", "tr", "sort", "uniq", "diff", "comm", "cmp",
		"awk", "gawk", "mawk", "column", "fold", "rev", "paste", "join", "expand", "unexpand", "fmt",
		"which", "where", "type", "command", "stat", "file", "readlink", "realpath", "basename", "dirname",
		"pwd", "id", "whoami", "uname", "hostname", "date", "cal", "locale", "du", "df", "ps", "pgrep", "lsof",
		"sysctl", "sw_vers", "arch", "nproc", "lscpu", "free", "uptime", "vm_stat", "iostat",
		"env", "printenv", "echo", "printf", "jq", "yq", "strings", "nm", "otool", "ldd", "hexdump", "xxd", "od",
		"md5", "md5sum", "shasum", "sha256sum", "cksum", "seq", "expr", "bc", "test", "[", "[[",
		"man", "info", "apropos", "whatis", "dig", "nslookup", "host", "whois", "ifconfig", "netstat", "ss", "scutil", "mdls", "mdfind":
		return ShellRecon, "recon"

	case "node", "python", "python3", "rustc", "clang", "gcc", "swift":
		if len(args) == 1 && (args[0] == "-v" || args[0] == "-V" || args[0] == "--version") {
			return ShellRecon, "recon"
		}
		return ShellMutate, "run"
	}

	return ShellMutate, "run"
}

func baseName(s string) string {
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}
