// Package i18n provides lightweight, zero-dependency localization bundles for
// reusable TUI widgets and agent components. English (EnUS) is the default;
// ZhCN is bundled out of the box and any host can supply or extend custom locales.
package i18n

import (
	"fmt"
	"strings"
)

// Key identifies a localized UI string.
type Key string

const (
	KeyOK                Key = "common.ok"
	KeyCancel            Key = "common.cancel"
	KeyClose             Key = "common.close"
	KeySave              Key = "common.save"
	KeyConfirm           Key = "common.confirm"
	KeyRetry             Key = "common.retry"
	KeySkip              Key = "common.skip"
	KeySubmit            Key = "common.submit"
	KeyOn                Key = "common.on"
	KeyOff               Key = "common.off"
	KeyLoading           Key = "common.loading"
	KeySearch            Key = "common.search"
	KeyNoMatches         Key = "common.no_matches"
	KeyEmptyList         Key = "common.empty_list"
	KeyEscClose          Key = "common.esc_close"
	KeyCopy              Key = "common.copy"
	KeyCopiedToast       Key = "common.copied_toast"
	KeyScrollBottom      Key = "scroll.to_bottom"
	KeyNewOutput         Key = "scroll.new_output"
	KeyPaletteSearch     Key = "palette.placeholder"
	KeyPaletteEmpty      Key = "palette.empty"
	KeyThemeTitle        Key = "theme.title"
	KeyThemeOpaque       Key = "theme.opaque"
	KeyThemeGlass        Key = "theme.transparent"
	KeyThemeHints        Key = "theme.hints"
	KeyThemeCurrent      Key = "theme.current"
	KeyThemeDescPhosphor Key = "theme.desc.phosphor-moss"
	KeyThemeDescPaper    Key = "theme.desc.paper-draft"
	KeyThemeDescGraphite Key = "theme.desc.graphite-amber"
	KeyThemeDescTitanium Key = "theme.desc.titanium-mono"
	KeyThemeDescVesper   Key = "theme.desc.vesper-ember"
	KeyThemeDescObsidian Key = "theme.desc.obsidian-lens"
	KeyHelpTitle         Key = "help.title"
	KeyMouseOnToast      Key = "mouse.on_toast"
	KeyMouseOffToast     Key = "mouse.off_toast"
	KeyMouseOnStatus     Key = "mouse.on_status"
	KeyMouseOffStatus    Key = "mouse.off_status"
	KeyPasteFolded       Key = "editor.paste_folded"
	KeyAllowOnce         Key = "agent.allow_once"
	KeyAllowSession      Key = "agent.allow_session"
	KeyAllowRule         Key = "agent.allow_rule"
	KeyAllowAlways       Key = "agent.allow_always"
	KeyDeny              Key = "agent.deny"
	KeyDenyWithNote      Key = "agent.deny_with_note"
	KeyApprovalTitle       Key = "agent.approval_title"
	KeyApprovalHint        Key = "agent.approval_hint"
	KeyDenyPlaceholder     Key = "agent.deny_placeholder"
	KeyReasoningFold       Key = "agent.reasoning_fold"
	KeyReasoningOpen       Key = "agent.reasoning_open"
	KeyRequestingToken     Key = "agent.requesting_token"
	KeyRetryingAttempt     Key = "agent.retrying_attempt"
	KeyRecentSessions      Key = "agent.recent_sessions"
	KeyQuestionHint        Key = "agent.question_hint"
	KeyQuestionHintSingle  Key = "agent.question_hint_single"
	KeyQuestionHintSummary Key = "agent.question_hint_summary"
	KeySteer               Key = "agent.steer"
	KeyFollowUp            Key = "agent.follow_up"
	KeyWithdraw            Key = "agent.withdraw"
	KeyCustomOption        Key = "agent.custom_option"
	KeySummaryTab          Key = "agent.summary_tab"
	KeyTrustBanner         Key = "agent.trust_banner"
	KeyTrustAction         Key = "agent.trust_action"
	KeyTodoTitle           Key = "agent.todo_title"
	KeyFooterIdle          Key = "agent.footer_idle"
	KeyFooterTyping        Key = "agent.footer_typing"
	KeyFooterRunning       Key = "agent.footer_running"
	KeyFooterNoModel       Key = "agent.footer_no_model"
	KeyShellModeTag        Key = "agent.shell_mode_tag"
	KeyWelcomeSetupTitle   Key = "agent.welcome_setup_title"
	KeyWelcomeSetupBody    Key = "agent.welcome_setup_body"
	KeyWelcomeQuickHint    Key = "agent.welcome_quick_hint"
	KeyWelcomeTagline      Key = "agent.welcome_tagline"
	KeyWelcomeCmdDesc      Key = "agent.welcome_cmd_desc"
	KeyWelcomeFileDesc     Key = "agent.welcome_file_desc"
	KeyWelcomeShellDesc    Key = "agent.welcome_shell_desc"
	KeyWelcomeThemeDesc    Key = "agent.welcome_theme_desc"
	KeyWelcomePaletteDesc  Key = "agent.welcome_palette_desc"
	KeyWelcomeHelpDesc     Key = "agent.welcome_help_desc"
	KeyPaletteHints        Key = "palette.hints"
	KeyToolFailed          Key = "tool.failed"
	KeyDevToolsTitle       Key = "devtools.title"
	KeyDevToolsDamage      Key = "devtools.damage"
	KeyDevToolsBox         Key = "devtools.box"
	KeyOutcomePkgPassed    Key = "outcome.pkg_passed"
	KeyOutcomePkgsPassed   Key = "outcome.pkgs_passed"
	KeyOutcomeTestsPassed  Key = "outcome.tests_passed"
	KeyOutcomeBuildPassed  Key = "outcome.build_passed"
	KeyOutcomeCheckPassed  Key = "outcome.check_passed"
	KeyBeatExplore         Key = "beat.explore"
	KeyBeatWorking         Key = "beat.working"
	KeyBeatReadCount       Key = "beat.read_count"
	KeyBeatSearchCount     Key = "beat.search_count"
	KeyBeatListCount       Key = "beat.list_count"
	KeyBeatCmdCount        Key = "beat.cmd_count"
	KeyBeatEditCount       Key = "beat.edit_count"
	KeyBeatRecovered       Key = "beat.recovered"
	KeyBeatExpandMore      Key = "beat.expand_more"
	KeyWorkbenchThinking   Key = "workbench.thinking"
	KeyWorkbenchExploring  Key = "workbench.exploring"
	KeyWorkbenchWorking    Key = "workbench.working"
	KeyWorkbenchVerifying  Key = "workbench.verifying"
	KeyWorkbenchCompacting Key = "workbench.compacting"
	KeyVerifyTest          Key = "verify.test"
	KeyVerifyBuild         Key = "verify.build"
	KeyVerifyLint          Key = "verify.lint"
	KeyXRayOnToast         Key = "xray.on_toast"
	KeyXRayOffToast        Key = "xray.off_toast"
	KeyThought             Key = "agent.thought"
	KeyThoughtDur          Key = "agent.thought_dur"
	KeyTagThinking         Key = "agent.tag_thinking"
	KeyMoreLines           Key = "tool.more_lines"
	KeyMoreLinesShort      Key = "tool.more_lines_short"
	KeyMoreLineShort       Key = "tool.more_line_short"
	KeyVerbShell           Key = "verb.shell"
	KeyVerbEdit            Key = "verb.edit"
	KeyVerbCreate          Key = "verb.create"
	KeyVerbRead            Key = "verb.read"
	KeyVerbSearch          Key = "verb.search"
	KeyVerbList            Key = "verb.list"
	KeyVerbTool            Key = "verb.tool"
	KeyEarlierCmds         Key = "beat.earlier_cmds"
	KeyCreatedLines        Key = "tool.created_lines"
	KeyLangTitle           Key = "lang.title"
	KeyLangHints           Key = "lang.hints"
	KeyLangCurrent         Key = "lang.current"
	KeyDiffSplit           Key = "diff.split"
	KeyDiffUnified         Key = "diff.unified"
)

