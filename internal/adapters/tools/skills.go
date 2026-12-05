package tools

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"cobo.local/agent/internal/agent"
	"gopkg.in/yaml.v3"
)

type skillSource struct {
	root *os.Root
	path string
}

func loadSkills(workspace *os.Root, home string) (string, agent.Tool, func()) {
	var roots []*os.Root
	byName := map[string]skillSource{}
	var index strings.Builder
	add := func(root *os.Root, folder string) {
		entries, err := fs.ReadDir(root.FS(), folder)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if !entry.IsDir() || len(byName) >= 40 {
				continue
			}
			target := filepath.Join(folder, entry.Name(), "SKILL.md")
			text, err := skillFile(root, target)
			if err != nil {
				continue
			}
			meta := struct{ Name, Description string }{}
			if _, err := frontmatter(text, &meta); err != nil {
				continue
			}
			if meta.Name == "" || meta.Name != entry.Name() || meta.Description == "" {
				continue
			}
			if _, exists := byName[meta.Name]; exists {
				continue
			}
			byName[meta.Name] = skillSource{root, target}
			fmt.Fprintf(&index, "- %s: %.300s\n", meta.Name, strings.Join(strings.Fields(meta.Description), " "))
		}
	}
	add(workspace, ".cobo/skills")
	if home != "" {
		if root, err := os.OpenRoot(home); err == nil {
			roots = append(roots, root)
			add(root, ".")
		}
	}
	close := func() {
		for _, root := range roots {
			root.Close()
		}
	}
	if len(byName) == 0 {
		return "", nil, close
	}
	skill := define("read_skill", "Load the instructions for an available skill, or a supporting file relative to that skill.", `{"name":{"type":"string"},"file":{"type":"string"}}`, `["name"]`,
		func(_ context.Context, a struct{ Name, File string }) (string, error) {
			source, ok := byName[a.Name]
			if !ok {
				return "", fmt.Errorf("no skill named %q", a.Name)
			}
			if a.File == "" || a.File == "SKILL.md" {
				raw, err := skillFile(source.root, source.path)
				if err != nil {
					return "", err
				}
				return frontmatter(raw, &struct{ Name, Description string }{})
			}
			if !filepath.IsLocal(a.File) {
				return "", fmt.Errorf("file must be relative to the skill directory")
			}
			root, err := source.root.OpenRoot(filepath.Dir(source.path))
			if err != nil {
				return "", err
			}
			defer root.Close()
			return skillFile(root, a.File)
		})
	return "Available skills. Use read_skill only when relevant:\n" + index.String(), skill, close
}
func skillFile(root *os.Root, path string) (string, error) {
	f, err := root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 64000 {
		return "", fmt.Errorf("skill file is not a small regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, 64001))
	if len(b) > 64000 {
		return "", fmt.Errorf("skill file exceeds size limit")
	}
	return string(b), err
}
func frontmatter(raw string, v any) (string, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(raw, "---\n") {
		return "", fmt.Errorf("missing skill metadata")
	}
	header, body, ok := strings.Cut(raw[4:], "\n---\n")
	if !ok {
		return "", fmt.Errorf("invalid skill metadata")
	}
	return body, yaml.Unmarshal([]byte(header), v)
}
