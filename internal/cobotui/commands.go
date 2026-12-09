package cobotui

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"cobo.local/agent/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/edit"
)

const (
	maxAttachmentsPerDraft = 4
	maxAttachmentFileBytes = 5 << 20
)

// BuiltinCommands lists all 16 canonical Cobo slash commands plus lightweight TUI utilities.
var BuiltinCommands = []edit.SlashCommand{
	{Name: "/model", Description: "切换模型或添加提供商"},
	{Name: "/setup", Description: "配置模型提供商"},
	{Name: "/mode", Description: "切换执行模式（read-only / workspace-write / full-access）", Hint: "Ctrl+X m"},
	{Name: "/policy", Description: "配置禁用工具、审批规则与沙箱网络"},
	{Name: "/undo", Description: "回滚最近一轮或指定 Run 的文件改动"},
	{Name: "/attach", Description: "附带本地图片/截图进入上下文（/attach 路径）"},
	{Name: "/fork", Description: "分叉对话或对话+独立 Worktree（/fork [seq] [--worktree]）"},
	{Name: "/steer", Description: "运行中立即转向，跳过本轮剩余工具调用（/steer 指令）", Hint: "Tab"},
	{Name: "/worktree", Description: "合并或清理当前 Git Worktree（/worktree merge|cleanup）"},
	{Name: "/compact", Description: "手动压缩当前会话上下文（/compact [保留重点]）"},
	{Name: "/think", Description: "设置默认推理深度（off|low|medium|high|max）"},
	{Name: "/init", Description: "分析当前仓库并生成 AGENTS.md 项目指令"},
	{Name: "/logs", Description: "浏览和展开会话里的工具结果", Hint: "Ctrl+X l"},
	{Name: "/agents", Description: "查看子 Agent 的运行状态与会话记录", Hint: "Ctrl+X a"},
	{Name: "/diff", Description: "查看工作区的 Git diff", Hint: "Ctrl+D"},
	{Name: "/new", Description: "在当前工作区新建空白会话（/new [标题]）"},
	{Name: "/sessions", Description: "打开会话列表", Hint: "Ctrl+X s"},
	{Name: "/mcp", Description: "管理多 MCP 服务与健康状态"},
	{Name: "/extensions", Description: "查看已加载的本地扩展与自定义命令"},
	{Name: "/config", Description: "查看分层生效配置与 ~/.cobo/config.json 路径"},
	{Name: "/reload", Description: "热重载配置、Skills、扩展、自定义角色与空闲 MCP 连接"},
	{Name: "/triggers", Description: "查看、启停或立即执行零 token 预检定时触发器"},
	{Name: "/trust", Description: "查看或信任当前仓库的 .cobo/ 配置与扩展"},
	// Native Go TUI ergonomic utilities:
	{Name: "/copy", Description: "复制最新 AI 回复或代码块（/copy [code [N]]）", Hint: "Ctrl+X y"},
	{Name: "/find", Description: "在当前会话中搜索消息并跳转（/find 关键词）", Hint: "Ctrl+F"},
	{Name: "/theme", Description: "切换光学主题与透明玻璃", Hint: "Ctrl+T"},
	{Name: "/info", Description: "打开会话概览（上下文 / 改动 / MCP）", Hint: "Ctrl+B"},
	{Name: "/edit", Description: "使用外部 $EDITOR 编辑当前草稿", Hint: "Ctrl+X e"},
	{Name: "/help", Description: "快捷键与鼠标复制说明", Hint: "?"},
	{Name: "/exit", Description: "退出 TUI（后台会话继续运行）", Hint: "Ctrl+C"},
	{Name: "/quit", Description: "退出 TUI（/exit 别名）", Hint: "Ctrl+X q"},
}

// MergedSlashCommands merges canonical commands with dynamic loaded extension commands.
func MergedSlashCommands(extra []app.ExtensionCommand) []edit.SlashCommand {
	return MergedSlashCommandsWithSkills(extra, nil)
}

// MergedSlashCommandsWithSkills merges canonical commands, loaded extension commands,
// and user-invocable /skill:<name> entries.
func MergedSlashCommandsWithSkills(extra []app.ExtensionCommand, skills []app.SkillInfo) []edit.SlashCommand {
	seen := make(map[string]bool, len(BuiltinCommands))
	out := make([]edit.SlashCommand, 0, len(BuiltinCommands)+len(extra)+len(skills))
	for _, c := range BuiltinCommands {
		seen[c.Name] = true
		out = append(out, c)
	}
	for _, ec := range extra {
		if ec.Name == "" || seen[ec.Name] {
			continue
		}
		seen[ec.Name] = true
		out = append(out, edit.SlashCommand{
			Name:        ec.Name,
			Description: "[扩展] " + CleanText(ec.Description),
			Hint:        "ext",
		})
	}
	for _, sk := range skills {
		if !sk.UserInvocable || sk.Name == "" {
			continue
		}
		cmd := "/skill:" + sk.Name
		if seen[cmd] {
			continue
		}
		seen[cmd] = true
		hint := sk.Source
		if sk.ArgumentHint != "" {
			hint = CleanText(sk.ArgumentHint)
		}
		out = append(out, edit.SlashCommand{
			Name:        cmd,
			Description: "[skill] " + CleanText(sk.Description),
			Hint:        hint,
		})
	}
	return out
}

