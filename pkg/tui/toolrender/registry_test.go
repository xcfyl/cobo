package toolrender

import (
	"strings"
	"testing"

	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

type customRenderer struct{}

func (customRenderer) Category() Category               { return CatOther }
func (customRenderer) Describe(c CallInfo) string       { return "自定义 " + c.Name }
func (customRenderer) ApprovalHeadline(CallInfo) string { return "确认自定义" }
func (customRenderer) Badge(CallInfo) string            { return "v2" }

func TestDefaultRegistryDescribeBadgeAndApproval(t *testing.T) {
	reg := NewDefaultRegistry()
	if reg.Locale().ID != i18n.EnUS.ID {
		t.Fatalf("default locale should be %q, got %q", i18n.EnUS.ID, reg.Locale().ID)
	}

	editCall := CallInfo{
		Name: "edit_file",
		Args: map[string]any{"path": "auth/session.go", "old": "a\nb\n", "new": "a\nc\nd\n"},
	}
	if got := reg.Describe(editCall); got != "Edit auth/session.go" {
		t.Fatalf("edit describe got %q", got)
	}
	if got := reg.Badge(editCall); got != "+2 -1" {
		t.Fatalf("edit badge got %q", got)
	}
	if got := reg.ApprovalHeadline(editCall); got != "Confirm editing auth/session.go" {
		t.Fatalf("edit approval got %q", got)
	}

	createCall := CallInfo{
		Name: "edit_file",
		Args: map[string]any{"path": "new.go", "create": true, "new": "package main\n"},
	}
	if got := reg.Describe(createCall); got != "Create new.go" {
		t.Fatalf("create describe got %q", got)
	}
	if got := reg.ApprovalHeadline(createCall); got != "Confirm creating new.go" {
		t.Fatalf("create approval got %q", got)
	}

	readCall := CallInfo{
		Name:   "read_file",
		Args:   map[string]any{"path": "main.go", "start": 10, "end": 20},
		Result: "line1\n",
	}
	if got := reg.Describe(readCall); got != "Read main.go:10-20" {
		t.Fatalf("read describe got %q", got)
	}
	if got := reg.Badge(readCall); got != "1 line" {
		t.Fatalf("read badge got %q", got)
	}
	if got := reg.ApprovalHeadline(readCall); got != "Confirm reading main.go" {
		t.Fatalf("read approval got %q", got)
	}

	cmdCall := CallInfo{
		Name:   "shell",
		Args:   map[string]any{"command": "go test ./..."},
		Result: "ok 1\nok 2\n",
	}
	if got := reg.Describe(cmdCall); got != "go test ./..." {
		t.Fatalf("cmd describe got %q", got)
	}
	if got := reg.Badge(cmdCall); got != "2 lines" {
		t.Fatalf("cmd badge got %q", got)
	}
	if got := reg.ApprovalHeadline(cmdCall); got != "Confirm running command" {
		t.Fatalf("cmd approval got %q", got)
	}

	wrappedShell := CallInfo{
		Name: "shell",
		Args: map[string]any{"command": "grep -n 'Scrim' -r pkg/tui | head -20"},
	}
	if got := reg.Describe(wrappedShell); got != "grep -n 'Scrim' -r pkg/tui | head -20" {
		t.Fatalf("expected unwrapped shell script without escaped quotes, got %q", got)
	}

	searchCall := CallInfo{
		Name:   "search",
		Args:   map[string]any{"pattern": "TODO", "path": "pkg/tui"},
		Result: "a.go:1\nb.go:2\nc.go:3\n",
	}
	if got := reg.Describe(searchCall); got != "Search TODO · pkg/tui" {
		t.Fatalf("search describe got %q", got)
	}
	if got := reg.Badge(searchCall); got != "3 matches" {
		t.Fatalf("search badge got %q", got)
	}
	noMatch := CallInfo{Name: "search", Result: "No matching lines.\n"}
	if got := reg.Describe(noMatch); got != "Search files" {
		t.Fatalf("empty search describe got %q", got)
	}
	if got := reg.Badge(noMatch); got != "no matches" {
		t.Fatalf("no matches badge got %q", got)
	}

	listCall := CallInfo{
		Name:   "list_files",
		Args:   map[string]any{"path": "pkg"},
		Result: "a.go\nb.go\n",
	}
	if got := reg.Describe(listCall); got != "List files · pkg" {
		t.Fatalf("list describe got %q", got)
	}
	if got := reg.Badge(listCall); got != "2 files" {
		t.Fatalf("list badge got %q", got)
	}

	patchCall := CallInfo{
		Name: "apply_patch",
		Args: map[string]any{
			"files": []any{
				map[string]any{"path": "a.go"},
				map[string]any{"path": "b.go"},
			},
		},
	}
	if got := reg.Describe(patchCall); got != "Patch 2 files · a.go, b.go" {
		t.Fatalf("patch describe got %q", got)
	}

	// Failed calls hide positive stat badges.
	failed := editCall
	failed.Failed = true
	if got := reg.Badge(failed); got != "" {
		t.Fatalf("failed badge should be empty, got %q", got)
	}
}

func TestLocalizedRegistryZhCN(t *testing.T) {
	reg := NewLocalizedRegistry(i18n.ZhCN)
	if reg.Locale().ID != i18n.ZhCN.ID {
		t.Fatalf("locale should be %q, got %q", i18n.ZhCN.ID, reg.Locale().ID)
	}

	editCall := CallInfo{
		Name: "edit_file",
		Args: map[string]any{"path": "auth/session.go", "old": "a\nb\n", "new": "a\nc\nd\n"},
	}
	if got := reg.Describe(editCall); got != "修改 auth/session.go" {
		t.Fatalf("zh edit describe got %q", got)
	}
	if got := reg.Badge(editCall); got != "+2 -1" {
		t.Fatalf("zh edit badge got %q", got)
	}
	if got := reg.ApprovalHeadline(editCall); got != "确认修改文件" {
		t.Fatalf("zh edit approval got %q", got)
	}

	createCall := CallInfo{
		Name: "edit_file",
		Args: map[string]any{"path": "new.go", "create": true},
	}
	if got := reg.Describe(createCall); got != "新建 new.go" {
		t.Fatalf("zh create describe got %q", got)
	}
	if got := reg.ApprovalHeadline(createCall); got != "确认新建文件" {
		t.Fatalf("zh create approval got %q", got)
	}

	readCall := CallInfo{
		Name:   "read_file",
		Args:   map[string]any{"path": "main.go"},
		Result: "a\nb\nc\n",
	}
	if got := reg.Describe(readCall); got != "读取 main.go" {
		t.Fatalf("zh read describe got %q", got)
	}
	if got := reg.Badge(readCall); got != "3 行" {
		t.Fatalf("zh read badge got %q", got)
	}
	if got := reg.ApprovalHeadline(readCall); got != "确认读取文件" {
		t.Fatalf("zh read approval got %q", got)
	}

	patchCall := CallInfo{
		Name: "apply_patch",
		Args: map[string]any{
			"files": []any{
				map[string]any{"path": "a.go"},
				map[string]any{"path": "b.go"},
			},
		},
	}
	if got := reg.Describe(patchCall); got != "批量补丁 2 个文件 · a.go, b.go" {
		t.Fatalf("zh patch describe got %q", got)
	}
	if got := reg.ApprovalHeadline(patchCall); got != "确认应用补丁" {
		t.Fatalf("zh patch approval got %q", got)
	}

	searchCall := CallInfo{
		Name:   "search",
		Args:   map[string]any{"pattern": "TODO", "path": "pkg/tui"},
		Result: "1\n2\n3\n",
	}
	if got := reg.Describe(searchCall); got != "搜索 TODO · pkg/tui" {
		t.Fatalf("zh search describe got %q", got)
	}
	if got := reg.Badge(searchCall); got != "3 处匹配" {
		t.Fatalf("zh search badge got %q", got)
	}
	if got := reg.Badge(CallInfo{Name: "search", Result: "No matching lines."}); got != "无匹配" {
		t.Fatalf("zh no matches badge got %q", got)
	}

	listCall := CallInfo{Name: "list_files", Args: map[string]any{"path": "pkg"}, Result: "a.go\nb.go\n"}
	if got := reg.Describe(listCall); got != "列出文件 · pkg" {
		t.Fatalf("zh list describe got %q", got)
	}
	if got := reg.Badge(listCall); got != "2 个文件" {
		t.Fatalf("zh list badge got %q", got)
	}

	subCall := CallInfo{Name: "run_subagent", Args: map[string]any{"role": "reviewer", "task": "check diff"}}
	if got := reg.Describe(subCall); got != "委派子 Agent reviewer · check diff" {
		t.Fatalf("zh subagent describe got %q", got)
	}

	skillCall := CallInfo{Name: "read_skill", Args: map[string]any{"name": "go-test", "file": "ref.md"}}
	if got := reg.Describe(skillCall); got != "读取 Skill go-test · ref.md" {
		t.Fatalf("zh skill describe got %q", got)
	}

	extCall := CallInfo{Name: "ext_lint_check"}
	if got := reg.Describe(extCall); got != "扩展 lint / check" {
		t.Fatalf("zh ext describe got %q", got)
	}
	if got := reg.ApprovalHeadline(extCall); got != "确认调用 扩展 lint / check" {
		t.Fatalf("zh ext approval got %q", got)
	}

	// Simple registered tools preserve exact Chinese labels.
	if got := reg.Describe(CallInfo{Name: "glob"}); got != "匹配文件" {
		t.Fatalf("zh glob describe got %q", got)
	}
	if got := reg.ApprovalHeadline(CallInfo{Name: "ask_user"}); got != "请回答问题" {
		t.Fatalf("zh ask_user approval got %q", got)
	}
	if got := reg.Describe(CallInfo{Name: "read_terminal", Args: map[string]any{"id": "t1"}}); got != "读取终端输出 · t1" {
		t.Fatalf("zh read_terminal describe got %q", got)
	}

	// SetLocale dynamically switches between locales; zero Bundle falls back to EnUS.
	reg.SetLocale(i18n.EnUS)
	if got := reg.Describe(editCall); got != "Edit auth/session.go" {
		t.Fatalf("switched en edit describe got %q", got)
	}
	reg.SetLocale(i18n.Bundle{})
	if reg.Locale().ID != i18n.EnUS.ID {
		t.Fatalf("zero bundle should reset to %q, got %q", i18n.EnUS.ID, reg.Locale().ID)
	}
}

func TestMCPAndExtensionFallbackAndOverride(t *testing.T) {
	reg := NewDefaultRegistry()
	mcp := CallInfo{Name: "mcp_github_list_prs"}
	if got := reg.Describe(mcp); got != "MCP github / list_prs" {
		t.Fatalf("mcp describe got %q", got)
	}
	if got := reg.ApprovalHeadline(mcp); got != "Confirm calling MCP github / list_prs" {
		t.Fatalf("mcp approval got %q", got)
	}
	ext := CallInfo{Name: "ext_lint_check"}
	if got := reg.Describe(ext); got != "Ext lint / check" {
		t.Fatalf("ext describe got %q", got)
	}

	// Custom plain Renderer remains 100% backwards-compatible.
	reg.Register("ext_lint_check", customRenderer{})
	if got := reg.Describe(ext); got != "自定义 ext_lint_check" {
		t.Fatalf("override describe got %q", got)
	}
	if got := reg.Badge(ext); got != "v2" {
		t.Fatalf("override badge got %q", got)
	}
	if got := reg.ApprovalHeadline(ext); got != "确认自定义" {
		t.Fatalf("override approval got %q", got)
	}
}

func TestNarrativeSummaryVariants(t *testing.T) {
	enReg := NewDefaultRegistry()
	zhReg := NewLocalizedRegistry(i18n.ZhCN)

	if enReg.NarrativeSummary(nil, false) != "" {
		t.Fatal("empty calls should produce empty summary")
	}

	single := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "main.go"}, Result: "a\nb\nc\n", DurationMs: 250},
	}
	if got := enReg.NarrativeSummary(single, false); got != "Read main.go · 3 lines · 250ms" {
		t.Fatalf("en single summary got %q", got)
	}
	if got := zhReg.NarrativeSummary(single, false); got != "读取 main.go · 3 行 · 250ms" {
		t.Fatalf("zh single summary got %q", got)
	}

	allCmd := []CallInfo{
		{Name: "shell", Args: map[string]any{"command": "gofmt -w ."}, DurationMs: 120},
		{Name: "shell", Args: map[string]any{"command": "go vet ./..."}, DurationMs: 900},
	}
	s2 := enReg.NarrativeSummary(allCmd, false)
	if !strings.Contains(s2, "1.0s") {
		t.Fatalf("all-command summary missing duration: %q", s2)
	}

	mixed := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "a.go"}, DurationMs: 20},
		{Name: "read_file", Args: map[string]any{"path": "b.go"}, DurationMs: 30},
		{Name: "edit_file", Args: map[string]any{"path": "auth/session.go", "old": "1", "new": "2\n3"}, DurationMs: 50},
		{Name: "shell", Args: map[string]any{"command": "go test"}, DurationMs: 700},
	}
	if got := enReg.NarrativeSummary(mixed, true); got != "Read 2 files · Edit auth/session.go +2 -1 · $ go test · 800ms" {
		t.Fatalf("en mixed summary got %q", got)
	}
	if got := zhReg.NarrativeSummary(mixed, true); got != "读取 2 个文件 · 修改 auth/session.go +2 -1 · $ go test · 800ms" {
		t.Fatalf("zh mixed summary got %q", got)
	}
	// Expanded headers only count; the child rows carry names and commands.
	if got := enReg.OverviewSummary(mixed); got != "Read 2 files · Edit 1 file +2 -1 · Run 1 command · 800ms" {
		t.Fatalf("en mixed overview got %q", got)
	}
	if got := zhReg.OverviewSummary(mixed); got != "读取 2 个文件 · 修改 1 个文件 +2 -1 · 运行 1 条命令 · 800ms" {
		t.Fatalf("zh mixed overview got %q", got)
	}

	// One read + one command (the case from the bug report): name the file, mark the command.
	readCmd := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "cobo/HANDOFF.md", "end": 80}},
		{Name: "shell", Args: map[string]any{"command": "cd cobo && ls"}},
	}
	if got := zhReg.NarrativeSummary(readCmd, false); got != "读取 cobo/HANDOFF.md · $ cd cobo && ls" {
		t.Fatalf("zh read+cmd summary got %q", got)
	}
	if got := zhReg.OverviewSummary(readCmd); got != "读取 1 个文件 · 运行 1 条命令" {
		t.Fatalf("zh read+cmd overview got %q", got)
	}
	if got := zhReg.OverviewSummary(single[:1]); got != "读取 1 个文件 · 250ms" {
		t.Fatalf("zh single overview got %q", got)
	}
	if got := enReg.OverviewSummary(allCmd); got != "Run 2 commands · 1.0s" {
		t.Fatalf("en all-command overview got %q", got)
	}

	allCats := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "a.go"}},
		{Name: "search", Args: map[string]any{"pattern": "x"}},
		{Name: "list_files"},
		{Name: "edit_file", Args: map[string]any{"path": "a.go", "old": "", "new": "1\n"}},
		{Name: "edit_file", Args: map[string]any{"path": "b.go", "old": "", "new": "2\n"}},
		{Name: "run_subagent", Args: map[string]any{"role": "r"}},
		{Name: "todo"},
	}
	if got := enReg.NarrativeSummary(allCats, false); got != "Read a.go · Search 1 time · List 1 directory · Edit 2 files +2 · Delegate 1 subagent · 1 other call" {
		t.Fatalf("en all-cats summary got %q", got)
	}
	if got := zhReg.NarrativeSummary(allCats, false); got != "读取 a.go · 搜索 1 次 · 浏览 1 个目录 · 修改 2 个文件 +2 · 委派 1 个子 Agent · 其他 1 项" {
		t.Fatalf("zh all-cats summary got %q", got)
	}

	withReason := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "a.go"}},
		{Name: "search", Args: map[string]any{"pattern": "x"}},
	}
	if got := enReg.NarrativeSummary(withReason, true); got != "Read a.go · Search 1 time · with reasoning" {
		t.Fatalf("en reasoning summary got %q", got)
	}
	if got := zhReg.NarrativeSummary(withReason, true); got != "读取 a.go · 搜索 1 次 · 含思考" {
		t.Fatalf("zh reasoning summary got %q", got)
	}
}

