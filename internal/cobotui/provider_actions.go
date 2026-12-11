package cobotui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func (r *Root) openModes(ctx *scene.Context) {
	d := newListDialog(r.alloc, r.locale, r.tr("Permission Mode (/permission)", "权限模式 (/permission)"), r.tr("↑↓ select · Enter apply · p tool rules · Esc close", "↑↓ 选择 · Enter 应用 · p 工具规则 · Esc 关闭"), 8)
	d.list.LabelWidth = 18
	cur := ""
	if r.state != nil {
		cur = r.state.Snap.Session.Mode
	}
	items := make([]widget.ListItem, len(ExecutionModes))
	sel := 0
	for i, m := range ExecutionModes {
		if m.ID == cur {
			sel = i
		}
		tag := ""
		if m.ID == cur {
			tag = r.tr("● current", "● 当前")
		}
		items[i] = widget.ListItem{ID: m.ID, Label: trLoc(r.locale, m.Label, m.LabelZH), Description: trLoc(r.locale, m.Description, m.DescriptionZH), Tag: tag, Data: m.ID}
	}
	d.list.SetItems(items)
	d.list.Selected = sel
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		r.applyMode(c, it.Data.(string))
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code == input.KeyText && ev.Mod == 0 && ev.Text == "p" {
			c.PopOverlay(false)
			r.openConfigWithFilter(c, "policy")
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
}

func (r *Root) commandModel(ctx *scene.Context, arg string) {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" {
		r.openModels(ctx)
		return
	}
	fields := strings.Fields(trimmed)
	if strings.EqualFold(fields[0], "add") {
		preset := ""
		if len(fields) > 1 {
			preset = strings.Join(fields[1:], " ")
		}
		r.openSetupWithArg(ctx, preset)
		return
	}
	// Filter existing profiles; switch directly on exact or unique match.
	q := strings.ToLower(trimmed)
	var exact *app.Profile
	var matches []app.Profile
	for i := range r.profiles {
		p := r.profiles[i]
		if strings.EqualFold(p.ID, trimmed) || strings.EqualFold(p.Name, trimmed) || strings.EqualFold(p.Model, trimmed) {
			cp := p
			exact = &cp
			break
		}
		if strings.Contains(strings.ToLower(p.Name), q) || strings.Contains(strings.ToLower(p.Model), q) || strings.Contains(strings.ToLower(p.ID), q) {
			matches = append(matches, p)
		}
	}
	if exact != nil {
		r.selectSessionModel(ctx, *exact)
		return
	}
	if len(matches) == 1 {
		r.selectSessionModel(ctx, matches[0])
		return
	}
	r.openModelsFiltered(ctx, trimmed)
}

func (r *Root) selectSessionModel(ctx *scene.Context, p app.Profile) {
	if r.state == nil {
		return
	}
	sid := r.state.Snap.Session.ID
	if r.client == nil {
		r.state.Snap.Session.ProfileID = p.ID
		r.state.Version++
		ctx.ShowToast(r.tr("Switched model: ", "已切换模型：")+CleanText(p.Model), scene.ToastOK)
		return
	}
	go func() {
		err := r.client.SelectModel(r.appCtx, sid, p.ID)
		ctx.Post(func(uc *scene.Context) {
			if err != nil {
				uc.ShowToast(r.tr("Failed to switch model: ", "切换模型失败：")+err.Error(), scene.ToastError)
				return
			}
			if r.state != nil && r.state.Snap.Session.ID == sid {
				r.state.Snap.Session.ProfileID = p.ID
				r.state.Version++
			}
			uc.ShowToast(r.tr("Switched model: ", "已切换模型：")+CleanText(p.Model), scene.ToastOK)
		})
	}()
}

func (r *Root) openModels(ctx *scene.Context) {
	r.openModelsFiltered(ctx, "")
}

