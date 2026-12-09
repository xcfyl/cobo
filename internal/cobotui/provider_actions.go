package cobotui

import (
	"fmt"
	"strconv"
	"strings"

	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

func (r *Root) openModes(ctx *scene.Context) {
	d := newListDialog(r.alloc, "选择执行模式", "↑↓ 选择 · Enter 应用 · Esc 关闭", 8)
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
			tag = "当前"
		}
		items[i] = widget.ListItem{ID: m.ID, Label: m.Label, Description: m.Description, Tag: tag, Data: m.ID}
	}
	d.list.SetItems(items)
	d.list.Selected = sel
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		c.PopOverlay(false)
		r.applyMode(c, it.Data.(string))
	}
	ctx.PushOverlay(d)
}

func (r *Root) openModels(ctx *scene.Context) {
	d := newListDialog(r.alloc, "模型与提供商", "Enter 选用 · d 设为默认 · n 新增 · e 编辑 · Esc 关闭", 32)
	d.list.EmptyText = "暂无已配置模型（按 n 新增）"
	fill := func() {
		curID := ""
		if r.state != nil {
			curID = r.state.Snap.Session.ProfileID
		}
		items := make([]widget.ListItem, len(r.profiles))
		sel := 0
		for i, p := range r.profiles {
			if p.ID == curID {
				sel = i
			}
			tag := p.Protocol
			if p.ID == r.defaultProfID {
				tag = "★ 默认 · " + tag
			}
			items[i] = widget.ListItem{ID: p.ID, Label: CleanText(p.Name), Description: CleanText(p.Model), Tag: tag, Data: p}
		}
		d.list.SetItems(items)
		d.list.Selected = sel
	}
	fill()
	d.list.OnConfirm = func(c *scene.Context, _ int, it widget.ListItem) {
		p := it.Data.(app.Profile)
		c.PopOverlay(false)
		if r.state == nil {
			return
		}
		sid := r.state.Snap.Session.ID
		go func() {
			err := r.client.SelectModel(r.appCtx, sid, p.ID)
			c.Post(func(uc *scene.Context) {
				if err != nil {
					uc.ShowToast("切换模型失败："+err.Error(), scene.ToastError)
					return
				}
				if r.state != nil && r.state.Snap.Session.ID == sid {
					r.state.Snap.Session.ProfileID = p.ID
				}
				uc.ShowToast("已切换模型："+CleanText(p.Model), scene.ToastOK)
			})
		}()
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
							uc.ShowToast("设置默认失败："+err.Error(), scene.ToastError)
							return
						}
						r.defaultProfID = p.ID
						fill()
						uc.ShowToast("已设为默认模型："+CleanText(p.Name), scene.ToastOK)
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
	Desc     string
	Tag      string
	Profile  app.Profile
	EnvVar   string
	FocusIdx int // 6 = API Key, 3 = Model ID, 0 = Name
}

