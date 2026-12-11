package toolrender

import (
	"fmt"
	"strings"

	"github.com/xcfyl/cobo/pkg/tui/diffview"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

// Category classifies tool calls for Cobo's cool-state NarrativeSummary.
type Category uint8

const (
	CatOther Category = iota
	CatRead
	CatSearch
	CatList
	CatEdit
	CatCommand
	CatSubagent
)

// CallInfo is a domain-agnostic descriptor passed to registered tool renderers.
type CallInfo struct {
	Name       string
	Args       map[string]any
	Result     string
	Failed     bool
	DurationMs int64
}

// Renderer customizes how a specific tool appears in collapsed summaries and approvals.
type Renderer interface {
	Category() Category
	Describe(c CallInfo) string
	ApprovalHeadline(c CallInfo) string
	Badge(c CallInfo) string
}

// LocalizedRenderer is an optional interface implemented by renderers that adapt
// labels, confirmation headlines, and badges to the Registry's active i18n.Bundle.
type LocalizedRenderer interface {
	Renderer
	DescribeLocalized(c CallInfo, loc i18n.Bundle) string
	ApprovalHeadlineLocalized(c CallInfo, loc i18n.Bundle) string
	BadgeLocalized(c CallInfo, loc i18n.Bundle) string
}

// Registry maps tool names to Renderer implementations (built-in, MCP, or extension).
type Registry struct {
	byName map[string]Renderer
	locale i18n.Bundle
}

// NewDefaultRegistry returns a Registry preloaded with standard coding-agent tool renderers
// using English (i18n.EnUS) as the default locale.
func NewDefaultRegistry() *Registry {
	r := &Registry{
		byName: make(map[string]Renderer, 25),
		locale: i18n.EnUS,
	}
	r.Register("read_file", readRenderer{})
	r.Register("view_file", readRenderer{})
	r.Register("edit_file", editRenderer{})
	r.Register("write_file", editRenderer{})
	r.Register("apply_patch", patchRenderer{})
	r.Register("shell", cmdRenderer{})
	r.Register("bash", cmdRenderer{})
	r.Register("run_command", cmdRenderer{})
	r.Register("search", searchRenderer{})
	r.Register("grep", searchRenderer{})
	r.Register("grep_search", searchRenderer{})
	r.Register("search_files", searchRenderer{})
	r.Register("glob", simpleRenderer{CatSearch, i18n.KeyToolGlob, i18n.KeyToolGlobApprove})
	r.Register("list_files", listRenderer{})
	r.Register("list_dir", listRenderer{})
	r.Register("find_files", listRenderer{})
	r.Register("start_terminal", termStartRenderer{})
	r.Register("read_terminal", simpleRenderer{CatOther, i18n.KeyToolTermRead, i18n.KeyToolTermReadApprove})
	r.Register("write_terminal", simpleRenderer{CatOther, i18n.KeyToolTermWrite, i18n.KeyToolTermWriteApprove})
	r.Register("close_terminal", simpleRenderer{CatOther, i18n.KeyToolTermClose, i18n.KeyToolTermCloseApprove})
	r.Register("run_subagent", subagentRenderer{})
	r.Register("send_subagent_message", simpleRenderer{CatSubagent, i18n.KeyToolSubagentSend, i18n.KeyToolSubagentSendApprove})
	r.Register("wait_subagent", simpleRenderer{CatSubagent, i18n.KeyToolSubagentWait, i18n.KeyToolSubagentWaitApprove})
	r.Register("git_diff", simpleRenderer{CatRead, i18n.KeyToolGitDiff, i18n.KeyToolGitDiffApprove})
	r.Register("read_skill", skillRenderer{})
	r.Register("skill_manage", simpleRenderer{CatEdit, i18n.KeyToolSkillManage, i18n.KeyToolSkillManageApprove})
	r.Register("web_search", simpleRenderer{CatSearch, i18n.KeyToolWebSearch, i18n.KeyToolWebSearchApprove})
	r.Register("web_fetch", simpleRenderer{CatRead, i18n.KeyToolWebFetch, i18n.KeyToolWebFetchApprove})
	r.Register("todo", simpleRenderer{CatOther, i18n.KeyToolTodo, i18n.KeyToolTodoApprove})
	r.Register("ask_user", simpleRenderer{CatOther, i18n.KeyToolAskUser, i18n.KeyToolAskUserApprove})
	r.Register("memory", simpleRenderer{CatOther, i18n.KeyToolMemory, i18n.KeyToolMemoryApprove})
	r.Register("session_search", simpleRenderer{CatSearch, i18n.KeyToolSessionSearch, i18n.KeyToolSessionSearchApprove})
	r.Register("search_tools", simpleRenderer{CatSearch, i18n.KeyToolSearchTools, i18n.KeyToolSearchToolsApprove})
	r.Register("lsp", simpleRenderer{CatSearch, i18n.KeyToolLSP, i18n.KeyToolLSPApprove})
	return r
}

// NewLocalizedRegistry returns a default Registry configured with loc.
// A zero-value Bundle defaults to i18n.EnUS.
func NewLocalizedRegistry(loc i18n.Bundle) *Registry {
	r := NewDefaultRegistry()
	r.SetLocale(loc)
	return r
}

// SetLocale updates the active localization bundle used for tool descriptions,
// approval headlines, badges, and narrative summaries. A zero-value Bundle resets to i18n.EnUS.
func (r *Registry) SetLocale(loc i18n.Bundle) {
	if r == nil {
		return
	}
	r.locale = normalizeLocale(loc)
}

// Locale returns the active localization bundle (defaulting to i18n.EnUS).
func (r *Registry) Locale() i18n.Bundle {
	if r == nil {
		return i18n.EnUS
	}
	return normalizeLocale(r.locale)
}

func normalizeLocale(loc i18n.Bundle) i18n.Bundle {
	if loc.ID == "" && len(loc.Messages) == 0 && loc.Fallback == nil {
		return i18n.EnUS
	}
	return loc
}

// Register binds a custom Renderer for tool name (overriding any previous entry).
func (r *Registry) Register(name string, ren Renderer) {
	if r == nil {
		return
	}
	if r.byName == nil {
		r.byName = make(map[string]Renderer)
	}
	r.byName[name] = ren
}

// Lookup finds a registered Renderer or returns the default MCP/extension fallback.
func (r *Registry) Lookup(name string) Renderer {
	if r != nil {
		if ren, ok := r.byName[name]; ok {
			return ren
		}
	}
	return fallbackRenderer{}
}

// Describe returns a concise human-readable label for c in the Registry's active locale.
func (r *Registry) Describe(c CallInfo) string {
	ren := r.Lookup(c.Name)
	if lr, ok := ren.(LocalizedRenderer); ok {
		return lr.DescribeLocalized(c, r.Locale())
	}
	return ren.Describe(c)
}

// Badge returns compact secondary stat text (e.g. "+14 -3", "42 lines", "3 matches").
func (r *Registry) Badge(c CallInfo) string {
	if c.Failed {
		return ""
	}
	ren := r.Lookup(c.Name)
	if lr, ok := ren.(LocalizedRenderer); ok {
		return lr.BadgeLocalized(c, r.Locale())
	}
	return ren.Badge(c)
}

// ApprovalHeadline returns a natural localized confirmation title.
func (r *Registry) ApprovalHeadline(c CallInfo) string {
	ren := r.Lookup(c.Name)
	if lr, ok := ren.(LocalizedRenderer); ok {
		return lr.ApprovalHeadlineLocalized(c, r.Locale())
	}
	return ren.ApprovalHeadline(c)
}

// NarrativeSummary collapses a completed group of tool calls into Cobo's signature
// single-line editorial sentence (e.g. "Read 2 files · Edit auth/session.go +14 -3 · $ go test · 0.8s").
// It is meant for the collapsed state, where the header line is the only thing visible.
func (r *Registry) NarrativeSummary(calls []CallInfo, hasReasoning bool) string {
	main, meta := r.SplitNarrativeSummary(calls, hasReasoning)
	if meta == "" {
		return main
	}
	if main == "" {
		return meta
	}
	return main + " · " + meta
}

// SplitNarrativeSummary returns the primary narrative payload separately from its
// trailing metadata (badge + duration) so renderers can reserve right-side budget
// for timing/status before truncating long commands (DESIGN.md §1.6).
func (r *Registry) SplitNarrativeSummary(calls []CallInfo, hasReasoning bool) (main, meta string) {
	if len(calls) == 0 {
		return "", ""
	}
	if len(calls) == 1 {
		desc := r.Describe(calls[0])
		if r.Lookup(calls[0].Name).Category() == CatCommand && desc != "" && !strings.HasPrefix(desc, "$ ") {
			desc = "$ " + desc
		}
		var metaParts []string
		if b := r.Badge(calls[0]); b != "" {
			metaParts = append(metaParts, b)
		}
		if calls[0].DurationMs > 0 {
			metaParts = append(metaParts, FormatDuration(calls[0].DurationMs))
		}
		return desc, strings.Join(metaParts, " · ")
	}
	t := r.tally(calls)
	if t.cmds == len(calls) {
		last := r.Describe(calls[len(calls)-1])
		if last != "" && !strings.HasPrefix(last, "$ ") {
			last = "$ " + last
		}
		if t.totalMs > 0 {
			return last, FormatDuration(t.totalMs)
		}
		return last, ""
	}

	loc := r.Locale()
	var parts []string
	if t.reads > 0 {
		parts = append(parts, t.readPhrase(loc, true))
	}
	if t.searches > 0 {
		parts = append(parts, countPhrase(loc, t.searches, i18n.KeyToolSummarySearchOne, i18n.KeyToolSummarySearch))
	}
	if t.lists > 0 {
		parts = append(parts, countPhrase(loc, t.lists, i18n.KeyToolSummaryListOne, i18n.KeyToolSummaryList))
	}
	if t.edits > 0 {
		parts = append(parts, t.editPhrase(loc, true))
	}
	if t.subagents > 0 {
		parts = append(parts, countPhrase(loc, t.subagents, i18n.KeyToolSummarySubagentOne, i18n.KeyToolSummarySubagent))
	}
	if t.lastCmd != "" {
		// Prefix with a prompt glyph so a raw command never reads as a continuation
		// of the previous phrase ("Read 1 file · cd x && ls" → "… · $ cd x && ls").
		parts = append(parts, "$ "+t.lastCmd)
	}
	if t.other > 0 {
		parts = append(parts, countPhrase(loc, t.other, i18n.KeyToolSummaryOtherOne, i18n.KeyToolSummaryOther))
	}
	if hasReasoning && len(parts) <= 2 {
		parts = append(parts, loc.T(i18n.KeyToolSummaryReasoning))
	}
	if t.totalMs > 0 {
		return strings.Join(parts, " · "), FormatDuration(t.totalMs)
	}
	return strings.Join(parts, " · "), ""
}

// OverviewSummary is the header line for an expanded (or still running) tool group.
// The individual calls are listed right below it, so this deliberately carries only
// counts (e.g. "Read 1 file · Run 1 command · 0.8s") instead of repeating a file name
// or command that the first child row already shows.
func (r *Registry) OverviewSummary(calls []CallInfo) string {
	if len(calls) == 0 {
		return ""
	}
	t := r.tally(calls)
	loc := r.Locale()
	var parts []string
	if t.reads > 0 {
		parts = append(parts, t.readPhrase(loc, false))
	}
	if t.searches > 0 {
		parts = append(parts, countPhrase(loc, t.searches, i18n.KeyToolSummarySearchOne, i18n.KeyToolSummarySearch))
	}
	if t.lists > 0 {
		parts = append(parts, countPhrase(loc, t.lists, i18n.KeyToolSummaryListOne, i18n.KeyToolSummaryList))
	}
	if t.edits > 0 {
		parts = append(parts, t.editPhrase(loc, false))
	}
	if t.subagents > 0 {
		parts = append(parts, countPhrase(loc, t.subagents, i18n.KeyToolSummarySubagentOne, i18n.KeyToolSummarySubagent))
	}
	if t.cmds > 0 {
		parts = append(parts, countPhrase(loc, t.cmds, i18n.KeyToolSummaryCmdOne, i18n.KeyToolSummaryCmd))
	}
	if t.other > 0 {
		parts = append(parts, countPhrase(loc, t.other, i18n.KeyToolSummaryOtherOne, i18n.KeyToolSummaryOther))
	}
	if t.totalMs > 0 {
		parts = append(parts, FormatDuration(t.totalMs))
	}
	return strings.Join(parts, " · ")
}

// groupTally aggregates a tool group by Category for the summary lines.
type groupTally struct {
	reads, searches, lists, subagents, cmds, other int
	edits, added, removed                          int
	readPaths                                      []string
	editedOrder                                    []string
	lastCmd                                        string
	totalMs                                        int64
}

func (r *Registry) tally(calls []CallInfo) groupTally {
	var t groupTally
	edited := make(map[string]bool)
	for _, c := range calls {
		t.totalMs += c.DurationMs
		switch r.Lookup(c.Name).Category() {
		case CatRead:
			t.reads++
			if c.Name == "read_file" {
				if p := strArg(c.Args, "path"); p != "" {
					t.readPaths = append(t.readPaths, shortPath(p))
				}
			}
		case CatSearch:
			t.searches++
		case CatList:
			t.lists++
		case CatSubagent:
			t.subagents++
		case CatCommand:
			t.cmds++
			t.lastCmd = r.Describe(c)
		case CatEdit:
			t.edits++
			addPath := func(p string) {
				if p == "" {
					return
				}
				sp := shortPath(p)
				if !edited[sp] {
					edited[sp] = true
					t.editedOrder = append(t.editedOrder, sp)
				}
			}
			if c.Name == "edit_file" {
				addPath(strArg(c.Args, "path"))
				if rawEdits, ok := c.Args["edits"].([]any); ok && len(rawEdits) > 0 {
					for _, raw := range rawEdits {
						if em, ok := raw.(map[string]any); ok {
							d := diffview.Compute("", strArg(em, "old"), strArg(em, "new"), false)
							t.added += d.Added
							t.removed += d.Removed
						}
					}
				} else {
					d := diffview.Compute("", strArg(c.Args, "old"), strArg(c.Args, "new"), boolArg(c.Args, "create"))
					t.added += d.Added
					t.removed += d.Removed
				}
			} else if c.Name == "write_file" {
				addPath(strArg(c.Args, "path"))
				content := strArg(c.Args, "content")
				if content == "" {
					content = strArg(c.Args, "new")
				}
				if content != "" {
					d := diffview.Compute("", "", content, true)
					t.added += d.Added
				}
			} else if files, ok := c.Args["files"].([]any); ok {
				for _, raw := range files {
					if m, ok := raw.(map[string]any); ok {
						addPath(strArg(m, "path"))
					}
				}
			}
		default:
			t.other++
		}
	}
	return t
}

// readPhrase names the file when exactly one was read ("Read main.go") and
// counts otherwise ("Read 3 files"). named=false always counts.
func (t groupTally) readPhrase(loc i18n.Bundle, named bool) string {
	if named && t.reads == 1 && len(t.readPaths) == 1 {
		return loc.T(i18n.KeyToolSummaryReadFile, "file", t.readPaths[0])
	}
	return countPhrase(loc, t.reads, i18n.KeyToolSummaryReadOne, i18n.KeyToolSummaryRead)
}

func (t groupTally) editPhrase(loc i18n.Bundle, named bool) string {
	stat := ""
	if t.added > 0 || t.removed > 0 {
		stat = fmt.Sprintf(" +%d", t.added)
		if t.removed > 0 {
			stat += fmt.Sprintf(" -%d", t.removed)
		}
	}
	n := len(t.editedOrder)
	if n == 0 {
		n = t.edits
	}
	if named && len(t.editedOrder) == 1 {
		return loc.T(i18n.KeyToolSummaryEditFile, "file", t.editedOrder[0], "stat", stat)
	}
	if n == 1 {
		return loc.T(i18n.KeyToolSummaryEditFilesOne, "n", n, "stat", stat)
	}
	return loc.T(i18n.KeyToolSummaryEditFiles, "n", n, "stat", stat)
}

func countPhrase(loc i18n.Bundle, n int, oneKey, manyKey i18n.Key) string {
	if n == 1 {
		return loc.T(oneKey, "n", n)
	}
	return loc.T(manyKey, "n", n)
}

// FormatDuration formats millisecond execution timings compactly.
func FormatDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60_000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dm %ds", ms/60_000, (ms%60_000+500)/1000)
}

