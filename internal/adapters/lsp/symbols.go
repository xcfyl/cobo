package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxHoverBytes       = 8 << 10
	maxDocumentSymbols  = 200
	maxWorkspaceSymbols = 100
)

type lspHover struct {
	Contents json.RawMessage `json:"contents"`
	Range    *lspRange       `json:"range,omitempty"`
}

type lspDocumentSymbol struct {
	Name           string              `json:"name"`
	Detail         string              `json:"detail,omitempty"`
	Kind           int                 `json:"kind"`
	Range          lspRange            `json:"range"`
	SelectionRange lspRange            `json:"selectionRange"`
	Children       []lspDocumentSymbol `json:"children,omitempty"`
}

type lspSymbolInformation struct {
	Name          string      `json:"name"`
	Kind          int         `json:"kind"`
	ContainerName string      `json:"containerName,omitempty"`
	Location      lspLocation `json:"location"`
}

// Hover synchronizes relPath and queries textDocument/hover at the 1-based line and col.
func (m *Manager) Hover(ctx context.Context, relPath string, line, col int) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if line < 1 || col < 1 {
		return "", fmt.Errorf("line and col must be >= 1 (got line=%d, col=%d)", line, col)
	}
	rootReal, absPath, displayRel, err := m.resolveFilePath(relPath)
	if err != nil {
		return "", err
	}
	srv, err := m.resolveServer(absPath, displayRel)
	if err != nil {
		return "", err
	}
	var result string
	err = m.withClient(ctx, rootReal, srv, func(c *client) error {
		synced, err := c.syncFile(absPath, displayRel, srv.languageID)
		if err != nil {
			return err
		}
		params := map[string]any{
			"textDocument": map[string]any{"uri": synced.uri},
			"position":     toLSPPosition(synced.data, line, col),
		}
		raw, err := c.call(ctx, "textDocument/hover", params)
		if err != nil {
			return err
		}
		text, err := parseHoverContents(raw)
		if err != nil {
			return fmt.Errorf("parse hover response: %w", err)
		}
		if text == "" {
			result = fmt.Sprintf("No hover information for %s:%d:%d.", synced.relPath, line, col)
			return nil
		}
		if len(text) > maxHoverBytes {
			text = strings.TrimRight(strings.ToValidUTF8(text[:maxHoverBytes], ""), "\n") + "\n... [truncated]"
		}
		result = fmt.Sprintf("%s:%d:%d\n%s", synced.relPath, line, col, text)
		return nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

// DocumentSymbol synchronizes relPath and renders its symbol outline (supporting
// both hierarchical DocumentSymbol trees and flat SymbolInformation arrays).
func (m *Manager) DocumentSymbol(ctx context.Context, relPath string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rootReal, absPath, displayRel, err := m.resolveFilePath(relPath)
	if err != nil {
		return "", err
	}
	srv, err := m.resolveServer(absPath, displayRel)
	if err != nil {
		return "", err
	}
	var result string
	err = m.withClient(ctx, rootReal, srv, func(c *client) error {
		synced, err := c.syncFile(absPath, displayRel, srv.languageID)
		if err != nil {
			return err
		}
		params := map[string]any{
			"textDocument": map[string]any{"uri": synced.uri},
		}
		raw, err := c.call(ctx, "textDocument/documentSymbol", params)
		if err != nil {
			return err
		}
		formatted, err := formatDocumentSymbols(synced.relPath, synced.data, raw)
		if err != nil {
			return fmt.Errorf("parse documentSymbol response: %w", err)
		}
		result = formatted
		return nil
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

// WorkspaceSymbol queries workspace/symbol for query. When pathHint is supplied
// (either a workspace-relative file path or a language/extension key such as "go"
// or ".ts"), that specific server is queried. Otherwise running servers are queried,
// falling back to auto-detected workspace root markers whose server binary is on PATH.
func (m *Manager) WorkspaceSymbol(ctx context.Context, query, pathHint string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	rootReal, err := m.resolveWorkspaceRoot()
	if err != nil {
		return "", err
	}
	targets, syncRel, syncAbs, err := m.resolveWorkspaceSymbolTargets(rootReal, pathHint)
	if err != nil {
		return "", err
	}
	type symbolRow struct {
		path string
		line int
		col  int
		kind string
		name string
	}
	var rows []symbolRow
	seen := map[symbolRow]bool{}
	var firstErr error
	queried := 0
	for _, srv := range targets {
		err := m.withClient(ctx, rootReal, srv, func(c *client) error {
			if syncAbs != "" {
				_, _ = c.syncFile(syncAbs, syncRel, srv.languageID)
			}
			raw, err := c.call(ctx, "workspace/symbol", map[string]any{"query": query})
			if err != nil {
				return err
			}
			items, err := parseWorkspaceSymbols(raw)
			if err != nil {
				return fmt.Errorf("parse workspace/symbol response: %w", err)
			}
			queried++
			for _, item := range items {
				if strings.TrimSpace(item.Name) == "" {
					continue
				}
				disp := displayURIPath(rootReal, item.Location.URI)
				label := item.Name
				if container := strings.TrimSpace(item.ContainerName); container != "" {
					label = container + "." + label
				}
				row := symbolRow{
					path: disp,
					line: item.Location.Range.Start.Line + 1,
					col:  item.Location.Range.Start.Character + 1,
					kind: symbolKindLabel(item.Kind),
					name: normalizeInlineText(label),
				}
				if !seen[row] {
					seen[row] = true
					rows = append(rows, row)
				}
			}
			return nil
		})
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if queried == 0 && firstErr != nil {
		return "", firstErr
	}
	if len(rows) == 0 {
		if strings.TrimSpace(query) == "" {
			return "No workspace symbols found.", nil
		}
		return fmt.Sprintf("No workspace symbols matching %q.", query), nil
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].path != rows[j].path {
			return rows[i].path < rows[j].path
		}
		if rows[i].line != rows[j].line {
			return rows[i].line < rows[j].line
		}
		if rows[i].col != rows[j].col {
			return rows[i].col < rows[j].col
		}
		return rows[i].name < rows[j].name
	})
	limit := min(len(rows), maxWorkspaceSymbols)
	var b strings.Builder
	for i := range limit {
		r := rows[i]
		if i > 0 {
			b.WriteByte('\n')
		}
		if r.path != "" {
			fmt.Fprintf(&b, "%s:%d:%d [%s] %s", r.path, r.line, r.col, r.kind, r.name)
		} else {
			fmt.Fprintf(&b, "[%s] %s", r.kind, r.name)
		}
	}
	if len(rows) > limit {
		fmt.Fprintf(&b, "\n... and %d more", len(rows)-limit)
	}
	return b.String(), nil
}

func (m *Manager) resolveWorkspaceSymbolTargets(rootReal, pathHint string) (targets []resolvedServer, syncRel, syncAbs string, err error) {
	hint := strings.TrimSpace(pathHint)
	if hint != "" {
		if srv, ok := m.resolveServerByKey(hint); ok {
			return []resolvedServer{srv}, "", "", nil
		}
		_, absPath, displayRel, rErr := m.resolveFilePath(hint)
		if rErr != nil {
			return nil, "", "", rErr
		}
		srv, sErr := m.resolveServer(absPath, displayRel)
		if sErr != nil {
			return nil, "", "", sErr
		}
		return []resolvedServer{srv}, displayRel, absPath, nil
	}

	// Prefer servers already running in this workspace to avoid spawning cold processes.
	seen := map[string]bool{}
	m.mu.Lock()
	for key, c := range m.servers {
		if c != nil && !c.isDead() && !seen[key] && c.srv.config.Command != "" {
			seen[key] = true
			targets = append(targets, c.srv)
		}
	}
	m.mu.Unlock()
	if len(targets) > 0 {
		sort.Slice(targets, func(i, j int) bool { return targets[i].instanceKey < targets[j].instanceKey })
		return targets, "", "", nil
	}

	markers := []struct {
		files []string
		ext   string
	}{
		{[]string{"go.mod"}, ".go"},
		{[]string{"tsconfig.json", "jsconfig.json", "package.json"}, ".ts"},
		{[]string{"pyproject.toml", "pyrightconfig.json", "setup.py", "requirements.txt"}, ".py"},
		{[]string{"Cargo.toml"}, ".rs"},
	}
	var missing []string
	for _, mk := range markers {
		matched := false
		for _, f := range mk.files {
			if _, statErr := os.Stat(filepath.Join(rootReal, f)); statErr == nil {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		srv, sErr := m.resolveServer(filepath.Join(rootReal, "probe"+mk.ext), "probe"+mk.ext)
		if sErr != nil || seen[srv.instanceKey] {
			continue
		}
		if _, lpErr := lookPathWithEnv(srv.config.Command, m.env); lpErr != nil {
			missing = append(missing, srv.config.Command)
			continue
		}
		seen[srv.instanceKey] = true
		targets = append(targets, srv)
	}
	if len(targets) > 0 {
		return targets, "", "", nil
	}
	if len(missing) > 0 {
		return nil, "", "", fmt.Errorf("no workspace LSP server binary found in PATH (checked: %s); pass path to target a configured server or configure lsp.servers", strings.Join(missing, ", "))
	}
	return nil, "", "", errors.New("could not infer language server from workspace root; pass path (e.g. a source file path or extension like \".go\")")
}

func (m *Manager) resolveServerByKey(hint string) (resolvedServer, bool) {
	low := strings.ToLower(strings.TrimSpace(hint))
	if low == "" || strings.ContainsAny(low, `/\`) {
		return resolvedServer{}, false
	}
	if strings.HasPrefix(low, ".") && len(low) > 1 {
		srv, err := m.resolveServer(filepath.Join(m.workspace, "probe"+low), "probe"+low)
		return srv, err == nil
	}
	for ext, spec := range defaultLanguages {
		if low == spec.serverKey || low == spec.languageID || low == strings.TrimPrefix(ext, ".") {
			srv, err := m.resolveServer(filepath.Join(m.workspace, "probe"+ext), "probe"+ext)
			return srv, err == nil
		}
	}
	if _, ok := m.overrides[low]; ok {
		srv, err := m.resolveServer(filepath.Join(m.workspace, "probe."+low), "probe."+low)
		return srv, err == nil
	}
	return resolvedServer{}, false
}

func parseHoverContents(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	var hover lspHover
	if err := json.Unmarshal(trimmed, &hover); err != nil {
		return "", err
	}
	c := bytes.TrimSpace(hover.Contents)
	if len(c) == 0 || bytes.Equal(c, []byte("null")) {
		return "", nil
	}
	switch c[0] {
	case '"':
		var s string
		if err := json.Unmarshal(c, &s); err != nil {
			return "", err
		}
		return strings.TrimSpace(s), nil
	case '{':
		return parseMarkedObject(c)
	case '[':
		var items []json.RawMessage
		if err := json.Unmarshal(c, &items); err != nil {
			return "", err
		}
		var parts []string
		for _, item := range items {
			it := bytes.TrimSpace(item)
			if len(it) == 0 || bytes.Equal(it, []byte("null")) {
				continue
			}
			var part string
			var err error
			if it[0] == '"' {
				err = json.Unmarshal(it, &part)
			} else {
				part, err = parseMarkedObject(it)
			}
			if err != nil {
				return "", err
			}
			if part = strings.TrimSpace(part); part != "" {
				parts = append(parts, part)
			}
		}
		return strings.Join(parts, "\n\n"), nil
	default:
		return "", fmt.Errorf("unexpected hover contents token %q", string(c[:1]))
	}
}

func parseMarkedObject(raw json.RawMessage) (string, error) {
	var obj struct {
		Kind     string `json:"kind"`
		Language string `json:"language"`
		Value    string `json:"value"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return "", err
	}
	val := strings.TrimSpace(obj.Value)
	if val == "" {
		return "", nil
	}
	if lang := strings.TrimSpace(obj.Language); lang != "" {
		return fmt.Sprintf("```%s\n%s\n```", lang, val), nil
	}
	return val, nil
}

func formatDocumentSymbols(relPath string, fileData []byte, raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return fmt.Sprintf("No symbols found in %s.", relPath), nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return "", err
	}
	if len(items) == 0 {
		return fmt.Sprintf("No symbols found in %s.", relPath), nil
	}
	// Distinguish hierarchical DocumentSymbol (carries selectionRange) from flat SymbolInformation (carries location).
	var probe struct {
		SelectionRange *lspRange    `json:"selectionRange"`
		Location       *lspLocation `json:"location"`
	}
	if err := json.Unmarshal(items[0], &probe); err != nil {
		return "", err
	}
	lines := splitLines(fileData)
	colAt := func(pos lspPosition) int {
		if pos.Line >= 0 && pos.Line < len(lines) {
			return utf16ToCol(lines[pos.Line], pos.Character)
		}
		return pos.Character + 1
	}

	var out []string
	total := 0
	if probe.SelectionRange != nil || probe.Location == nil {
		var docs []lspDocumentSymbol
		if err := json.Unmarshal(trimmed, &docs); err != nil {
			return "", err
		}
		var walk func(nodes []lspDocumentSymbol, depth int)
		walk = func(nodes []lspDocumentSymbol, depth int) {
			for _, n := range nodes {
				total++
				if len(out) < maxDocumentSymbols {
					sel := n.SelectionRange
					if sel == (lspRange{}) {
						sel = n.Range
					}
					startLine := n.Range.Start.Line + 1
					endLine := n.Range.End.Line + 1
					selLine := sel.Start.Line + 1
					selCol := colAt(sel.Start)
					indent := strings.Repeat("  ", depth)
					detail := normalizeInlineText(n.Detail)
					span := fmt.Sprintf("L%d", startLine)
					if endLine > startLine {
						span = fmt.Sprintf("L%d-L%d", startLine, endLine)
					}
					line := fmt.Sprintf("%s[%s] %s", indent, symbolKindLabel(n.Kind), normalizeInlineText(n.Name))
					if detail != "" {
						line += " — " + truncateRunes(detail, 120)
					}
					line += fmt.Sprintf(" (%s:%d, %s)", relPath, selLine, span)
					if selCol > 1 {
						line = fmt.Sprintf("%s[%s] %s", indent, symbolKindLabel(n.Kind), normalizeInlineText(n.Name))
						if detail != "" {
							line += " — " + truncateRunes(detail, 120)
						}
						line += fmt.Sprintf(" (%s:%d:%d, %s)", relPath, selLine, selCol, span)
					}
					out = append(out, line)
				}
				if len(n.Children) > 0 {
					walk(n.Children, depth+1)
				}
			}
		}
		walk(docs, 0)
	} else {
		var syms []lspSymbolInformation
		if err := json.Unmarshal(trimmed, &syms); err != nil {
			return "", err
		}
		sort.SliceStable(syms, func(i, j int) bool {
			if syms[i].Location.Range.Start.Line != syms[j].Location.Range.Start.Line {
				return syms[i].Location.Range.Start.Line < syms[j].Location.Range.Start.Line
			}
			return syms[i].Location.Range.Start.Character < syms[j].Location.Range.Start.Character
		})
		total = len(syms)
		for i := 0; i < len(syms) && i < maxDocumentSymbols; i++ {
			s := syms[i]
			ln := s.Location.Range.Start.Line + 1
			col := colAt(s.Location.Range.Start)
			name := normalizeInlineText(s.Name)
			if c := strings.TrimSpace(s.ContainerName); c != "" {
				name = normalizeInlineText(c) + "." + name
			}
			out = append(out, fmt.Sprintf("[%s] %s (%s:%d:%d)", symbolKindLabel(s.Kind), name, relPath, ln, col))
		}
	}
	if total == 0 {
		return fmt.Sprintf("No symbols found in %s.", relPath), nil
	}
	res := strings.Join(out, "\n")
	if total > len(out) {
		res += fmt.Sprintf("\n... and %d more", total-len(out))
	}
	return res, nil
}

func parseWorkspaceSymbols(raw json.RawMessage) ([]lspSymbolInformation, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var out []lspSymbolInformation
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func displayURIPath(rootReal, uri string) string {
	if uri == "" {
		return ""
	}
	p, ok := uriToPath(uri)
	if !ok {
		return uri
	}
	resolved := p
	if r, err := filepath.EvalSymlinks(p); err == nil {
		resolved = r
	} else {
		resolved = filepath.Clean(p)
	}
	if isWithinDir(rootReal, resolved) {
		if rel, err := filepath.Rel(rootReal, resolved); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(resolved)
}

func symbolKindLabel(kind int) string {
	names := [...]string{
		1: "file", 2: "module", 3: "namespace", 4: "package", 5: "class",
		6: "method", 7: "property", 8: "field", 9: "constructor", 10: "enum",
		11: "interface", 12: "function", 13: "variable", 14: "constant", 15: "string",
		16: "number", 17: "boolean", 18: "array", 19: "object", 20: "key",
		21: "null", 22: "enumMember", 23: "struct", 24: "event", 25: "operator",
		26: "typeParameter",
	}
	if kind >= 1 && kind < len(names) {
		return names[kind]
	}
	return "symbol"
}
