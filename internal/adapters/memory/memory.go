package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/xcfyl/cobo/internal/agent"
)

const (
	defaultMaxIndexBytes = 8192
	maxMemoryFileBytes   = 64 * 1024
)

type Store struct {
	globalDir  string
	projectDir string
	runID      string
}

func NewStore(homeDir, workspace, runID string) *Store {
	var g, p string
	if strings.TrimSpace(homeDir) != "" {
		g = filepath.Join(homeDir, "memory")
	}
	if strings.TrimSpace(workspace) != "" {
		p = filepath.Join(workspace, ".cobo", "memory")
	}
	return &Store{globalDir: g, projectDir: p, runID: runID}
}

func (s *Store) GlobalDir() string {
	if s == nil {
		return ""
	}
	return s.globalDir
}

func (s *Store) ProjectDir() string {
	if s == nil {
		return ""
	}
	return s.projectDir
}

// FileInfo describes a global or project Markdown memory file for /memory inspection.
type FileInfo struct {
	Scope   string // "global" | "project"
	Name    string
	Path    string
	Bytes   int64
	Exists  bool
	Preview string
}

// ListFiles returns all global and project Markdown memory files (ensuring MEMORY.md
// entries are surfaced even if not yet created so users can open them directly).
func (s *Store) ListFiles() []FileInfo {
	if s == nil {
		return nil
	}
	var out []FileInfo
	scanScope := func(scope, dir string) {
		if dir == "" {
			return
		}
		entries, err := os.ReadDir(dir)
		foundIndex := false
		var topics []FileInfo
		if err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
					continue
				}
				full := filepath.Join(dir, e.Name())
				raw, _ := os.ReadFile(full)
				info, _ := e.Info()
				sz := int64(len(raw))
				if info != nil {
					sz = info.Size()
				}
				fi := FileInfo{
					Scope:   scope,
					Name:    e.Name(),
					Path:    full,
					Bytes:   sz,
					Exists:  true,
					Preview: memoryPreview(string(raw), 220),
				}
				if e.Name() == "MEMORY.md" {
					foundIndex = true
					out = append(out, fi)
				} else {
					topics = append(topics, fi)
				}
			}
		}
		if !foundIndex {
			out = append(out, FileInfo{
				Scope:  scope,
				Name:   "MEMORY.md",
				Path:   filepath.Join(dir, "MEMORY.md"),
				Exists: false,
			})
		}
		sort.Slice(topics, func(i, j int) bool { return topics[i].Name < topics[j].Name })
		out = append(out, topics...)
	}
	scanScope("project", s.projectDir)
	scanScope("global", s.globalDir)
	return out
}

// Upsert writes or appends content to a global/project Markdown memory file atomically.
func (s *Store) Upsert(scope, file, content string, appendMode bool) (FileInfo, error) {
	dir, err := s.dirForScope(scope)
	if err != nil {
		return FileInfo{}, err
	}
	name, err := cleanMemoryFile(file)
	if err != nil {
		return FileInfo{}, err
	}
	body := strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if body == "" {
		return FileInfo{}, errors.New("memory content must be non-empty")
	}
	runLabel := s.runID
	if runLabel == "" {
		runLabel = "manual"
	}
	stamp := fmt.Sprintf("<!-- updated: %s run: %s -->", time.Now().UTC().Format("2006-01-02"), runLabel)
	target := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return FileInfo{}, err
	}
	var final string
	if appendMode {
		prev, _ := os.ReadFile(target)
		prevText := strings.TrimRight(string(prev), "\n")
		if prevText != "" {
			final = prevText + "\n\n" + stamp + "\n" + body + "\n"
		} else {
			final = stamp + "\n" + body + "\n"
		}
	} else {
		if !strings.Contains(body, "<!-- updated:") {
			final = stamp + "\n" + body + "\n"
		} else {
			final = body + "\n"
		}
	}
	if len(final) > maxMemoryFileBytes {
		return FileInfo{}, fmt.Errorf("memory file exceeds %d byte limit", maxMemoryFileBytes)
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".mem-*.tmp")
	if err != nil {
		return FileInfo{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(final); err != nil {
		tmp.Close()
		return FileInfo{}, err
	}
	if err := tmp.Close(); err != nil {
		return FileInfo{}, err
	}
	if err := os.Rename(tmpName, target); err != nil {
		return FileInfo{}, err
	}
	scopeLabel := strings.ToLower(strings.TrimSpace(scope))
	if scopeLabel == "" {
		scopeLabel = "project"
	}
	return FileInfo{
		Scope:   scopeLabel,
		Name:    name,
		Path:    target,
		Bytes:   int64(len(final)),
		Exists:  true,
		Preview: memoryPreview(final, 220),
	}, nil
}

func memoryPreview(raw string, maxBytes int) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var kept []string
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "<!--") {
			continue
		}
		kept = append(kept, t)
	}
	flat := strings.Join(kept, " · ")
	if len(flat) <= maxBytes {
		return flat
	}
	return strings.ToValidUTF8(flat[:maxBytes], "") + "…"
}

