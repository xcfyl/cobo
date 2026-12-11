package cobotui

import (
	"os"
	"strings"
	"time"

	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

// ResolveInitialLocale applies CLI --lang > COBO_LANG > saved config ui.language > English default.
func ResolveInitialLocale(opts Options) i18n.Bundle {
	for _, raw := range []string{opts.Language, os.Getenv("COBO_LANG"), LoadPrefs(opts.HomeDir).Language} {
		if b, ok := i18n.Lookup(raw); ok {
			return b
		}
	}
	return i18n.EnUS
}

func isZH(loc i18n.Bundle) bool {
	return strings.HasPrefix(strings.ToLower(loc.ID), "zh")
}

func trLoc(loc i18n.Bundle, en, zh string) string {
	if isZH(loc) {
		return zh
	}
	return en
}

func (r *Root) tr(en, zh string) string {
	return trLoc(r.locale, en, zh)
}

func (r *Root) welcomeSubtitle(loc i18n.Bundle) string {
	return trLoc(loc,
		"Type a message · / commands · @ files · ! shell · Ctrl+P palette · ? shortcuts",
		"输入指令开始对话 · / 命令 · @ 引用文件 · ! 执行 Shell · Ctrl+P 命令面板 · ? 快捷键",
	)
}

func (r *Root) composerPlaceholder(loc i18n.Bundle) string {
	return trLoc(loc,
		"Ask anything, / commands, @ files, ! shell…",
		"输入指令，/ 唤起命令，@ 引用文件，! 执行 Shell…",
	)
}

// SetLocale switches Cobo's UI language instantaneously without restarting.
func (r *Root) SetLocale(loc i18n.Bundle) {
	if loc.ID == "" {
		loc = i18n.EnUS
	}
	r.locale = loc
	if r.tools != nil {
		r.tools.SetLocale(loc)
	}
	if r.composer != nil {
		r.composer.Placeholder = r.composerPlaceholder(loc)
	}
	if r.shell != nil {
		r.shell.SetLocale(loc, r.welcomeSubtitle(loc))
	}
	if r.rt != nil {
		r.rt.SetLocale(loc)
	}
	r.projValid = false
	r.syncSignals(time.Now())
}

func (r *Root) applyLanguage(ctx *scene.Context, loc i18n.Bundle) {
	r.SetLocale(loc)
	code := i18n.CanonicalCode(loc)
	r.prefs.Language = code
	if ctx != nil {
		ctx.ForceFull()
		ctx.ShowToast(trLoc(loc, "Language set to English", "已切换为简体中文"), scene.ToastOK)
	}
	r.persistDaemonPrefs(ctx, map[string]any{"ui.language": code})
}

func (r *Root) commandLanguage(ctx *scene.Context, arg string) {
	arg = strings.TrimSpace(arg)
	if arg != "" {
		if loc, ok := i18n.Lookup(arg); ok {
			r.applyLanguage(ctx, loc)
			return
		}
		ctx.ShowToast(r.tr("Supported languages: en | zh", "支持语言：en | zh"), scene.ToastWarn)
		return
	}
	r.openLanguage(ctx)
}

func (r *Root) openLanguage(ctx *scene.Context) {
	orig := r.locale
	curTag := r.locale.T(i18n.KeyLangCurrent)
	d := newListDialog(r.alloc, r.locale, r.locale.T(i18n.KeyLangTitle), r.locale.T(i18n.KeyLangHints), 4)
	d.list.LabelWidth = 18
	items := []widget.ListItem{
		{
			ID:          "en",
			Label:       "English",
			Description: "Default · Clean international interface",
			Data:        i18n.EnUS,
		},
		{
			ID:          "zh",
			Label:       "简体中文",
			Description: "Simplified Chinese · 简体中文界面",
			Data:        i18n.ZhCN,
		},
	}
	sel := 0
	for i, it := range items {
		b := it.Data.(i18n.Bundle)
		if i18n.CanonicalCode(b) == i18n.CanonicalCode(orig) {
			items[i].Tag = curTag
			items[i].TagColor = ctx.Theme.Accent
			sel = i
		}
	}
	d.list.SetItems(items)
	d.list.Selected = sel
	d.list.OnChange = func(c *scene.Context, _ int, it widget.ListItem) {
		loc := it.Data.(i18n.Bundle)
		r.SetLocale(loc)
		d.list.Locale = loc
		d.title = loc.T(i18n.KeyLangTitle)
		d.footer = loc.T(i18n.KeyLangHints)
		c.ForceFull()
	}
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		loc := it.Data.(i18n.Bundle)
		c.PopOverlay(false)
		r.applyLanguage(c, loc)
	}
	d.onClose = func(c *scene.Context, cancelled bool) {
		if cancelled {
			r.SetLocale(orig)
			c.ForceFull()
		}
	}
	ctx.PushOverlay(d)
}
