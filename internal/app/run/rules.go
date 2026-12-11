package run

import (
	"encoding/json"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/xcfyl/cobo/internal/agent"
	"github.com/xcfyl/cobo/internal/app/model"
)

var (
	mcpQualifiedRe = regexp.MustCompile(`^mcp_([^_]+)_(.+)_[0-9a-f]{8}$`)
	extQualifiedRe = regexp.MustCompile(`^ext_([^_]+)_(.+)$`)
	ruleSanitizeRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)
)

func sanitizeRuleSegment(s string) string {
	s = ruleSanitizeRe.ReplaceAllString(strings.TrimSpace(s), "-")
	s = strings.ReplaceAll(s, "_", "-")
	return strings.Trim(s, "-")
}

func sanitizeRuleTool(s string) string {
	return strings.Trim(ruleSanitizeRe.ReplaceAllString(strings.TrimSpace(s), "_"), "_")
}

const (
	ScopeAllowOnce    = "allow_once"
	ScopeAllowSession = "allow_session"
	ScopeAllowAlways  = "allow_always"
	ScopeDeny         = "deny"
)

type ApprovalAnswer struct {
	Approve bool   `json:"approve"`
	Scope   string `json:"scope,omitempty"`
	Rule    string `json:"rule,omitempty"`
	Note    string `json:"note,omitempty"`
}

func NormalizeApprovalAnswer(ans ApprovalAnswer) (ApprovalAnswer, error) {
	ans.Scope = strings.TrimSpace(ans.Scope)
	ans.Rule = strings.TrimSpace(ans.Rule)
	ans.Note = strings.TrimSpace(ans.Note)
	if len(ans.Note) > 10000 {
		return ans, model.InputError("approval note is too long")
	}
	if len(ans.Rule) > 256 {
		return ans, model.InputError("approval rule is too long")
	}
	if ans.Scope == "" {
		if ans.Approve {
			ans.Scope = ScopeAllowOnce
		} else {
			ans.Scope = ScopeDeny
		}
	}
	switch ans.Scope {
	case ScopeAllowOnce, ScopeAllowSession, ScopeAllowAlways:
		ans.Approve = true
	case ScopeDeny:
		ans.Approve = false
	default:
		return ans, model.InputError("select a supported approval scope (allow_once, allow_session, allow_always, deny)")
	}
	return ans, nil
}

var shellLikePrograms = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true,
	"python": true, "python3": true, "node": true, "ruby": true, "perl": true, "env": true,
	"eval": true, "exec": true, "xargs": true, "sudo": true,
}

// SplitShellCommands splits a shell command string by top-level control operators
// (&&, ||, ;, |, newline) respecting single/double quotes and backslash escapes.
// Returns hasDynamic=true if command substitution ($(), backticks), subshells,
// process substitution, or redirections (> / >>) are detected so allow-rules stay
// conservative and never silently auto-approve unsafe compound expressions.
func SplitShellCommands(raw string) (segments [][]string, hasDynamic bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}
	var (
		curArgs []string
		tok     strings.Builder
		hasTok  bool
		inSing  bool
		inDoub  bool
		escaped bool
	)
	flushTok := func() {
		if hasTok {
			curArgs = append(curArgs, tok.String())
			tok.Reset()
			hasTok = false
		}
	}
	flushSeg := func() {
		flushTok()
		if len(curArgs) > 0 {
			// Skip leading KEY=VAL env assignments when checking the program name.
			start := 0
			for start < len(curArgs) && isEnvAssign(curArgs[start]) {
				start++
			}
			if start < len(curArgs) {
				segments = append(segments, curArgs[start:])
			}
			curArgs = nil
		}
	}

	for i := 0; i < len(s); i++ {
		c := s[i]
		if escaped {
			tok.WriteByte(c)
			hasTok = true
			escaped = false
			continue
		}
		if inSing {
			if c == '\'' {
				inSing = false
			} else {
				tok.WriteByte(c)
				hasTok = true
			}
			continue
		}
		if inDoub {
			switch c {
			case '\\':
				escaped = true
			case '"':
				inDoub = false
			case '`':
				hasDynamic = true
				tok.WriteByte(c)
				hasTok = true
			case '$':
				if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '{') {
					hasDynamic = true
				}
				tok.WriteByte(c)
				hasTok = true
			default:
				tok.WriteByte(c)
				hasTok = true
			}
			continue
		}
		switch c {
		case '\\':
			escaped = true
		case '\'':
			inSing = true
			hasTok = true
		case '"':
			inDoub = true
			hasTok = true
		case ' ', '\t', '\r':
			flushTok()
		case '\n', ';':
			flushSeg()
		case '&':
			if i+1 < len(s) && s[i+1] == '&' {
				i++
				flushSeg()
			} else {
				hasDynamic = true
				flushSeg()
			}
		case '|':
			if i+1 < len(s) && s[i+1] == '|' {
				i++
			}
			flushSeg()
		case '`', '(', ')':
			hasDynamic = true
			tok.WriteByte(c)
			hasTok = true
		case '$':
			if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '{') {
				hasDynamic = true
			}
			tok.WriteByte(c)
			hasTok = true
		case '>':
			hasDynamic = true
			flushTok()
		case '<':
			if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '<') {
				hasDynamic = true
			}
			flushTok()
		default:
			tok.WriteByte(c)
			hasTok = true
		}
	}
	if inSing || inDoub || escaped {
		hasDynamic = true
	}
	flushSeg()
	return segments, hasDynamic
}

