package lsp

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	postEditTotalBudget = 900 * time.Millisecond
	postEditDiagWait    = 650 * time.Millisecond
	postEditMaxFiles    = 5
	postEditMaxErrors   = 20
)

type diagFingerprint struct {
	line    int
	message string
}

// PostEditDiagnostics performs best-effort, strictly time-bounded error diagnostics
// for files just written by edit_file or apply_patch. Missing language servers are
// cached so subsequent edits return immediately. Cold servers warm in the background
// tied to Manager's lifecycle if initialization exceeds the per-edit budget. Stale
// cached diagnostics are never surfaced on timeout, and clean edits return "" unless
// previously reported errors on that file were just cleared.
func (m *Manager) PostEditDiagnostics(ctx context.Context, relPaths []string) string {
	if m == nil || len(relPaths) == 0 || m.isClosed() {
		return ""
	}
	seen := make(map[string]bool, len(relPaths))
	var unique []string
	for _, p := range relPaths {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		unique = append(unique, p)
		if len(unique) >= postEditMaxFiles {
			break
		}
	}
	if len(unique) == 0 {
		return ""
	}

	budgetCtx, cancel := context.WithTimeout(normalizeContext(ctx), postEditTotalBudget)
	defer cancel()

	// Single-file fast path avoids goroutine overhead; multi-file edits query
	// LSP servers concurrently so latency stays bounded by one wait window.
	if len(unique) == 1 {
		section := m.postEditDiagnosticsForFile(budgetCtx, unique[0])
		if section == "" {
			return ""
		}
		return "[LSP diagnostics]\n" + section
	}

	results := make([]string, len(unique))
	var wg sync.WaitGroup
	for i, relPath := range unique {
		wg.Go(func() {
			if budgetCtx.Err() != nil {
				return
			}
			results[i] = m.postEditDiagnosticsForFile(budgetCtx, relPath)
		})
	}
	wg.Wait()

	var sections []string
	for _, s := range results {
		if s != "" {
			sections = append(sections, s)
		}
	}
	if len(sections) == 0 {
		return ""
	}
	return "[LSP diagnostics]\n" + strings.Join(sections, "\n")
}

func (m *Manager) postEditDiagnosticsForFile(ctx context.Context, relPath string) string {
	rootReal, absPath, displayRel, err := m.resolveFilePath(relPath)
	if err != nil {
		return ""
	}
	srv, err := m.resolveServer(absPath, displayRel)
	if err != nil {
		return ""
	}
	c := m.getOrWarmClient(ctx, rootReal, srv)
	if c == nil {
		return ""
	}
	normURI := pathToURI(absPath)
	prevDiags, hadBaseline := c.cachedDiagnostics(normURI)
	synced, err := c.syncFile(absPath, displayRel, srv.languageID)
	if err != nil {
		return ""
	}
	waitBudget := postEditDiagWait
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline); rem < waitBudget {
			waitBudget = rem
		}
	}
	if waitBudget <= 0 {
		return ""
	}
	diags, fresh, err := c.waitDiagnosticsFresh(ctx, synced.normURI, synced.version, synced.prevSeq, waitBudget)
	if err != nil || !fresh {
		return ""
	}
	return formatPostEditErrors(synced.relPath, synced.data, prevDiags, hadBaseline, diags)
}

func (m *Manager) getOrWarmClient(ctx context.Context, rootReal string, srv resolvedServer) *client {
	m.mu.Lock()
	if m.closed || m.unavailable[srv.instanceKey] {
		m.mu.Unlock()
		return nil
	}
	if existing, ok := m.servers[srv.instanceKey]; ok && !existing.isDead() {
		m.mu.Unlock()
		return existing
	}
	_, alreadyStarting := m.starting[srv.instanceKey]
	m.mu.Unlock()

	if !alreadyStarting {
		if _, err := lookPathWithEnv(srv.config.Command, m.env); err != nil {
			m.mu.Lock()
			if m.unavailable != nil {
				m.unavailable[srv.instanceKey] = true
			}
			m.mu.Unlock()
			return nil
		}
		m.mu.Lock()
		if !m.closed {
			if _, ok := m.servers[srv.instanceKey]; !ok {
				if _, warming := m.starting[srv.instanceKey]; !warming {
					m.warmWG.Add(1)
					go func() {
						defer m.warmWG.Done()
						warmCtx, cancel := context.WithTimeout(m.baseCtx, defaultInitTimeout)
						defer cancel()
						_, _, _ = m.getOrStartClient(warmCtx, rootReal, srv)
					}()
				}
			}
		}
		m.mu.Unlock()
	}

	c, _, err := m.getOrStartClient(ctx, rootReal, srv)
	if err != nil {
		return nil
	}
	return c
}

