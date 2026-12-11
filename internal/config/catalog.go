package config

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// SettingKind classifies how a configuration entry is formatted, edited, and validated.
type SettingKind string

const (
	KindBool       SettingKind = "bool"
	KindEnum       SettingKind = "enum"
	KindInt        SettingKind = "int"
	KindFloat      SettingKind = "float"
	KindString     SettingKind = "string"
	KindStringList SettingKind = "stringList"
	KindJSON       SettingKind = "json"
)

// SettingCategory groups related settings inside interactive configuration UIs.
type SettingCategory string

const (
	CatCore   SettingCategory = "core"
	CatSafety SettingCategory = "safety"
	CatTools  SettingCategory = "tools"
	CatUI     SettingCategory = "ui"
)

// CategoryTitle returns the localized heading for cat.
func CategoryTitle(cat SettingCategory, zh bool) string {
	switch cat {
	case CatCore:
		if zh {
			return "核心与执行"
		}
		return "CORE & EXECUTION"
	case CatSafety:
		if zh {
			return "预算与安全"
		}
		return "BUDGET & SAFETY"
	case CatTools:
		if zh {
			return "工具与上下文"
		}
		return "TOOLS & CONTEXT"
	case CatUI:
		if zh {
			return "界面与外观"
		}
		return "INTERFACE"
	default:
		return strings.ToUpper(string(cat))
	}
}

// SettingSpec is the declarative single source of truth for a Cobo setting's
// schema metadata, constraints, trust boundary, and bilingual documentation.
type SettingSpec struct {
	Key           string
	Category      SettingCategory
	Kind          SettingKind
	Options       []string // Enum candidates
	Optional      bool     // Empty input clears / unsets this key
	DefaultHint   string
	RangeHint     string
	EnvVar        string
	RequiresTrust bool
	Secret        bool
	ClientLocal   bool // Stored in client-local state (e.g. ~/.cobo/tui.json), never written to cobod config.json
	LabelEN       string
	LabelZH       string
	DescEN        string
	DescZH        string
}

// Label returns the localized human-friendly name for the setting.
func (s SettingSpec) Label(zh bool) string {
	if zh && s.LabelZH != "" {
		return s.LabelZH
	}
	if s.LabelEN != "" {
		return s.LabelEN
	}
	return s.Key
}

// Description returns the localized explanation for the setting.
func (s SettingSpec) Description(zh bool) string {
	if zh && s.DescZH != "" {
		return s.DescZH
	}
	return s.DescEN
}