func (r *Root) openModelsFiltered(ctx *scene.Context, filter string) {
	title := r.tr("Models & Providers (/model)", "模型与提供商 (/model)")
	if strings.TrimSpace(filter) != "" {
		title = r.tr("Models · ", "模型 · ") + strings.TrimSpace(filter)
	}
	d := newListDialog(r.alloc, r.locale, title, r.tr("Enter use · d default · n add · e edit · Esc close", "Enter 选用 · d 设为默认 · n 新增 · e 编辑 · Esc 关闭"), 32)
	d.list.EmptyText = r.tr("No matching models (press n to add)", "未找到匹配模型（按 n 新增）")
	q := strings.ToLower(strings.TrimSpace(filter))
	fill := func() {
		curID := ""
		if r.state != nil {
			curID = r.state.Snap.Session.ProfileID
		}
		var items []widget.ListItem
		sel := 0
		for _, p := range r.profiles {
			if q != "" && !strings.Contains(strings.ToLower(p.Name), q) && !strings.Contains(strings.ToLower(p.Model), q) && !strings.Contains(strings.ToLower(p.ID), q) {
				continue
			}
			if p.ID == curID {
				sel = len(items)
			}
			tag := p.Protocol
			if p.ID == r.defaultProfID {
				tag = r.tr("★ default · ", "★ 默认 · ") + tag
			}
			items = append(items, widget.ListItem{ID: p.ID, Label: CleanText(p.Name), Description: CleanText(p.Model), Tag: tag, Data: p})
		}
		d.list.SetItems(items)
		d.list.Selected = sel
	}
	fill()
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		p := it.Data.(app.Profile)
		c.PopOverlay(false)
		r.selectSessionModel(c, p)
	}
	d.onKey = func(c *scene.Context, ev input.KeyEvent) bool {
		if ev.Code != input.KeyText || ev.Mod != 0 {
			return false
		}
		switch ev.Text {
		case "n":
			c.PopOverlay(false)
			r.openSetup(c, nil)
			return true
		case "e":
			if it, ok := d.list.Current(); ok {
				p := it.Data.(app.Profile)
				c.PopOverlay(false)
				r.openSetup(c, &p)
			}
			return true
		case "d":
			if it, ok := d.list.Current(); ok {
				p := it.Data.(app.Profile)
				go func() {
					err := r.client.SetDefaultProfile(r.appCtx, p.ID)
					c.Post(func(uc *scene.Context) {
						if err != nil {
							uc.ShowToast(r.tr("Failed to set default: ", "设置默认失败：")+err.Error(), scene.ToastError)
							return
						}
						r.defaultProfID = p.ID
						fill()
						uc.ShowToast(r.tr("Set as default model: ", "已设为默认模型：")+CleanText(p.Name), scene.ToastOK)
					})
				}()
			}
			return true
		}
		return false
	}
	ctx.PushOverlay(d)
	go func() {
		if resp, err := r.client.Profiles(r.appCtx); err == nil {
			ctx.Post(func(*scene.Context) {
				r.profiles = resp.Profiles
				r.defaultProfID = resp.DefaultID
				fill()
			})
		}
	}()
}

type providerPreset struct {
	ID       string
	Label    string
	LabelZH  string
	Desc     string
	DescZH   string
	Tag      string
	Profile  app.Profile
	EnvVar   string
	FocusIdx int // 6 = API Key, 3 = Model ID, 0 = Name
}