// Built-in renderers.

type readRenderer struct{}

func (readRenderer) Category() Category           { return CatRead }
func (r readRenderer) Describe(c CallInfo) string { return r.DescribeLocalized(c, i18n.EnUS) }
func (r readRenderer) Badge(c CallInfo) string    { return r.BadgeLocalized(c, i18n.EnUS) }
func (r readRenderer) ApprovalHeadline(c CallInfo) string {
	return r.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (readRenderer) ApprovalHeadlineLocalized(c CallInfo, loc i18n.Bundle) string {
	p := strArg(c.Args, "path")
	if p == "" {
		p = loc.T(i18n.KeyToolDefaultFile)
	}
	return loc.T(i18n.KeyToolReadApprove, "target", p)
}
func (readRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	p := strArg(c.Args, "path")
	if p == "" {
		p = loc.T(i18n.KeyToolDefaultFile)
	}
	return loc.T(i18n.KeyToolRead, "target", p+lineSuffix(c.Args))
}
func (readRenderer) BadgeLocalized(c CallInfo, loc i18n.Bundle) string {
	return lineCountBadge(c.Result, loc, i18n.KeyToolBadgeLine, i18n.KeyToolBadgeLines)
}

type editRenderer struct{}

func (editRenderer) Category() Category           { return CatEdit }
func (e editRenderer) Describe(c CallInfo) string { return e.DescribeLocalized(c, i18n.EnUS) }
func (e editRenderer) Badge(c CallInfo) string    { return e.BadgeLocalized(c, i18n.EnUS) }
func (e editRenderer) ApprovalHeadline(c CallInfo) string {
	return e.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (editRenderer) ApprovalHeadlineLocalized(c CallInfo, loc i18n.Bundle) string {
	p := strArg(c.Args, "path")
	if p == "" {
		p = loc.T(i18n.KeyToolDefaultFile)
	}
	if boolArg(c.Args, "create") {
		return loc.T(i18n.KeyToolCreateApprove, "target", p)
	}
	return loc.T(i18n.KeyToolEditApprove, "target", p)
}
func (editRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	p := strArg(c.Args, "path")
	if p == "" {
		p = loc.T(i18n.KeyToolDefaultFile)
	}
	if boolArg(c.Args, "create") {
		return loc.T(i18n.KeyToolCreate, "target", p)
	}
	return loc.T(i18n.KeyToolEdit, "target", p)
}
func (editRenderer) BadgeLocalized(c CallInfo, _ i18n.Bundle) string {
	if _, ok := c.Args["new"].(string); !ok {
		return ""
	}
	d := diffview.Compute("", strArg(c.Args, "old"), strArg(c.Args, "new"), boolArg(c.Args, "create"))
	if d.Removed > 0 {
		return fmt.Sprintf("+%d -%d", d.Added, d.Removed)
	}
	return fmt.Sprintf("+%d", d.Added)
}

type patchRenderer struct{}

func (patchRenderer) Category() Category           { return CatEdit }
func (p patchRenderer) Describe(c CallInfo) string { return p.DescribeLocalized(c, i18n.EnUS) }
func (patchRenderer) Badge(CallInfo) string        { return "" }
func (p patchRenderer) ApprovalHeadline(c CallInfo) string {
	return p.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (patchRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolPatchApprove)
}
func (patchRenderer) BadgeLocalized(CallInfo, i18n.Bundle) string { return "" }
func (patchRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	files, _ := c.Args["files"].([]any)
	var names []string
	seen := make(map[string]bool, 4)
	addName := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			names = append(names, p)
		}
	}
	for _, raw := range files {
		if m, ok := raw.(map[string]any); ok {
			addName(strArg(m, "path"))
		}
	}
	if len(names) == 0 {
		if p := strArg(c.Args, "path"); p != "" {
			addName(p)
		}
	}
	if len(names) == 0 {
		for _, key := range []string{"patch", "input", "diff"} {
			rawPatch := strArg(c.Args, key)
			if rawPatch == "" {
				continue
			}
			for _, ln := range strings.Split(rawPatch, "\n") {
				t := strings.TrimSpace(ln)
				for _, pref := range []string{"*** Update File: ", "*** Add File: ", "*** Delete File: ", "+++ b/", "+++ "} {
					if strings.HasPrefix(t, pref) {
						cand := strings.TrimSpace(strings.TrimPrefix(t, pref))
						if cand != "" && cand != "/dev/null" {
							addName(cand)
						}
					}
				}
			}
		}
	}
	if len(names) == 1 {
		return loc.T(i18n.KeyToolEdit, "target", names[0])
	}
	n := max(len(files), len(names))
	key := i18n.KeyToolPatch
	if n == 1 {
		key = i18n.KeyToolPatchOne
	}
	head := loc.T(key, "n", n)
	if len(names) > 0 {
		preview := strings.Join(names[:min(3, len(names))], ", ")
		if len(names) > 3 {
			preview += "…"
		}
		return head + " · " + preview
	}
	return head
}

