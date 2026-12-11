package cobotui

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/xcfyl/cobo/internal/config"
	"github.com/xcfyl/cobo/pkg/tui/buffer"
	"github.com/xcfyl/cobo/pkg/tui/color"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
	"github.com/xcfyl/cobo/pkg/tui/input"
	"github.com/xcfyl/cobo/pkg/tui/layout"
	"github.com/xcfyl/cobo/pkg/tui/render"
	"github.com/xcfyl/cobo/pkg/tui/scene"
	"github.com/xcfyl/cobo/pkg/tui/text"
	"github.com/xcfyl/cobo/pkg/tui/theme"
	"github.com/xcfyl/cobo/pkg/tui/widget"
)

type cfgOverlayMode uint8

const (
	cfgModeBrowse cfgOverlayMode = iota
	cfgModeFilter
	cfgModeEdit
)

type cfgRow struct {
	isHeader bool
	isSpacer bool
	category config.SettingCategory
	spec     config.SettingSpec
}

func (r cfgRow) nonSelectable() bool { return r.isHeader || r.isSpacer }

// configOverlay is an interactive, categorized, bilingual Settings & Configuration
// workbench supporting live Global/Project/Local scope switching, search filtering,
// inline editing, immediate TUI/session synchronization, reset-to-default, and
// direct $EDITOR handoff.
type configOverlay struct {
	root       *Root
	ws, sid    string
	hitID      uint32
	rowHitBase uint32
	rowHitCap  uint32
	scopeHits  [3]uint32

	loading bool
	saving  bool
	loadErr string
	editErr string

	res       config.Resolved
	scope     string // "global" | "project" | "local"
	mode      cfgOverlayMode
	filterBuf *edit.Buffer
	editBuf   *edit.Buffer

	rows      []cfgRow
	selected  int
	scroll    int
	hovered   int
	lastListH int
	lastCursor render.CursorSpec

	onPatch    func(scope string, patch map[string]any) (config.Resolved, error)
	onOpenFile func(ctx *scene.Context, path string)
}

func newConfigOverlay(root *Root, ws, sid string) *configOverlay {
	const maxRows = 48
	var hitID, rowBase uint32
	var scopeHits [3]uint32
	if root != nil && root.alloc != nil {
		hitID = root.alloc.One()
		rowBase = root.alloc.Range(maxRows)
		for i := range scopeHits {
			scopeHits[i] = root.alloc.One()
		}
	}
	co := &configOverlay{
		root:       root,
		ws:         ws,
		sid:        sid,
		hitID:      hitID,
		rowHitBase: rowBase,
		rowHitCap:  maxRows,
		scopeHits:  scopeHits,
		scope:      "global",
		hovered:    -1,
		filterBuf:  edit.NewBuffer(),
		editBuf:    edit.NewBuffer(),
	}
	co.rebuildRows()
	return co
}

func (co *configOverlay) locale() i18n.Bundle {
	if co.root != nil && co.root.locale.ID != "" {
		return co.root.locale
	}
	return i18n.EnUS
}

func (co *configOverlay) isZH() bool {
	return isZH(co.locale())
}

func (co *configOverlay) tr(en, zh string) string {
	return trLoc(co.locale(), en, zh)
}

func (co *configOverlay) setResolved(res config.Resolved) {
	co.res = res
	co.loading = false
	co.loadErr = ""
	co.rebuildRows()
}

func (co *configOverlay) availableScopes() []string {
	if strings.TrimSpace(co.ws) != "" || strings.TrimSpace(co.res.Paths.Project) != "" {
		return []string{"global", "project", "local"}
	}
	return []string{"global"}
}

func (co *configOverlay) activeScopePath() string {
	if sp, ok := co.currentSpec(); ok && sp.ClientLocal {
		if p := TUILocalPath(co.homeDir()); p != "" {
			return p
		}
		return "~/.cobo/tui.json"
	}
	switch co.scope {
	case "project":
		if co.res.Paths.Project != "" {
			return co.res.Paths.Project
		}
		return config.ProjectPath(co.ws)
	case "local":
		if co.res.Paths.Local != "" {
			return co.res.Paths.Local
		}
		return config.LocalPath(co.ws)
	default:
		if co.res.Paths.Global != "" {
			return co.res.Paths.Global
		}
		if home, err := config.HomeDir(co.homeDir()); err == nil {
			return config.GlobalPath(home)
		}
		return "~/.cobo/config.json"
	}
}

func (co *configOverlay) homeDir() string {
	if co.root != nil {
		return co.root.opts.HomeDir
	}
	return ""
}

func (co *configOverlay) cycleScope(delta int) {
	scopes := co.availableScopes()
	if len(scopes) <= 1 {
		return
	}
	idx := slices.Index(scopes, co.scope)
	if idx < 0 {
		idx = 0
	}
	co.scope = scopes[(idx+delta+len(scopes))%len(scopes)]
}

