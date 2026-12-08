package skill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"cobo.local/agent/internal/agent"
	"gopkg.in/yaml.v3"
)

const (
	maxDiscoveredSkills = 120
	maxSkillFileBytes   = 128 * 1024
)

var validSkillNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// Metadata captures Agent Skills standard YAML frontmatter fields.
type Metadata struct {
	Name                   string            `yaml:"name" json:"name"`
	Description            string            `yaml:"description" json:"description"`
	License                string            `yaml:"license,omitempty" json:"license,omitempty"`
	Compatibility          string            `yaml:"compatibility,omitempty" json:"compatibility,omitempty"`
	AllowedTools           any               `yaml:"allowed-tools,omitempty" json:"allowedTools,omitempty"`
	DisableModelInvocation bool              `yaml:"disable-model-invocation,omitempty" json:"disableModelInvocation,omitempty"`
	UserInvocable          *bool             `yaml:"user-invocable,omitempty" json:"userInvocable,omitempty"`
	ArgumentHint           string            `yaml:"argument-hint,omitempty" json:"argumentHint,omitempty"`
	Context                string            `yaml:"context,omitempty" json:"context,omitempty"` // "" or "fork"
	Model                  string            `yaml:"model,omitempty" json:"model,omitempty"`
	Metadata               map[string]string `yaml:"metadata,omitempty" json:"metadata,omitempty"`
}

func (m Metadata) IsUserInvocable() bool {
	return m.UserInvocable == nil || *m.UserInvocable
}