type cmdRenderer struct{}

func (cmdRenderer) Category() Category           { return CatCommand }
func (r cmdRenderer) Describe(c CallInfo) string { return r.DescribeLocalized(c, i18n.EnUS) }
func (r cmdRenderer) Badge(c CallInfo) string    { return r.BadgeLocalized(c, i18n.EnUS) }
func (r cmdRenderer) ApprovalHeadline(c CallInfo) string {
	return r.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (cmdRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolShellApprove)
}
func (cmdRenderer) BadgeLocalized(c CallInfo, loc i18n.Bundle) string {
	return lineCountBadge(c.Result, loc, i18n.KeyToolBadgeLine, i18n.KeyToolBadgeLines)
}
func (cmdRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	if cmdStr := compactShellScript(strArg(c.Args, "command")); cmdStr != "" {
		if cwd := strings.TrimSpace(strArg(c.Args, "cwd")); cwd != "" && cwd != "." {
			return fmt.Sprintf("(%s) %s", cwd, cmdStr)
		}
		return cmdStr
	}
	prog := strArg(c.Args, "program")
	if prog == "" {
		return loc.T(i18n.KeyToolShell)
	}
	var argv []string
	if rawArgs, ok := c.Args["args"].([]any); ok {
		for _, a := range rawArgs {
			if s, ok := a.(string); ok {
				argv = append(argv, s)
			}
		}
	}
	// Unwrap `bash|sh|zsh -c|-lc "<script>"` so nested quotes aren't mangled into '\'' noise.
	if isShellWrapper(prog) && len(argv) == 2 && (argv[0] == "-c" || argv[0] == "-lc" || argv[0] == "-cl") {
		script := compactShellScript(argv[1])
		if script != "" {
			return script
		}
	}
	parts := make([]string, 0, 1+len(argv))
	parts = append(parts, shellQuote(prog))
	for _, s := range argv {
		parts = append(parts, shellQuote(s))
	}
	return strings.Join(parts, " ")
}

