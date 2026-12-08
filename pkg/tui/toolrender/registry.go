package toolrender

import (
	"fmt"
	"strings"

	"cobo.local/agent/pkg/tui/diffview"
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

// Registry maps tool names to Renderer implementations (built-in, MCP, or extension).
type Registry struct {
	byName map[string]Renderer
}

// NewDefaultRegistry returns a Registry preloaded with standard coding-agent tool renderers.
func NewDefaultRegistry() *Registry {
	r := &Registry{byName: make(map[string]Renderer, 16)}
	r.Register("read_file", readRenderer{})
	r.Register("edit_file", editRenderer{})
	r.Register("apply_patch", patchRenderer{})
	r.Register("shell", cmdRenderer{})
	r.Register("search", searchRenderer{})
	r.Register("glob", simpleRenderer{CatSearch, "匹配文件", "确认匹配文件"})
	r.Register("list_files", listRenderer{})
	r.Register("start_terminal", termStartRenderer{})
	r.Register("read_terminal", simpleRenderer{CatOther, "读取终端输出", "确认读取终端"})
	r.Register("write_terminal", simpleRenderer{CatOther, "向终端写入", "确认写入终端"})
	r.Register("close_terminal", simpleRenderer{CatOther, "关闭终端", "确认关闭终端"})
	r.Register("run_subagent", subagentRenderer{})
	r.Register("send_subagent_message", simpleRenderer{CatSubagent, "向子 Agent 发消息", "确认发送子 Agent 消息"})
	r.Register("wait_subagent", simpleRenderer{CatSubagent, "等待子 Agent 返回", "确认等待子 Agent"})
	r.Register("git_diff", simpleRenderer{CatRead, "查看 Git diff", "确认查看 diff"})
	r.Register("read_skill", skillRenderer{})
	r.Register("skill_manage", simpleRenderer{CatEdit, "管理 Skill", "确认写入 Skill"})
	r.Register("web_search", simpleRenderer{CatSearch, "联网搜索", "确认联网搜索"})
	r.Register("web_fetch", simpleRenderer{CatRead, "抓取网页", "确认抓取网页"})
	r.Register("todo", simpleRenderer{CatOther, "更新任务清单", "确认更新任务清单"})
	r.Register("ask_user", simpleRenderer{CatOther, "向用户提问", "请回答问题"})
	r.Register("memory", simpleRenderer{CatOther, "读写本地记忆", "确认修改记忆"})
	r.Register("session_search", simpleRenderer{CatSearch, "检索历史会话", "确认检索历史会话"})
	r.Register("search_tools", simpleRenderer{CatSearch, "按需激活工具", "确认激活工具"})
	r.Register("lsp", simpleRenderer{CatSearch, "LSP 代码分析", "确认执行 LSP 查询"})
	return r
}

// Register binds a custom Renderer for tool name (overriding any previous entry).
func (r *Registry) Register(name string, ren Renderer) {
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

// Describe returns a concise human-readable label for c.
func (r *Registry) Describe(c CallInfo) string { return r.Lookup(c.Name).Describe(c) }

// Badge returns compact secondary stat text (e.g. "+14 -3", "42 行", "3 处匹配").
func (r *Registry) Badge(c CallInfo) string {
	if c.Failed {
		return ""
	}
	return r.Lookup(c.Name).Badge(c)
}

// ApprovalHeadline returns a natural Chinese confirmation title.
func (r *Registry) ApprovalHeadline(c CallInfo) string {
	return r.Lookup(c.Name).ApprovalHeadline(c)
}

// NarrativeSummary collapses a completed group of tool calls into Cobo's signature
// single-line editorial sentence (e.g. "读 2 文件 · 改 auth/session.go +14 -3 · go test ... · 0.8s").
func (r *Registry) NarrativeSummary(calls []CallInfo, hasReasoning bool) string {
	if len(calls) == 0 {
		return ""
	}
	if len(calls) == 1 {
		desc := r.Describe(calls[0])
		parts := []string{desc}
		if b := r.Badge(calls[0]); b != "" {
			parts = append(parts, b)
		}
		if calls[0].DurationMs > 0 {
			parts = append(parts, FormatDuration(calls[0].DurationMs))
		}
		return strings.Join(parts, " · ")
	}
	allCmd := true
	for _, c := range calls {
		if r.Lookup(c.Name).Category() != CatCommand {
			allCmd = false
			break
		}
	}
	var totalMs int64
	for _, c := range calls {
		totalMs += c.DurationMs
	}
	if allCmd {
		last := r.Describe(calls[len(calls)-1])
		if totalMs > 0 {
			return last + " · " + FormatDuration(totalMs)
		}
		return last
	}

	var reads, searches, lists, subagents, other, added, removed int
	edited := make(map[string]bool)
	var editedOrder []string
	var lastCmd string

	for _, c := range calls {
		switch r.Lookup(c.Name).Category() {
		case CatRead:
			reads++
		case CatSearch:
			searches++
		case CatList:
			lists++
		case CatSubagent:
			subagents++
		case CatCommand:
			lastCmd = r.Describe(c)
		case CatEdit:
			if c.Name == "edit_file" {
				if p := strArg(c.Args, "path"); p != "" {
					sp := shortPath(p)
					if !edited[sp] {
						edited[sp] = true
						editedOrder = append(editedOrder, sp)
					}
				}
				d := diffview.Compute("", strArg(c.Args, "old"), strArg(c.Args, "new"), boolArg(c.Args, "create"))
				added += d.Added
				removed += d.Removed
			} else if files, ok := c.Args["files"].([]any); ok {
				for _, raw := range files {
					if m, ok := raw.(map[string]any); ok {
						if p := strArg(m, "path"); p != "" {
							sp := shortPath(p)
							if !edited[sp] {
								edited[sp] = true
								editedOrder = append(editedOrder, sp)
							}
						}
					}
				}
			}
		default:
			other++
		}
	}

	var parts []string
	if reads > 0 {
		parts = append(parts, fmt.Sprintf("读 %d 文件", reads))
	}
	if searches > 0 {
		parts = append(parts, fmt.Sprintf("搜 %d", searches))
	}
	if lists > 0 {
		parts = append(parts, fmt.Sprintf("列 %d", lists))
	}
	if len(editedOrder) > 0 {
		stat := ""
		if added > 0 || removed > 0 {
			stat = fmt.Sprintf(" +%d", added)
			if removed > 0 {
				stat += fmt.Sprintf(" -%d", removed)
			}
		}
		if len(editedOrder) == 1 {
			parts = append(parts, "改 "+editedOrder[0]+stat)
		} else {
			parts = append(parts, fmt.Sprintf("改 %d 文件%s", len(editedOrder), stat))
		}
	}
	if subagents > 0 {
		parts = append(parts, fmt.Sprintf("子 Agent ×%d", subagents))
	}
	if lastCmd != "" {
		parts = append(parts, lastCmd)
	}
	if other > 0 {
		parts = append(parts, fmt.Sprintf("其余 %d", other))
	}
	if hasReasoning && len(parts) <= 2 {
		parts = append(parts, "含思考")
	}
	if totalMs > 0 {
		parts = append(parts, FormatDuration(totalMs))
	}
	return strings.Join(parts, " · ")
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

func (readRenderer) Category() Category               { return CatRead }
func (readRenderer) ApprovalHeadline(CallInfo) string { return "确认读取文件" }
func (readRenderer) Describe(c CallInfo) string {
	p := strArg(c.Args, "path")
	if p == "" {
		p = "文件"
	}
	return "读取 " + p + lineSuffix(c.Args)
}
func (readRenderer) Badge(c CallInfo) string { return lineCountBadge(c.Result, "行") }

type editRenderer struct{}

func (editRenderer) Category() Category               { return CatEdit }
func (editRenderer) ApprovalHeadline(CallInfo) string { return "确认修改文件" }
func (editRenderer) Describe(c CallInfo) string {
	verb := "修改 "
	if boolArg(c.Args, "create") {
		verb = "新建 "
	}
	p := strArg(c.Args, "path")
	if p == "" {
		p = "文件"
	}
	return verb + p
}
func (editRenderer) Badge(c CallInfo) string {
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

func (patchRenderer) Category() Category               { return CatEdit }
func (patchRenderer) ApprovalHeadline(CallInfo) string { return "确认应用补丁" }
func (patchRenderer) Badge(CallInfo) string            { return "" }
func (patchRenderer) Describe(c CallInfo) string {
	files, _ := c.Args["files"].([]any)
	var names []string
	for _, raw := range files {
		if m, ok := raw.(map[string]any); ok {
			if p := strArg(m, "path"); p != "" {
				names = append(names, p)
			}
		}
	}
	preview := strings.Join(names[:min(3, len(names))], ", ")
	if len(names) > 3 {
		preview += "…"
	}
	if preview != "" {
		return fmt.Sprintf("批量补丁 %d 个文件 · %s", len(files), preview)
	}
	return fmt.Sprintf("批量补丁 %d 个文件", len(files))
}

type cmdRenderer struct{}

func (cmdRenderer) Category() Category               { return CatCommand }
func (cmdRenderer) ApprovalHeadline(CallInfo) string { return "确认运行命令" }
func (cmdRenderer) Badge(c CallInfo) string          { return lineCountBadge(c.Result, "行") }
func (cmdRenderer) Describe(c CallInfo) string {
	if cmdStr := compactShellScript(strArg(c.Args, "command")); cmdStr != "" {
		if cwd := strings.TrimSpace(strArg(c.Args, "cwd")); cwd != "" && cwd != "." {
			return fmt.Sprintf("(%s) %s", cwd, cmdStr)
		}
		return cmdStr
	}
	prog := strArg(c.Args, "program")
	if prog == "" {
		return "运行命令"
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

func (termStartRenderer) Category() Category               { return CatCommand }
func (termStartRenderer) ApprovalHeadline(CallInfo) string { return "确认启动终端" }
func (termStartRenderer) Badge(CallInfo) string            { return "" }
func (termStartRenderer) Describe(c CallInfo) string {
	if strArg(c.Args, "program") == "" {
		return "启动终端"
	}
	return "启动终端 " + (cmdRenderer{}).Describe(c)
}

type searchRenderer struct{}

func (searchRenderer) Category() Category               { return CatSearch }
func (searchRenderer) ApprovalHeadline(CallInfo) string { return "确认搜索文件" }
func (searchRenderer) Describe(c CallInfo) string {
	pat := strArg(c.Args, "pattern")
	if pat == "" {
		pat = "文件"
	}
	if p := strArg(c.Args, "path"); p != "" && p != "." {
		return "搜索 " + pat + " · " + p
	}
	return "搜索 " + pat
}
func (searchRenderer) Badge(c CallInfo) string {
	if strings.TrimSpace(c.Result) == "No matching lines." {
		return "无匹配"
	}
	return lineCountBadge(c.Result, "处匹配")
}

type listRenderer struct{}

func (listRenderer) Category() Category               { return CatList }
func (listRenderer) ApprovalHeadline(CallInfo) string { return "确认列出文件" }
func (listRenderer) Describe(c CallInfo) string {
	if p := strArg(c.Args, "path"); p != "" && p != "." {
		return "列出文件 · " + p
	}
	return "列出文件"
}
func (listRenderer) Badge(c CallInfo) string { return lineCountBadge(c.Result, "个文件") }

type subagentRenderer struct{}

func (subagentRenderer) Category() Category               { return CatSubagent }
func (subagentRenderer) ApprovalHeadline(CallInfo) string { return "确认委派子 Agent" }
func (subagentRenderer) Badge(CallInfo) string            { return "" }
func (subagentRenderer) Describe(c CallInfo) string {
	role := strArg(c.Args, "role")
	if role == "" {
		role = "task"
	}
	task := strings.Join(strings.Fields(strArg(c.Args, "task")), " ")
	if len(task) > 60 {
		task = task[:60] + "…"
	}
	if task != "" {
		return fmt.Sprintf("委派子 Agent %s · %s", role, task)
	}
	return "委派子 Agent " + role
}

type skillRenderer struct{}

func (skillRenderer) Category() Category               { return CatRead }
func (skillRenderer) ApprovalHeadline(CallInfo) string { return "确认读取 Skill" }
func (skillRenderer) Badge(c CallInfo) string          { return lineCountBadge(c.Result, "行") }
func (skillRenderer) Describe(c CallInfo) string {
	s := "读取 Skill " + strArg(c.Args, "name")
	if f := strArg(c.Args, "file"); f != "" && f != "SKILL.md" {
		s += " · " + f
	}
	return s
}

type simpleRenderer struct {
	cat      Category
	desc     string
	headline string
}

func (s simpleRenderer) Category() Category               { return s.cat }
func (s simpleRenderer) ApprovalHeadline(CallInfo) string { return s.headline }
func (s simpleRenderer) Badge(CallInfo) string            { return "" }
func (s simpleRenderer) Describe(c CallInfo) string {
	if id := strArg(c.Args, "id"); id != "" {
		return s.desc + " · " + id
	}
	return s.desc
}

type fallbackRenderer struct{}

func (fallbackRenderer) Category() Category { return CatOther }
func (fallbackRenderer) ApprovalHeadline(c CallInfo) string {
	return "确认调用 " + formatToolName(c.Name)
}
func (fallbackRenderer) Describe(c CallInfo) string { return formatToolName(c.Name) }
func (fallbackRenderer) Badge(c CallInfo) string    { return lineCountBadge(c.Result, "行") }

func formatToolName(name string) string {
	if strings.HasPrefix(name, "mcp_") {
		rest := name[4:]
		if sep := strings.IndexByte(rest, '_'); sep > 0 {
			srv := rest[:sep]
			tool := rest[sep+1:]
			if last := strings.LastIndexByte(tool, '_'); last > 0 && len(tool)-last-1 == 8 {
				tool = tool[:last]
			}
			return "MCP " + srv + " / " + tool
		}
	}
	if strings.HasPrefix(name, "ext_") {
		rest := name[4:]
		if sep := strings.IndexByte(rest, '_'); sep > 0 {
			return "扩展 " + rest[:sep] + " / " + rest[sep+1:]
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

func lineCountBadge(result, unit string) string {
	t := strings.TrimRight(result, "\n")
	if strings.TrimSpace(t) == "" {
		return ""
	}
	return fmt.Sprintf("%d %s", strings.Count(t, "\n")+1, unit)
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