var catalog = []SettingSpec{
	// Core & Execution
	{
		Key: "mode", Category: CatCore, Kind: KindEnum,
		Options: []string{"read-only", "workspace-write", "full-access"},
		DefaultHint: "workspace-write", EnvVar: "COBO_MODE", RequiresTrust: true,
		LabelEN: "Execution Mode", LabelZH: "默认执行模式",
		DescEN: "Default OS sandbox mode for new sessions: read-only (plan only), workspace-write (sandboxed workspace + /tmp), or full-access (unrestricted host). Also updates the current session immediately.",
		DescZH: "新会话默认的 OS 沙箱模式：read-only（只读规划）、workspace-write（工作区与 /tmp 沙箱写入）或 full-access（完全访问）。在此修改也会同步更新当前会话模式。",
	},
	{
		Key: "reasoningEffort", Category: CatCore, Kind: KindEnum,
		Options: []string{"", "off", "low", "medium", "high", "max"}, Optional: true,
		DefaultHint: "provider default", EnvVar: "COBO_REASONING_EFFORT",
		LabelEN: "Reasoning Effort", LabelZH: "默认推理深度",
		DescEN: "Default reasoning/thinking effort requested from reasoning-capable models (empty inherits the provider default).",
		DescZH: "向支持深度推理的模型请求的默认思考深度（留空则沿用模型提供商默认值）。",
	},
	{
		Key: "thinkingBudget", Category: CatCore, Kind: KindInt, Optional: true,
		DefaultHint: "auto", RangeHint: "0..200000",
		LabelEN: "Thinking Token Budget", LabelZH: "思考 Token 预算",
		DescEN: "Explicit extended-thinking token budget for models that accept a numeric budget (0 disables budget override).",
		DescZH: "面向支持显式思考预算的模型的最大思考 Token 数（0 表示不强制覆写）。",
	},
	{
		Key: "roleReasoning", Category: CatCore, Kind: KindJSON, Optional: true,
		DefaultHint: `{"explore":"off"}`,
		LabelEN: "Per-Role Reasoning", LabelZH: "子 Agent 角色推理深度",
		DescEN: "JSON map overriding reasoningEffort per subagent role (e.g. {\"explore\":\"off\",\"review\":\"medium\"}) to avoid wasting reasoning tokens on fast searches.",
		DescZH: "按子 Agent 角色覆写推理深度的 JSON 映射（例如 {\"explore\":\"off\",\"review\":\"medium\"}），避免只读探索浪费推理 Token。",
	},
	{
		Key: "defaultModel", Category: CatCore, Kind: KindString, Optional: true,
		DefaultHint: "active profile", EnvVar: "COBO_MODEL",
		LabelEN: "Default Model Profile", LabelZH: "默认模型配置",
		DescEN: "Default provider profile ID or name used when creating a new session without an explicit model.",
		DescZH: "新建会话且未指定模型时默认使用的 Provider Profile 名称或 ID。",
	},
	{
		Key: "compactModel", Category: CatCore, Kind: KindString, Optional: true,
		DefaultHint: "same as active", EnvVar: "COBO_COMPACT_MODEL",
		LabelEN: "Compaction Model", LabelZH: "上下文压缩专用模型",
		DescEN: "Optional cheaper/faster model profile used exclusively for context compaction summaries (empty uses the session model).",
		DescZH: "可选的上下文压缩专用模型（更低成本/更快）；留空时直接使用当前会话模型。",
	},
	{
		Key: "maxTurns", Category: CatCore, Kind: KindInt,
		DefaultHint: "100", RangeHint: "1..500",
		LabelEN: "Max Turns per Run", LabelZH: "单次运行最大回合数",
		DescEN: "Maximum model-tool interaction turns allowed in a single run before producing a final summary.",
		DescZH: "单次任务运行中允许的最大「模型-工具」交互回合数，达到上限后自动总结收尾。",
	},
	{
		Key: "maxParallel", Category: CatCore, Kind: KindInt,
		DefaultHint: "4", RangeHint: "1..32",
		LabelEN: "Max Parallel Tool Calls", LabelZH: "同轮最大并行工具数",
		DescEN: "Maximum number of read-only tool calls executed concurrently within a single assistant turn.",
		DescZH: "单个模型回合内允许并发执行的最大只读工具调用数量。",
	},
	{
		Key: "workers", Category: CatCore, Kind: KindInt,
		DefaultHint: "4", RangeHint: "1..32", EnvVar: "COBO_WORKERS",
		LabelEN: "Daemon Worker Pool", LabelZH: "后台并发 Worker 数",
		DescEN: "Number of concurrent background run workers in cobod across different workspaces.",
		DescZH: "后台守护进程 cobod 跨工作区同时执行任务的最大并发 Worker 数量。",
	},
	{
		Key: "doomLoopThreshold", Category: CatCore, Kind: KindInt,
		DefaultHint: "3", RangeHint: "0 (off) or 2..20", RequiresTrust: true,
		LabelEN: "Doom-Loop Threshold", LabelZH: "死循环熔断阈值",
		DescEN: "Consecutive identical stagnant tool calls or failures before Cobo nudges or halts a runaway loop (0 disables).",
		DescZH: "连续重复停滞调用或连续工具失败达到该次数时自动提醒或熔断（0 表示关闭）。",
	},
	{
		Key: "deferBuiltinTools", Category: CatCore, Kind: KindBool,
		DefaultHint: "true",
		LabelEN: "Defer Low-Frequency Tools", LabelZH: "延迟加载低频内置工具",
		DescEN: "Hide infrequently used built-in tools behind search_tools until needed, keeping system prompts compact and cache hit rates high.",
		DescZH: "将低频内置工具收拢在 search_tools 后按需激活，显著减少每轮 Token 开销并提升缓存命中率。",
	},
	{
		Key: "autoStartDaemon", Category: CatCore, Kind: KindBool,
		DefaultHint: "true",
		LabelEN: "Auto-Start Daemon", LabelZH: "自动拉起后台守护进程",
		DescEN: "Automatically start local cobod when launching cobo if no daemon is currently reachable.",
		DescZH: "启动 cobo 时若本机 cobod 尚未运行，自动在后台拉起守护进程。",
	},
	{
		Key: "snapshot", Category: CatCore, Kind: KindBool,
		DefaultHint: "true", RequiresTrust: true,
		LabelEN: "Git Undo Snapshots", LabelZH: "Git 每回合撤销快照",
		DescEN: "Automatically capture isolated incremental Git checkpoints before each turn so /rewind can roll back file changes cleanly.",
		DescZH: "每回合执行前自动记录独立的增量 Git 检查点，便于随时通过 /rewind 无损回滚文件改动。",
	},

	// Budget & Safety
	{
		Key: "maxRunCostUSD", Category: CatSafety, Kind: KindFloat, Optional: true,
		DefaultHint: "unlimited", RangeHint: "0..10000", EnvVar: "COBO_MAX_RUN_COST_USD", RequiresTrust: true,
		LabelEN: "Max Cost per Run (USD)", LabelZH: "单次运行费用上限（美元）",
		DescEN: "Hard server-enforced USD spending cap for a single run (0 or empty disables the cap).",
		DescZH: "服务端强制执行的单次任务最大费用上限（美元）；0 或留空表示不限制。",
	},
	{
		Key: "maxDailyCostUSD", Category: CatSafety, Kind: KindFloat, Optional: true,
		DefaultHint: "unlimited", RangeHint: "0..100000", EnvVar: "COBO_MAX_DAILY_COST_USD", RequiresTrust: true,
		LabelEN: "Max Daily Cost (USD)", LabelZH: "每日累计费用上限（美元）",
		DescEN: "Hard server-enforced USD spending cap across all runs in a UTC day (0 or empty disables).",
		DescZH: "服务端强制执行的单日（UTC）累计最大费用上限（美元）；0 或留空表示不限制。",
	},
	{
		Key: "sandbox.allowNetwork", Category: CatSafety, Kind: KindBool,
		DefaultHint: "false", RequiresTrust: true,
		LabelEN: "Sandbox Outbound Network", LabelZH: "沙箱出站网络访问",
		DescEN: "Allow outbound network connections from sandboxed shell/PTY commands in workspace-write mode (disabled by default for safety).",
		DescZH: "允许 workspace-write 沙箱中的 shell/PTY 命令访问外部网络（默认关闭以确保安全）。",
	},
	{
		Key: "sandbox.writablePaths", Category: CatSafety, Kind: KindStringList, Optional: true,
		DefaultHint: "[]", RequiresTrust: true,
		LabelEN: "Sandbox Extra Writable Paths", LabelZH: "沙箱额外可写目录",
		DescEN: "Additional host directories writable in workspace-write mode (comma-separated or JSON array). Sensitive credential dirs remain blocked.",
		DescZH: "在 workspace-write 模式下额外放行写入的目录列表（支持逗号分隔或 JSON 数组）；敏感凭据目录仍强制拦截。",
	},
	{
		Key: "sandbox.extraReadDirs", Category: CatSafety, Kind: KindStringList, Optional: true,
		DefaultHint: "[]", RequiresTrust: true,
		LabelEN: "Sandbox Extra Read Dirs", LabelZH: "沙箱额外只读目录",
		DescEN: "Additional read-only host directories exposed to sandboxed commands and read_file (useful for custom SDKs or linked Git repos).",
		DescZH: "向沙箱子进程与 read_file 额外开放只读权限的外部目录列表（适用于自定义工具链或外部依赖仓库）。",
	},
	{
		Key: "policy.allowNetwork", Category: CatSafety, Kind: KindBool,
		DefaultHint: "false", RequiresTrust: true,
		LabelEN: "Policy Allow Network", LabelZH: "策略层允许联网",
		DescEN: "Legacy/policy-level network toggle merged with sandbox.allowNetwork when determining shell network access.",
		DescZH: "与 sandbox.allowNetwork 合并生效的策略层网络开关。",
	},
	{
		Key: "policy.requireApproval", Category: CatSafety, Kind: KindStringList, Optional: true,
		DefaultHint: `["skill_manage"]`,
		LabelEN: "Require Approval Rules", LabelZH: "需人工审批规则",
		DescEN: "Tool or pattern rules (e.g. shell:git push, skill_manage, mcp:remote) that pause and ask for user confirmation before running.",
		DescZH: "执行前强制暂停并请求确认的工具或命令规则（如 shell:git push、skill_manage、mcp:remote）。",
	},
	{
		Key: "policy.allow", Category: CatSafety, Kind: KindStringList, Optional: true,
		DefaultHint: "[]", RequiresTrust: true,
		LabelEN: "Auto-Allow Rules", LabelZH: "自动放行规则",
		DescEN: "Tool or command pattern rules explicitly pre-approved without prompting (requires workspace trust if set at project scope).",
		DescZH: "显式免审批自动放行的工具或命令规则（若写在项目级配置中需先信任工作区）。",
	},
	{
		Key: "policy.deny", Category: CatSafety, Kind: KindStringList, Optional: true,
		DefaultHint: "[]",
		LabelEN: "Deny Rules", LabelZH: "禁止执行规则",
		DescEN: "Tool or command patterns unconditionally blocked from executing.",
		DescZH: "无条件拒绝执行的工具或命令匹配规则。",
	},
	{
		Key: "policy.disabled", Category: CatSafety, Kind: KindStringList, Optional: true,
		DefaultHint: "[]",
		LabelEN: "Disabled Tools", LabelZH: "禁用工具列表",
		DescEN: "Tool names completely hidden and removed from the model's active toolset.",
		DescZH: "从模型可用工具集中完全隐藏并禁用的工具名称列表。",
	},

	// Tools & Context
	{
		Key: "memory.enabled", Category: CatTools, Kind: KindBool,
		DefaultHint: "true",
		LabelEN: "Cross-Session Memory", LabelZH: "跨会话持久记忆",
		DescEN: "Enable reading and updating transparent Markdown project/user memory indexed by MEMORY.md.",
		DescZH: "启用基于 MEMORY.md 索引的透明 Markdown 跨会话持久记忆读写。",
	},
	{
		Key: "memory.maxIndexBytes", Category: CatTools, Kind: KindInt,
		DefaultHint: "8192", RangeHint: "512..65536",
		LabelEN: "Memory Index Budget (Bytes)", LabelZH: "记忆索引注入上限（字节）",
		DescEN: "Maximum byte size of MEMORY.md injected into the system prompt per run.",
		DescZH: "每次运行注入系统提示词的 MEMORY.md 最大字节预算。",
	},
	{
		Key: "lsp.enabled", Category: CatTools, Kind: KindBool,
		DefaultHint: "true",
		LabelEN: "Built-in LSP Tool", LabelZH: "启用内置 LSP 工具",
		DescEN: "Enable on-demand Language Server Protocol support (diagnostics, definition, references, hover, symbols) inside the sandbox.",
		DescZH: "按需在沙箱内启动语言服务器，提供诊断、跳转定义、引用查找、悬停文档与符号检索。",
	},
	{
		Key: "lsp.autoDiagnostics", Category: CatTools, Kind: KindBool,
		DefaultHint: "true",
		LabelEN: "Post-Edit Auto Diagnostics", LabelZH: "编辑后自动诊断",
		DescEN: "Automatically append fresh LSP compiler/type errors right after edit_file, write_file, or apply_patch.",
		DescZH: "在 edit_file / write_file / apply_patch 完成后自动附带最新 LSP 编译与类型诊断结果。",
	},
	{
		Key: "web.fetch.enabled", Category: CatTools, Kind: KindBool,
		DefaultHint: "true",
		LabelEN: "Web Fetch Tool", LabelZH: "启用网页抓取工具",
		DescEN: "Enable the SSRF-protected web_fetch tool for reading external documentation URLs.",
		DescZH: "启用带 SSRF 防护的 web_fetch 工具以读取外部技术文档页面。",
	},
	{
		Key: "web.fetch.timeoutSeconds", Category: CatTools, Kind: KindInt,
		DefaultHint: "20", RangeHint: "1..120",
		LabelEN: "Web Fetch Timeout (s)", LabelZH: "网页抓取超时（秒）",
		DescEN: "HTTP request timeout in seconds for each web_fetch call.",
		DescZH: "单次 web_fetch 请求的网络超时秒数。",
	},
	{
		Key: "web.fetch.maxBytes", Category: CatTools, Kind: KindInt,
		DefaultHint: "2097152", RangeHint: "1024..16777216",
		LabelEN: "Web Fetch Max Bytes", LabelZH: "网页抓取最大字节数",
		DescEN: "Maximum response body size read by web_fetch before truncating (default 2 MiB).",
		DescZH: "单次 web_fetch 允许读取的最大响应体字节数（默认 2 MiB）。",
	},
	{
		Key: "web.search.provider", Category: CatTools, Kind: KindEnum,
		Options: []string{"", "tavily", "brave", "exa", "firecrawl", "searxng"}, Optional: true,
		DefaultHint: "disabled", EnvVar: "COBO_WEB_SEARCH_PROVIDER",
		LabelEN: "Web Search Provider", LabelZH: "网页搜索引擎",
		DescEN: "Search backend enabling the web_search tool (tavily, brave, exa, firecrawl, or self-hosted searxng; empty disables).",
		DescZH: "启用 web_search 工具所使用的搜索引擎（支持 tavily、brave、exa、firecrawl 或自建 searxng；留空关闭）。",
	},
	{
		Key: "web.search.endpoint", Category: CatTools, Kind: KindString, Optional: true,
		DefaultHint: "provider default", EnvVar: "COBO_WEB_SEARCH_ENDPOINT",
		LabelEN: "Web Search Endpoint", LabelZH: "搜索自定义端点",
		DescEN: "Custom API base URL for self-hosted SearXNG or proxied search providers.",
		DescZH: "用于自建 SearXNG 或代理转发的自定义搜索接口地址。",
	},
	{
		Key: "web.search.apiKey", Category: CatTools, Kind: KindString, Optional: true,
		DefaultHint: "unset", EnvVar: "COBO_WEB_SEARCH_API_KEY", Secret: true,
		LabelEN: "Web Search API Key", LabelZH: "搜索服务 API Key",
		DescEN: "API key for web.search.provider (supports ${ENV_VAR} references so secrets stay out of project files).",
		DescZH: "网页搜索服务的 API Key（推荐使用 ${ENV_VAR} 环境变量引用，避免在文件中明文存储）。",
	},

	// Interface
	{
		Key: "ui.themeId", Category: CatUI, Kind: KindEnum,
		Options: []string{"phosphor-moss", "paper-draft", "graphite-amber", "titanium-mono", "vesper-ember", "obsidian-lens"},
		DefaultHint: "auto (dark/light)", EnvVar: "COBO_THEME",
		LabelEN: "Color Theme", LabelZH: "界面光学主题",
		DescEN: "Calibrated Chronicle Tape color theme (dark and paper-light palettes). Takes effect immediately in the TUI.",
		DescZH: "Chronicle Tape 光学配色主题（含深色与纸感浅色），保存后立即刷新当前界面。",
	},
	{
		Key: "ui.language", Category: CatUI, Kind: KindEnum,
		Options: []string{"en", "zh"},
		DefaultHint: "en", EnvVar: "COBO_LANG",
		LabelEN: "Interface Language", LabelZH: "界面语言",
		DescEN: "Display language for the TUI chrome, overlays, and setting descriptions (English or 简体中文). Takes effect immediately.",
		DescZH: "终端界面、弹窗与配置项说明的显示语言（English 或 简体中文），保存后立即生效。",
	},
	{
		Key: "ui.transparent", Category: CatUI, Kind: KindBool, ClientLocal: true,
		DefaultHint: "false",
		LabelEN: "Transparent Glass Canvas", LabelZH: "透明玻璃背景",
		DescEN: "TUI-only setting stored in ~/.cobo/tui.json: use your terminal emulator's native translucent background instead of an opaque Canvas fill. Takes effect immediately.",
		DescZH: "终端端侧专属设置（保存在 ~/.cobo/tui.json）：使用终端模拟器自身的透明/毛玻璃背景替代不透明画布，保存后立即生效。",
	},
	{
		Key: "ui.splitDiff", Category: CatUI, Kind: KindBool,
		DefaultHint: "true",
		LabelEN: "Side-by-Side Diff", LabelZH: "双栏并排 Diff",
		DescEN: "Cross-client preference: prefer side-by-side split view in the Git Diff inspector when viewport width permits. Takes effect immediately.",
		DescZH: "跨端共享偏好：宽屏下在 Git Diff 查看器中优先使用左右双栏并排视图，保存后立即生效。",
	},
	{
		Key: "ui.sideOpen", Category: CatUI, Kind: KindBool, ClientLocal: true,
		DefaultHint: "false",
		LabelEN: "Session Inspector Open", LabelZH: "侧边会话概览状态",
		DescEN: "TUI-only setting stored in ~/.cobo/tui.json: remember whether the Session Overview inspector drawer (Ctrl+B) is open.",
		DescZH: "终端端侧专属设置（保存在 ~/.cobo/tui.json）：记住会话概览面板（Ctrl+B）的默认展开状态。",
	},
}