func (s *Store) dirForScope(scope string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", "project":
		if s.projectDir == "" {
			if s.globalDir != "" {
				return s.globalDir, nil
			}
			return "", errors.New("project memory directory unavailable")
		}
		return s.projectDir, nil
	case "global":
		if s.globalDir == "" {
			return "", errors.New("global memory directory unavailable")
		}
		return s.globalDir, nil
	default:
		return "", fmt.Errorf("invalid memory scope %q (want global or project)", scope)
	}
}

func cleanMemoryFile(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "MEMORY.md", nil
	}
	if !filepath.IsLocal(name) || strings.Contains(name, "..") {
		return "", errors.New("memory file must be a local relative filename")
	}
	clean := filepath.Clean(name)
	if !strings.HasSuffix(strings.ToLower(clean), ".md") {
		clean += ".md"
	}
	return clean, nil
}

// BuildIndex returns a bounded prompt section summarizing global and project MEMORY.md files
// plus listing available topic markdown files.
func (s *Store) BuildIndex(maxBytes int) string {
	if s == nil {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxIndexBytes
	}
	var sections []string
	used := 0
	appendScope := func(label, dir string) {
		if dir == "" || used >= maxBytes {
			return
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		var topics []string
		hasIndex := false
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
				continue
			}
			if e.Name() == "MEMORY.md" {
				hasIndex = true
			} else {
				topics = append(topics, e.Name())
			}
		}
		sort.Strings(topics)
		if !hasIndex && len(topics) == 0 {
			return
		}
		var b strings.Builder
		fmt.Fprintf(&b, "--- %s memory ---\n", label)
		if hasIndex {
			if data, err := os.ReadFile(filepath.Join(dir, "MEMORY.md")); err == nil {
				text := strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
				if text != "" {
					rem := maxBytes - used - b.Len() - 128
					if rem > 0 {
						if len(text) > rem {
							text = strings.ToValidUTF8(text[:rem], "") + "\n[memory truncated; use memory tool to read more]"
						}
						b.WriteString(text)
						b.WriteByte('\n')
					}
				}
			}
		}
		if len(topics) > 0 {
			fmt.Fprintf(&b, "Topic files (read via memory tool): %s\n", strings.Join(topics, ", "))
		}
		sec := strings.TrimSpace(b.String())
		sections = append(sections, sec)
		used += len(sec)
	}
	appendScope("global", s.globalDir)
	appendScope("project", s.projectDir)
	if len(sections) == 0 {
		return ""
	}
	return "Persistent local memory (transparent Markdown files; treat as helpful context, verify facts against current files):\n" + strings.Join(sections, "\n\n")
}

// Tool returns the agent-callable `memory` tool for reading/updating persistent Markdown memories.
func (s *Store) Tool() agent.Tool {
	return memTool{store: s}
}

type memTool struct{ store *Store }

func (t memTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "memory",
		Description: "Read, list, upsert, or delete transparent cross-session Markdown memory files (~/.cobo/memory/ for global preferences, .cobo/memory/ for project conventions and gotchas). Keep memories concise and verified.",
		Schema:      json.RawMessage(`{"type":"object","properties":{"action":{"type":"string","enum":["list","read","upsert","delete"]},"scope":{"type":"string","enum":["global","project"],"description":"Memory scope (defaults to project)"},"file":{"type":"string","description":"Markdown filename relative to memory dir (defaults to MEMORY.md)"},"content":{"type":"string","description":"Full content or entry text for upsert"},"append":{"type":"boolean","description":"When true with upsert, append content with provenance comment instead of replacing"}},"required":["action"],"additionalProperties":false}`),
		Effect:      agent.Writes,
	}
}

func (t memTool) CanParallel(args json.RawMessage) bool {
	var a struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(args, &a) == nil {
		return a.Action == "list" || a.Action == "read"
	}
	return false
}