func isEnvAssign(tok string) bool {
	eq := strings.IndexByte(tok, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := tok[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func suggestForTokens(tool string, tokens []string) string {
	if len(tokens) == 0 {
		return tool
	}
	prog := filepath.Base(strings.TrimSpace(tokens[0]))
	if prog == "" || prog == "." || prog == "/" || strings.ContainsAny(prog, " \t\n\r") {
		return tool
	}
	if shellLikePrograms[prog] {
		return tool
	}
	if len(tokens) > 1 {
		sub := strings.TrimSpace(tokens[1])
		if sub != "" && !strings.HasPrefix(sub, "-") && !strings.ContainsAny(sub, " \t\n\r/") {
			return tool + ":" + prog + " " + sub
		}
	}
	return tool + ":" + prog
}

// SuggestedRule derives a safe default rule string for remembering an approval
// decision (e.g. "edit_file", "shell:git status", or "start_terminal:go test").
// Compound or dynamic shell commands and shell/interpreter wrappers fall back to
// the bare tool name so approvals never silently generalize to arbitrary scripts.
func SuggestedRule(tool string, args json.RawMessage) string {
	if m := mcpQualifiedRe.FindStringSubmatch(tool); len(m) == 3 {
		return "mcp:" + m[1] + ":" + m[2]
	}
	if m := extQualifiedRe.FindStringSubmatch(tool); len(m) == 3 {
		return "ext:" + m[1] + ":" + m[2]
	}
	if tool == "shell" {
		var parsed struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(args, &parsed); err != nil {
			return tool
		}
		segs, dyn := SplitShellCommands(parsed.Command)
		if dyn || len(segs) != 1 {
			return tool
		}
		return suggestForTokens(tool, segs[0])
	}
	if tool == "start_terminal" {
		var parsed struct {
			Program string   `json:"program"`
			Args    []string `json:"args"`
		}
		if err := json.Unmarshal(args, &parsed); err != nil {
			return tool
		}
		toks := append([]string{parsed.Program}, parsed.Args...)
		return suggestForTokens(tool, toks)
	}
	return tool
}

func segmentMatchesPrefix(seg, prefixTokens []string) bool {
	if len(seg) == 0 || len(prefixTokens) == 0 {
		return false
	}
	prog := strings.TrimSpace(seg[0])
	wantProg := prefixTokens[0]
	if wantProg != "*" && prog != wantProg && filepath.Base(prog) != wantProg {
		return false
	}
	if len(prefixTokens) == 1 {
		return true
	}
	if len(seg) < len(prefixTokens) {
		return false
	}
	for i, want := range prefixTokens[1:] {
		if want == "*" {
			return true
		}
		if ok, _ := path.Match(want, seg[i+1]); !ok && seg[i+1] != want {
			return false
		}
	}
	return true
}

func matchPathPattern(pattern, rawPath string) bool {
	pattern = filepath.ToSlash(strings.TrimSpace(pattern))
	pattern = strings.TrimPrefix(pattern, "./")
	if pattern == "" {
		return false
	}
	p := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rawPath)))
	p = strings.TrimPrefix(p, "./")
	if p == "" {
		return false
	}
	if prefix, ok := strings.CutSuffix(pattern, "/**"); ok {
		prefix = strings.TrimSuffix(prefix, "/")
		if prefix == "" || p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	if ok, _ := path.Match(pattern, p); ok {
		return true
	}
	if !strings.Contains(pattern, "/") {
		if ok, _ := path.Match(pattern, path.Base(p)); ok {
			return true
		}
	}
	return p == pattern
}

// extractApplyPatchPaths returns all target/destination workspace paths touched
// by an apply_patch invocation across both structured files[] and Codex-style
// unified patch headers (*** Add/Update/Delete File: and *** Move to:).
// wellFormed reports whether the payload specifies exactly one non-empty form
// (and, for patch text, a complete *** Begin Patch ... *** End Patch envelope),
// so strict allow-rules fail closed on malformed or ambiguous payloads while
// deny/requireApproval rules still inspect any column-0 patch header paths.
func extractApplyPatchPaths(args json.RawMessage, includeDelete bool) (paths []string, wellFormed bool) {
	var a struct {
		Files []struct {
			Path     string `json:"path"`
			RenameTo string `json:"renameTo"`
			Delete   bool   `json:"delete"`
		} `json:"files"`
		Patch string `json:"patch"`
	}
	if json.Unmarshal(args, &a) != nil {
		return nil, false
	}
	hasFiles := len(a.Files) > 0
	hasPatch := strings.TrimSpace(a.Patch) != ""
	add := func(raw string) {
		if p := strings.TrimSpace(raw); p != "" {
			paths = append(paths, p)
		}
	}
	filesValid := hasFiles
	for _, f := range a.Files {
		if strings.TrimSpace(f.Path) == "" {
			filesValid = false
		}
		if includeDelete || !f.Delete {
			add(f.Path)
			add(f.RenameTo)
		}
	}
	patchValid := false
	if hasPatch {
		lines := strings.Split(strings.ReplaceAll(a.Patch, "\r\n", "\n"), "\n")
		first, last := -1, -1
		emptyHeader := false
		addHeader := func(raw string) {
			if strings.TrimSpace(raw) == "" {
				emptyHeader = true
				return
			}
			add(raw)
		}
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				if first < 0 {
					first = i
				}
				last = i
			}
			// Match column-0 headers identically to workspace.ParseUnifiedPatch
			// so indented diff context lines (" *** Add File: ...") never match.
			switch {
			case strings.HasPrefix(line, "*** Add File:"):
				addHeader(strings.TrimPrefix(line, "*** Add File:"))
			case strings.HasPrefix(line, "*** Update File:"):
				addHeader(strings.TrimPrefix(line, "*** Update File:"))
			case strings.HasPrefix(line, "*** Move to:"):
				addHeader(strings.TrimPrefix(line, "*** Move to:"))
			case strings.HasPrefix(line, "*** Delete File:"):
				val := strings.TrimPrefix(line, "*** Delete File:")
				if strings.TrimSpace(val) == "" {
					emptyHeader = true
				} else if includeDelete {
					add(val)
				}
			}
		}
		patchValid = !emptyHeader && first >= 0 && last > first &&
			strings.TrimSpace(lines[first]) == "*** Begin Patch" &&
			strings.TrimSpace(lines[last]) == "*** End Patch"
	}
	wellFormed = hasFiles != hasPatch && ((hasFiles && filesValid) || (hasPatch && patchValid)) && len(paths) > 0
	return paths, wellFormed
}

