package toolrender

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

// ShellHeadline formats a concise, single-line display label for a shell/command
// tool call without guessing command semantics. When the model provides an explicit
// `description` argument (OpenCode / Claude Code tool contract), that human intent
// label is preferred; otherwise a cleanly trimmed `$ <command>` string is returned.
func (r *Registry) ShellHeadline(c CallInfo) (label string, hasDescription bool) {
	if r.Lookup(c.Name).Category() != CatCommand {
		return "", false
	}
	if desc := cleanSingleLine(strArg(c.Args, "description")); desc != "" {
		return desc, true
	}
	raw := strArg(c.Args, "command")
	if raw == "" {
		raw = (cmdRenderer{}).DescribeLocalized(c, r.Locale())
	}
	trimmed := trimLeadingCd(cleanSingleLine(raw))
	if trimmed == "" {
		return r.Locale().T(i18n.KeyToolShell), false
	}
	if cwd := strings.TrimSpace(strArg(c.Args, "cwd")); cwd != "" && cwd != "." {
		return fmt.Sprintf("$ (%s) %s", cwd, trimmed), false
	}
	return "$ " + trimmed, false
}

// IsTypedReadOnly reports whether c is a deterministically read-only typed tool
// (read, search, list, or todo). Shell commands are NEVER guessed to be read-only.
func (r *Registry) IsTypedReadOnly(c CallInfo) bool {
	if c.Name == "todo" {
		return true
	}
	switch r.Lookup(c.Name).Category() {
	case CatRead, CatSearch, CatList:
		return true
	default:
		return false
	}
}

// OutcomeEcho distills a factual, single-line post-execution outcome summary from
// actual tool results (never by statically guessing what a shell command does).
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

func cleanSingleLine(s string) string {
	s = normalizeLineBreaks(s)
	if strings.IndexByte(s, '\n') >= 0 {
		lines := strings.Split(s, "\n")
		kept := make([]string, 0, len(lines))
		for _, l := range lines {
			if t := strings.TrimSpace(l); t != "" {
				kept = append(kept, t)
			}
		}
		return strings.Join(kept, " ; ")
	}
	return strings.TrimSpace(s)
}

// trimLeadingCd strips purely visual redundant `cd <dir> && ` prefixes at the start
// of a command string so the real command fits cleanly inside a single terminal row.
func trimLeadingCd(cmd string) string {
	cur := strings.TrimSpace(cmd)
	for strings.HasPrefix(cur, "cd ") {
		idx := strings.Index(cur, "&&")
		if idx < 0 {
			break
		}
		next := strings.TrimSpace(cur[idx+2:])
		if next == "" {
			break
		}
		cur = next
	}
	return cur
}

func extractCommandOutcome(result string, loc i18n.Bundle) string {
	norm := normalizeLineBreaks(result)
	lines := strings.Split(norm, "\n")
	okPkgs := 0
	nonEmpty := 0
	failLine := ""
	last := ""
	for _, raw := range lines {
		t := strings.TrimSpace(raw)
		if t == "" || strings.HasPrefix(t, "@spill/") {
			continue
		}
		nonEmpty++
		last = t
		if failLine == "" && (strings.HasPrefix(t, "--- FAIL") || strings.HasPrefix(t, "FAIL\t") || strings.HasPrefix(t, "FAIL ")) {
			failLine = t
		}
		if strings.HasPrefix(t, "ok  ") || strings.HasPrefix(t, "ok\t") {
			okPkgs++
		}
	}
	if failLine != "" {
		return failLine
	}
	if okPkgs > 0 {
		return loc.T(i18n.KeyOutcomePkgsPassed, "n", okPkgs)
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