func (co *configOverlay) rebuildRows() {
	prevKey := ""
	if sp, ok := co.currentSpec(); ok {
		prevKey = sp.Key
	}
	q := strings.ToLower(strings.TrimSpace(co.filterBuf.Text()))
	zh := co.isZH()
	all := config.Catalog()
	var rows []cfgRow
	var lastCat config.SettingCategory
	for _, spec := range all {
		if q != "" {
			hay := strings.ToLower(spec.Key + " " + spec.LabelEN + " " + spec.LabelZH + " " + spec.DescEN + " " + spec.DescZH + " " + config.CategoryTitle(spec.Category, false) + " " + config.CategoryTitle(spec.Category, true))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		if spec.Category != lastCat {
			if len(rows) > 0 {
				rows = append(rows, cfgRow{isSpacer: true})
			}
			rows = append(rows, cfgRow{isHeader: true, category: spec.Category})
			lastCat = spec.Category
		}
		_ = zh
		rows = append(rows, cfgRow{spec: spec})
	}
	co.rows = rows
	co.selected = -1
	for i, r := range rows {
		if !r.nonSelectable() && r.spec.Key == prevKey {
			co.selected = i
			break
		}
	}
	if co.selected < 0 {
		for i, r := range rows {
			if !r.nonSelectable() {
				co.selected = i
				break
			}
		}
	}
	co.ensureSelectedVisible()
}

func (co *configOverlay) currentSpec() (config.SettingSpec, bool) {
	if co.selected >= 0 && co.selected < len(co.rows) && !co.rows[co.selected].nonSelectable() {
		return co.rows[co.selected].spec, true
	}
	return config.SettingSpec{}, false
}

func (co *configOverlay) selectableCount() (cur, total int) {
	for i, r := range co.rows {
		if r.nonSelectable() {
			continue
		}
		total++
		if i == co.selected {
			cur = total
		}
	}
	return cur, total
}

func (co *configOverlay) moveSelection(delta int) bool {
	if len(co.rows) == 0 {
		return false
	}
	step := 1
	if delta < 0 {
		step = -1
		delta = -delta
	}
	cur := co.selected
	if cur < 0 {
		cur = 0
	}
	moved := false
	for rem := 0; rem < delta; rem++ {
		next := cur + step
		for next >= 0 && next < len(co.rows) && co.rows[next].nonSelectable() {
			next += step
		}
		if next < 0 || next >= len(co.rows) {
			break
		}
		cur = next
		moved = true
	}
	if moved {
		co.selected = cur
		co.ensureSelectedVisible()
	}
	return moved
}

func (co *configOverlay) ensureSelectedVisible() {
	if co.selected < 0 || co.lastListH <= 0 {
		if co.scroll < 0 {
			co.scroll = 0
		}
		return
	}
	// When selecting the first item under a category header, keep its header visible too.
	topTarget := co.selected
	if topTarget > 0 && co.rows[topTarget-1].isHeader {
		topTarget--
	}
	if topTarget < co.scroll {
		co.scroll = topTarget
	} else if co.selected >= co.scroll+co.lastListH {
		co.scroll = co.selected - co.lastListH + 1
	}
	maxOff := max(0, len(co.rows)-co.lastListH)
	if co.scroll > maxOff {
		co.scroll = maxOff
	}
	if co.scroll < 0 {
		co.scroll = 0
	}
}

func (co *configOverlay) effectiveValue(ctx *scene.Context, spec config.SettingSpec) (val any, exists bool) {
	// Client-local TUI settings are read from live TUI state / ~/.cobo/tui.json first.
	if spec.ClientLocal {
		switch spec.Key {
		case "ui.transparent":
			if ctx != nil {
				return ctx.Theme.Transparent, true
			}
			if co.root != nil {
				return co.root.prefs.Transparent, true
			}
		case "ui.sideOpen":
			if co.root != nil {
				return co.root.sideOpen, true
			}
		}
	}
	v, ok, _ := config.Get(co.res.Effective, spec.Key)
	if ok {
		return v, true
	}
	// Reflect live UI state for cross-client UI keys not explicitly serialized yet.
	switch spec.Key {
	case "ui.themeId":
		if ctx != nil && ctx.Theme.ID != "" {
			return ctx.Theme.ID, true
		}
	case "ui.language":
		return i18n.CanonicalCode(co.locale()), true
	case "ui.splitDiff":
		if co.root != nil {
			return co.root.splitDiff, true
		}
	}
	return nil, false
}

func (co *configOverlay) formatValue(spec config.SettingSpec, val any, exists bool, full bool) string {
	zh := co.isZH()
	if !exists || val == nil {
		if spec.Kind == config.KindEnum && len(spec.Options) > 0 && spec.Options[0] == "" {
			return trLoc(co.locale(), "default", "默认")
		}
		return "—"
	}
	if spec.Secret {
		if s, _ := val.(string); strings.TrimSpace(s) != "" {
			return "••••••••"
		}
		return "—"
	}
	switch spec.Kind {
	case config.KindBool:
		b, _ := val.(bool)
		if b {
			if zh {
				return "● 开启"
			}
			return "● ON"
		}
		if zh {
			return "○ 关闭"
		}
		return "○ OFF"
	case config.KindEnum:
		s := strings.TrimSpace(fmt.Sprint(val))
		if s == "" {
			return trLoc(co.locale(), "default", "默认")
		}
		return s
	case config.KindString:
		s := fmt.Sprint(val)
		if s == "" {
			return "—"
		}
		return s
	case config.KindInt:
		if f, ok := val.(float64); ok {
			return fmt.Sprintf("%d", int64(f))
		}
		return fmt.Sprint(val)
	case config.KindFloat:
		if f, ok := val.(float64); ok {
			if f == 0 {
				return trLoc(co.locale(), "0 (unlimited)", "0（不限制）")
			}
			return fmt.Sprintf("%g", f)
		}
		return fmt.Sprint(val)
	default:
		raw, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprint(val)
		}
		if !full && string(raw) == "null" {
			return "—"
		}
		return string(raw)
	}
}

func (co *configOverlay) initialEditText(ctx *scene.Context, spec config.SettingSpec) string {
	if spec.Secret {
		return ""
	}
	val, ok := co.effectiveValue(ctx, spec)
	if !ok || val == nil {
		return ""
	}
	switch spec.Kind {
	case config.KindString, config.KindEnum:
		return fmt.Sprint(val)
	case config.KindInt:
		if f, ok := val.(float64); ok {
			return fmt.Sprintf("%d", int64(f))
		}
		return fmt.Sprint(val)
	case config.KindFloat:
		if f, ok := val.(float64); ok {
			return fmt.Sprintf("%g", f)
		}
		return fmt.Sprint(val)
	case config.KindStringList:
		if arr, ok := val.([]any); ok {
			parts := make([]string, 0, len(arr))
			for _, it := range arr {
				parts = append(parts, fmt.Sprint(it))
			}
			return strings.Join(parts, ", ")
		}
		if raw, err := json.Marshal(val); err == nil {
			return string(raw)
		}
		return ""
	default:
		if raw, err := json.Marshal(val); err == nil {
			return string(raw)
		}
		return fmt.Sprint(val)
	}
}

