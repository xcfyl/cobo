package skill

import (
	"bytes"
	"context"
	"encoding/json"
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

type source struct {
	root *os.Root
	path string
}

type readTool struct {
	byName map[string]source
}

func (t readTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "read_skill",
		Description: "Load the instructions for an available skill, or a supporting file relative to that skill.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"file":{"type":"string"}},"required":["name"],"additionalProperties":false}`),
		Effect:      agent.ReadOnly,
	}
}

func (t readTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct{ Name, File string }
	decoder := json.NewDecoder(bytes.NewReader(inv.Args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	src, ok := t.byName[args.Name]
	if !ok {
		return agent.Result{}, fmt.Errorf("no skill named %q", args.Name)
	}
	if args.File == "" || args.File == "SKILL.md" {
		raw, err := readFile(src.root, src.path)
		if err != nil {
			return agent.Result{}, err
		}
		body, err := frontmatter(raw, &struct{ Name, Description string }{})
		return agent.Result{Text: body}, err
	}
	if !filepath.IsLocal(args.File) {
		return agent.Result{}, fmt.Errorf("file must be relative to the skill directory")
	}
	root, err := src.root.OpenRoot(filepath.Dir(src.path))
	if err != nil {
		return agent.Result{}, err
	}
	defer root.Close()
	text, err := readFile(root, args.File)
	return agent.Result{Text: text}, err
}

// Load discovers skills from the workspace (.cobo/skills) and global home
// directory, returning the progressive index instructions, optional read_skill
// tool, and cleanup closure.
func Load(ws *os.Root, home string) (string, agent.Tool, func()) {
	var roots []*os.Root
	byName := map[string]source{}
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
			text, err := readFile(root, target)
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
			byName[meta.Name] = source{root, target}
			fmt.Fprintf(&index, "- %s: %.300s\n", meta.Name, strings.Join(strings.Fields(meta.Description), " "))
		}
	}
	add(ws, ".cobo/skills")
	if home != "" {
		if root, err := os.OpenRoot(home); err == nil {
			roots = append(roots, root)
			add(root, ".")
		}
	}
	cleanup := func() {
		for _, root := range roots {
			root.Close()
		}
	}
	if len(byName) == 0 {
		return "", nil, cleanup
	}
	return "Available skills. Use read_skill only when relevant:\n" + index.String(), readTool{byName: byName}, cleanup
}

func readFile(root *os.Root, path string) (string, error) {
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
