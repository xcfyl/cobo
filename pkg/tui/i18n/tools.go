package i18n

// Tool rendering, approval headline, badge, and narrative summary keys.
const (
	KeyToolDefaultFile  Key = "tool.default_file"
	KeyToolDefaultFiles Key = "tool.default_files"

	KeyToolRead          Key = "tool.read"
	KeyToolReadApprove   Key = "tool.read.approve"
	KeyToolEdit          Key = "tool.edit"
	KeyToolEditApprove   Key = "tool.edit.approve"
	KeyToolCreate        Key = "tool.create"
	KeyToolCreateApprove Key = "tool.create.approve"
	KeyToolPatchOne      Key = "tool.patch.one"
	KeyToolPatch         Key = "tool.patch"
	KeyToolPatchApprove  Key = "tool.patch.approve"
	KeyToolShell         Key = "tool.shell"
	KeyToolShellApprove  Key = "tool.shell.approve"
	KeyToolSearch        Key = "tool.search"
	KeyToolSearchApprove Key = "tool.search.approve"
	KeyToolGlob          Key = "tool.glob"
	KeyToolGlobApprove   Key = "tool.glob.approve"
	KeyToolList          Key = "tool.list"
	KeyToolListApprove   Key = "tool.list.approve"

	KeyToolTermStart        Key = "tool.term.start"
	KeyToolTermStartCmd     Key = "tool.term.start_cmd"
	KeyToolTermStartApprove Key = "tool.term.start.approve"
	KeyToolTermRead         Key = "tool.term.read"
	KeyToolTermReadApprove  Key = "tool.term.read.approve"
	KeyToolTermWrite        Key = "tool.term.write"
	KeyToolTermWriteApprove Key = "tool.term.write.approve"
	KeyToolTermClose        Key = "tool.term.close"
	KeyToolTermCloseApprove Key = "tool.term.close.approve"

	KeyToolSubagentRun         Key = "tool.subagent.run"
	KeyToolSubagentRunApprove  Key = "tool.subagent.run.approve"
	KeyToolSubagentSend        Key = "tool.subagent.send"
	KeyToolSubagentSendApprove Key = "tool.subagent.send.approve"
	KeyToolSubagentWait        Key = "tool.subagent.wait"
	KeyToolSubagentWaitApprove Key = "tool.subagent.wait.approve"

	KeyToolGitDiff              Key = "tool.git_diff"
	KeyToolGitDiffApprove       Key = "tool.git_diff.approve"
	KeyToolSkillRead            Key = "tool.skill.read"
	KeyToolSkillReadApprove     Key = "tool.skill.read.approve"
	KeyToolSkillManage          Key = "tool.skill.manage"
	KeyToolSkillManageApprove   Key = "tool.skill.manage.approve"
	KeyToolWebSearch            Key = "tool.web_search"
	KeyToolWebSearchApprove     Key = "tool.web_search.approve"
	KeyToolWebFetch             Key = "tool.web_fetch"
	KeyToolWebFetchApprove      Key = "tool.web_fetch.approve"
	KeyToolTodo                 Key = "tool.todo"
	KeyToolTodoApprove          Key = "tool.todo.approve"
	KeyToolAskUser              Key = "tool.ask_user"
	KeyToolAskUserApprove       Key = "tool.ask_user.approve"
	KeyToolMemory               Key = "tool.memory"
	KeyToolMemoryApprove        Key = "tool.memory.approve"
	KeyToolSessionSearch        Key = "tool.session_search"
	KeyToolSessionSearchApprove Key = "tool.session_search.approve"
	KeyToolSearchTools          Key = "tool.search_tools"
	KeyToolSearchToolsApprove   Key = "tool.search_tools.approve"
	KeyToolLSP                  Key = "tool.lsp"
	KeyToolLSPApprove           Key = "tool.lsp.approve"

	KeyToolMCPName         Key = "tool.mcp_name"
	KeyToolExtName         Key = "tool.ext_name"
	KeyToolFallbackApprove Key = "tool.fallback.approve"

	KeyToolBadgeLine      Key = "tool.badge.line"
	KeyToolBadgeLines     Key = "tool.badge.lines"
	KeyToolBadgeMatch     Key = "tool.badge.match"
	KeyToolBadgeMatches   Key = "tool.badge.matches"
	KeyToolBadgeNoMatches Key = "tool.badge.no_matches"
	KeyToolBadgeFile      Key = "tool.badge.file"
	KeyToolBadgeFiles     Key = "tool.badge.files"

	KeyToolSummaryReadFile     Key = "tool.summary.read.file"
	KeyToolSummaryReadOne      Key = "tool.summary.read.one"
	KeyToolSummaryRead         Key = "tool.summary.read"
	KeyToolSummarySearchOne    Key = "tool.summary.search.one"
	KeyToolSummarySearch       Key = "tool.summary.search"
	KeyToolSummaryListOne      Key = "tool.summary.list.one"
	KeyToolSummaryList         Key = "tool.summary.list"
	KeyToolSummaryEditFile     Key = "tool.summary.edit.file"
	KeyToolSummaryEditFilesOne Key = "tool.summary.edit.files.one"
	KeyToolSummaryEditFiles    Key = "tool.summary.edit.files"
	KeyToolSummarySubagentOne  Key = "tool.summary.subagent.one"
	KeyToolSummarySubagent     Key = "tool.summary.subagent"
	KeyToolSummaryCmdOne       Key = "tool.summary.cmd.one"
	KeyToolSummaryCmd          Key = "tool.summary.cmd"
	KeyToolSummaryOtherOne     Key = "tool.summary.other.one"
	KeyToolSummaryOther        Key = "tool.summary.other"
	KeyToolSummaryReasoning    Key = "tool.summary.reasoning"
)

