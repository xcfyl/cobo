package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// EditChange is one targeted replacement inside a multi-edit EditOptions call.
type EditChange struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// normalizeUnicodePunct maps common typographic Unicode punctuation (smart
// quotes, em/en dashes, special space separators) to ASCII equivalents while
// keeping every mapping deterministic.
func normalizeUnicodePunct(s string) string {
	var b strings.Builder
	changed := false
	for i, r := range s {
		var rep rune
		switch r {
		case '\u2018', '\u2019', '\u201A', '\u201B':
			rep = '\''
		case '\u201C', '\u201D', '\u201E', '\u201F':
			rep = '"'
		case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
			rep = '-'
		case '\u00A0', '\u2000', '\u2001', '\u2002', '\u2003', '\u2004', '\u2005',
			'\u2006', '\u2007', '\u2008', '\u2009', '\u200A', '\u202F', '\u205F', '\u3000':
			rep = ' '
		default:
			if changed {
				b.WriteRune(r)
			}
			continue
		}
		if !changed {
			b.Grow(len(s))
			b.WriteString(s[:i])
			changed = true
		}
		b.WriteRune(rep)
	}
	if !changed {
		return s
	}
	return b.String()
}

// buildUnicodeNormIndex builds the Unicode-normalized copy of s together with
// exact byte offset tables mapping each normalized byte back to original bytes.
func buildUnicodeNormIndex(s string) (norm string, origStart, origEnd []int) {
	var b strings.Builder
	b.Grow(len(s))
	origStart = make([]int, 0, len(s))
	origEnd = make([]int, 0, len(s))
	for i, r := range s {
		rLen := len(string(r))
		rep := r
		switch r {
		case '\u2018', '\u2019', '\u201A', '\u201B':
			rep = '\''
		case '\u201C', '\u201D', '\u201E', '\u201F':
			rep = '"'
		case '\u2010', '\u2011', '\u2012', '\u2013', '\u2014', '\u2015', '\u2212':
			rep = '-'
		case '\u00A0', '\u2000', '\u2001', '\u2002', '\u2003', '\u2004', '\u2005',
			'\u2006', '\u2007', '\u2008', '\u2009', '\u200A', '\u202F', '\u205F', '\u3000':
			rep = ' '
		}
		var tmp [4]byte
		n := len(string(rep))
		copy(tmp[:], string(rep))
		b.Write(tmp[:n])
		for k := 0; k < n; k++ {
			origStart = append(origStart, i)
			origEnd = append(origEnd, i+rLen)
		}
	}
	return b.String(), origStart, origEnd
}

// collapseHorizontalWS collapses runs of spaces and tabs inside a line into a
// single space while trimming leading and trailing horizontal whitespace.
func collapseHorizontalWS(line string) string {
	line = normalizeUnicodePunct(line)
	var b strings.Builder
	b.Grow(len(line))
	inWS := true // skip leading horizontal WS
	pendingSpace := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == ' ' || c == '\t' {
			if !inWS {
				pendingSpace = true
			}
			inWS = true
			continue
		}
		if pendingSpace {
			b.WriteByte(' ')
			pendingSpace = false
		}
		inWS = false
		b.WriteByte(c)
	}
	return b.String()
}

var accidentalLinePrefixRe = regexp.MustCompile(`^\s*(\d+)(?:\||:\s)`)

// stripAccidentalLineNumbers detects when a model accidentally copied read_file
// line-number prefixes (e.g. "42|code" or "42: code") onto every non-empty line
// of old (with monotonically increasing line numbers) and strips them cleanly.
func stripAccidentalLineNumbers(old string) (string, bool) {
	lf := strings.ReplaceAll(old, "\r\n", "\n")
	hasTrailingNL := strings.HasSuffix(lf, "\n")
	trimmed := lf
	if hasTrailingNL {
		trimmed = strings.TrimSuffix(lf, "\n")
	}
	lines := strings.Split(trimmed, "\n")
	nonEmpty := 0
	prevNum := -1
	out := make([]string, len(lines))
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			out[i] = line
			continue
		}
		m := accidentalLinePrefixRe.FindStringSubmatchIndex(line)
		if m == nil {
			return old, false
		}
		num, err := strconv.Atoi(line[m[2]:m[3]])
		if err != nil || num <= 0 {
			return old, false
		}
		if prevNum >= 0 && num <= prevNum {
			return old, false
		}
		prevNum = num
		nonEmpty++
		out[i] = line[m[1]:]
	}
	if nonEmpty < 2 {
		return old, false
	}
	res := strings.Join(out, "\n")
	if hasTrailingNL {
		res += "\n"
	}
	return res, true
}