var builtinProviderPresets = []providerPreset{
	{
		ID: "deepseek", Label: "DeepSeek Chat (V3)", Desc: "官方 API · deepseek-chat · 128K 上下文（性价比首选）", Tag: "chat-completions",
		Profile:  app.Profile{Name: "deepseek", Protocol: "chat-completions", URL: "https://api.deepseek.com/v1", Model: "deepseek-chat", Context: 128000, Output: 8192},
		EnvVar:   "DEEPSEEK_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "deepseek-reasoner", Label: "DeepSeek Reasoner (R1)", Desc: "官方 API · deepseek-reasoner · 深度推理", Tag: "chat-completions",
		Profile:  app.Profile{Name: "deepseek-reasoner", Protocol: "chat-completions", URL: "https://api.deepseek.com/v1", Model: "deepseek-reasoner", Context: 128000, Output: 8192},
		EnvVar:   "DEEPSEEK_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "anthropic", Label: "Anthropic Claude", Desc: "官方 Messages API · claude-sonnet-4-5 · 原生缓存断点", Tag: "anthropic",
		Profile:  app.Profile{Name: "claude", Protocol: "anthropic", URL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", Context: 200000, Output: 8192},
		EnvVar:   "ANTHROPIC_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "openai", Label: "OpenAI (Responses API)", Desc: "官方 Responses API · gpt-5 · 原生 reasoning", Tag: "responses",
		Profile:  app.Profile{Name: "openai", Protocol: "responses", URL: "https://api.openai.com/v1", Model: "gpt-5", Context: 200000, Output: 16384},
		EnvVar:   "OPENAI_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "gemini", Label: "Google Gemini", Desc: "OpenAI 兼容端点 · gemini-2.5-pro · 1M 上下文", Tag: "chat-completions",
		Profile:  app.Profile{Name: "gemini", Protocol: "chat-completions", URL: "https://generativelanguage.googleapis.com/v1beta/openai", Model: "gemini-2.5-pro", Context: 1000000, Output: 8192},
		EnvVar:   "GEMINI_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "openrouter", Label: "OpenRouter", Desc: "聚合网关 · 支持多家主流模型", Tag: "chat-completions",
		Profile:  app.Profile{Name: "openrouter", Protocol: "chat-completions", URL: "https://openrouter.ai/api/v1", Model: "anthropic/claude-sonnet-4", Context: 200000, Output: 8192},
		EnvVar:   "OPENROUTER_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "minimax", Label: "MiniMax", Desc: "Anthropic 兼容端点 · MiniMax-M2.5", Tag: "anthropic",
		Profile:  app.Profile{Name: "minimax", Protocol: "anthropic", URL: "https://api.minimaxi.com/anthropic", Model: "MiniMax-M2.5", Context: 200000, Output: 8192},
		EnvVar:   "MINIMAX_API_KEY",
		FocusIdx: 6,
	},
	{
		ID: "ollama", Label: "Ollama（本机免 Key）", Desc: "本机 OpenAI 兼容端点 · http://127.0.0.1:11434/v1", Tag: "local",
		Profile:  app.Profile{Name: "ollama", Protocol: "chat-completions", URL: "http://127.0.0.1:11434/v1", Model: "qwen2.5-coder:14b", Context: 65536, Output: 8192},
		FocusIdx: 3,
	},
	{
		ID: "custom", Label: "自定义提供商…", Desc: "手动填写中转站 / 私有网关 / 任意兼容端点", Tag: "custom",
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
	d := newListDialog(r.alloc, "选择模型提供商 (/setup)", "选预设自动预填地址与模型，粘贴 API Key 回车即保存", 26)
	items := make([]widget.ListItem, 0, len(builtinProviderPresets))
	for i := range builtinProviderPresets {
		pr := builtinProviderPresets[i]
		items = append(items, widget.ListItem{
			ID:          pr.ID,
			Label:       pr.Label,
			Description: pr.Desc,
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
	title := "新增模型提供商"
	subtitle := "留空 API Key 保留已存密钥 · 支持 Cmd+V 粘贴 · Ctrl+T 测试连通性"
	focusIdx := 0
	if preset != nil {
		p = preset.Profile
		focusIdx = preset.FocusIdx
		if preset.ID != "custom" {
			title = "配置 " + preset.Label
			if preset.EnvVar != "" {
				subtitle = "已预填参数 · 直接粘贴 API Key 按 Enter 保存（或 Ctrl+T 测通）"
			} else {
				subtitle = "已预填本机地址 · 确认模型 ID 后按 Ctrl+S 保存"
			}
		}
	}
	if existing != nil {
		p = *existing
		title = "编辑提供商 · " + CleanText(p.Name)
		focusIdx = 0
	}
	fm := widget.NewForm(title, []*widget.FormField{
		{Name: "name", Label: "名称", Kind: widget.FieldText, Value: p.Name},
		{Name: "protocol", Label: "协议", Kind: widget.FieldEnum, Value: p.Protocol, Options: []string{"anthropic", "responses", "chat-completions"}},
		{Name: "url", Label: "Base URL", Kind: widget.FieldText, Value: p.URL},
		{Name: "model", Label: "模型 ID", Kind: widget.FieldText, Value: p.Model},
		{Name: "context", Label: "上下文窗口", Kind: widget.FieldText, Value: strconv.Itoa(p.Context)},
		{Name: "output", Label: "最大输出", Kind: widget.FieldText, Value: strconv.Itoa(p.Output)},
		{Name: "key", Label: "API Key", Kind: widget.FieldSecret, Value: ""},
	})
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
				msg := "已保存提供商：" + CleanText(saved.Name)
				if wasEmpty {
					msg += "（已设为默认）"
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
		footer: "↑↓ 移动 · ←→ 切协议 · Ctrl+T 测通 · Ctrl+S 保存 · Esc 取消",
		hitID:  r.alloc.One(),
		onKey: func(c *scene.Context, ev input.KeyEvent) bool {
			if ev.String() == "ctrl+t" && !fm.Working {
				prof, key := buildProfile(fm.Values())
				fm.Working = true
				fm.Error = ""
				c.ShowToast("正在探测提供商连通性…", scene.ToastInfo)
				go func() {
					probe, err := r.client.ProbeProfile(r.appCtx, prof, key, false)
					c.Post(func(uc *scene.Context) {
						fm.Working = false
						if err != nil {
							fm.Error = err.Error()
							return
						}
						uc.ShowToast(fmt.Sprintf("探测完成 · text:%v stream:%v tools:%v", probe.Text, probe.Streaming, probe.Tools), scene.ToastOK)
					})
				}()
				return true
			}
			return false
		},
	}
	ctx.PushOverlay(fd)
}