func matchesPathRule(toolName, pattern string, args json.RawMessage, strictAllow bool) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	switch toolName {
	case "edit_file", "write_file", "read_file":
		var a struct {
			Path string `json:"path"`
		}
		return json.Unmarshal(args, &a) == nil && a.Path != "" && matchPathPattern(pattern, a.Path)
	case "apply_patch":
		paths, wellFormed := extractApplyPatchPaths(args, true)
		if len(paths) == 0 {
			return false
		}
		if strictAllow {
			if !wellFormed {
				return false
			}
			for _, p := range paths {
				if !matchPathPattern(pattern, p) {
					return false
				}
			}
			return true
		}
		for _, p := range paths {
			if matchPathPattern(pattern, p) {
				return true
			}
		}
	}
	return false
}

// toolMayMatchAllowRules reports whether a tool could satisfy at least one rule
// in rules at runtime. Argument-scoped rules keep their base tool visible so
// per-call enforcement validates the actual arguments.
func toolMayMatchAllowRules(rules []string, spec agent.Spec) bool {
	ch := agent.Check{Call: agent.Call{Name: spec.Name}, Spec: spec}
	for _, raw := range rules {
		rule := strings.TrimSpace(raw)
		if rule == "" {
			continue
		}
		if toolPrefix, rest, ok := strings.Cut(rule, ":"); ok && strings.TrimSpace(rest) != "" {
			switch toolPrefix {
			case "shell", "start_terminal", "edit_file", "write_file", "read_file", "apply_patch":
				if spec.Name == toolPrefix {
					return true
				}
				continue
			}
		}
		if matchRuleMode(rule, ch, true) {
			return true
		}
	}
	return false
}

// MatchesRule reports whether rule matches the tool call in ch (any-segment semantics
// for deny/requireApproval, where hitting ANY subcommand inside a compound shell
// command triggers the rule).
func MatchesRule(rule string, ch agent.Check) bool {
	return matchRuleMode(rule, ch, false)
}