func isShellWrapper(prog string) bool {
	base := prog
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 {
		base = base[idx+1:]
	}
	return base == "bash" || base == "sh" || base == "zsh"
}

func compactShellScript(raw string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(norm, "\n")
	kept := make([]string, 0, len(lines))
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, " ; ")
}

type termStartRenderer struct{}

func (termStartRenderer) Category() Category           { return CatCommand }
func (t termStartRenderer) Describe(c CallInfo) string { return t.DescribeLocalized(c, i18n.EnUS) }
func (termStartRenderer) Badge(CallInfo) string        { return "" }
func (t termStartRenderer) ApprovalHeadline(c CallInfo) string {
	return t.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (termStartRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolTermStartApprove)
}
func (termStartRenderer) BadgeLocalized(CallInfo, i18n.Bundle) string { return "" }
func (termStartRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	if strArg(c.Args, "program") == "" {
		return loc.T(i18n.KeyToolTermStart)
	}
	return loc.T(i18n.KeyToolTermStartCmd, "cmd", (cmdRenderer{}).DescribeLocalized(c, loc))
}

type searchRenderer struct{}

func (searchRenderer) Category() Category           { return CatSearch }
func (s searchRenderer) Describe(c CallInfo) string { return s.DescribeLocalized(c, i18n.EnUS) }
func (s searchRenderer) Badge(c CallInfo) string    { return s.BadgeLocalized(c, i18n.EnUS) }
func (s searchRenderer) ApprovalHeadline(c CallInfo) string {
	return s.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (searchRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolSearchApprove)
}
func (searchRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	pat := strArg(c.Args, "pattern")
	if pat == "" {
		pat = loc.T(i18n.KeyToolDefaultFiles)
	}
	head := loc.T(i18n.KeyToolSearch, "pattern", pat)
	if p := strArg(c.Args, "path"); p != "" && p != "." {
		return head + " · " + p
	}
	return head
}
func (searchRenderer) BadgeLocalized(c CallInfo, loc i18n.Bundle) string {
	if strings.TrimSpace(c.Result) == "No matching lines." {
		return loc.T(i18n.KeyToolBadgeNoMatches)
	}
	return lineCountBadge(c.Result, loc, i18n.KeyToolBadgeMatch, i18n.KeyToolBadgeMatches)
}