var builtinProviderPresets = []providerPreset{
	{
		ID: "deepseek", Label: "DeepSeek Chat (V3)", Desc: "deepseek-chat · 128K · great value", DescZH: "deepseek-chat · 128K · 性价比首选", Tag: "openai",
		Profile:  app.Profile{Name: "deepseek", Protocol: "chat-completions", URL: "https://api.deepseek.com/v1", Model: "deepseek-chat", Context: 128000, Output: 8192},
		EnvVar:   "DEEPSEEK_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "deepseek-reasoner", Label: "DeepSeek Reasoner (R1)", Desc: "deepseek-reasoner · deep reasoning", DescZH: "deepseek-reasoner · 深度推理", Tag: "openai",
		Profile:  app.Profile{Name: "deepseek-reasoner", Protocol: "chat-completions", URL: "https://api.deepseek.com/v1", Model: "deepseek-reasoner", Context: 128000, Output: 8192},
		EnvVar:   "DEEPSEEK_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "anthropic", Label: "Anthropic Claude", Desc: "claude-sonnet-4-5 · native prompt cache", DescZH: "claude-sonnet-4-5 · 原生缓存断点", Tag: "anthropic",
		Profile:  app.Profile{Name: "claude", Protocol: "anthropic", URL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", Context: 200000, Output: 8192},
		EnvVar:   "ANTHROPIC_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "openai", Label: "OpenAI (Responses)", Desc: "gpt-5 · native reasoning", DescZH: "gpt-5 · 原生 reasoning", Tag: "responses",
		Profile:  app.Profile{Name: "openai", Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Context: 200000, Output: 16384},
		EnvVar:   "OPENAI_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "gemini", Label: "Google Gemini", Desc: "gemini-2.5-pro · 1M context", DescZH: "gemini-2.5-pro · 1M 上下文", Tag: "openai",
		Profile:  app.Profile{Name: "gemini", Protocol: "chat-completions", URL: "https://generativelanguage.googleapis.com/v1beta/openai", Model: "gemini-2.5-pro", Context: 1000000, Output: 8192},
		EnvVar:   "GEMINI_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "openrouter", Label: "OpenRouter", Desc: "Unified gateway · multi-provider", DescZH: "聚合网关 · 支持多家主流模型", Tag: "openai",
		Profile:  app.Profile{Name: "openrouter", Protocol: "chat-completions", URL: "https://openrouter.ai/api/v1", Model: "anthropic/claude-sonnet-4", Context: 200000, Output: 8192},
		EnvVar:   "OPENROUTER_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "minimax", Label: "MiniMax", Desc: "MiniMax-M2.5 · Anthropic-compatible", DescZH: "MiniMax-M2.5 · Anthropic 兼容端点", Tag: "anthropic",
		Profile:  app.Profile{Name: "minimax", Protocol: "anthropic", URL: "https://api.minimaxi.com/anthropic", Model: "MiniMax-M2.5", Context: 200000, Output: 8192},
		EnvVar:   "MINIMAX_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "ollama", Label: "Ollama (Local, no key)", LabelZH: "Ollama（本机免 Key）", Desc: "Local endpoint · 127.0.0.1:11434/v1", DescZH: "本机端点 · 127.0.0.1:11434/v1", Tag: "local",
		Profile:  app.Profile{Name: "ollama", Protocol: "chat-completions", URL: "http://127.0.0.1:11434/v1", Model: "qwen2.5-coder:14b", Context: 65536, Output: 8192},
		FocusIdx: 3,
	},
	{
		ID: "custom", Label: "Custom provider…", LabelZH: "自定义提供商…", Desc: "Proxy / private gateway / any compatible endpoint", DescZH: "中转站 / 私有网关 / 任意兼容端点", Tag: "custom",
		Profile:  app.Profile{Protocol: "chat-completions", Context: 128000, Output: 8192},
		FocusIdx: 0,
	},
}

func (r *Root) openSetupWithArg(ctx *scene.Context, arg string) {
	q := strings.ToLower(strings.TrimSpace(arg))
	if q != "" {
		for i := range builtinProviderPresets {
			pr := &builtinProviderPresets[i]
			if pr.ID == q || strings.ToLower(pr.Profile.Name) == q || strings.Contains(strings.ToLower(pr.Label), q) {
				r.openProviderForm(ctx, nil, pr)
				return
			}
		}
	}
	r.openSetup(ctx, nil)
}

func (r *Root) openSetup(ctx *scene.Context, existing *app.Profile) {
	if existing != nil {
		r.openProviderForm(ctx, existing, nil)
		return
	}
	d := newListDialog(r.alloc, r.locale, r.tr("Add Model Provider (/model add)", "添加模型提供商 (/model add)"), r.tr("Enter pick preset · Esc close", "Enter 选择预设 · Esc 关闭"), 26)
	items := make([]widget.ListItem, 0, len(builtinProviderPresets))
	for i := range builtinProviderPresets {
		pr := builtinProviderPresets[i]
		lbl := pr.Label
		if pr.LabelZH != "" && isZH(r.locale) {
			lbl = pr.LabelZH
		}
		desc := pr.Desc
		if pr.DescZH != "" && isZH(r.locale) {
			desc = pr.DescZH
		}
		items = append(items, widget.ListItem{
			ID:          pr.ID,
			Label:       lbl,
			Description: desc,
			Tag:         pr.Tag,
			Data:        pr,
		})
	}
	d.list.SetItems(items)
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		pr := it.Data.(providerPreset)
		c.PopOverlay(false)
		r.openProviderForm(c, nil, &pr)
	}
	ctx.PushOverlay(d)
}

