package edit

import (
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CompletionItem represents a single selectable popup entry returned by an AutocompleteProvider.
type CompletionItem struct {
	ID          string
	Label       string
	Description string
	RightHint   string
	Value       any
}

// CompletionMatch describes an active completion trigger inside an EditBuffer.
type CompletionMatch struct {
	TokenKey string
	Start    int // inclusive grapheme index
	End      int // exclusive grapheme index
	Items    []CompletionItem
}

// ApplyMode differentiates Tab completion from Enter confirmation.
type ApplyMode uint8

const (
	ApplyTab ApplyMode = iota
	ApplyEnter
)

// ApplyResult communicates how TextArea should proceed after applying a completion.
type ApplyResult struct {
	Handled bool
	Submit  string // non-empty triggers immediate submission (e.g. Enter on /model)
}

// AutocompleteProvider decouples inline completion triggers (/, @, #, custom extensions)
// from the TextArea editor widget.
type AutocompleteProvider interface {
	Match(buf *Buffer) *CompletionMatch
	Apply(buf *Buffer, match *CompletionMatch, item CompletionItem, mode ApplyMode) ApplyResult
}

// ChainProvider returns the first matching provider in priority order.
type ChainProvider []AutocompleteProvider

func (cp ChainProvider) Match(buf *Buffer) (*CompletionMatch, AutocompleteProvider) {
	for _, p := range cp {
		if p == nil {
			continue
		}
		if m := p.Match(buf); m != nil && len(m.Items) > 0 {
			return m, p
		}
	}
	return nil, nil
}

// SlashCommand describes a /command entry for SlashProvider.
type SlashCommand struct {
	Name        string
	Description string
	Hint        string
}

// SlashProvider triggers when the entire buffer starts with '/' followed by command characters.
// Prefix matches come first; if none match, it falls back to substring matching on command name.
type SlashProvider struct {
	Commands func() []SlashCommand
}

func (p *SlashProvider) Match(buf *Buffer) *CompletionMatch {
	if p == nil || p.Commands == nil {
		return nil
	}
	raw := buf.Text()
	if !strings.HasPrefix(raw, "/") || len(raw) == 0 {
		return nil
	}
	for i := 1; i < len(raw); i++ {
		c := raw[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return nil
		}
	}
	all := p.Commands()
	var prefix, sub []CompletionItem
	q := raw[1:]
	for _, cmd := range all {
		it := CompletionItem{
			ID:          cmd.Name,
			Label:       cmd.Name,
			Description: cmd.Description,
			RightHint:   cmd.Hint,
			Value:       cmd,
		}
		if strings.HasPrefix(cmd.Name, raw) {
			prefix = append(prefix, it)
		} else if q != "" && strings.Contains(strings.TrimPrefix(cmd.Name, "/"), q) {
			sub = append(sub, it)
		}
	}
	items := prefix
	if len(items) == 0 {
		items = sub
	}
	if len(items) == 0 {
		return nil
	}
	return &CompletionMatch{
		TokenKey: "slash:" + raw,
		Start:    0,
		End:      buf.Len(),
		Items:    items,
	}
}

func (p *SlashProvider) Apply(buf *Buffer, match *CompletionMatch, item CompletionItem, mode ApplyMode) ApplyResult {
	if mode == ApplyEnter {
		return ApplyResult{Handled: true, Submit: item.Label}
	}
	buf.ReplaceRange(match.Start, match.End, item.Label, time.Now())
	return ApplyResult{Handled: true}
}

// AtFileProvider provides fuzzy @file workspace completion while ignoring email addresses.
type AtFileProvider struct {
	Files func() []string
	Limit int
}

func (p *AtFileProvider) Match(buf *Buffer) *CompletionMatch {
	if p == nil || p.Files == nil {
		return nil
	}
	cur := buf.Cursor()
	start := cur
	for start > 0 {
		g := buf.At(start - 1)
		if g == " " || g == "\t" || g == "\n" {
			break
		}
		start--
	}
	if start >= cur || buf.At(start) != "@" {
		return nil
	}
	// Do not trigger inside email-like tokens (non-space before @ already excluded above).
	query := strings.ToLower(buf.Slice(start+1, cur))
	files := p.Files()
	if len(files) == 0 {
		return nil
	}
	type scored struct {
		path  string
		score int
	}
	var hits []scored
	for _, f := range files {
		sc := fuzzyFileScore(f, query)
		if sc >= 0 {
			hits = append(hits, scored{path: f, score: sc})
		}
	}
	if len(hits) == 0 {
		return nil
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score < hits[j].score
		}
		if len(hits[i].path) != len(hits[j].path) {
			return len(hits[i].path) < len(hits[j].path)
		}
		return hits[i].path < hits[j].path
	})
	limit := p.Limit
	if limit <= 0 {
		limit = 8
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	items := make([]CompletionItem, len(hits))
	for i, h := range hits {
		items[i] = CompletionItem{
			ID:          h.path,
			Label:       "@" + h.path,
			Description: path.Dir(h.path),
			Value:       h.path,
		}
		if items[i].Description == "." {
			items[i].Description = ""
		}
	}
	return &CompletionMatch{
		TokenKey: "at:" + strconv.Itoa(start) + ":" + query,
		Start:    start,
		End:      cur,
		Items:    items,
	}
}

func (p *AtFileProvider) Apply(buf *Buffer, match *CompletionMatch, item CompletionItem, _ ApplyMode) ApplyResult {
	pathVal, _ := item.Value.(string)
	if pathVal == "" {
		pathVal = strings.TrimPrefix(item.Label, "@")
	}
	buf.ReplaceRange(match.Start, match.End, "@"+pathVal+" ", time.Now())
	return ApplyResult{Handled: true}
}

func fuzzyFileScore(filePath, query string) int {
	if query == "" {
		return 100
	}
	lower := strings.ToLower(filePath)
	base := strings.ToLower(path.Base(filePath))
	if base == query {
		return 0
	}
	if strings.HasPrefix(base, query) {
		return 10
	}
	if idx := strings.Index(base, query); idx >= 0 {
		return 20 + idx
	}
	if idx := strings.Index(lower, query); idx >= 0 {
		return 50 + idx
	}
	// Subsequence match across full path.
	qi := 0
	for i := 0; i < len(lower) && qi < len(query); i++ {
		if lower[i] == query[qi] {
			qi++
		}
	}
	if qi == len(query) {
		return 200
	}
	return -1
}