func (m Metadata) AllowedToolList() []string {
	switch v := m.AllowedTools.(type) {
	case string:
		return strings.Fields(strings.ReplaceAll(v, ",", " "))
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// Entry describes one discovered skill for catalog display and slash expansion.
type Entry struct {
	Meta   Metadata
	Source string // "project" or "global"
	Dir    string // absolute resolved directory path
}

type source struct {
	root *os.Root
	dir  string // absolute path to skill directory
	meta Metadata
}

type readTool struct {
	byName map[string]source
}

func (t readTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "read_skill",
		Description: "Load instructions for an available skill, read a supporting file relative to that skill directory, or list all files inside the skill directory (listFiles=true).",
		Schema:      json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"file":{"type":"string","description":"Optional supporting file path relative to the skill directory"},"listFiles":{"type":"boolean","description":"List all supporting files inside the skill directory"}},"required":["name"],"additionalProperties":false}`),
		Effect:      agent.ReadOnly,
	}
}

func (t readTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Name      string `json:"name"`
		File      string `json:"file"`
		ListFiles bool   `json:"listFiles"`
	}
	decoder := json.NewDecoder(bytes.NewReader(inv.Args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	src, ok := t.byName[args.Name]
	if !ok {
		return agent.Result{}, fmt.Errorf("no skill named %q", args.Name)
	}
	if args.ListFiles {
		var files []string
		err := fs.WalkDir(src.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if len(files) < 200 {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			return agent.Result{}, err
		}
		sort.Strings(files)
		if len(files) == 0 {
			return agent.Result{Text: "No files in skill directory."}, nil
		}
		return agent.Result{Text: strings.Join(files, "\n")}, nil
	}
	if args.File == "" || args.File == "SKILL.md" {
		raw, err := readFile(src.root, "SKILL.md")
		if err != nil {
			return agent.Result{}, err
		}
		var meta Metadata
		body, err := frontmatter(raw, &meta)
		if err != nil {
			return agent.Result{}, err
		}
		var header strings.Builder
		fmt.Fprintf(&header, "[skill: %s", src.meta.Name)
		if tools := src.meta.AllowedToolList(); len(tools) > 0 {
			fmt.Fprintf(&header, " | allowed-tools: %s", strings.Join(tools, ", "))
		}
		if src.meta.Context != "" {
			fmt.Fprintf(&header, " | context: %s", src.meta.Context)
		}
		if src.meta.Model != "" {
			fmt.Fprintf(&header, " | model: %s", src.meta.Model)
		}
		header.WriteString("]\n")
		return agent.Result{Text: header.String() + strings.TrimLeft(body, "\n")}, nil
	}
	if !filepath.IsLocal(args.File) {
		return agent.Result{}, fmt.Errorf("file must be relative to the skill directory")
	}
	text, err := readFile(src.root, args.File)
	return agent.Result{Text: text}, err
}

// LoadOptions controls cross-ecosystem skill discovery paths.
type LoadOptions struct {
	WorkspaceDir      string
	GlobalSkillsDir   string // e.g. ~/.cobo/skills
	IncludeUserCompat bool   // include ~/.agents/skills, ~/.claude/skills, ~/.codex/skills
}

// Bundle contains the progressive index, read_skill tool, entries metadata, and cleanup.
type Bundle struct {
	Instructions string
	Tool         agent.Tool
	Entries      []Entry
	Cleanup      func()
}

// Load keeps compatibility for workspace-root + global skillsDir callers.
func Load(ws *os.Root, home string) (string, agent.Tool, func()) {
	wsDir := ""
	if ws != nil {
		wsDir = ws.Name()
	}
	b := LoadWithOptions(LoadOptions{
		WorkspaceDir:      wsDir,
		GlobalSkillsDir:   home,
		IncludeUserCompat: false,
	})
	return b.Instructions, b.Tool, b.Cleanup
}

// LoadWithOptions discovers skills across Cobo and cross-agent standard folders
// (.cobo/skills, .agents/skills, .claude/skills, .codex/skills) including symlinked
// skill directories.
func LoadWithOptions(opts LoadOptions) Bundle {
	type scanRoot struct {
		dir    string
		source string
	}
	var scanRoots []scanRoot
	if ws := strings.TrimSpace(opts.WorkspaceDir); ws != "" {
		for _, rel := range []string{
			filepath.Join(".cobo", "skills"),
			filepath.Join(".agents", "skills"),
			filepath.Join(".claude", "skills"),
			filepath.Join(".codex", "skills"),
		} {
			scanRoots = append(scanRoots, scanRoot{dir: filepath.Join(ws, rel), source: "project"})
		}
	}
	if g := strings.TrimSpace(opts.GlobalSkillsDir); g != "" {
		scanRoots = append(scanRoots, scanRoot{dir: g, source: "global"})
	}
	if opts.IncludeUserCompat {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			for _, rel := range []string{
				filepath.Join(".agents", "skills"),
				filepath.Join(".claude", "skills"),
				filepath.Join(".codex", "skills"),
			} {
				scanRoots = append(scanRoots, scanRoot{dir: filepath.Join(home, rel), source: "global"})
			}
		}
	}

	var opened []*os.Root
	byName := map[string]source{}
	var entries []Entry
	var index strings.Builder
	seenDirs := map[string]bool{}

	for _, sr := range scanRoots {
		absDir, err := filepath.Abs(sr.dir)
		if err != nil {
			continue
		}
		if resolved, err := filepath.EvalSymlinks(absDir); err == nil {
			absDir = resolved
		}
		if seenDirs[absDir] {
			continue
		}
		seenDirs[absDir] = true
		dirEntries, err := os.ReadDir(absDir)
		if err != nil {
			continue
		}
		sort.Slice(dirEntries, func(i, j int) bool { return dirEntries[i].Name() < dirEntries[j].Name() })
		for _, de := range dirEntries {
			if len(byName) >= maxDiscoveredSkills {
				break
			}
			candPath := filepath.Join(absDir, de.Name())
			// Follow symlinks so symlinked skill installs (e.g. `npx skills add` or dotfiles) work.
			isDir := de.IsDir()
			if !isDir && de.Type()&fs.ModeSymlink != 0 {
				if info, err := os.Stat(candPath); err == nil && info.IsDir() {
					isDir = true
				}
			}
			if !isDir {
				continue
			}
			resolvedCand := candPath
			if r, err := filepath.EvalSymlinks(candPath); err == nil {
				resolvedCand = r
			}
			skillRoot, err := os.OpenRoot(resolvedCand)
			if err != nil {
				continue
			}
			raw, err := readFile(skillRoot, "SKILL.md")
			if err != nil {
				_ = skillRoot.Close()
				continue
			}
			var meta Metadata
			if _, err := frontmatter(raw, &meta); err != nil {
				_ = skillRoot.Close()
				continue
			}
			meta.Name = strings.TrimSpace(meta.Name)
			meta.Description = strings.TrimSpace(meta.Description)
			if meta.Name == "" {
				meta.Name = de.Name()
			}
			if meta.Name != de.Name() || meta.Description == "" {
				_ = skillRoot.Close()
				continue
			}
			if _, exists := byName[meta.Name]; exists {
				_ = skillRoot.Close()
				continue
			}
			opened = append(opened, skillRoot)
			byName[meta.Name] = source{root: skillRoot, dir: resolvedCand, meta: meta}
			entries = append(entries, Entry{Meta: meta, Source: sr.source, Dir: resolvedCand})
			if !meta.DisableModelInvocation {
				desc := strings.Join(strings.Fields(meta.Description), " ")
				if len(desc) > 300 {
					desc = strings.ToValidUTF8(desc[:300], "") + "…"
				}
				extra := ""
				if meta.Context == "fork" {
					extra = " [context:fork]"
				}
				fmt.Fprintf(&index, "- %s%s: %s\n", meta.Name, extra, desc)
			}
		}
	}

	cleanup := func() {
		for _, r := range opened {
			_ = r.Close()
		}
	}
	if len(byName) == 0 {
		return Bundle{Cleanup: cleanup}
	}
	instr := ""
	if index.Len() > 0 {
		instr = "Available skills. Call read_skill before following a relevant skill's workflow:\n" + index.String()
	}
	return Bundle{
		Instructions: instr,
		Tool:         readTool{byName: byName},
		Entries:      entries,
		Cleanup:      cleanup,
	}
}

// ExpandInvocation loads a skill body and substitutes $ARGUMENTS (or appends args).
func ExpandInvocation(entry Entry, args string) (string, error) {
	rawBytes, err := os.ReadFile(filepath.Join(entry.Dir, "SKILL.md"))
	if err != nil {
		return "", err
	}
	var meta Metadata
	body, err := frontmatter(string(rawBytes), &meta)
	if err != nil {
		return "", err
	}
	body = strings.TrimSpace(body)
	args = strings.TrimSpace(args)
	if strings.Contains(body, "$ARGUMENTS") {
		body = strings.ReplaceAll(body, "$ARGUMENTS", args)
	} else if args != "" {
		body += "\n\nUser arguments: " + args
	}
	return fmt.Sprintf("Follow the skill %q instructions below:\n\n%s", entry.Meta.Name, body), nil
}

// NewManageTool returns the `skill_manage` procedural-memory tool (Effect: Writes,
// guarded by RequireApproval in default config.json).
func NewManageTool(workspaceDir, globalSkillsDir string) agent.Tool {
	return manageTool{workspaceDir: workspaceDir, globalSkillsDir: globalSkillsDir}
}

type manageTool struct {
	workspaceDir    string
	globalSkillsDir string
}

func (t manageTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "skill_manage",
		Description: "Create, patch, or list reusable SKILL.md workflow guides under ~/.cobo/skills (global) or .cobo/skills (project). Use after completing a reusable complex procedure.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["list","create","patch"]},"scope":{"type":"string","enum":["global","project"]},"name":{"type":"string","description":"Skill folder and YAML frontmatter name"},"description":{"type":"string","description":"Concise trigger description (required for create)"},"body":{"type":"string","description":"Markdown instruction body for create"},"old":{"type":"string","description":"Exact text to replace inside SKILL.md for patch"},"new":{"type":"string","description":"Replacement text for patch"},"file":{"type":"string","description":"Optional supporting file path relative to the skill directory"}},"required":["action"],"additionalProperties":false}`),
		Effect:      agent.Writes,
	}
}

