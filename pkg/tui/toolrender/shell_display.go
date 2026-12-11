package toolrender

import (
	"fmt"
	"path/filepath"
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
			if rawEdits, ok := c.Args["edits"].([]any); ok && len(rawEdits) > 0 {
				var added, removed int
				for _, raw := range rawEdits {
					if em, ok := raw.(map[string]any); ok {
						d := diffview.Compute("", strArg(em, "old"), strArg(em, "new"), false)
						added += d.Added
						removed += d.Removed
					}
				}
				if removed > 0 {
					return fmt.Sprintf("+%d -%d", added, removed)
				}
				if added > 0 {
					return fmt.Sprintf("+%d", added)
				}
			}
			if _, ok := c.Args["new"].(string); ok {
				create := boolArg(c.Args, "create")
				d := diffview.Compute("", strArg(c.Args, "old"), strArg(c.Args, "new"), create)
				if create {
					return loc.T(i18n.KeyCreatedLines, "path", filepath.Base(strArg(c.Args, "path")), "n", d.Added)
				}
				if d.Removed > 0 {
					return fmt.Sprintf("+%d -%d", d.Added, d.Removed)
				}
				return fmt.Sprintf("+%d", d.Added)
			}
		}
		if c.Name == "write_file" {
			content := strArg(c.Args, "content")
			if content == "" {
				content = strArg(c.Args, "new")
			}
			if content != "" {
				d := diffview.Compute("", "", content, true)
				return loc.T(i18n.KeyCreatedLines, "path", filepath.Base(strArg(c.Args, "path")), "n", d.Added)
			}
		}
		return firstMeaningfulLine(c.Result)

	case CatCommand:
		return extractCommandOutcome(c.Result, loc)

	default:
		return ""
	}
}

// OutcomeEchoLines extracts up to maxLines concise, factual post-execution lines
// alongside the count of omitted lines for settled command/error blocks.
func (r *Registry) OutcomeEchoLines(c CallInfo, maxLines int) (lines []string, omitted int) {
	if maxLines <= 0 {
		maxLines = 3
	}
	loc := r.Locale()
	if c.Failed {
		lines, omitted = extractErrorLines(c.Result, maxLines)
		if len(lines) == 0 {
			return []string{loc.T(i18n.KeyToolFailed)}, 0
		}
		return lines, omitted
	}
	if r.Lookup(c.Name).Category() != CatCommand {
		if single := r.OutcomeEcho(c); single != "" {
			return []string{single}, 0
		}
		return nil, 0
	}
	return extractCommandOutcomeLines(c.Result, loc, maxLines)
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

// trimLeadingCd strips purely visual redundant `cd <dir> && ` or `cd <dir>; ` prefixes
// at the start of a command string so the real command fits cleanly inside a single row.
func trimLeadingCd(cmd string) string {
	cur := strings.TrimSpace(cmd)
	for strings.HasPrefix(cur, "cd ") {
		idxAnd := strings.Index(cur, "&&")
		idxSemi := strings.IndexByte(cur, ';')
		cut := -1
		sepLen := 0
		if idxAnd >= 0 && (idxSemi < 0 || idxAnd < idxSemi) {
			cut = idxAnd
			sepLen = 2
		} else if idxSemi >= 0 {
			cut = idxSemi
			sepLen = 1
		}
		if cut < 0 {
			break
		}
		next := strings.TrimSpace(cur[cut+sepLen:])
		if next == "" {
			break
		}
		cur = next
	}
	return cur
}

func isHarnessMetaLine(t string) bool {
	return t == "" ||
		strings.HasPrefix(t, "@spill/") ||
		strings.HasPrefix(t, "[note] ") ||
		strings.HasPrefix(t, "[system] ")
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
		if isHarnessMetaLine(t) {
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
	if okPkgs == 1 {
		return loc.T(i18n.KeyOutcomePkgPassed)
	}
	if okPkgs > 1 {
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

func extractCommandOutcomeLines(result string, loc i18n.Bundle, maxLines int) ([]string, int) {
	norm := normalizeLineBreaks(result)
	rawLines := strings.Split(norm, "\n")
	okPkgs := 0
	failIdx := -1
	nonEmpty := make([]string, 0, min(len(rawLines), 16))
	for _, raw := range rawLines {
		t := strings.TrimSpace(raw)
		if isHarnessMetaLine(t) {
			continue
		}
		if failIdx < 0 && (strings.HasPrefix(t, "--- FAIL") || strings.HasPrefix(t, "FAIL\t") || strings.HasPrefix(t, "FAIL ")) {
			failIdx = len(nonEmpty)
		}
		if strings.HasPrefix(t, "ok  ") || strings.HasPrefix(t, "ok\t") {
			okPkgs++
		}
		nonEmpty = append(nonEmpty, t)
	}
	if failIdx >= 0 {
		end := min(len(nonEmpty), failIdx+maxLines)
		picked := append([]string(nil), nonEmpty[failIdx:end]...)
		return picked, max(0, len(nonEmpty)-len(picked))
	}
	if okPkgs == 1 {
		return []string{loc.T(i18n.KeyOutcomePkgPassed)}, 0
	}
	if okPkgs > 1 {
		return []string{loc.T(i18n.KeyOutcomePkgsPassed, "n", okPkgs)}, 0
	}
	if len(nonEmpty) == 0 {
		return nil, 0
	}
	if len(nonEmpty) <= maxLines {
		return nonEmpty, 0
	}
	picked := append([]string(nil), nonEmpty[len(nonEmpty)-maxLines:]...)
	return picked, len(nonEmpty) - len(picked)
}

func extractErrorLines(result string, maxLines int) ([]string, int) {
	norm := normalizeLineBreaks(result)
	rawLines := strings.Split(norm, "\n")
	nonEmpty := make([]string, 0, min(len(rawLines), 16))
	errIdx := -1
	for _, raw := range rawLines {
		t := strings.TrimSpace(raw)
		if isHarnessMetaLine(t) {
			continue
		}
		if errIdx < 0 && looksLikeErrorLine(t) {
			errIdx = len(nonEmpty)
		}
		nonEmpty = append(nonEmpty, t)
	}
	if len(nonEmpty) == 0 {
		return nil, 0
	}
	if errIdx >= 0 {
		end := min(len(nonEmpty), errIdx+maxLines)
		picked := append([]string(nil), nonEmpty[errIdx:end]...)
		return picked, max(0, len(nonEmpty)-len(picked))
	}
	if len(nonEmpty) <= maxLines {
		return nonEmpty, 0
	}
	picked := append([]string(nil), nonEmpty[len(nonEmpty)-maxLines:]...)
	return picked, len(nonEmpty) - len(picked)
}

func looksLikeErrorLine(t string) bool {
	low := strings.ToLower(t)
	return strings.Contains(low, "error:") ||
		strings.Contains(low, "panic:") ||
		strings.HasPrefix(t, "--- FAIL") ||
		strings.HasPrefix(t, "FAIL") ||
		strings.Contains(low, "permission denied") ||
		strings.Contains(low, "operation not permitted") ||
		strings.Contains(low, "no such file") ||
		strings.Contains(low, "not found") ||
		strings.Contains(low, "denied") ||
		strings.Contains(low, "failed")
}

func extractErrorLine(result string) string {
	lines, _ := extractErrorLines(result, 1)
	if len(lines) > 0 {
		return lines[0]
	}
	return ""
}

func firstMeaningfulLine(s string) string {
	for _, raw := range strings.Split(normalizeLineBreaks(s), "\n") {
		if t := strings.TrimSpace(raw); !isHarnessMetaLine(t) {
			return t
		}
	}
	return ""
}