// Lookup resolves a short or full locale identifier ("en", "en-US", "zh", "zh-CN")
// to a built-in Bundle.
func Lookup(code string) (Bundle, bool) {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "en", "en-us", "en_us", "english":
		return EnUS, true
	case "zh", "zh-cn", "zh_cn", "zh-hans", "chinese", "中文", "简体中文":
		return ZhCN, true
	default:
		return EnUS, false
	}
}

// CanonicalCode returns the short persisted language tag ("en" or "zh").
func CanonicalCode(b Bundle) string {
	if strings.HasPrefix(strings.ToLower(b.ID), "zh") {
		return "zh"
	}
	return "en"
}

// Bundle holds localized templates mapped by Key with an optional Fallback chain.
type Bundle struct {
	ID       string
	Messages map[Key]string
	Fallback *Bundle
}

// T resolves key and substitutes optional ("name", value) pairs into {name} tokens.
func (b Bundle) T(key Key, kv ...any) string {
	tmpl, ok := b.lookup(key)
	if !ok {
		tmpl = string(key)
	}
	if len(kv) < 2 {
		return tmpl
	}
	var pairs []string
	for i := 0; i+1 < len(kv); i += 2 {
		name, ok := kv[i].(string)
		if !ok {
			continue
		}
		pairs = append(pairs, "{"+name+"}", fmt.Sprint(kv[i+1]))
	}
	if len(pairs) == 0 {
		return tmpl
	}
	return strings.NewReplacer(pairs...).Replace(tmpl)
}