func (r *Root) openProviderForm(ctx *scene.Context, existing *app.Profile, preset *providerPreset) {
	p := app.Profile{Protocol: "chat-completions", Context: 128000, Output: 8192}
	title := r.tr("Add Model Provider", "新增模型提供商")
	subtitle := r.tr("Leave API Key empty to keep saved key · Paste supported · Ctrl+T probe", "留空 API Key 保留已存密钥 · 支持 Cmd+V 粘贴 · Ctrl+T 测试连通性")
	focusIdx := 0
	if preset != nil {
		p = preset.Profile
		focusIdx = preset.FocusIdx
		if preset.ID != "custom" {
			lbl := preset.Label
			if preset.LabelZH != "" && isZH(r.locale) {
				lbl = preset.LabelZH
			}
			title = r.tr("Configure ", "配置 ") + lbl
			if preset.EnvVar != "" {
				subtitle = r.tr("Preset filled · paste API Key and press Enter (or Ctrl+T to probe)", "已预填参数 · 直接粘贴 API Key 按 Enter 保存（或 Ctrl+T 测通）")
			} else {
				subtitle = r.tr("Local URL filled · verify model ID then press Ctrl+S to save", "已预填本机地址 · 确认模型 ID 后按 Ctrl+S 保存")
			}
		}
	}
	if existing != nil {
		p = *existing
		title = r.tr("Edit Provider · ", "编辑提供商 · ") + CleanText(p.Name)
		focusIdx = 0
	}
	fm := widget.NewForm(title, []*widget.FormField{
		{Name: "name", Label: r.tr("Name", "名称"), Kind: widget.FieldText, Value: p.Name},
		{Name: "protocol", Label: r.tr("Protocol", "协议"), Kind: widget.FieldEnum, Value: p.Protocol, Options: []string{"anthropic", "responses", "chat-completions"}},
		{Name: "url", Label: "Base URL", Kind: widget.FieldText, Value: p.URL},
		{Name: "model", Label: r.tr("Model ID", "模型 ID"), Kind: widget.FieldText, Value: p.Model},
		{Name: "context", Label: r.tr("Context window", "上下文窗口"), Kind: widget.FieldText, Value: strconv.Itoa(p.Context)},
		{Name: "output", Label: r.tr("Max output", "最大输出"), Kind: widget.FieldText, Value: strconv.Itoa(p.Output)},
		{Name: "key", Label: "API Key", Kind: widget.FieldSecret, Value: "", Placeholder: r.tr("Paste API Key…", "粘贴 API Key…")},
	})
	fm.Locale = r.locale
	fm.Selected = focusIdx
	buildProfile := func(vals map[string]string) (app.Profile, string) {
		out := p
		out.Name = strings.TrimSpace(vals["name"])
		out.Protocol = vals["protocol"]
		out.URL = strings.TrimSpace(vals["url"])
		out.Model = strings.TrimSpace(vals["model"])
		out.Context = parsePositiveInt(vals["context"], 32768)
		out.Output = parsePositiveInt(vals["output"], 4096)
		return out, strings.TrimSpace(vals["key"])
	}
	fm.Subtitle = subtitle
	fm.OnCancel = func(c *scene.Context) { c.PopOverlay(true) }
	fm.OnSave = func(c *scene.Context, vals map[string]string) {
		prof, key := buildProfile(vals)
		fm.Working = true
		fm.Error = ""
		wasEmpty := existing == nil && r.defaultProfID == ""
		curSessID := ""
		curSessHasProf := false
		if r.state != nil && r.state.Loaded {
			curSessID = r.state.Snap.Session.ID
			curSessHasProf = strings.TrimSpace(r.state.Snap.Session.ProfileID) != ""
		}
		go func() {
			saved, err := r.client.SaveProfile(r.appCtx, prof, key, false)
			if err == nil && wasEmpty {
				_ = r.client.SetDefaultProfile(r.appCtx, saved.ID)
			}
			if err == nil && existing == nil && curSessID != "" && !curSessHasProf {
				_ = r.client.SelectModel(r.appCtx, curSessID, saved.ID)
			}
			c.Post(func(uc *scene.Context) {
				fm.Working = false
				if err != nil {
					fm.Error = err.Error()
					return
				}
				uc.PopOverlay(false)
				if existing == nil && curSessID != "" && !curSessHasProf && r.state != nil && r.state.Snap.Session.ID == curSessID {
					r.state.Snap.Session.ProfileID = saved.ID
					r.state.Version++
				}
				msg := r.tr("Saved provider: ", "已保存提供商：") + CleanText(saved.Name)
				if wasEmpty {
					msg += r.tr(" (set as default)", "（已设为默认）")
				}
				uc.ShowToast(msg, scene.ToastOK)
				go func() {
					if resp, err := r.client.Profiles(r.appCtx); err == nil {
						uc.Post(func(*scene.Context) {
							r.profiles = resp.Profiles
							r.defaultProfID = resp.DefaultID
						})
					}
				}()
			})
		}()
	}
	fd := &formDialog{
		form:   fm,
		footer: r.tr("↑↓ move · ←→ protocol · ^T probe · ^S save · Esc cancel", "↑↓ 移动 · ←→ 切协议 · ^T 测通 · ^S 保存 · Esc 取消"),
		hitID:  r.alloc.One(),
		onKey: func(c *scene.Context, ev input.KeyEvent) bool {
			if ev.String() == "ctrl+t" && !fm.Working {
				prof, key := buildProfile(fm.Values())
				fm.Working = true
				fm.Error = ""
				c.ShowToastKey("probe", r.tr("Probing provider connectivity…", "正在探测提供商连通性…"), scene.ToastInfo)
				go func() {
					probe, err := r.client.ProbeProfile(r.appCtx, prof, key, false)
					c.Post(func(uc *scene.Context) {
						fm.Working = false
						if err != nil {
							fm.Error = err.Error()
							uc.ShowToastKey("probe", r.tr("Probe failed: ", "探测失败：")+CleanText(err.Error()), scene.ToastError)
							return
						}
						uc.ShowToastKey("probe", fmt.Sprintf("%s · text:%v stream:%v tools:%v", r.tr("Probe OK", "探测完成"), probe.Text, probe.Streaming, probe.Tools), scene.ToastOK)
					})
				}()
				return true
			}
			return false
		},
	}
	ctx.PushOverlay(fd)
}