func TestCustomExtendedBundle(t *testing.T) {
	custom := i18n.Extend(i18n.EnUS, "en-custom", map[i18n.Key]string{
		i18n.KeyToolEdit: "Modify {target}",
	})
	reg := NewLocalizedRegistry(custom)
	editCall := CallInfo{Name: "edit_file", Args: map[string]any{"path": "main.go"}}
	if got := reg.Describe(editCall); got != "Modify main.go" {
		t.Fatalf("custom override describe got %q", got)
	}
	if got := reg.ApprovalHeadline(editCall); got != "Confirm editing main.go" {
		t.Fatalf("custom fallback approval got %q", got)
	}
}

func TestSplitNarrativeSummaryAndShellPrefix(t *testing.T) {
	zhReg := NewLocalizedRegistry(i18n.ZhCN)
	calls := []CallInfo{
		{Name: "read_file", Args: map[string]any{"path": "pkg/calc/calc.go"}, DurationMs: 120},
		{Name: "shell", Args: map[string]any{"command": "go test ./pkg/calc"}, DurationMs: 482},
	}
	mainSum, metaSum := zhReg.SplitNarrativeSummary(calls, false)
	if !strings.Contains(mainSum, "$ go test ./pkg/calc") {
		t.Fatalf("expected '$ ' shell prefix in main summary, got %q", mainSum)
	}
	if metaSum != "602ms" {
		t.Fatalf("expected split meta duration '602ms', got %q", metaSum)
	}
	if strings.Contains(mainSum, "602ms") {
		t.Fatalf("duration should be split out of mainSum, got %q", mainSum)
	}
}