type listRenderer struct{}

func (listRenderer) Category() Category           { return CatList }
func (l listRenderer) Describe(c CallInfo) string { return l.DescribeLocalized(c, i18n.EnUS) }
func (l listRenderer) Badge(c CallInfo) string    { return l.BadgeLocalized(c, i18n.EnUS) }
func (l listRenderer) ApprovalHeadline(c CallInfo) string {
	return l.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (listRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolListApprove)
}
func (listRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	head := loc.T(i18n.KeyToolList)
	if p := strArg(c.Args, "path"); p != "" && p != "." {
		return head + " · " + p
	}
	return head
}
func (listRenderer) BadgeLocalized(c CallInfo, loc i18n.Bundle) string {
	return lineCountBadge(c.Result, loc, i18n.KeyToolBadgeFile, i18n.KeyToolBadgeFiles)
}

type subagentRenderer struct{}

func (subagentRenderer) Category() Category           { return CatSubagent }
func (s subagentRenderer) Describe(c CallInfo) string { return s.DescribeLocalized(c, i18n.EnUS) }
func (subagentRenderer) Badge(CallInfo) string        { return "" }
func (s subagentRenderer) ApprovalHeadline(c CallInfo) string {
	return s.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (subagentRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolSubagentRunApprove)
}
func (subagentRenderer) BadgeLocalized(CallInfo, i18n.Bundle) string { return "" }
func (subagentRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	role := strArg(c.Args, "role")
	if role == "" {
		role = "task"
	}
	task := strings.Join(strings.Fields(strArg(c.Args, "task")), " ")
	if len(task) > 60 {
		task = task[:60] + "…"
	}
	head := loc.T(i18n.KeyToolSubagentRun, "role", role)
	if task != "" {
		return head + " · " + task
	}
	return head
}