// maybeCorrectQuoteEscapeDrift conservatively repairs spurious wire-level quote
// double-escaping (e.g. `\"` or `\'` appearing on EVERY quote of that kind across
// both old and new) ONLY when the stripped old appears verbatim in content.
// Inspired by Hermes tools/escape_drift_autocorrect.py.
func maybeCorrectQuoteEscapeDrift(oldStr, newStr, content string) (corrOld, corrNew, note string, err error) {
	hasQuoteSuspect := (strings.Contains(oldStr, `\"`) && strings.Contains(newStr, `\"`)) ||
		(strings.Contains(oldStr, `\'`) && strings.Contains(newStr, `\'`))
	if !hasQuoteSuspect || strings.Contains(content, oldStr) {
		return oldStr, newStr, "", nil
	}
	for _, q := range []byte{'"', '\''} {
		esc := `\` + string(q)
		if !strings.Contains(oldStr, esc) && !strings.Contains(newStr, esc) {
			continue
		}
		if !allQuotesSinglyEscaped(oldStr, q) || !allQuotesSinglyEscaped(newStr, q) {
			return oldStr, newStr, "", nil
		}
	}
	stripQuotes := func(s string) string {
		s = strings.ReplaceAll(s, `\"`, `"`)
		s = strings.ReplaceAll(s, `\'`, `'`)
		return s
	}
	strippedOld := stripQuotes(oldStr)
	if !strings.Contains(content, strippedOld) {
		return oldStr, newStr, "", nil
	}
	for _, q := range []byte{'"', '\''} {
		esc := `\` + string(q)
		if strings.Contains(newStr, esc) && !strings.Contains(oldStr, esc) {
			return oldStr, newStr, "", fmt.Errorf("escape-drift detected: unescaping %s in old matches the file, but new also escapes %s ambiguously; resend with intended escaping", esc, esc)
		}
	}
	return strippedOld, stripQuotes(newStr), "auto-corrected spurious quote escape drift", nil
}

func allQuotesSinglyEscaped(s string, q byte) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != q {
			continue
		}
		bs := 0
		for j := i - 1; j >= 0 && s[j] == '\\'; j-- {
			bs++
		}
		if bs != 1 {
			return false
		}
	}
	return true
}

func isDistinctLine(norm string) bool {
	for _, r := range norm {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

// buildMissHint builds a high-signal self-healing hint when old fails to match
// uniquely, modeled after OpenCode's missHint:
//   - If count > 1: lists matched line numbers + 1-line preview at each match.
//   - If count == 0:
//     1. Detects when newText (>=20 non-WS chars) is already present in content.
//     2. Uses distinct-line offset voting (ignoring punctuation-only lines like `{`)
//        to locate the closest region and embeds up to 12 actual numbered lines so
//        the model can correct its edit immediately without another read_file call.
func buildMissHint(content, old, newText, tier string, count int, allowReplaceAll bool) string {
	spans := splitLineSpans(content)
	if count > 1 {
		lines := findMatchLines(content, old, tier, 5)
		var b strings.Builder
		if len(lines) > 0 {
			fmt.Fprintf(&b, " at lines %s", formatLineNumbers(lines, count))
			for _, ln := range lines {
				if ln >= 1 && ln <= len(spans) {
					sp := spans[ln-1]
					preview := strings.TrimSpace(content[sp.start:sp.textEnd])
					if len(preview) > 90 {
						preview = string(trimIncompleteUTF8End([]byte(preview[:90]))) + "…"
					}
					fmt.Fprintf(&b, "\n  %d| %s", ln, preview)
				}
			}
		}
		b.WriteString("; include more surrounding lines in old to match uniquely")
		if allowReplaceAll {
			b.WriteString(", or set replaceAll=true")
		}
		return b.String()
	}

	// Check whether newText is already in the file (prevents duplicate retry loops).
	trimmedNew := strings.TrimSpace(strings.ReplaceAll(newText, "\r\n", "\n"))
	if len(trimmedNew) >= 20 {
		viewLF := strings.ReplaceAll(content, "\r\n", "\n")
		if strings.Contains(normalizeUnicodePunct(viewLF), normalizeUnicodePunct(trimmedNew)) {
			return "; new text is already present in the file — this edit may already be applied"
		}
	}

	if len(spans) == 0 {
		return "; file is empty"
	}

	// Build distinct-line index over file lines.
	fileNorm := make([]string, len(spans))
	positions := make(map[string][]int, len(spans))
	for i, sp := range spans {
		key := collapseHorizontalWS(content[sp.start:sp.textEnd])
		fileNorm[i] = key
		if isDistinctLine(key) {
			positions[key] = append(positions[key], i)
		}
	}

	oldLines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(old, "\r\n", "\n"), "\n"), "\n")
	votes := make(map[int]int)
	wanted := 0
	for off, line := range oldLines {
		key := collapseHorizontalWS(line)
		if !isDistinctLine(key) {
			continue
		}
		wanted++
		for _, idx := range positions[key] {
			votes[idx-off]++
		}
	}

	const maxHintLines = 12
	const maxHintLineLen = 180
	renderSnippet := func(from, to int) string {
		if from < 0 {
			from = 0
		}
		if to > len(spans) {
			to = len(spans)
		}
		if to-from > maxHintLines {
			to = from + maxHintLines
		}
		var b strings.Builder
		b.WriteString("\nClosest lines in file:")
		for i := from; i < to; i++ {
			sp := spans[i]
			raw := content[sp.start:sp.textEnd]
			if len(raw) > maxHintLineLen {
				raw = string(trimIncompleteUTF8End([]byte(raw[:maxHintLineLen]))) + "…"
			}
			fmt.Fprintf(&b, "\n%d|%s", i+1, raw)
		}
		return b.String()
	}

	bestStart, bestCount := 0, 0
	for start, v := range votes {
		if v > bestCount || (v == bestCount && start < bestStart) {
			bestStart, bestCount = start, v
		}
	}
	if bestCount > 0 && bestCount*2 >= wanted {
		from := max(0, bestStart-1)
		to := min(len(spans), bestStart+len(oldLines)+1)
		return fmt.Sprintf("; nearest match around line %d%s", bestStart+1, renderSnippet(from, to))
	}

	// Fallback: pick the first non-empty distinct anchor line (preferring the rarest
	// matching line in old rather than blindly trusting line 0 like `{`).
	var bestAnchor string
	var bestNear []int
	bestTotal := 0
	for _, line := range oldLines {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		var near []int
		total := 0
		for i, sp := range spans {
			if strings.Contains(strings.TrimSpace(content[sp.start:sp.textEnd]), t) {
				total++
				if len(near) < 3 {
					near = append(near, i+1)
				}
			}
		}
		if total > 0 && (bestTotal == 0 || (isDistinctLine(t) && !isDistinctLine(bestAnchor)) || (isDistinctLine(t) && total < bestTotal)) {
			bestAnchor = t
			bestNear = near
			bestTotal = total
		}
	}
	if len(bestNear) > 0 {
		preview := bestAnchor
		if len(preview) > 60 {
			preview = string(trimIncompleteUTF8End([]byte(preview[:60]))) + "..."
		}
		anchorIdx := bestNear[0] - 1
		from := max(0, anchorIdx-2)
		to := min(len(spans), anchorIdx+min(maxHintLines-2, max(4, len(oldLines)+1)))
		return fmt.Sprintf("; nearest line matching %q: %s%s", preview, formatLineNumbers(bestNear, bestTotal), renderSnippet(from, to))
	}
	return "; call read_file and copy old verbatim"
}

// checkInprocSyntaxDelta runs zero-subprocess stdlib syntax checks on Go and
// JSON files after an edit, reporting only NEW syntax errors introduced by the
// edit (pre-existing errors in `before` are filtered out).
func checkInprocSyntaxDelta(path, before, after string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".json":
		if json.Valid([]byte(after)) {
			return ""
		}
		if before != "" && !json.Valid([]byte(before)) {
			return ""
		}
		var probe any
		err := json.Unmarshal([]byte(after), &probe)
		if err == nil {
			return ""
		}
		var syn *json.SyntaxError
		if errors.As(err, &syn) && syn.Offset > 0 {
			ln := lineNumberAt(after, int(syn.Offset)-1)
			return fmt.Sprintf("[syntax check] %s:%d: JSON error: %s", path, ln, syn.Error())
		}
		return fmt.Sprintf("[syntax check] %s: JSON error: %s", path, err.Error())

	case ".go":
		fsetAfter := token.NewFileSet()
		_, errAfter := parser.ParseFile(fsetAfter, path, after, 0)
		if errAfter == nil {
			return ""
		}
		if before != "" {
			fsetBefore := token.NewFileSet()
			if _, errBefore := parser.ParseFile(fsetBefore, path, before, 0); errBefore != nil {
				return ""
			}
		}
		return fmt.Sprintf("[syntax check] %s", errAfter.Error())
	}
	return ""
}