func (b Bundle) lookup(key Key) (string, bool) {
	if b.Messages != nil {
		if v, ok := b.Messages[key]; ok {
			return v, true
		}
	}
	if b.Fallback != nil {
		return b.Fallback.lookup(key)
	}
	if b.ID != EnUS.ID {
		if v, ok := EnUS.Messages[key]; ok {
			return v, true
		}
	}
	return "", false
}

// Extend creates a derived Bundle inheriting from base with selective overrides.
func Extend(base Bundle, id string, overrides map[Key]string) Bundle {
	cp := make(map[Key]string, len(overrides))
	for k, v := range overrides {
		cp[k] = v
	}
	parent := base
	return Bundle{
		ID:       id,
		Messages: cp,
		Fallback: &parent,
	}
}

// IsRecommendedOption reports whether an option label carries a standard
// English or Chinese recommendation marker.
func IsRecommendedOption(opt string) bool {
	low := strings.ToLower(opt)
	return strings.Contains(low, "(recommended)") ||
		strings.Contains(low, "[recommended]") ||
		strings.Contains(opt, "（推荐）") ||
		strings.Contains(opt, "[推荐]")
}

// SplitRecommendedOption strips a trailing recommendation marker from opt and
// returns the main label plus the clean badge text for subtle accent styling.
func SplitRecommendedOption(opt string) (mainText, badge string) {
	trimmed := strings.TrimSpace(opt)
	for _, suf := range []string{" (Recommended)", "(Recommended)", " [Recommended]", "[Recommended]", "（推荐）", " (推荐)", " [推荐]", "[推荐]"} {
		if strings.HasSuffix(trimmed, suf) {
			return strings.TrimSpace(strings.TrimSuffix(trimmed, suf)), strings.TrimSpace(strings.Trim(suf, " ()[]（）"))
		}
	}
	return trimmed, ""
}