type skillRenderer struct{}

func (skillRenderer) Category() Category           { return CatRead }
func (s skillRenderer) Describe(c CallInfo) string { return s.DescribeLocalized(c, i18n.EnUS) }
func (s skillRenderer) Badge(c CallInfo) string    { return s.BadgeLocalized(c, i18n.EnUS) }
func (s skillRenderer) ApprovalHeadline(c CallInfo) string {
	return s.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (skillRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolSkillReadApprove)
}
func (skillRenderer) BadgeLocalized(c CallInfo, loc i18n.Bundle) string {
	return lineCountBadge(c.Result, loc, i18n.KeyToolBadgeLine, i18n.KeyToolBadgeLines)
}
func (skillRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	s := loc.T(i18n.KeyToolSkillRead, "name", strArg(c.Args, "name"))
	if f := strArg(c.Args, "file"); f != "" && f != "SKILL.md" {
		s += " · " + f
	}
	return s
}

type simpleRenderer struct {
	cat         Category
	descKey     i18n.Key
	headlineKey i18n.Key
}

func (s simpleRenderer) Category() Category         { return s.cat }
func (s simpleRenderer) Describe(c CallInfo) string { return s.DescribeLocalized(c, i18n.EnUS) }
func (s simpleRenderer) Badge(CallInfo) string      { return "" }
func (s simpleRenderer) ApprovalHeadline(c CallInfo) string {
	return s.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (s simpleRenderer) ApprovalHeadlineLocalized(_ CallInfo, loc i18n.Bundle) string {
	return loc.T(s.headlineKey)
}
func (s simpleRenderer) BadgeLocalized(CallInfo, i18n.Bundle) string { return "" }
func (s simpleRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	desc := loc.T(s.descKey)
	if id := strArg(c.Args, "id"); id != "" {
		return desc + " · " + id
	}
	return desc
}

type fallbackRenderer struct{}

func (fallbackRenderer) Category() Category           { return CatOther }
func (f fallbackRenderer) Describe(c CallInfo) string { return f.DescribeLocalized(c, i18n.EnUS) }
func (f fallbackRenderer) Badge(c CallInfo) string    { return f.BadgeLocalized(c, i18n.EnUS) }
func (f fallbackRenderer) ApprovalHeadline(c CallInfo) string {
	return f.ApprovalHeadlineLocalized(c, i18n.EnUS)
}
func (fallbackRenderer) ApprovalHeadlineLocalized(c CallInfo, loc i18n.Bundle) string {
	return loc.T(i18n.KeyToolFallbackApprove, "name", formatToolName(c.Name, loc))
}
func (fallbackRenderer) DescribeLocalized(c CallInfo, loc i18n.Bundle) string {
	return formatToolName(c.Name, loc)
}
func (fallbackRenderer) BadgeLocalized(c CallInfo, loc i18n.Bundle) string {
	return lineCountBadge(c.Result, loc, i18n.KeyToolBadgeLine, i18n.KeyToolBadgeLines)
}

func formatToolName(name string, loc i18n.Bundle) string {
	if strings.HasPrefix(name, "mcp_") {
		rest := name[4:]
		if sep := strings.IndexByte(rest, '_'); sep > 0 {
			srv := rest[:sep]
			tool := rest[sep+1:]
			if last := strings.LastIndexByte(tool, '_'); last > 0 && len(tool)-last-1 == 8 {
				tool = tool[:last]
			}
			return loc.T(i18n.KeyToolMCPName, "server", srv, "tool", tool)
		}
	}
	if strings.HasPrefix(name, "ext_") {
		rest := name[4:]
		if sep := strings.IndexByte(rest, '_'); sep > 0 {
			return loc.T(i18n.KeyToolExtName, "namespace", rest[:sep], "tool", rest[sep+1:])
		}
	}
	return name
}

func strArg(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

func boolArg(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	b, _ := m[key].(bool)
	return b
}

func intArg(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

func lineSuffix(m map[string]any) string {
	s, e := intArg(m, "start"), intArg(m, "end")
	switch {
	case s > 0 && e > 0:
		return fmt.Sprintf(":%d-%d", s, e)
	case s > 0:
		return fmt.Sprintf(":%d+", s)
	case e > 0:
		return fmt.Sprintf(":1-%d", e)
	default:
		return ""
	}
}

func lineCountBadge(result string, loc i18n.Bundle, oneKey, manyKey i18n.Key) string {
	t := strings.TrimRight(result, "\n")
	if strings.TrimSpace(t) == "" {
		return ""
	}
	n := strings.Count(t, "\n") + 1
	if n == 1 {
		return loc.T(oneKey, "n", n)
	}
	return loc.T(manyKey, "n", n)
}

func shortPath(raw string) string {
	parts := strings.Split(raw, "/")
	if len(parts) <= 2 {
		return raw
	}
	return strings.Join(parts[len(parts)-2:], "/")
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.IndexByte("./:@%+=,-_", c) >= 0
		if !ok {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