func filterErrorDiagnostics(diags []lspDiagnostic) []lspDiagnostic {
	var out []lspDiagnostic
	for _, d := range diags {
		if d.Severity == 1 {
			out = append(out, d)
		}
	}
	return out
}

func formatPostEditErrors(relPath string, fileData []byte, prev []lspDiagnostic, hadBaseline bool, curr []lspDiagnostic) string {
	prevErrs := filterErrorDiagnostics(prev)
	currErrs := filterErrorDiagnostics(curr)
	if len(currErrs) == 0 {
		if hadBaseline && len(prevErrs) > 0 {
			return fmt.Sprintf("%s: clean (previous errors resolved)", relPath)
		}
		return ""
	}
	prevSet := make(map[diagFingerprint]bool, len(prevErrs))
	if hadBaseline {
		for _, d := range prevErrs {
			prevSet[diagFingerprint{
				line:    d.Range.Start.Line,
				message: normalizeInlineText(d.Message),
			}] = true
		}
	}
	type rankedDiag struct {
		diag  lspDiagnostic
		isNew bool
	}
	ranked := make([]rankedDiag, 0, len(currErrs))
	for _, d := range currErrs {
		fp := diagFingerprint{line: d.Range.Start.Line, message: normalizeInlineText(d.Message)}
		ranked = append(ranked, rankedDiag{diag: d, isNew: hadBaseline && !prevSet[fp]})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].isNew != ranked[j].isNew {
			return ranked[i].isNew
		}
		if ranked[i].diag.Range.Start.Line != ranked[j].diag.Range.Start.Line {
			return ranked[i].diag.Range.Start.Line < ranked[j].diag.Range.Start.Line
		}
		return ranked[i].diag.Range.Start.Character < ranked[j].diag.Range.Start.Character
	})
	lines := splitLines(fileData)
	limit := min(len(ranked), postEditMaxErrors)
	var b strings.Builder
	for i := range limit {
		item := ranked[i]
		d := item.diag
		lineNum := d.Range.Start.Line + 1
		colNum := d.Range.Start.Character + 1
		if d.Range.Start.Line >= 0 && d.Range.Start.Line < len(lines) {
			colNum = utf16ToCol(lines[d.Range.Start.Line], d.Range.Start.Character)
		}
		tag := "[error]"
		if item.isNew {
			tag = "[error/new]"
		}
		src := strings.TrimSpace(d.Source)
		msg := normalizeInlineText(d.Message)
		if i > 0 {
			b.WriteByte('\n')
		}
		if src != "" {
			fmt.Fprintf(&b, "%s:%d:%d %s (%s) %s", relPath, lineNum, colNum, tag, src, msg)
		} else {
			fmt.Fprintf(&b, "%s:%d:%d %s %s", relPath, lineNum, colNum, tag, msg)
		}
	}
	if len(ranked) > limit {
		fmt.Fprintf(&b, "\n... and %d more error(s) in %s", len(ranked)-limit, relPath)
	}
	return b.String()
}

func (c *client) cachedDiagnostics(normURI string) ([]lspDiagnostic, bool) {
	c.diagMu.Lock()
	defer c.diagMu.Unlock()
	st, ok := c.diags[normURI]
	if !ok || st.seq == 0 {
		return nil, false
	}
	return slices.Clone(st.diagnostics), true
}