func (t manageTool) baseDir(scope string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", "global":
		if strings.TrimSpace(t.globalSkillsDir) == "" {
			return "", errors.New("global skills directory unavailable")
		}
		return t.globalSkillsDir, nil
	case "project":
		if strings.TrimSpace(t.workspaceDir) == "" {
			return "", errors.New("project workspace directory unavailable")
		}
		return filepath.Join(t.workspaceDir, ".cobo", "skills"), nil
	default:
		return "", fmt.Errorf("invalid scope %q (want global or project)", scope)
	}
}

func (t manageTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Action      string `json:"action"`
		Scope       string `json:"scope"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Body        string `json:"body"`
		Old         string `json:"old"`
		New         string `json:"new"`
		File        string `json:"file"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	if args.Action == "list" {
		b := LoadWithOptions(LoadOptions{WorkspaceDir: t.workspaceDir, GlobalSkillsDir: t.globalSkillsDir, IncludeUserCompat: true})
		defer b.Cleanup()
		if len(b.Entries) == 0 {
			return agent.Result{Status: agent.Completed, Text: "No skills installed."}, nil
		}
		var out strings.Builder
		for _, e := range b.Entries {
			fmt.Fprintf(&out, "- %s [%s]: %s\n", e.Meta.Name, e.Source, e.Meta.Description)
		}
		return agent.Result{Status: agent.Completed, Text: strings.TrimSpace(out.String())}, nil
	}
	name := strings.TrimSpace(args.Name)
	if !validSkillNameRe.MatchString(name) {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("invalid skill name %q (use letters, digits, ., _, -)", name)
	}
	base, err := t.baseDir(args.Scope)
	if err != nil {
		return agent.Result{Status: agent.Failed}, err
	}
	skillDir := filepath.Join(base, name)
	relFile := strings.TrimSpace(args.File)
	if relFile == "" {
		relFile = "SKILL.md"
	}
	if !filepath.IsLocal(relFile) {
		return agent.Result{Status: agent.Invalid}, errors.New("file must be relative to skill directory")
	}
	target := filepath.Join(skillDir, relFile)

	switch args.Action {
	case "create":
		if _, err := os.Stat(target); err == nil {
			return agent.Result{Status: agent.Failed}, fmt.Errorf("%s already exists; use action=patch", target)
		}
		var content string
		if relFile == "SKILL.md" {
			desc := strings.TrimSpace(args.Description)
			body := strings.TrimSpace(args.Body)
			if desc == "" || body == "" {
				return agent.Result{Status: agent.Invalid}, errors.New("create requires non-empty description and body")
			}
			metaBytes, _ := yaml.Marshal(struct {
				Name        string `yaml:"name"`
				Description string `yaml:"description"`
			}{Name: name, Description: desc})
			content = "---\n" + string(metaBytes) + "---\n\n" + body + "\n"
		} else {
			content = args.Body
		}
		if len(content) > maxSkillFileBytes {
			return agent.Result{Status: agent.Invalid}, errors.New("skill file exceeds size limit")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		return agent.Result{Status: agent.Completed, Text: fmt.Sprintf("Created skill file %s (available starting next run).", target)}, nil

	case "patch":
		if args.Old == "" {
			return agent.Result{Status: agent.Invalid}, errors.New("patch requires non-empty old text")
		}
		raw, err := os.ReadFile(target)
		if err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		s := string(raw)
		if n := strings.Count(s, args.Old); n != 1 {
			return agent.Result{Status: agent.Failed}, fmt.Errorf("old text matched %d times (must match once)", n)
		}
		updated := strings.Replace(s, args.Old, args.New, 1)
		if relFile == "SKILL.md" {
			var meta Metadata
			if _, err := frontmatter(updated, &meta); err != nil || meta.Name != name || strings.TrimSpace(meta.Description) == "" {
				return agent.Result{Status: agent.Invalid}, fmt.Errorf("patched SKILL.md has invalid frontmatter (name must stay %q with description)", name)
			}
		}
		if len(updated) > maxSkillFileBytes {
			return agent.Result{Status: agent.Invalid}, errors.New("patched skill exceeds size limit")
		}
		if err := os.WriteFile(target, []byte(updated), 0o644); err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		return agent.Result{Status: agent.Completed, Text: fmt.Sprintf("Patched skill file %s.", target)}, nil

	default:
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("unsupported action %q", args.Action)
	}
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
	if !info.Mode().IsRegular() || info.Size() > maxSkillFileBytes {
		return "", fmt.Errorf("skill file is not a small regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSkillFileBytes+1))
	if len(b) > maxSkillFileBytes {
		return "", fmt.Errorf("skill file exceeds size limit")
	}
	return string(b), err
}

func frontmatter(raw string, v any) (string, error) {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	if !strings.HasPrefix(raw, "---") {
		return "", fmt.Errorf("missing skill metadata")
	}
	firstNL := strings.IndexByte(raw, '\n')
	if firstNL < 0 || strings.TrimSpace(raw[:firstNL]) != "---" {
		return "", fmt.Errorf("missing skill metadata")
	}
	rest := raw[firstNL+1:]
	lines := strings.Split(rest, "\n")
	endIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			endIdx = i
			break
		}
	}
	if endIdx < 0 {
		return "", fmt.Errorf("invalid skill metadata")
	}
	header := strings.Join(lines[:endIdx], "\n")
	body := strings.Join(lines[endIdx+1:], "\n")
	return body, yaml.Unmarshal([]byte(header), v)
}