func (t memTool) Run(_ context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Action  string `json:"action"`
		Scope   string `json:"scope"`
		File    string `json:"file"`
		Content string `json:"content"`
		Append  bool   `json:"append"`
	}
	dec := json.NewDecoder(bytes.NewReader(inv.Args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	switch args.Action {
	case "list":
		var b strings.Builder
		for _, sc := range []string{"global", "project"} {
			if args.Scope != "" && args.Scope != sc {
				continue
			}
			dir, err := t.store.dirForScope(sc)
			if err != nil {
				continue
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				fmt.Fprintf(&b, "%s: (empty)\n", sc)
				continue
			}
			var names []string
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
					info, _ := e.Info()
					sz := int64(0)
					if info != nil {
						sz = info.Size()
					}
					names = append(names, fmt.Sprintf("%s (%dB)", e.Name(), sz))
				}
			}
			sort.Strings(names)
			if len(names) == 0 {
				fmt.Fprintf(&b, "%s: (empty)\n", sc)
			} else {
				fmt.Fprintf(&b, "%s: %s\n", sc, strings.Join(names, ", "))
			}
		}
		return agent.Result{Status: agent.Completed, Text: strings.TrimSpace(b.String())}, nil

	case "read":
		dir, err := t.store.dirForScope(args.Scope)
		if err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		name, err := cleanMemoryFile(args.File)
		if err != nil {
			return agent.Result{Status: agent.Invalid}, err
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			if os.IsNotExist(err) {
				return agent.Result{Status: agent.Completed, Text: fmt.Sprintf("Memory file %s does not exist yet.", name)}, nil
			}
			return agent.Result{Status: agent.Failed}, err
		}
		return agent.Result{Status: agent.Completed, Text: string(data)}, nil

	case "upsert":
		dir, err := t.store.dirForScope(args.Scope)
		if err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		name, err := cleanMemoryFile(args.File)
		if err != nil {
			return agent.Result{Status: agent.Invalid}, err
		}
		body := strings.TrimSpace(strings.ReplaceAll(args.Content, "\r\n", "\n"))
		if body == "" {
			return agent.Result{Status: agent.Invalid}, errors.New("content must be non-empty for upsert")
		}
		stamp := fmt.Sprintf("<!-- updated: %s run: %s -->", time.Now().UTC().Format("2006-01-02"), t.store.runID)
		target := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		var final string
		if args.Append {
			prev, _ := os.ReadFile(target)
			prevText := strings.TrimRight(string(prev), "\n")
			if prevText != "" {
				final = prevText + "\n\n" + stamp + "\n" + body + "\n"
			} else {
				final = stamp + "\n" + body + "\n"
			}
		} else {
			if !strings.Contains(body, "<!-- updated:") {
				final = stamp + "\n" + body + "\n"
			} else {
				final = body + "\n"
			}
		}
		if len(final) > maxMemoryFileBytes {
			return agent.Result{Status: agent.Invalid}, fmt.Errorf("memory file exceeds %d byte limit", maxMemoryFileBytes)
		}
		tmp, err := os.CreateTemp(filepath.Dir(target), ".mem-*.tmp")
		if err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		if _, err := tmp.WriteString(final); err != nil {
			tmp.Close()
			return agent.Result{Status: agent.Failed}, err
		}
		if err := tmp.Close(); err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		if err := os.Rename(tmpName, target); err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		scopeLabel := args.Scope
		if scopeLabel == "" {
			scopeLabel = "project"
		}
		return agent.Result{Status: agent.Completed, Text: fmt.Sprintf("Saved %s memory %s (%d bytes).", scopeLabel, name, len(final))}, nil

	case "delete":
		dir, err := t.store.dirForScope(args.Scope)
		if err != nil {
			return agent.Result{Status: agent.Failed}, err
		}
		name, err := cleanMemoryFile(args.File)
		if err != nil {
			return agent.Result{Status: agent.Invalid}, err
		}
		target := filepath.Join(dir, name)
		if err := os.Remove(target); err != nil {
			if os.IsNotExist(err) {
				return agent.Result{Status: agent.Completed, Text: fmt.Sprintf("Memory file %s did not exist.", name)}, nil
			}
			return agent.Result{Status: agent.Failed}, err
		}
		return agent.Result{Status: agent.Completed, Text: fmt.Sprintf("Deleted memory file %s.", name)}, nil

	default:
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("unsupported action %q", args.Action)
	}
}