func init() {
	enTools := map[Key]string{
		KeyToolDefaultFile:  "file",
		KeyToolDefaultFiles: "files",

		KeyToolRead:          "Read {target}",
		KeyToolReadApprove:   "Confirm reading {target}",
		KeyToolEdit:          "Edit {target}",
		KeyToolEditApprove:   "Confirm editing {target}",
		KeyToolCreate:        "Create {target}",
		KeyToolCreateApprove: "Confirm creating {target}",
		KeyToolPatchOne:      "Patch {n} file",
		KeyToolPatch:         "Patch {n} files",
		KeyToolPatchApprove:  "Confirm applying patch",
		KeyToolShell:         "Run command",
		KeyToolShellApprove:  "Confirm running command",
		KeyToolSearch:        "Search {pattern}",
		KeyToolSearchApprove: "Confirm searching files",
		KeyToolGlob:          "Match files",
		KeyToolGlobApprove:   "Confirm matching files",
		KeyToolList:          "List files",
		KeyToolListApprove:   "Confirm listing files",

		KeyToolTermStart:        "Start terminal",
		KeyToolTermStartCmd:     "Start terminal {cmd}",
		KeyToolTermStartApprove: "Confirm starting terminal",
		KeyToolTermRead:         "Read terminal output",
		KeyToolTermReadApprove:  "Confirm reading terminal",
		KeyToolTermWrite:        "Write to terminal",
		KeyToolTermWriteApprove: "Confirm writing to terminal",
		KeyToolTermClose:        "Close terminal",
		KeyToolTermCloseApprove: "Confirm closing terminal",

		KeyToolSubagentRun:         "Delegate subagent {role}",
		KeyToolSubagentRunApprove:  "Confirm delegating subagent",
		KeyToolSubagentSend:        "Message subagent",
		KeyToolSubagentSendApprove: "Confirm messaging subagent",
		KeyToolSubagentWait:        "Wait for subagent",
		KeyToolSubagentWaitApprove: "Confirm waiting for subagent",

		KeyToolGitDiff:              "View Git diff",
		KeyToolGitDiffApprove:       "Confirm viewing diff",
		KeyToolSkillRead:            "Read skill {name}",
		KeyToolSkillReadApprove:     "Confirm reading skill",
		KeyToolSkillManage:          "Manage skill",
		KeyToolSkillManageApprove:   "Confirm updating skill",
		KeyToolWebSearch:            "Web search",
		KeyToolWebSearchApprove:     "Confirm web search",
		KeyToolWebFetch:             "Fetch webpage",
		KeyToolWebFetchApprove:      "Confirm fetching webpage",
		KeyToolTodo:                 "Update task list",
		KeyToolTodoApprove:          "Confirm updating task list",
		KeyToolAskUser:              "Ask user",
		KeyToolAskUserApprove:       "Please answer the question",
		KeyToolMemory:               "Access local memory",
		KeyToolMemoryApprove:        "Confirm updating memory",
		KeyToolSessionSearch:        "Search past sessions",
		KeyToolSessionSearchApprove: "Confirm searching past sessions",
		KeyToolSearchTools:          "Activate tools on demand",
		KeyToolSearchToolsApprove:   "Confirm activating tools",
		KeyToolLSP:                  "LSP code analysis",
		KeyToolLSPApprove:           "Confirm running LSP query",

		KeyToolMCPName:         "MCP {server} / {tool}",
		KeyToolExtName:         "Ext {namespace} / {tool}",
		KeyToolFallbackApprove: "Confirm calling {name}",

		KeyToolBadgeLine:      "{n} line",
		KeyToolBadgeLines:     "{n} lines",
		KeyToolBadgeMatch:     "{n} match",
		KeyToolBadgeMatches:   "{n} matches",
		KeyToolBadgeNoMatches: "no matches",
		KeyToolBadgeFile:      "{n} file",
		KeyToolBadgeFiles:     "{n} files",

		KeyToolSummaryReadFile:     "Read {file}",
		KeyToolSummaryReadOne:      "Read {n} file",
		KeyToolSummaryRead:         "Read {n} files",
		KeyToolSummarySearchOne:    "Search {n} time",
		KeyToolSummarySearch:       "Search {n} times",
		KeyToolSummaryListOne:      "List {n} directory",
		KeyToolSummaryList:         "List {n} directories",
		KeyToolSummaryEditFile:     "Edit {file}{stat}",
		KeyToolSummaryEditFilesOne: "Edit {n} file{stat}",
		KeyToolSummaryEditFiles:    "Edit {n} files{stat}",
		KeyToolSummarySubagentOne:  "Delegate {n} subagent",
		KeyToolSummarySubagent:     "Delegate {n} subagents",
		KeyToolSummaryCmdOne:       "Run {n} command",
		KeyToolSummaryCmd:          "Run {n} commands",
		KeyToolSummaryOtherOne:     "{n} other call",
		KeyToolSummaryOther:        "{n} other calls",
		KeyToolSummaryReasoning:    "with reasoning",
	}

	zhTools := map[Key]string{
		KeyToolDefaultFile:  "文件",
		KeyToolDefaultFiles: "文件",

		KeyToolRead:          "读取 {target}",
		KeyToolReadApprove:   "确认读取文件",
		KeyToolEdit:          "修改 {target}",
		KeyToolEditApprove:   "确认修改文件",
		KeyToolCreate:        "新建 {target}",
		KeyToolCreateApprove: "确认新建文件",
		KeyToolPatchOne:      "批量补丁 {n} 个文件",
		KeyToolPatch:         "批量补丁 {n} 个文件",
		KeyToolPatchApprove:  "确认应用补丁",
		KeyToolShell:         "运行命令",
		KeyToolShellApprove:  "确认运行命令",
		KeyToolSearch:        "搜索 {pattern}",
		KeyToolSearchApprove: "确认搜索文件",
		KeyToolGlob:          "匹配文件",
		KeyToolGlobApprove:   "确认匹配文件",
		KeyToolList:          "列出文件",
		KeyToolListApprove:   "确认列出文件",

		KeyToolTermStart:        "启动终端",
		KeyToolTermStartCmd:     "启动终端 {cmd}",
		KeyToolTermStartApprove: "确认启动终端",
		KeyToolTermRead:         "读取终端输出",
		KeyToolTermReadApprove:  "确认读取终端",
		KeyToolTermWrite:        "向终端写入",
		KeyToolTermWriteApprove: "确认写入终端",
		KeyToolTermClose:        "关闭终端",
		KeyToolTermCloseApprove: "确认关闭终端",

		KeyToolSubagentRun:         "委派子 Agent {role}",
		KeyToolSubagentRunApprove:  "确认委派子 Agent",
		KeyToolSubagentSend:        "向子 Agent 发消息",
		KeyToolSubagentSendApprove: "确认发送子 Agent 消息",
		KeyToolSubagentWait:        "等待子 Agent 返回",
		KeyToolSubagentWaitApprove: "确认等待子 Agent",

		KeyToolGitDiff:              "查看 Git diff",
		KeyToolGitDiffApprove:       "确认查看 diff",
		KeyToolSkillRead:            "读取 Skill {name}",
		KeyToolSkillReadApprove:     "确认读取 Skill",
		KeyToolSkillManage:          "管理 Skill",
		KeyToolSkillManageApprove:   "确认写入 Skill",
		KeyToolWebSearch:            "联网搜索",
		KeyToolWebSearchApprove:     "确认联网搜索",
		KeyToolWebFetch:             "抓取网页",
		KeyToolWebFetchApprove:      "确认抓取网页",
		KeyToolTodo:                 "更新任务清单",
		KeyToolTodoApprove:          "确认更新任务清单",
		KeyToolAskUser:              "向用户提问",
		KeyToolAskUserApprove:       "请回答问题",
		KeyToolMemory:               "读写本地记忆",
		KeyToolMemoryApprove:        "确认修改记忆",
		KeyToolSessionSearch:        "检索历史会话",
		KeyToolSessionSearchApprove: "确认检索历史会话",
		KeyToolSearchTools:          "按需激活工具",
		KeyToolSearchToolsApprove:   "确认激活工具",
		KeyToolLSP:                  "LSP 代码分析",
		KeyToolLSPApprove:           "确认执行 LSP 查询",

		KeyToolMCPName:         "MCP {server} / {tool}",
		KeyToolExtName:         "扩展 {namespace} / {tool}",
		KeyToolFallbackApprove: "确认调用 {name}",

		KeyToolBadgeLine:      "{n} 行",
		KeyToolBadgeLines:     "{n} 行",
		KeyToolBadgeMatch:     "{n} 处匹配",
		KeyToolBadgeMatches:   "{n} 处匹配",
		KeyToolBadgeNoMatches: "无匹配",
		KeyToolBadgeFile:      "{n} 个文件",
		KeyToolBadgeFiles:     "{n} 个文件",

		KeyToolSummaryReadFile:     "读取 {file}",
		KeyToolSummaryReadOne:      "读取 {n} 个文件",
		KeyToolSummaryRead:         "读取 {n} 个文件",
		KeyToolSummarySearchOne:    "搜索 {n} 次",
		KeyToolSummarySearch:       "搜索 {n} 次",
		KeyToolSummaryListOne:      "浏览 {n} 个目录",
		KeyToolSummaryList:         "浏览 {n} 个目录",
		KeyToolSummaryEditFile:     "修改 {file}{stat}",
		KeyToolSummaryEditFilesOne: "修改 {n} 个文件{stat}",
		KeyToolSummaryEditFiles:    "修改 {n} 个文件{stat}",
		KeyToolSummarySubagentOne:  "委派 {n} 个子 Agent",
		KeyToolSummarySubagent:     "委派 {n} 个子 Agent",
		KeyToolSummaryCmdOne:       "运行 {n} 条命令",
		KeyToolSummaryCmd:          "运行 {n} 条命令",
		KeyToolSummaryOtherOne:     "其他 {n} 项",
		KeyToolSummaryOther:        "其他 {n} 项",
		KeyToolSummaryReasoning:    "含思考",
	}

	for k, v := range enTools {
		EnUS.Messages[k] = v
	}
	for k, v := range zhTools {
		ZhCN.Messages[k] = v
	}
}