// Catalog returns a copy of all documented configuration settings in display order.
func Catalog() []SettingSpec {
	out := make([]SettingSpec, len(catalog))
	copy(out, catalog)
	return out
}

// LookupSpec looks up schema metadata for a dot-separated config key.
func LookupSpec(key string) (SettingSpec, bool) {
	k := strings.TrimSpace(key)
	for _, s := range catalog {
		if s.Key == k {
			return s, true
		}
	}
	return SettingSpec{}, false
}

// ParseSettingInput parses a user-entered string into the typed Go value suitable
// for PatchFile / PATCH /v1/config according to spec. Empty input on optional
// settings returns nil (which deletes the key from the target scope).
func ParseSettingInput(spec SettingSpec, raw string) (any, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		if spec.Optional {
			return nil, nil
		}
		if spec.Kind == KindString {
			return "", nil
		}
		return nil, fmt.Errorf("value is required for %s", spec.Key)
	}
	switch spec.Kind {
	case KindBool:
		switch strings.ToLower(s) {
		case "true", "on", "yes", "1":
			return true, nil
		case "false", "off", "no", "0":
			return false, nil
		default:
			return nil, fmt.Errorf("expected true or false for %s", spec.Key)
		}
	case KindEnum:
		for _, opt := range spec.Options {
			if strings.EqualFold(opt, s) {
				if opt == "" {
					return nil, nil
				}
				return opt, nil
			}
		}
		return nil, fmt.Errorf("invalid value %q for %s (allowed: %s)", s, spec.Key, strings.Join(spec.Options, ", "))
	case KindInt:
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, fmt.Errorf("expected integer for %s", spec.Key)
		}
		return n, nil
	case KindFloat:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("expected number for %s", spec.Key)
		}
		return f, nil
	case KindString:
		return s, nil
	case KindStringList:
		if strings.HasPrefix(s, "[") {
			var arr []string
			if err := json.Unmarshal([]byte(s), &arr); err != nil {
				return nil, fmt.Errorf("invalid JSON string array for %s: %w", spec.Key, err)
			}
			return arr, nil
		}
		parts := strings.Split(s, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if item := strings.TrimSpace(p); item != "" {
				out = append(out, item)
			}
		}
		return out, nil
	case KindJSON:
		var v any
		if err := json.Unmarshal([]byte(s), &v); err != nil {
			return nil, fmt.Errorf("invalid JSON for %s: %w", spec.Key, err)
		}
		return v, nil
	default:
		return parseScalar(s), nil
	}
}