// EnUS is the default English locale bundle.
var EnUS = Bundle{
	ID: "en-US",
	Messages: map[Key]string{
		KeyOK:                "OK",
		KeyCancel:            "Cancel",
		KeyClose:             "Close",
		KeySave:              "Save",
		KeyConfirm:           "Confirm",
		KeyRetry:             "Retry",
		KeySkip:              "Skip",
		KeySubmit:            "Submit",
		KeyOn:                "● On",
		KeyOff:               "○ Off",
		KeyLoading:           "Loading…",
		KeySearch:            "Search…",
		KeyNoMatches:         "No matches",
		KeyEmptyList:         "No items",
		KeyEscClose:          "Esc close",
		KeyCopy:              "Copy",
		KeyCopiedToast:       "Copied {count} chars · {method}",
		KeyScrollBottom:      " ↓ Bottom · End ",
		KeyNewOutput:         " ↓ New +{count} · End ",
		KeyPaletteSearch:     "Search commands or actions…",
		KeyPaletteEmpty:      "No matching commands",
		KeyThemeTitle:        "Select Theme (Live Preview)",
		KeyThemeOpaque:       "Backdrop · Solid",
		KeyThemeGlass:        "Backdrop · Glass",
		KeyThemeHints:        "↑↓ preview · g backdrop · Enter apply · Esc revert",
		KeyThemeCurrent:      "● current",
		KeyThemeDescPhosphor: "Default dark · deep phosphor green-black + emerald",
		KeyThemeDescPaper:    "Default light · architectural warm draft paper + copper ink",
		KeyThemeDescGraphite: "Pure neutral graphite + warm Leica amber",
		KeyThemeDescTitanium: "High-contrast charcoal + minimal silver titanium teal",
		KeyThemeDescVesper:   "Warm charcoal ash + matte burnished copper",
		KeyThemeDescObsidian: "Dusk deep slate + soft mist steel blue",
		KeyHelpTitle:         "Keyboard Shortcuts",
		KeyMouseOnToast:      "Mouse capture enabled (pane drag-select active)",
		KeyMouseOffToast:     "Mouse capture paused (native terminal select)",
		KeyMouseOnStatus:     "Mouse capture: ON (press m to pause for native terminal select)",
		KeyMouseOffStatus:    "Mouse capture: PAUSED (press m to restore)",
		KeyPasteFolded:       "Folded paste {label} (expands on send)",
		KeyAllowOnce:         "Allow once",
		KeyAllowSession:      "Allow {tool} for session",
		KeyAllowRule:         "Always allow rule {rule}",
		KeyAllowAlways:       "Always allow",
		KeyDeny:              "Deny",
		KeyDenyWithNote:      "Deny (type guidance note)",
		KeyApprovalTitle:       "Approval",
		KeyApprovalHint:        "↑↓ / 1–4 choose · Enter confirm · type to deny · Esc reject",
		KeyDenyPlaceholder:     "Type directly to deny with guidance note…",
		KeyReasoningFold:       "Thought",
		KeyReasoningOpen:       "Thinking",
		KeyRequestingToken:     "Thinking…",
		KeyRetryingAttempt:     "Retrying (attempt {attempt})…",
		KeyRecentSessions:      "Recent sessions",
		KeyQuestionHint:        "↑↓ move · Space toggle · 1–9 quick · Tab next · Enter confirm · Esc skip",
		KeyQuestionHintSingle:  "↑↓ move · 1–9 quick · Tab next · Enter next · Esc skip",
		KeyQuestionHintSummary: "Enter submit · ←/Tab review · Esc skip",
		KeySteer:               "Steer",
		KeyFollowUp:            "Follow-up",
		KeyWithdraw:            "Withdraw",
		KeyCustomOption:        "Type custom answer…",
		KeySummaryTab:          "Confirm",
		KeyTrustBanner:         "Untrusted workspace config detected",
		KeyTrustAction:         "Trust",
		KeyTodoTitle:           "Tasks",
		KeyFooterIdle:          "? help · ^P commands",
		KeyFooterTyping:        "↵ send · ^J newline",
		KeyFooterRunning:       "Tab steer · Esc×2 cancel",
		KeyFooterNoModel:       "No model · /model add",
		KeyShellModeTag:        "SHELL",
		KeyWelcomeSetupTitle:   "No model provider configured yet",
		KeyWelcomeSetupBody:    "Run /model add to configure DeepSeek, Claude, OpenAI, Gemini, or local Ollama",
		KeyWelcomeQuickHint:    "/ commands · @ files · ! shell · ^T themes · ^P palette · ? help",
		KeyWelcomeTagline:      "Darkroom coding instrument · Chronicle Tape",
		KeyWelcomeCmdDesc:      "commands",
		KeyWelcomeFileDesc:     "files",
		KeyWelcomeShellDesc:    "shell",
		KeyWelcomeThemeDesc:    "themes",
		KeyWelcomePaletteDesc:  "palette",
		KeyWelcomeHelpDesc:     "shortcuts",
		KeyPaletteHints:        "↑↓ select · Enter run · Esc close",
		KeyToolFailed:          "failed",
		KeyDevToolsTitle:       "DevTools",
		KeyDevToolsDamage:      "d: damage",
		KeyDevToolsBox:         "b: box",
		KeyOutcomePkgPassed:    "1 package passed",
		KeyOutcomePkgsPassed:   "{n} packages passed",
		KeyOutcomeTestsPassed:  "tests passed",
		KeyOutcomeBuildPassed:  "build passed",
		KeyOutcomeCheckPassed:  "checks passed",
		KeyBeatExplore:         "Explored",
		KeyBeatWorking:         "Worked",
		KeyBeatReadCount:       "read {n}",
		KeyBeatSearchCount:     "search {n}",
		KeyBeatListCount:       "list {n}",
		KeyBeatCmdCount:        "cmd {n}",
		KeyBeatEditCount:       "edit {n}",
		KeyBeatRecovered:       "{n} recovered",
		KeyBeatExpandMore:      "··· +{n} more lines (Ctrl+R to expand all) ···",
		KeyWorkbenchThinking:   "Thinking",
		KeyWorkbenchExploring:  "Exploring",
		KeyWorkbenchWorking:    "Working",
		KeyWorkbenchVerifying:  "Verifying",
		KeyWorkbenchCompacting: "Compacting context…",
		KeyVerifyTest:          "Test",
		KeyVerifyBuild:         "Build",
		KeyVerifyLint:          "Check",
		KeyXRayOnToast:         "Expanded thinking & steps (Ctrl+R to fold)",
		KeyXRayOffToast:        "Collapsed to clean timeline",
		KeyThought:             "Thought",
		KeyThoughtDur:          "Thought · {dur}",
		KeyTagThinking:         "thinking",
		KeyMoreLines:           "+{n} lines",
		KeyMoreLinesShort:      "+{n} lines",
		KeyMoreLineShort:       "+1 line",
		KeyVerbShell:           "Shell",
		KeyVerbEdit:            "Edit",
		KeyVerbCreate:          "Create",
		KeyVerbRead:            "Read",
		KeyVerbSearch:          "Search",
		KeyVerbList:            "List",
		KeyVerbTool:            "Tool",
		KeyEarlierCmds:         "{n} earlier commands",
		KeyCreatedLines:        "Created {path} · +{n} lines",
		KeyLangTitle:           "Language",
		KeyLangHints:           "↑↓ select · Enter apply · Esc close",
		KeyLangCurrent:         "● current",
		KeyDiffSplit:           "split",
		KeyDiffUnified:         "unified",
	},
}