func matchRuleMode(rule string, ch agent.Check, strictAllow bool) bool {
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(rule, "mcp:"); ok {
		m := mcpQualifiedRe.FindStringSubmatch(ch.Call.Name)
		if len(m) != 3 {
			return false
		}
		server, toolName, hasTool := strings.Cut(rest, ":")
		if sanitizeRuleSegment(server) != m[1] {
			return false
		}
		if !hasTool || strings.TrimSpace(toolName) == "" || toolName == "*" {
			return true
		}
		return sanitizeRuleTool(toolName) == m[2]
	}
	if rest, ok := strings.CutPrefix(rule, "ext:"); ok {
		m := extQualifiedRe.FindStringSubmatch(ch.Call.Name)
		if len(m) != 3 {
			return false
		}
		extName, toolName, hasTool := strings.Cut(rest, ":")
		if sanitizeRuleSegment(extName) != m[1] {
			return false
		}
		if !hasTool || strings.TrimSpace(toolName) == "" || toolName == "*" {
			return true
		}
		return sanitizeRuleTool(toolName) == m[2]
	}
	if prefix, ok := strings.CutPrefix(rule, "shell:"); ok {
		if ch.Call.Name != "shell" {
			return false
		}
		tokens := strings.Fields(prefix)
		if len(tokens) == 0 {
			return false
		}
		var parsed struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(ch.Call.Args, &parsed); err != nil {
			return false
		}
		segs, dyn := SplitShellCommands(parsed.Command)
		if len(segs) == 0 {
			return false
		}
		if strictAllow {
			if dyn {
				return false
			}
			for _, seg := range segs {
				if !segmentMatchesPrefix(seg, tokens) {
					return false
				}
			}
			return true
		}
		for _, seg := range segs {
			if segmentMatchesPrefix(seg, tokens) {
				return true
			}
		}
		// Also support substring/glob matching on raw command for deny patterns.
		if ok, _ := path.Match(strings.TrimSpace(prefix), strings.TrimSpace(parsed.Command)); ok {
			return true
		}
		return false
	}
	if prefix, ok := strings.CutPrefix(rule, "start_terminal:"); ok {
		if ch.Call.Name != "start_terminal" {
			return false
		}
		tokens := strings.Fields(prefix)
		if len(tokens) == 0 {
			return false
		}
		var parsed struct {
			Program string   `json:"program"`
			Args    []string `json:"args"`
		}
		if err := json.Unmarshal(ch.Call.Args, &parsed); err != nil {
			return false
		}
		seg := append([]string{parsed.Program}, parsed.Args...)
		return segmentMatchesPrefix(seg, tokens)
	}
	for _, ft := range []string{"edit_file", "write_file", "read_file", "apply_patch"} {
		if pat, ok := strings.CutPrefix(rule, ft+":"); ok && ch.Call.Name == ft {
			return matchesPathRule(ft, pat, ch.Call.Args, strictAllow)
		}
	}
	switch strings.ToLower(rule) {
	case "writes":
		return ch.Spec.Effect == agent.Writes
	case "external":
		return ch.Spec.Effect == agent.External
	default:
		return rule == ch.Call.Name
	}
}

func matchesAny(rules []string, ch agent.Check) bool {
	for _, rule := range rules {
		if matchRuleMode(rule, ch, false) {
			return true
		}
	}
	return false
}

// matchesAllow reports whether ch is fully authorized by allow rules. For compound
// shell commands (e.g. "go test ./... && git status"), EVERY subcommand must match
// at least one allow rule and no dynamic syntax ($(), backticks, >) may be present.
// For multi-file apply_patch calls, EVERY touched source and destination path must
// match at least one allow rule and the patch envelope must be well-formed.
func matchesAllow(rules []string, ch agent.Check) bool {
	if len(rules) == 0 {
		return false
	}
	for _, rule := range rules {
		r := strings.TrimSpace(rule)
		if !strings.HasPrefix(r, "shell:") && !strings.HasPrefix(r, "apply_patch:") && matchRuleMode(r, ch, true) {
			return true
		}
	}
	if ch.Call.Name == "apply_patch" {
		paths, wellFormed := extractApplyPatchPaths(ch.Call.Args, true)
		if !wellFormed || len(paths) == 0 {
			return false
		}
		for _, p := range paths {
			matched := false
			for _, rule := range rules {
				if pat, ok := strings.CutPrefix(strings.TrimSpace(rule), "apply_patch:"); ok {
					if matchPathPattern(pat, p) {
						matched = true
						break
					}
				}
			}
			if !matched {
				return false
			}
		}
		return true
	}
	if ch.Call.Name != "shell" {
		return false
	}
	var parsed struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(ch.Call.Args, &parsed); err != nil {
		return false
	}
	segs, dyn := SplitShellCommands(parsed.Command)
	if dyn || len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		matched := false
		for _, rule := range rules {
			if prefix, ok := strings.CutPrefix(strings.TrimSpace(rule), "shell:"); ok {
				if segmentMatchesPrefix(seg, strings.Fields(prefix)) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	return true
}