func (co *configOverlay) sourceOf(key string) string {
	if sp, ok := config.LookupSpec(key); ok && sp.ClientLocal {
		return "tui"
	}
	if slices.Contains(co.res.IgnoredUntrusted, key) {
		return "blocked"
	}
	if src := strings.TrimSpace(co.res.Sources[key]); src != "" {
		return src
	}
	return "default"
}

func (co *configOverlay) beginEdit(ctx *scene.Context, spec config.SettingSpec) {
	co.editErr = ""
	co.editBuf.SetText(co.initialEditText(ctx, spec))
	co.mode = cfgModeEdit
}

func (co *configOverlay) toggleOrCycle(ctx *scene.Context, spec config.SettingSpec, delta int) {
	val, exists := co.effectiveValue(ctx, spec)
	switch spec.Kind {
	case config.KindBool:
		cur, _ := val.(bool)
		co.commitPatch(ctx, spec, !cur)
	case config.KindEnum:
		if len(spec.Options) == 0 {
			return
		}
		curStr := ""
		if exists && val != nil {
			curStr = strings.TrimSpace(fmt.Sprint(val))
		}
		idx := -1
		for i, opt := range spec.Options {
			if strings.EqualFold(opt, curStr) {
				idx = i
				break
			}
		}
		if idx < 0 {
			idx = 0
		} else {
			idx = (idx + delta + len(spec.Options)) % len(spec.Options)
		}
		next := spec.Options[idx]
		if next == "" {
			co.commitPatch(ctx, spec, nil)
		} else {
			co.commitPatch(ctx, spec, next)
		}
	default:
		co.beginEdit(ctx, spec)
	}
}

func (co *configOverlay) commitPatch(ctx *scene.Context, spec config.SettingSpec, value any) {
	if co.saving {
		return
	}
	// TUI-only settings live exclusively in ~/.cobo/tui.json — never written to cobod config.json.
	if spec.ClientLocal {
		co.commitClientLocal(ctx, spec, value)
		return
	}
	scope := co.scope
	patch := map[string]any{spec.Key: value}
	if co.onPatch != nil {
		res, err := co.onPatch(scope, patch)
		if err != nil {
			co.editErr = CleanText(err.Error())
			ctx.ShowToast(co.tr("Save failed: ", "保存失败：")+co.editErr, scene.ToastError)
			return
		}
		co.editErr = ""
		co.mode = cfgModeBrowse
		co.setResolved(res)
		co.applyLiveEffect(ctx, spec, value)
		return
	}
	if co.root == nil || co.root.client == nil {
		// Synthetic --demo preview: zero disk writes.
		co.editErr = ""
		co.mode = cfgModeBrowse
		ctx.ShowToastKey("config-save", co.tr("Preview mode — connect to cobod to persist settings", "预览模式 — 连接 cobod 后即可持久化保存"), scene.ToastInfo)
		return
	}
	co.saving = true
	ws := co.ws
	go func() {
		res, err := co.root.client.PatchConfig(co.root.appCtx, scope, ws, patch)
		ctx.Post(func(c *scene.Context) {
			co.saving = false
			if err != nil {
				msg := CleanText(err.Error())
				if strings.Contains(msg, "unknown field") {
					msg += co.tr(" (running cobod is outdated — open /daemon or run `cobo daemon restart`)", "（后台 cobod 版本较旧，请打开 /daemon 或执行 cobo daemon restart）")
				}
				co.editErr = msg
				c.ShowToast(co.tr("Save failed: ", "保存失败：")+co.editErr, scene.ToastError)
				return
			}
			co.editErr = ""
			co.mode = cfgModeBrowse
			co.setResolved(res)
			co.applyLiveEffect(c, spec, value)
			target := shortHomePath(co.activeScopePath())
			if value == nil {
				c.ShowToastKey("config-save", co.tr(fmt.Sprintf("Reset %s in %s", spec.Key, target), fmt.Sprintf("已在 %s 中重置 %s", target, spec.Key)), scene.ToastOK)
			} else {
				disp := co.formatValue(spec, value, true, false)
				c.ShowToastKey("config-save", co.tr(fmt.Sprintf("Saved %s = %s → %s", spec.Key, disp, target), fmt.Sprintf("已保存 %s = %s → %s", spec.Key, disp, target)), scene.ToastOK)
			}
		})
	}()
}

func (co *configOverlay) commitClientLocal(ctx *scene.Context, spec config.SettingSpec, value any) {
	if co.root == nil {
		return
	}
	var bval bool
	if value != nil {
		bval, _ = value.(bool)
	}
	switch spec.Key {
	case "ui.transparent":
		co.root.prefs.Transparent = bval
		if ctx != nil {
			ctx.SetTheme(ctx.Theme.WithTransparent(bval))
			ctx.ForceFull()
		}
	case "ui.sideOpen":
		co.root.sideOpen = bval
		co.root.prefs.SideOpen = boolPtr(bval)
	}
	co.editErr = ""
	co.mode = cfgModeBrowse
	// Persist only when attached to a real session (zero disk writes in --demo preview).
	if co.root.client != nil || co.onPatch != nil {
		st := LoadTUILocalState(co.homeDir())
		switch spec.Key {
		case "ui.transparent":
			if value == nil {
				st.Transparent = nil
			} else {
				st.Transparent = boolPtr(bval)
			}
		case "ui.sideOpen":
			if value == nil {
				st.SideOpen = nil
			} else {
				st.SideOpen = boolPtr(bval)
			}
		}
		if err := SaveTUILocalState(co.homeDir(), st); err != nil {
			co.editErr = CleanText(err.Error())
			if ctx != nil {
				ctx.ShowToast(co.tr("Save failed: ", "保存失败：")+co.editErr, scene.ToastError)
			}
			return
		}
		if ctx != nil {
			target := shortHomePath(TUILocalPath(co.homeDir()))
			if value == nil {
				ctx.ShowToastKey("config-save", co.tr(fmt.Sprintf("Reset %s in %s", spec.Key, target), fmt.Sprintf("已在 %s 中重置 %s", target, spec.Key)), scene.ToastOK)
			} else {
				disp := co.formatValue(spec, bval, true, false)
				ctx.ShowToastKey("config-save", co.tr(fmt.Sprintf("Saved %s = %s → %s", spec.Key, disp, target), fmt.Sprintf("已保存 %s = %s → %s", spec.Key, disp, target)), scene.ToastOK)
			}
		}
	} else if ctx != nil {
		ctx.ShowToastKey("config-save", co.tr("Preview mode — updated in memory only", "预览模式 — 仅当前预览生效"), scene.ToastInfo)
	}
}