// ZhCN is the built-in Simplified Chinese locale bundle.
var ZhCN = Bundle{
	ID:       "zh-CN",
	Fallback: &EnUS,
	Messages: map[Key]string{
		KeyOK:                "确定",
		KeyCancel:            "取消",
		KeyClose:             "关闭",
		KeySave:              "保存",
		KeyConfirm:           "确认",
		KeyRetry:             "重试",
		KeySkip:              "跳过",
		KeySubmit:            "提交",
		KeyOn:                "● 开启",
		KeyOff:               "○ 关闭",
		KeyLoading:           "加载中…",
		KeySearch:            "搜索…",
		KeyNoMatches:         "无匹配结果",
		KeyEmptyList:         "暂无可选项",
		KeyEscClose:          "Esc 关闭",
		KeyCopy:              "复制",
		KeyCopiedToast:       "已复制 {count} 字 · {method}",
		KeyScrollBottom:      " ↓ 回到底部 · End ",
		KeyNewOutput:         " ↓ 新输出 +{count} · End ",
		KeyPaletteSearch:     "搜索命令或动作…",
		KeyPaletteEmpty:      "无匹配命令",
		KeyThemeTitle:        "选择主题（实时预览）",
		KeyThemeOpaque:       "背景 · 实色",
		KeyThemeGlass:        "背景 · 透明",
		KeyThemeHints:        "↑↓ 预览 · g 切换背景 · Enter 应用 · Esc 还原",
		KeyThemeCurrent:      "● 当前",
		KeyThemeDescPhosphor: "默认深色 · 深磷墨绿底配翡翠绿",
		KeyThemeDescPaper:    "默认浅色 · 建筑暖调草图纸配赤铜墨",
		KeyThemeDescGraphite: "纯中性石墨灰配暖调徕卡琥珀",
		KeyThemeDescTitanium: "高对比炭黑配极简钛银青",
		KeyThemeDescVesper:   "暖调炭灰配哑光锻铜",
		KeyThemeDescObsidian: "暮色深岩板配柔雾钢蓝",
		KeyHelpTitle:         "快捷键",
		KeyMouseOnToast:      "鼠标捕获已开启（支持分栏划词）",
		KeyMouseOffToast:     "鼠标捕获已暂停（原生拖选复制）",
		KeyMouseOnStatus:     "鼠标捕获：已开启（按 m 暂停以原生拖选，或直接分栏划词复制）",
		KeyMouseOffStatus:    "鼠标捕获：已暂停（可直接拖选，按 m 恢复）",
		KeyPasteFolded:       "已折叠粘贴内容 {label}（发送时自动展开）",
		KeyAllowOnce:         "仅本次允许",
		KeyAllowSession:      "本会话允许 {tool}",
		KeyAllowRule:         "永久允许规则 {rule}",
		KeyAllowAlways:       "始终允许",
		KeyDeny:              "拒绝",
		KeyDenyWithNote:      "拒绝（可直接打字说明原因）",
		KeyApprovalTitle:       "审批",
		KeyApprovalHint:        "↑↓ / 1–4 快选 · Enter 确认 · 直接打字拒绝 · Esc 取消",
		KeyDenyPlaceholder:     "直接打字可拒绝并附修改建议…",
		KeyReasoningFold:       "思考",
		KeyReasoningOpen:       "思考",
		KeyRequestingToken:     "思考中…",
		KeyRetryingAttempt:     "第 {attempt} 次重试…",
		KeyRecentSessions:      "最近会话",
		KeyQuestionHint:        "↑↓ 选择 · Space 多选 · 1–9 快选 · Tab 切换 · Enter 确认 · Esc 跳过",
		KeyQuestionHintSingle:  "↑↓ 选择 · 1–9 快选 · Tab 切换 · Enter 下一步 · Esc 跳过",
		KeyQuestionHintSummary: "Enter 提交回答 · ←/Tab 返回修改 · Esc 跳过",
		KeySteer:               "转向",
		KeyFollowUp:            "追问",
		KeyWithdraw:            "撤回",
		KeyCustomOption:        "输入自定义回答…",
		KeySummaryTab:          "确认提交",
		KeyTrustBanner:         "已跳过未信任的项目配置",
		KeyTrustAction:         "信任",
		KeyTodoTitle:           "任务清单",
		KeyFooterIdle:          "? 快捷键 · ^P 命令",
		KeyFooterTyping:        "↵ 发送 · ^J 换行",
		KeyFooterRunning:       "Tab 转向 · Esc×2 取消",
		KeyFooterNoModel:       "未配置模型 · /model add",
		KeyShellModeTag:        "SHELL",
		KeyWelcomeSetupTitle:   "尚未配置模型提供商",
		KeyWelcomeSetupBody:    "输入 /model add 一键选择 DeepSeek · Claude · OpenAI · Gemini 或本机 Ollama",
		KeyWelcomeQuickHint:    "/ 命令 · @ 引用文件 · ! 本地 Shell · ^T 换主题 · ^P 命令面板 · ? 快捷键",
		KeyWelcomeTagline:      "暗房精密编码工作台 · Chronicle Tape",
		KeyWelcomeCmdDesc:      "命令",
		KeyWelcomeFileDesc:     "引用文件",
		KeyWelcomeShellDesc:    "本地 Shell",
		KeyWelcomeThemeDesc:    "6 套主题",
		KeyWelcomePaletteDesc:  "命令面板",
		KeyWelcomeHelpDesc:     "快捷键",
		KeyPaletteHints:        "↑↓ 选择 · Enter 执行 · Esc 关闭",
		KeyToolFailed:          "失败",
		KeyDevToolsTitle:       "调试面板",
		KeyDevToolsDamage:      "d: 脏区",
		KeyDevToolsBox:         "b: 盒模型",
		KeyOutcomePkgPassed:    "1 个包通过",
		KeyOutcomePkgsPassed:   "{n} 个包通过",
		KeyOutcomeTestsPassed:  "测试通过",
		KeyOutcomeBuildPassed:  "构建通过",
		KeyOutcomeCheckPassed:  "检查通过",
		KeyBeatExplore:         "勘察",
		KeyBeatWorking:         "执行过程",
		KeyBeatReadCount:       "读 {n}",
		KeyBeatSearchCount:     "搜 {n}",
		KeyBeatListCount:       "列 {n}",
		KeyBeatCmdCount:        "跑 {n}",
		KeyBeatEditCount:       "改 {n}",
		KeyBeatRecovered:       "{n} 处已绕过",
		KeyBeatExpandMore:      "··· 其余 {n} 行已折叠（Ctrl+R 展开全部）···",
		KeyWorkbenchThinking:   "思考中",
		KeyWorkbenchExploring:  "勘察中",
		KeyWorkbenchWorking:    "处理中",
		KeyWorkbenchVerifying:  "验证中",
		KeyWorkbenchCompacting: "正在压缩上下文…",
		KeyVerifyTest:          "测试",
		KeyVerifyBuild:         "构建",
		KeyVerifyLint:          "检查",
		KeyXRayOnToast:         "已展开全部思考与步骤（Ctrl+R 收起）",
		KeyXRayOffToast:        "已收拢为精简视图",
		KeyThought:             "思考",
		KeyThoughtDur:          "思考 · {dur}",
		KeyTagThinking:         "思考",
		KeyMoreLines:           "+{n} 行",
		KeyMoreLinesShort:      "+{n} 行",
		KeyMoreLineShort:       "+1 行",
		KeyVerbShell:           "命令",
		KeyVerbEdit:            "修改",
		KeyVerbCreate:          "新建",
		KeyVerbRead:            "读取",
		KeyVerbSearch:          "搜索",
		KeyVerbList:            "列表",
		KeyVerbTool:            "工具",
		KeyEarlierCmds:         "{n} 条前置命令",
		KeyCreatedLines:        "新建 {path} · +{n} 行",
		KeyLangTitle:           "选择语言",
		KeyLangHints:           "↑↓ 选择 · Enter 应用 · Esc 关闭",
		KeyLangCurrent:         "● 当前",
		KeyDiffSplit:           "双栏",
		KeyDiffUnified:         "统一",
	},
}