// ExpandExtensionCommand matches a /command input against loaded extension prompts
// and substitutes {{args}}.
func ExpandExtensionCommand(raw string, extra []app.ExtensionCommand) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "/") {
		return "", false
	}
	cmdName, args, hasSpace := strings.Cut(trimmed, " ")
	if hasSpace {
		args = strings.TrimSpace(args)
	}
	for _, ec := range extra {
		if ec.Name != cmdName {
			continue
		}
		if strings.Contains(ec.Prompt, "{{args}}") {
			return strings.ReplaceAll(ec.Prompt, "{{args}}", args), true
		}
		if args != "" {
			return ec.Prompt + "\n\n" + args, true
		}
		return ec.Prompt, true
	}
	return "", false
}

// CollectExtensionCommands flattens commands from all enabled ExtensionInfo entries.
func CollectExtensionCommands(exts []app.ExtensionInfo) []app.ExtensionCommand {
	var out []app.ExtensionCommand
	for _, e := range exts {
		if !e.Enabled {
			continue
		}
		out = append(out, e.Commands...)
	}
	return out
}

// LoadImageAttachment validates and base64-encodes a local image for POST /runs.
func LoadImageAttachment(workspace, rawPath string) (app.AttachmentInput, string, error) {
	p := strings.TrimSpace(strings.Trim(rawPath, `"'`))
	if p == "" {
		return app.AttachmentInput{}, "", fmt.Errorf("请提供图片路径，例如：/attach ./screen.png")
	}
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(h, p[2:])
		}
	} else if !filepath.IsAbs(p) && workspace != "" {
		p = filepath.Join(workspace, p)
	}
	mime := imageMimeByExt(p)
	if mime == "" {
		return app.AttachmentInput{}, "", fmt.Errorf("仅支持 PNG / JPEG / WebP / GIF 图片")
	}
	info, err := os.Stat(p)
	if err != nil {
		return app.AttachmentInput{}, "", fmt.Errorf("无法读取图片：%v", err)
	}
	if info.IsDir() {
		return app.AttachmentInput{}, "", fmt.Errorf("路径是目录而非图片文件")
	}
	if info.Size() > maxAttachmentFileBytes {
		return app.AttachmentInput{}, "", fmt.Errorf("图片超过 5 MiB 限制")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return app.AttachmentInput{}, "", fmt.Errorf("读取图片失败：%v", err)
	}
	label := filepath.Base(p)
	return app.AttachmentInput{
		Path:     label,
		MimeType: mime,
		Data:     base64.StdEncoding.EncodeToString(data),
	}, label, nil
}

func imageMimeByExt(p string) string {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return ""
	}
}

// DetectDroppedImagePath inspects a bracketed-paste string (such as dragging an image
// file from macOS Finder into Terminal/iTerm2/Ghostty) and returns a verified local
// image path when it resolves to an existing regular supported image file.
func DetectDroppedImagePath(workspace, raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "\r\n") || len(s) > 4096 {
		return "", false
	}
	s = strings.Trim(s, `"'`)
	if strings.HasPrefix(strings.ToLower(s), "file://") {
		if u, err := url.Parse(s); err == nil && u.Path != "" {
			if unesc, err := url.PathUnescape(u.Path); err == nil {
				s = unesc
			} else {
				s = u.Path
			}
		}
	} else if strings.Contains(s, `\`) {
		// macOS Finder drag-drop escapes spaces and shell metacharacters with '\'.
		var b strings.Builder
		b.Grow(len(s))
		for i := 0; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				i++
			}
			b.WriteByte(s[i])
		}
		s = b.String()
	}
	if imageMimeByExt(s) == "" {
		return "", false
	}
	p := s
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(h, p[2:])
		}
	} else if !filepath.IsAbs(p) {
		if workspace == "" {
			return "", false
		}
		p = filepath.Join(workspace, p)
	}
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxAttachmentFileBytes {
		return "", false
	}
	return p, true
}

// ExtractCodeBlocks returns fenced Markdown code block contents (``` or ~~~) in document order.
func ExtractCodeBlocks(md string) []string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var blocks []string
	inFence := false
	var fenceChar byte
	fenceLen := 0
	var cur []string
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		if !inFence {
			if len(trimmed) >= 3 && (trimmed[0] == '`' || trimmed[0] == '~') {
				ch := trimmed[0]
				n := 0
				for n < len(trimmed) && trimmed[n] == ch {
					n++
				}
				if n >= 3 {
					inFence = true
					fenceChar = ch
					fenceLen = n
					cur = nil
				}
			}
			continue
		}
		if len(trimmed) >= fenceLen && trimmed[0] == fenceChar {
			n := 0
			for n < len(trimmed) && trimmed[n] == fenceChar {
				n++
			}
			if n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				blocks = append(blocks, strings.Join(cur, "\n"))
				inFence = false
				cur = nil
				continue
			}
		}
		cur = append(cur, line)
	}
	if inFence && len(cur) > 0 {
		blocks = append(blocks, strings.Join(cur, "\n"))
	}
	return blocks
}