// applyLiveEffect synchronizes saved settings immediately with the running TUI
// and active session whenever live application is possible.
func (co *configOverlay) applyLiveEffect(ctx *scene.Context, spec config.SettingSpec, _ any) {
	if co.root == nil || ctx == nil {
		return
	}
	val, exists := co.effectiveValue(ctx, spec)
	switch spec.Key {
	case "ui.themeId":
		if id, _ := val.(string); id != "" {
			if th, ok := theme.ByID(id); ok {
				trans := ctx.Theme.Transparent
				if tv, tok, _ := config.Get(co.res.Effective, "ui.transparent"); tok {
					if tb, ok := tv.(bool); ok {
						trans = tb
					}
				}
				co.root.prefs.ThemeID = th.ID
				ctx.SetTheme(th.WithTransparent(trans))
				ctx.ForceFull()
			}
		}
	case "ui.transparent":
		if on, ok := val.(bool); ok {
			co.root.prefs.Transparent = on
			ctx.SetTheme(ctx.Theme.WithTransparent(on))
			ctx.ForceFull()
		}
	case "ui.language":
		if code, _ := val.(string); code != "" {
			if loc, ok := i18n.Lookup(code); ok {
				co.root.SetLocale(loc)
				co.root.prefs.Language = i18n.CanonicalCode(loc)
				ctx.ForceFull()
			}
		}
	case "ui.splitDiff":
		if on, ok := val.(bool); ok {
			co.root.splitDiff = on
			co.root.prefs.SplitDiff = boolPtr(on)
			if co.root.shell != nil {
				co.root.shell.Transcript().SetSplitDiff(on)
			}
		}
	case "ui.sideOpen":
		if on, ok := val.(bool); ok {
			co.root.sideOpen = on
			co.root.prefs.SideOpen = boolPtr(on)
		}
	case "mode":
		if exists {
			if m, _ := val.(string); m != "" && co.root.state != nil && co.root.state.Loaded {
				co.root.applyMode(ctx, m)
			}
		}
	}
}

func (co *configOverlay) HandleKey(ctx *scene.Context, ev input.KeyEvent) bool {
	// 1. Inline edit mode inside bottom inspector band.
	if co.mode == cfgModeEdit {
		spec, ok := co.currentSpec()
		if !ok {
			co.mode = cfgModeBrowse
			return true
		}
		switch ev.Code {
		case input.KeyEscape:
			co.mode = cfgModeBrowse
			co.editErr = ""
			return true
		case input.KeyEnter:
			parsed, err := config.ParseSettingInput(spec, co.editBuf.Text())
			if err != nil {
				co.editErr = CleanText(err.Error())
				return true
			}
			co.commitPatch(ctx, spec, parsed)
			return true
		case input.KeyBackspace:
			co.editBuf.Backspace(ctx.Now)
			co.editErr = ""
		case input.KeyDelete:
			co.editBuf.Delete(ctx.Now)
			co.editErr = ""
		case input.KeyLeft:
			co.editBuf.MoveLeft(false)
		case input.KeyRight:
			co.editBuf.MoveRight(false)
		case input.KeyHome:
			co.editBuf.MoveLineStart(false)
		case input.KeyEnd:
			co.editBuf.MoveLineEnd(false)
		case input.KeyText:
			if ev.Mod == input.ModCtrl && strings.EqualFold(ev.Text, "u") {
				co.editBuf.Clear()
				co.editErr = ""
				return true
			}
			if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 && ev.Text != "" {
				co.editBuf.Insert(ev.Text, ctx.Now)
				co.editErr = ""
			}
		}
		return true
	}

	// 2. Filter mode in top recessed search well.
	if co.mode == cfgModeFilter {
		switch ev.Code {
		case input.KeyEscape:
			if co.filterBuf.Text() != "" {
				co.filterBuf.Clear()
				co.rebuildRows()
			}
			co.mode = cfgModeBrowse
			return true
		case input.KeyEnter:
			co.mode = cfgModeBrowse
			return true
		case input.KeyDown:
			co.mode = cfgModeBrowse
			co.moveSelection(1)
			return true
		case input.KeyUp:
			co.mode = cfgModeBrowse
			co.moveSelection(-1)
			return true
		case input.KeyBackspace:
			if co.filterBuf.Backspace(ctx.Now) {
				co.rebuildRows()
			}
		case input.KeyDelete:
			if co.filterBuf.Delete(ctx.Now) {
				co.rebuildRows()
			}
		case input.KeyLeft:
			co.filterBuf.MoveLeft(false)
		case input.KeyRight:
			co.filterBuf.MoveRight(false)
		case input.KeyText:
			if ev.Mod == input.ModCtrl && strings.EqualFold(ev.Text, "u") {
				co.filterBuf.Clear()
				co.rebuildRows()
				return true
			}
			if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) == 0 && ev.Text != "" {
				co.filterBuf.Insert(ev.Text, ctx.Now)
				co.rebuildRows()
			}
		}
		return true
	}

	// 3. Browse mode.
	switch ev.Code {
	case input.KeyEscape:
		if co.filterBuf.Text() != "" {
			co.filterBuf.Clear()
			co.rebuildRows()
			return true
		}
		ctx.PopOverlay(true)
		return true
	case input.KeyUp:
		co.moveSelection(-1)
		return true
	case input.KeyDown:
		co.moveSelection(1)
		return true
	case input.KeyPageUp:
		co.moveSelection(-max(4, co.lastListH-2))
		return true
	case input.KeyPageDown:
		co.moveSelection(max(4, co.lastListH-2))
		return true
	case input.KeyHome:
		co.moveSelection(-len(co.rows))
		return true
	case input.KeyEnd:
		co.moveSelection(len(co.rows))
		return true
	case input.KeyTab:
		if ev.Mod&input.ModShift != 0 {
			co.cycleScope(-1)
		} else {
			co.cycleScope(1)
		}
		return true
	case input.KeyLeft:
		if spec, ok := co.currentSpec(); ok && (spec.Kind == config.KindBool || spec.Kind == config.KindEnum) {
			co.toggleOrCycle(ctx, spec, -1)
		}
		return true
	case input.KeyRight:
		if spec, ok := co.currentSpec(); ok && (spec.Kind == config.KindBool || spec.Kind == config.KindEnum) {
			co.toggleOrCycle(ctx, spec, 1)
		}
		return true
	case input.KeyEnter:
		if spec, ok := co.currentSpec(); ok {
			co.toggleOrCycle(ctx, spec, 1)
		}
		return true
	case input.KeyText:
		if ev.Mod&(input.ModCtrl|input.ModAlt|input.ModSuper) != 0 {
			return true
		}
		switch ev.Text {
		case " ":
			if spec, ok := co.currentSpec(); ok {
				co.toggleOrCycle(ctx, spec, 1)
			}
		case "/":
			co.mode = cfgModeFilter
		case "r", "R":
			if spec, ok := co.currentSpec(); ok {
				co.commitPatch(ctx, spec, nil)
			}
		case "e", "E":
			path := co.activeScopePath()
			if co.onOpenFile != nil {
				co.onOpenFile(ctx, path)
			} else if co.root != nil && path != "" {
				co.root.wantEditor = true
				co.root.editorFile = path
				ctx.Quit()
			}
		}
		return true
	}
	return true
}

