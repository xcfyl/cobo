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
	KeyApprovalTitle     Key = "agent.approval_title"
	KeyDenyPlaceholder   Key = "agent.deny_placeholder"
	KeyReasoningFold     Key = "agent.reasoning_fold"
	KeyReasoningOpen     Key = "agent.reasoning_open"
	KeyRequestingToken   Key = "agent.requesting_token"
	KeyRetryingAttempt   Key = "agent.retrying_attempt"
	KeyRecentSessions    Key = "agent.recent_sessions"
	KeyQuestionHint      Key = "agent.question_hint"
	KeySteer             Key = "agent.steer"
	KeyFollowUp          Key = "agent.follow_up"
	KeyWithdraw          Key = "agent.withdraw"
	KeyCustomOption      Key = "agent.custom_option"
	KeySummaryTab        Key = "agent.summary_tab"
	KeyTrustBanner       Key = "agent.trust_banner"
	KeyTrustAction       Key = "agent.trust_action"
	KeyDevToolsTitle     Key = "devtools.title"
	KeyDevToolsDamage    Key = "devtools.damage"
	KeyDevToolsBox       Key = "devtools.box"
)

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
		KeyThemeHints:        " ↑↓ preview · g backdrop · Enter apply · Esc revert ",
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
		KeyApprovalTitle:     "Approval",
		KeyDenyPlaceholder:   "Type directly to deny with guidance note…",
		KeyReasoningFold:     "reasoning",
		KeyReasoningOpen:     "reasoning",
		KeyRequestingToken:   "Waiting for first token…",
		KeyRetryingAttempt:   "Retrying (attempt {attempt})…",
		KeyRecentSessions:    "Recent",
		KeyQuestionHint:      "↑↓ move · Space toggle · 1-9 quick · Tab next · Enter confirm · Esc skip",
		KeySteer:             "Steer",
		KeyFollowUp:          "Follow-up",
		KeyWithdraw:          "Withdraw",
		KeyCustomOption:      "Type custom answer…",
		KeySummaryTab:        "Confirm",
		KeyTrustBanner:       "Untrusted workspace config detected",
		KeyTrustAction:       "Trust",
		KeyDevToolsTitle:     "DevTools",
		KeyDevToolsDamage:    "d: damage",
		KeyDevToolsBox:       "b: box",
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
		KeyThemeHints:        " ↑↓ 预览 · g 切换背景 · Enter 应用 · Esc 还原 ",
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
		KeyApprovalTitle:     "审批",
		KeyDenyPlaceholder:   "直接打字可拒绝并附修改建议…",
		KeyReasoningFold:     "思考",
		KeyReasoningOpen:     "思考过程",
		KeyRequestingToken:   "等待模型首字…",
		KeyRetryingAttempt:   "第 {attempt} 次重试中…",
		KeyRecentSessions:    "最近会话",
		KeyQuestionHint:      "↑↓ 选择 · Space 多选 · 1-9 快选 · Tab 切换 · Enter 确认 · Esc 跳过",
		KeySteer:             "转向",
		KeyFollowUp:          "追问",
		KeyWithdraw:          "撤回",
		KeyCustomOption:      "输入自定义回答…",
		KeySummaryTab:        "确认提交",
		KeyTrustBanner:       "已跳过未信任的项目配置",
		KeyTrustAction:       "信任",
		KeyDevToolsTitle:     "调试面板",
		KeyDevToolsDamage:    "d: 脏区",
		KeyDevToolsBox:       "b: 盒模型",
	},
}
