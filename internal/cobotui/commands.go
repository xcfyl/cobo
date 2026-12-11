package cobotui

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/xcfyl/cobo/internal/app"
	"github.com/xcfyl/cobo/pkg/tui/edit"
	"github.com/xcfyl/cobo/pkg/tui/i18n"
)

const (
	maxAttachmentsPerDraft = 4
	maxAttachmentFileBytes = 5 << 20
)

// MergedSlashCommands merges canonical commands with dynamic loaded extension commands.
func MergedSlashCommands(extra []app.ExtensionCommand) []edit.SlashCommand {
	return MergedSlashCommandsWithSkills(extra, nil)
}

// MergedSlashCommandsWithSkills merges canonical commands, loaded extension commands,
// and user-invocable /skill:<name> entries.
func MergedSlashCommandsWithSkills(extra []app.ExtensionCommand, skills []app.SkillInfo) []edit.SlashCommand {
	return MergedSlashCommandsAll(extra, skills, nil)
}

// MergedSlashCommandsAll merges canonical commands, loaded extension commands,
// user-invocable /skill:<name> entries, and /mcp:<server>:<prompt> entries.
func MergedSlashCommandsAll(extra []app.ExtensionCommand, skills []app.SkillInfo, mcpPrompts []app.MCPPrompt) []edit.SlashCommand {
	return MergedSlashCommandsLocalized(i18n.EnUS, extra, skills, mcpPrompts)
}

// MergedSlashCommandsLocalized merges slash commands localized to loc.
func MergedSlashCommandsLocalized(loc i18n.Bundle, extra []app.ExtensionCommand, skills []app.SkillInfo, mcpPrompts []app.MCPPrompt) []edit.SlashCommand {
	seen := make(map[string]bool, len(tuiCommands))
	out := make([]edit.SlashCommand, 0, len(tuiCommands)+len(extra)+len(skills)+len(mcpPrompts))
	for _, command := range tuiCommands {
		if command.name == "" {
			continue
		}
		seen[command.name] = true
		for _, alias := range command.aliases {
			seen[alias] = true
		}
		out = append(out, edit.SlashCommand{
			Name: command.name, Description: command.localizedDesc(loc), Hint: command.shortcutHint(),
		})
	}
	extTag := trLoc(loc, "[ext] ", "[扩展] ")
	for _, ec := range extra {
		if ec.Name == "" || seen[ec.Name] {
			continue
		}
		seen[ec.Name] = true
		out = append(out, edit.SlashCommand{
			Name:        ec.Name,
			Description: extTag + CleanText(ec.Description),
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
	for _, mp := range mcpPrompts {
		if mp.Server == "" || mp.Name == "" {
			continue
		}
		cmd := "/mcp:" + mp.Server + ":" + mp.Name
		if seen[cmd] {
			continue
		}
		seen[cmd] = true
		var hintParts []string
		for _, a := range mp.Arguments {
			if a.Required {
				hintParts = append(hintParts, "<"+a.Name+">")
			} else {
				hintParts = append(hintParts, "["+a.Name+"]")
			}
		}
		hint := mp.Server
		if len(hintParts) > 0 {
			hint = strings.Join(hintParts, " ")
		}
		desc := mp.Description
		if desc == "" {
			desc = mp.Title
		}
		out = append(out, edit.SlashCommand{
			Name:        cmd,
			Description: "[mcp:" + CleanText(mp.Server) + "] " + CleanText(desc),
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
		return app.AttachmentInput{}, "", fmt.Errorf("provide an image path, e.g. /attach ./screen.png")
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
		return app.AttachmentInput{}, "", fmt.Errorf("only PNG, JPEG, WebP, and GIF images are supported")
	}
	info, err := os.Stat(p)
	if err != nil {
		return app.AttachmentInput{}, "", fmt.Errorf("cannot read image: %v", err)
	}
	if info.IsDir() {
		return app.AttachmentInput{}, "", fmt.Errorf("path is a directory, not an image file")
	}
	if info.Size() > maxAttachmentFileBytes {
		return app.AttachmentInput{}, "", fmt.Errorf("image exceeds the 5 MiB limit")
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return app.AttachmentInput{}, "", fmt.Errorf("failed to read image: %v", err)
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