func (co *configOverlay) HandlePaste(ctx *scene.Context, ev input.PasteEvent) bool {
	clean := strings.ReplaceAll(strings.ReplaceAll(ev.Text, "\r\n", " "), "\n", " ")
	if clean == "" {
		return true
	}
	switch co.mode {
	case cfgModeEdit:
		co.editBuf.Insert(clean, ctx.Now)
		co.editErr = ""
	case cfgModeFilter:
		co.filterBuf.Insert(clean, ctx.Now)
		co.rebuildRows()
	}
	return true
}

func (co *configOverlay) HandleMouse(ctx *scene.Context, ev input.MouseEvent, hitID uint32) bool {
	switch ev.Kind {
	case input.MouseWheelUp:
		return co.moveSelection(-1)
	case input.MouseWheelDown:
		return co.moveSelection(1)
	}
	scopes := co.availableScopes()
	if ev.Kind == input.MousePress && ev.Button == input.ButtonLeft {
		for i, sc := range scopes {
			if i < len(co.scopeHits) && hitID == co.scopeHits[i] {
				co.scope = sc
				return true
			}
		}
	}
	if co.rowHitBase == 0 || hitID < co.rowHitBase || hitID >= co.rowHitBase+co.rowHitCap {
		if ev.Kind == input.MouseMove && co.hovered != -1 {
			co.hovered = -1
			return true
		}
		return false
	}
	idx := co.scroll + int(hitID-co.rowHitBase)
	if idx < 0 || idx >= len(co.rows) || co.rows[idx].nonSelectable() {
		return false
	}
	switch ev.Kind {
	case input.MouseMove:
		if co.hovered != idx {
			co.hovered = idx
			return true
		}
	case input.MousePress:
		if ev.Button != input.ButtonLeft {
			return false
		}
		wasSelected := co.selected == idx
		co.selected = idx
		if co.mode == cfgModeFilter {
			co.mode = cfgModeBrowse
		}
		if wasSelected && co.mode == cfgModeBrowse {
			co.toggleOrCycle(ctx, co.rows[idx].spec, 1)
		}
		return true
	}
	return false
}

func (co *configOverlay) OnClose(_ *scene.Context, _ bool) {}
func (co *configOverlay) Cursor(_ *scene.Context) render.CursorSpec {
	return co.lastCursor
}

func (co *configOverlay) Paint(ctx *scene.Context, screen buffer.Rect) {
	co.lastCursor = render.CursorSpec{}
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	zh := co.isZH()

	w := min(102, max(54, screen.W-6))
	h := min(32, max(18, screen.H-4))
	box := layout.Center(screen, w, h)
	widget.PaintDialogFrame(ctx, box, co.hitID, t.Accent)

	// 1) Airy Header Row: ◆ Configuration · <scope path>      [Global] Project Local · Esc
	scopes := co.availableScopes()
	escLbl := "Esc"
	rx := box.Right() - 3
	escW := text.StringWidth(escLbl, mode)
	rx -= escW
	b.DrawText(rx, box.Y+1, escW, escLbl, t.TextMuted, color.None, 0)
	rx -= 3
	b.DrawText(rx+1, box.Y+1, 1, "·", t.Hairline, color.None, 0)

	for i := len(scopes) - 1; i >= 0; i-- {
		sc := scopes[i]
		lbl := co.scopeLabel(sc)
		active := sc == co.scope
		fg, bg := t.TextMuted, color.None
		var attr buffer.Attr
		if active {
			lbl = " " + lbl + " "
			fg, bg, attr = t.AccentSoft, t.Selected, buffer.AttrBold
		}
		sw := text.StringWidth(lbl, mode)
		if rx-sw < box.X+22 {
			break
		}
		rx -= sw
		b.DrawText(rx, box.Y+1, sw, lbl, fg, bg, attr)
		if i < len(co.scopeHits) && co.scopeHits[i] != 0 {
			b.RegisterHit(buffer.Rect{X: rx, Y: box.Y + 1, W: sw, H: 1}, co.scopeHits[i])
		}
		rx--
	}

	b.DrawText(box.X+3, box.Y+1, 2, "◆ ", t.Accent, color.None, 0)
	title := co.tr("Configuration", "配置中心")
	titleW := text.StringWidth(title, mode)
	titleMax := max(0, rx-box.X-6)
	b.DrawTextTrunc(box.X+5, box.Y+1, titleMax, title, t.TextPrimary, color.None, buffer.AttrBold)
	if p := shortHomePath(co.activeScopePath()); p != "" && titleMax > titleW+5 {
		pathX := box.X + 5 + titleW
		b.DrawText(pathX, box.Y+1, 3, " · ", t.Hairline, color.None, 0)
		b.DrawTextTrunc(pathX+3, box.Y+1, max(0, titleMax-titleW-3), p, t.TextMuted, color.None, 0)
	}

	// 2) Crisp hairline separating Title Header from Search Well (zero vertical collision).
	b.DrawHLine(box.X+2, box.Y+2, max(0, box.W-4), '─', t.Hairline, color.None)

	// 3) Sleek recessed filter bar at box.Y+3, followed by 1-row breathing space at box.Y+4.
	well := buffer.Rect{X: box.X + 2, Y: box.Y + 3, W: max(0, box.W-4), H: 1}
	b.FillRect(well, t.Recess)
	barCol := t.Rail
	if co.mode == cfgModeFilter {
		barCol = t.Accent
	}
	b.SetRune(well.X, well.Y, '▎', barCol, color.None, 0)
	curIdx, totCount := co.selectableCount()
	cntTag := fmt.Sprintf("%d/%d", curIdx, totCount)
	if co.saving {
		cntTag = co.tr("Saving…", "保存中…")
	}
	cntW := text.StringWidth(cntTag, mode)
	qMax := max(6, well.W-cntW-5)
	fq := co.filterBuf.Text()
	if fq == "" {
		ph := co.tr("/  Filter settings (sandbox, cost, lsp, theme)…", "/  筛选配置项（沙箱、费用、lsp、主题）…")
		if co.mode == cfgModeFilter {
			ph = co.tr("Type to filter settings…", "输入关键词筛选配置项…")
		}
		b.DrawTextTrunc(well.X+2, well.Y, qMax, ph, t.TextMuted, color.None, 0)
		if co.mode == cfgModeFilter {
			co.lastCursor = render.CursorSpec{X: well.X + 2, Y: well.Y, Visible: true, Style: render.CursorBar}
		}
	} else {
		beforeW := text.StringWidth(co.filterBuf.Slice(0, co.filterBuf.Cursor()), mode)
		win := text.VisibleWindow(fq, beforeW, qMax, mode)
		b.DrawText(well.X+2, well.Y, qMax, win.Text, t.TextPrimary, color.None, 0)
		if co.mode == cfgModeFilter {
			co.lastCursor = render.CursorSpec{X: well.X + 2 + win.CursorX, Y: well.Y, Visible: true, Style: render.CursorBar}
		}
	}
	b.DrawText(well.Right()-cntW-1, well.Y, cntW, cntTag, t.TextMuted, color.None, 0)

	// 4) Vertical split: breathing row (box.Y+4) + scrollable categorized list + 1-row gap + recessed Inspector Plate + footer.
	inspectorH := 5
	if box.H < 20 {
		inspectorH = 4
	}
	listTop := box.Y + 5
	inspectorTop := box.Bottom() - 3 - inspectorH // leaves 1 breathing row below plate before footer at box.Bottom()-2
	listH := max(1, inspectorTop-1-listTop)       // leaves 1 breathing row between list and plate
	co.lastListH = listH
	co.ensureSelectedVisible()

	listR := buffer.Rect{X: box.X + 2, Y: listTop, W: max(0, box.W-4), H: listH}
	if co.loading {
		b.DrawTextTrunc(listR.X+2, listR.Y, max(0, listR.W-4), co.locale().T(i18n.KeyLoading), t.TextMuted, color.None, 0)
	} else if co.loadErr != "" {
		for i, wl := range text.Wrap("✕ "+co.loadErr, max(12, listR.W-4), mode) {
			if i >= listR.H {
				break
			}
			b.DrawTextTrunc(listR.X+2, listR.Y+i, max(0, listR.W-4), wl.Text, t.Danger, color.None, 0)
		}
	} else if len(co.rows) == 0 {
		b.DrawTextTrunc(listR.X+2, listR.Y, max(0, listR.W-4), co.tr("No matching settings", "未找到匹配的配置项"), t.TextMuted, color.None, 0)
	} else {
		co.paintRows(ctx, listR)
	}

	// 5) Bottom Leica Inspector Plate: dedicated recessed card with semantic left rail.
	co.paintInspector(ctx, box, inspectorTop, inspectorH, zh)

	// 6) Context-sensitive footer hints.
	var hints string
	switch co.mode {
	case cfgModeEdit:
		hints = co.tr("Enter save · Esc cancel · empty clears optional", "Enter 保存 · Esc 取消 · 留空清除可选项")
	case cfgModeFilter:
		hints = co.tr("Type filter · Enter/↓ pick · ^U clear · Esc exit", "输入筛选 · Enter/↓ 选择 · ^U 清空 · Esc 退出筛选")
	default:
		if box.W < 84 {
			hints = co.tr("Enter edit · ←→ cycle · Tab scope · / filter · r reset · e file", "Enter 编辑 · ←→ 切换 · Tab 作用域 · / 筛选 · r 重置 · e 文件")
		} else {
			hints = co.tr("Space/Enter edit · ←→ cycle · Tab scope · / filter · r reset · e $EDITOR · Esc close", "空格/Enter 编辑 · ←→ 切换 · Tab 作用域 · / 筛选 · r 重置 · e 外部编辑 · Esc 关闭")
		}
	}
	widget.PaintDialogFooterText(ctx, box, hints)
}

func (co *configOverlay) paintRows(ctx *scene.Context, r buffer.Rect) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()
	zh := co.isZH()

	// Measure crisp key column width across catalog rows.
	keyColW := 24
	for _, row := range co.rows {
		if !row.nonSelectable() {
			if kw := text.StringWidth(row.spec.Key, mode); kw > keyColW {
				keyColW = kw
			}
		}
	}
	keyColW = min(keyColW, max(18, (r.W-20)*42/100))

	b.PushScissor(r)
	for i := 0; i < r.H && co.scroll+i < len(co.rows); i++ {
		idx := co.scroll + i
		row := co.rows[idx]
		y := r.Y + i
		if row.isSpacer {
			continue
		}
		if row.isHeader {
			// Architectural section header: ▪ SECTION TITLE ────────────────────────
			hdr := config.CategoryTitle(row.category, zh)
			b.DrawText(r.X, y, 2, "▪ ", t.AccentSoft, color.None, 0)
			hdrW := text.StringWidth(hdr, mode)
			b.DrawTextTrunc(r.X+2, y, max(0, r.W-4), hdr, t.TextMuted, color.None, buffer.AttrBold)
			ruleX := r.X + 2 + hdrW + 2
			if ruleW := r.Right() - ruleX - 1; ruleW > 3 {
				b.DrawHLine(ruleX, y, ruleW, '─', t.Hairline, color.None)
			}
			continue
		}
		rowR := buffer.Rect{X: r.X, Y: y, W: r.W, H: 1}
		if co.rowHitBase != 0 && uint32(i) < co.rowHitCap {
			b.RegisterHit(rowR, co.rowHitBase+uint32(i))
		}
		active := idx == co.selected
		if active {
			b.FillRect(rowR, t.Selected)
			b.SetRune(r.X, y, '▎', t.Accent, color.None, 0)
		} else if idx == co.hovered {
			b.FillRect(rowR, t.Hover)
		}

		// Right-aligned source badge reserved first (Law 6), plus subtle scroll arrows on top/bottom edges.
		src := co.sourceOf(row.spec.Key)
		srcLbl, srcCol := co.sourceBadge(src, t)
		edgeReserve := 1
		if (i == 0 && co.scroll > 0) || (i == r.H-1 && co.scroll+r.H < len(co.rows)) {
			edgeReserve = 3
		}
		srcW := text.StringWidth(srcLbl, mode) + edgeReserve
		if r.W > srcW+10 {
			b.DrawText(r.Right()-srcW, y, text.StringWidth(srcLbl, mode), srcLbl, srcCol, color.None, 0)
		}
		if i == 0 && co.scroll > 0 {
			b.DrawText(r.Right()-1, y, 1, "↑", t.TextMuted, color.None, 0)
		} else if i == r.H-1 && co.scroll+r.H < len(co.rows) {
			b.DrawText(r.Right()-1, y, 1, "↓", t.TextMuted, color.None, 0)
		}

		// Key column indented 2 cols right of the active rail for clean section hierarchy.
		keyX := r.X + 2
		keyFG := t.TextPrimary
		var keyAttr buffer.Attr
		if active {
			keyFG = t.AccentSoft
			keyAttr = buffer.AttrBold
		}
		b.DrawTextTrunc(keyX, y, keyColW, row.spec.Key, keyFG, color.None, keyAttr)

		// Value column.
		valX := keyX + keyColW + 2
		valW := max(0, r.Right()-srcW-valX-2)
		if valW > 2 {
			val, exists := co.effectiveValue(ctx, row.spec)
			disp := co.formatValue(row.spec, val, exists, false)
			valFG := t.TextSecondary
			if row.spec.Kind == config.KindBool {
				if on, _ := val.(bool); on {
					valFG = t.Success
				} else {
					valFG = t.TextMuted
				}
			} else if row.spec.Kind == config.KindEnum {
				disp = "◂ " + disp + " ▸"
				if active {
					valFG = t.AccentSoft
				} else {
					valFG = t.TextSecondary
				}
			} else if !exists || val == nil {
				valFG = t.TextMuted
			} else if active {
				valFG = t.TextPrimary
			}
			b.DrawTextTrunc(valX, y, valW, disp, valFG, color.None, 0)
		}
	}
	b.PopScissor()
}

func (co *configOverlay) paintInspector(ctx *scene.Context, box buffer.Rect, topY, height int, zh bool) {
	t := ctx.Theme
	b := ctx.Buf
	mode := b.WidthMode()

	plate := buffer.Rect{X: box.X + 2, Y: topY, W: max(0, box.W-4), H: height}
	if plate.Empty() {
		return
	}
	spec, ok := co.currentSpec()
	if !ok {
		return
	}
	src := co.sourceOf(spec.Key)
	railCol := t.Accent
	if src == "blocked" {
		railCol = t.Danger
	} else if src == "env" {
		railCol = t.Warning
	}
	plateBG := t.Recess
	if plateBG.IsNone() {
		plateBG = t.Plane
	}
	widget.DrawRailSurface(b, plate, plateBG, railCol)

	innerX := plate.X + 2
	innerW := max(12, plate.W-4)
	y := plate.Y
	botY := plate.Bottom()

	// Row 0: Localized label · key + right-aligned metadata badges (source / env / range).
	var metaParts []string
	srcLbl, srcCol := co.sourceBadge(src, t)
	metaParts = append(metaParts, co.tr("source: ", "来源：")+srcLbl)
	if spec.EnvVar != "" {
		metaParts = append(metaParts, spec.EnvVar)
	}
	if spec.RangeHint != "" {
		metaParts = append(metaParts, spec.RangeHint)
	}
	metaStr := strings.Join(metaParts, " · ")
	metaW := text.StringWidth(metaStr, mode)
	titleStr := spec.Label(zh)
	keySuffix := " · " + spec.Key
	titleBudget := innerW
	if innerW > metaW+16 {
		titleBudget = innerW - metaW - 2
		b.DrawText(innerX+innerW-metaW, y, metaW, metaStr, srcCol, color.None, 0)
	}
	drawnTitle := b.DrawTextTrunc(innerX, y, titleBudget, titleStr, t.TextPrimary, color.None, buffer.AttrBold)
	if rem := titleBudget - drawnTitle; rem > 4 {
		b.DrawTextTrunc(innerX+drawnTitle, y, rem, keySuffix, t.TextMuted, color.None, 0)
	}
	y++

	// Dynamically split remaining inspector rows between wrapped description and value/editor.
	desc := spec.Description(zh)
	if src == "blocked" {
		desc = co.tr("Blocked by untrusted workspace — approve via Ctrl+P → Workspace trust (or `cobo --trust`) to activate project overrides. ", "当前工作区尚未信任，项目级配置已被拦截（请通过 Ctrl+P → 工作区信任 或 `cobo --trust` 启用）。") + desc
	} else if src == "env" && spec.EnvVar != "" {
		desc = co.tr(fmt.Sprintf("Currently overridden by environment variable %s. ", spec.EnvVar), fmt.Sprintf("当前正被环境变量 %s 覆盖。", spec.EnvVar)) + desc
	}
	descLines := text.Wrap(desc, innerW, mode)

	val, exists := co.effectiveValue(ctx, spec)
	valFull := co.formatValue(spec, val, exists, true)
	valPrefix := co.tr("Value: ", "当前值：")
	fullLine := valPrefix + valFull
	if spec.DefaultHint != "" && (!exists || val == nil || src != "default") {
		fullLine += co.tr("   (default: ", "   （默认：") + spec.DefaultHint + co.tr(")", "）")
	}
	valLines := text.Wrap(fullLine, innerW, mode)

	remTotal := max(0, botY-y)
	reserveVal := 1
	if co.mode == cfgModeEdit {
		if co.editErr != "" {
			reserveVal = 2
		}
	} else if len(valLines) > 1 && remTotal >= 3 {
		reserveVal = min(len(valLines), 2)
	}
	maxDescLines := max(1, min(3, remTotal-reserveVal))
	for i := 0; i < len(descLines) && i < maxDescLines && y < botY; i++ {
		line := descLines[i].Text
		if i == maxDescLines-1 && len(descLines) > maxDescLines {
			line = text.Truncate(line, innerW, "…", mode)
		}
		b.DrawTextTrunc(innerX, y, innerW, line, t.TextSecondary, color.None, 0)
		y++
	}

	if y >= botY {
		return
	}

	// Bottom rows inside plate: Inline editor well OR full wrapped value (zero silent truncation!).
	if co.mode == cfgModeEdit {
		well := buffer.Rect{X: innerX, Y: y, W: innerW, H: 1}
		b.FillRect(well, t.Plane)
		b.SetRune(well.X, well.Y, '❯', t.Accent, color.None, buffer.AttrBold)
		editMax := max(6, well.W-3)
		raw := co.editBuf.Text()
		if raw == "" {
			ph := co.tr("Enter value (empty clears optional)…", "输入新值（可选项留空即清除）…")
			if spec.Kind == config.KindStringList {
				ph = co.tr("Comma-separated items or JSON array…", "多个值用逗号分隔，或输入 JSON 数组…")
			} else if spec.Kind == config.KindJSON {
				ph = co.tr(`JSON object, e.g. {"explore":"off"}`, `输入 JSON 对象，如 {"explore":"off"}`)
			}
			b.DrawTextTrunc(well.X+2, well.Y, editMax, ph, t.TextMuted, color.None, 0)
			co.lastCursor = render.CursorSpec{X: well.X + 2, Y: well.Y, Visible: true, Style: render.CursorBar}
		} else {
			curCol := text.StringWidth(co.editBuf.Slice(0, co.editBuf.Cursor()), mode)
			win := text.VisibleWindow(raw, curCol, editMax, mode)
			b.DrawText(well.X+2, well.Y, editMax, win.Text, t.TextPrimary, color.None, 0)
			co.lastCursor = render.CursorSpec{X: well.X + 2 + win.CursorX, Y: well.Y, Visible: true, Style: render.CursorBar}
		}
		y++
		if y < botY && co.editErr != "" {
			b.DrawTextTrunc(innerX, y, innerW, "✕ "+co.editErr, t.Danger, color.None, 0)
		}
		return
	}

	remRows := botY - y
	for i := 0; i < len(valLines) && i < remRows; i++ {
		line := valLines[i].Text
		if i == remRows-1 && len(valLines) > remRows {
			line = text.Truncate(line, innerW, "…", mode)
		}
		fg := t.TextPrimary
		if i == 0 && !exists {
			fg = t.TextMuted
		}
		b.DrawTextTrunc(innerX, y+i, innerW, line, fg, color.None, 0)
	}
}

func (co *configOverlay) scopeLabel(scope string) string {
	switch scope {
	case "project":
		return co.tr("Project", "项目")
	case "local":
		return co.tr("Local", "本地")
	default:
		return co.tr("Global", "全局")
	}
}

func (co *configOverlay) sourceBadge(src string, t theme.Theme) (string, color.RGBA) {
	switch src {
	case "global":
		return co.tr("global", "全局"), t.InfoColor()
	case "project":
		return co.tr("project", "项目"), t.Warning
	case "local":
		return co.tr("local", "本地"), t.Success
	case "env":
		return co.tr("env", "环境变量"), t.Warning
	case "cli":
		return "cli", t.Accent
	case "blocked":
		return co.tr("blocked", "未信任拦截"), t.Danger
	case "tui":
		return co.tr("tui", "端侧"), t.AccentSoft
	default:
		return co.tr("default", "默认"), t.TextMuted
	}
}
