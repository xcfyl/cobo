package localtool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"cobo.local/agent/internal/adapters/extension"
	"cobo.local/agent/internal/adapters/lsp"
	"cobo.local/agent/internal/adapters/mcpclient"
	"cobo.local/agent/internal/adapters/memory"
	"cobo.local/agent/internal/adapters/skill"
	"cobo.local/agent/internal/adapters/web"
	"cobo.local/agent/internal/adapters/workspace"
	"cobo.local/agent/internal/agent"
	"cobo.local/agent/internal/app"
	"cobo.local/agent/internal/app/run"
)

const deferredMCPThreshold = 20

// Factory assembles the per-run runtime environment (workspace tools, project
// instructions, skills, memory, web tools, MCP pool tools, and extensions).
type Factory struct {
	HomeDir   string
	SkillsDir string
	MCPPool   *mcpclient.Pool
}

type tool struct {
	spec agent.Spec
	fn   func(context.Context, agent.Invocation) (agent.Result, error)
}

func (t tool) Spec() agent.Spec { return t.spec }
func (t tool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	return t.fn(ctx, inv)
}

type validatedTool struct {
	tool
	validate func(json.RawMessage) error
}

func (t validatedTool) ValidateArgs(args json.RawMessage) error { return t.validate(args) }

func define[T any](name string, effect agent.Effect, descr, properties, required string, fn func(context.Context, T) (string, error)) agent.Tool {
	return defineChecked(name, effect, descr, properties, required, "", nil, nil, fn)
}

func formatDecodeError(err error, aliases map[string]string) error {
	if err == nil || len(aliases) == 0 {
		return err
	}
	const prefix = `json: unknown field "`
	msg := err.Error()
	if rest, ok := strings.CutPrefix(msg, prefix); ok && strings.HasSuffix(rest, `"`) {
		field := rest[:len(rest)-1]
		if target, ok := aliases[field]; ok {
			return fmt.Errorf(`unknown field %q (use %s instead)`, field, target)
		}
	}
	return err
}

func defineChecked[T any](name string, effect agent.Effect, descr, properties, required, hint string, aliases map[string]string, check func(T) error, fn func(context.Context, T) (string, error)) agent.Tool {
	schema := fmt.Sprintf(`{"type":"object","properties":%s,"required":%s,"additionalProperties":false}`, properties, required)
	parse := func(raw json.RawMessage) (T, error) {
		var args T
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		err := formatDecodeError(decoder.Decode(&args), aliases)
		if err == nil {
			if _, terr := decoder.Token(); terr != io.EOF {
				err = errors.New("unexpected trailing content after JSON object")
			}
		}
		if err == nil && check != nil {
			err = check(args)
		}
		if err != nil {
			err = fmt.Errorf("arguments: %w", err)
			if hint != "" {
				err = fmt.Errorf("%w. %s", err, hint)
			}
		}
		return args, err
	}
	t := tool{agent.Spec{Name: name, Description: descr, Schema: json.RawMessage(schema), Effect: effect}, func(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
		args, err := parse(inv.Args)
		if err != nil {
			return agent.Result{Status: agent.Invalid}, err
		}
		text, err := fn(ctx, args)
		return agent.Result{Text: text}, err
	}}
	if check == nil {
		return t
	}
	return validatedTool{tool: t, validate: func(raw json.RawMessage) error {
		_, err := parse(raw)
		return err
	}}
}

type shellTool struct {
	dir  string
	opts workspace.CommandOptions
}

func (t shellTool) Spec() agent.Spec {
	return agent.Spec{
		Name:        "shell",
		Description: "Execute a shell command string (supports pipes, redirections, globs, and chaining via zsh/sh) inside the selected workspace and OS sandbox. Use cwd for subdirectories. Oversized output preserves head+tail and spills full logs to @spill/<callId>.log.",
		Schema: json.RawMessage(`{
			"type":"object",
			"properties":{
				"command":{"type":"string","description":"Shell command string to run"},
				"description":{"type":"string","description":"Short human-readable summary of what this command does (5-12 words)"},
				"cwd":{"type":"string","description":"Optional subdirectory relative to workspace"},
				"timeoutSeconds":{"type":"integer","minimum":1,"maximum":600,"description":"Timeout in seconds (default 90, max 600)"}
			},
			"required":["command"],
			"additionalProperties":false
		}`),
		Effect: agent.External,
	}
}

func (t shellTool) Run(ctx context.Context, inv agent.Invocation) (agent.Result, error) {
	var args struct {
		Command        string `json:"command"`
		Description    string `json:"description"`
		Cwd            string `json:"cwd"`
		TimeoutSeconds int    `json:"timeoutSeconds"`
	}
	decoder := json.NewDecoder(bytes.NewReader(inv.Args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
	}
	if strings.TrimSpace(args.Command) == "" || len(args.Command) > 65536 {
		return agent.Result{Status: agent.Invalid}, errors.New("provide a non-empty bounded shell command")
	}
	timeout := args.TimeoutSeconds
	if timeout == 0 {
		timeout = 90
	}
	if timeout < 1 || timeout > 600 {
		return agent.Result{Status: agent.Invalid}, errors.New("timeoutSeconds must be 1–600")
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	opts := t.opts
	opts.CallID = inv.CallID
	output, info, err := workspace.StreamShellWithOptions(runCtx, t.dir, args.Cwd, args.Command, opts, inv.Output)
	status := agent.Completed
	if err != nil {
		status = agent.Failed
		if ctx.Err() != nil {
			status = agent.Cancelled
		}
	}
	return agent.Result{Status: status, Text: output, Execution: info}, err
}

func appendSubdirGuidance(text string, tracker *workspace.SubdirTracker, paths ...string) string {
	if tracker == nil {
		return text
	}
	var notes []string
	for _, p := range paths {
		if p == "" || strings.HasPrefix(p, "@spill/") || filepath.IsAbs(p) {
			continue
		}
		if note := tracker.ForFile(p); note != "" {
			notes = append(notes, note)
		}
	}
	if len(notes) == 0 {
		return text
	}
	return text + "\n\n" + strings.Join(notes, "\n\n")
}

func appendPostEditDiagnostics(ctx context.Context, mgr *lsp.Manager, text string, paths ...string) string {
	if mgr == nil || len(paths) == 0 {
		return text
	}
	diag := mgr.PostEditDiagnostics(ctx, paths)
	if diag == "" {
		return text
	}
	return text + "\n\n" + diag
}

// Core returns the built-in local workspace tools.
func Core(w *workspace.Workspace, cmdOpts workspace.CommandOptions, terms *workspace.TerminalManager) []agent.Tool {
	return coreWithTracker(w, cmdOpts, terms, nil, false, nil)
}

func coreWithTracker(w *workspace.Workspace, cmdOpts workspace.CommandOptions, terms *workspace.TerminalManager, tracker *workspace.SubdirTracker, requireRead bool, diagMgr *lsp.Manager) []agent.Tool {
	readTool := tool{
		spec: agent.Spec{
			Name:        "read_file",
			Description: "Read lines of a workspace text file (or @spill/<callId>.log overflow log, or configured extra read directories), or inspect an image (.png/.jpg/.webp/.gif). Always prints [file: path | lines X-Y of Z | truncated: yes/no].",
			Schema:      json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"start":{"type":"integer","minimum":1},"end":{"type":"integer","minimum":1},"tail":{"type":"integer","minimum":1,"description":"Read the last N lines of the file"}},"required":["path"],"additionalProperties":false}`),
			Effect:      agent.ReadOnly,
		},
		fn: func(_ context.Context, inv agent.Invocation) (agent.Result, error) {
			var a struct {
				Path             string `json:"path"`
				Start, End, Tail int
			}
			dec := json.NewDecoder(bytes.NewReader(inv.Args))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&a); err != nil {
				return agent.Result{Status: agent.Invalid}, fmt.Errorf("arguments: %w", err)
			}
			res, err := w.ReadFile(a.Path, a.Start, a.End, a.Tail)
			if err != nil {
				return agent.Result{Text: res.Text}, err
			}
			return agent.Result{
				Status:      agent.Completed,
				Text:        appendSubdirGuidance(res.Text, tracker, a.Path),
				Attachments: res.Attachments,
			}, nil
		},
	}

	tools := []agent.Tool{
		define("list_files", agent.ReadOnly, "List files relative to the workspace, respecting .gitignore and optional max directory depth.", `{"path":{"type":"string","description":"Directory relative to workspace, defaults to ."},"depth":{"type":"integer","minimum":1,"maximum":20,"description":"Optional maximum recursion depth"}}`, `[]`,
			func(ctx context.Context, a struct {
				Path  string `json:"path"`
				Depth int    `json:"depth"`
			}) (string, error) {
				if a.Depth > 0 {
					return w.ListFilesWithDepth(ctx, a.Path, a.Depth)
				}
				return w.ListFiles(ctx, a.Path)
			}),
		define("glob", agent.ReadOnly, "Find workspace files matching a glob pattern (supports **, *, ?, {a,b}), respecting .gitignore and sorted by most recently modified.", `{"pattern":{"type":"string","description":"Glob pattern such as **/*.go or src/**/*.{ts,tsx}"},"path":{"type":"string","description":"Optional directory relative to workspace"},"maxResults":{"type":"integer","minimum":1,"maximum":500}}`, `["pattern"]`,
			func(ctx context.Context, a struct {
				Pattern    string `json:"pattern"`
				Path       string `json:"path"`
				MaxResults int    `json:"maxResults"`
			}) (string, error) {
				return w.Glob(ctx, a.Pattern, a.Path, a.MaxResults)
			}),
		define("search", agent.ReadOnly, "Search text in the current workspace via ripgrep (respecting .gitignore). Supports regex/literal, case-insensitive, outputMode (content|files_with_matches|count), glob/type filters, context lines, and offset/limit pagination.", `{"pattern":{"type":"string"},"path":{"type":"string","description":"Directory relative to workspace, defaults to ."},"glob":{"type":"string","description":"Optional file glob filter such as *.go or **/*.ts"},"type":{"type":"string","description":"Optional ripgrep file type such as go, ts, py, js, rust"},"context":{"type":"integer","minimum":0,"maximum":5,"description":"Optional surrounding context lines"},"caseInsensitive":{"type":"boolean"},"fixedStrings":{"type":"boolean","description":"Treat pattern as literal text instead of regex"},"outputMode":{"type":"string","enum":["content","files_with_matches","count"]},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":250}}`, `["pattern"]`,
			func(ctx context.Context, a struct {
				Pattern         string `json:"pattern"`
				Path            string `json:"path"`
				Glob            string `json:"glob"`
				Type            string `json:"type"`
				Context         int    `json:"context"`
				CaseInsensitive bool   `json:"caseInsensitive"`
				FixedStrings    bool   `json:"fixedStrings"`
				OutputMode      string `json:"outputMode"`
				Offset          int    `json:"offset"`
				Limit           int    `json:"limit"`
			}) (string, error) {
				return w.SearchWithOptions(ctx, workspace.SearchOptions{
					Path:            a.Path,
					Pattern:         a.Pattern,
					Glob:            a.Glob,
					FileType:        a.Type,
					Context:         a.Context,
					CaseInsensitive: a.CaseInsensitive,
					FixedStrings:    a.FixedStrings,
					OutputMode:      a.OutputMode,
					Offset:          a.Offset,
					Limit:           a.Limit,
				})
			}),
		readTool,
		defineChecked("edit_file", agent.Writes, "Replace text in a workspace file (with whitespace/indent fuzzy unique fallback), create a new file (create=true), overwrite an existing file (overwrite=true), or replace all exact occurrences (replaceAll=true). Returns a compact unified diff.", `{"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"create":{"type":"boolean"},"overwrite":{"type":"boolean"},"replaceAll":{"type":"boolean"}}`, `["path","new"]`, editArgsHint, editFieldAliases, editArgs.validate,
			func(ctx context.Context, a editArgs) (string, error) {
				out, err := w.EditWithOptions(ctx, workspace.EditOptions{
					Path:        a.Path,
					Old:         a.Old,
					New:         *a.New,
					Create:      a.Create,
					Overwrite:   a.Overwrite,
					ReplaceAll:  a.ReplaceAll,
					RequireRead: requireRead,
				})
				if err != nil {
					return out, err
				}
				out = appendSubdirGuidance(out, tracker, a.Path)
				return appendPostEditDiagnostics(ctx, diagMgr, out, a.Path), nil
			}),
		defineChecked("apply_patch", agent.Writes, "Apply coordinated edits, creations, overwrites, deletions, or renames across up to 32 workspace files in one call. Provide either structured `files` array OR Codex-style unified `patch` text (*** Begin Patch ... *** End Patch).", `{"patch":{"type":"string","description":"Optional Codex-style unified patch text (*** Begin Patch ... *** End Patch)"},"files":{"type":"array","minItems":1,"maxItems":32,"items":{"type":"object","properties":{"path":{"type":"string"},"renameTo":{"type":"string"},"create":{"type":"boolean"},"overwrite":{"type":"boolean"},"delete":{"type":"boolean"},"content":{"type":"string"},"hunks":{"type":"array","items":{"type":"object","properties":{"old":{"type":"string"},"new":{"type":"string"}},"required":["old","new"],"additionalProperties":false}}},"required":["path"],"additionalProperties":false}}}`, `[]`, patchArgsHint, patchFieldAliases, patchArgs.validate,
			func(ctx context.Context, a patchArgs) (string, error) {
				files := a.Files
				if strings.TrimSpace(a.Patch) != "" {
					parsed, err := workspace.ParseUnifiedPatch(a.Patch)
					if err != nil {
						return "", fmt.Errorf("%w. %s", err, patchArgsHint)
					}
					files = parsed
				}
				out, err := w.ApplyPatchWithOptions(ctx, files, requireRead)
				if err != nil {
					return out, err
				}
				var touched, written []string
				for _, f := range files {
					touched = append(touched, f.Path, f.RenameTo)
					if f.Delete {
						continue
					}
					if strings.TrimSpace(f.RenameTo) != "" {
						written = append(written, f.RenameTo)
					} else {
						written = append(written, f.Path)
					}
				}
				out = appendSubdirGuidance(out, tracker, touched...)
				return appendPostEditDiagnostics(ctx, diagMgr, out, written...), nil
			}),
		shellTool{dir: w.Dir(), opts: cmdOpts},
		define("git_diff", agent.ReadOnly, "Show changes and untracked file names in the selected workspace.", `{}`, `[]`,
			func(ctx context.Context, _ struct{}) (string, error) { return workspace.Diff(ctx, w.Dir()) }),
	}
	if terms != nil {
		marshalSnap := func(s workspace.TerminalSnapshot) (string, error) {
			raw, err := json.Marshal(s)
			return string(raw), err
		}
		tools = append(tools,
			define("start_terminal", agent.External, "Start a persistent interactive PTY/background command session (for dev servers or interactive CLIs). All sessions are cleaned up automatically when the run finishes.", `{"program":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"cols":{"type":"integer","minimum":20,"maximum":400},"rows":{"type":"integer","minimum":5,"maximum":200}}`, `["program"]`,
				func(ctx context.Context, a struct {
					Program    string
					Args       []string
					Cols, Rows int
				}) (string, error) {
					snap, err := terms.Start(ctx, a.Program, a.Args, a.Cols, a.Rows)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
			define("read_terminal", agent.ReadOnly, "Read incremental output and status from a running or exited terminal session.", `{"id":{"type":"string"},"waitMs":{"type":"integer","minimum":0,"maximum":5000}}`, `["id"]`,
				func(ctx context.Context, a struct {
					ID     string
					WaitMs int
				}) (string, error) {
					snap, err := terms.Read(ctx, a.ID, a.WaitMs)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
			define("write_terminal", agent.External, "Write input bytes (including newlines or control characters) to a running terminal session.", `{"id":{"type":"string"},"input":{"type":"string"}}`, `["id","input"]`,
				func(ctx context.Context, a struct {
					ID, Input string
				}) (string, error) {
					snap, err := terms.Write(ctx, a.ID, a.Input)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
			define("close_terminal", agent.External, "Terminate and clean up a persistent terminal session and its child process group.", `{"id":{"type":"string"}}`, `["id"]`,
				func(_ context.Context, a struct{ ID string }) (string, error) {
					snap, err := terms.Close(a.ID)
					if err != nil {
						return "", err
					}
					return marshalSnap(snap)
				}),
		)
	}
	return tools
}

const editArgsHint = `For a new file use {"path":"note.txt","create":true,"new":"contents"}. For a replacement use path, old, and new (set overwrite:true to replace a whole file or replaceAll:true for all exact matches).`
const patchArgsHint = "Provide exactly one of files (array of {path, hunks:[{old,new}]} or create/overwrite/delete/renameTo) or patch text (*** Begin Patch ... *** End Patch)."

var editFieldAliases = map[string]string{
	"content":     `"new"`,
	"contents":    `"new"`,
	"new_string":  `"new"`,
	"newString":   `"new"`,
	"new_text":    `"new"`,
	"newText":     `"new"`,
	"replacement": `"new"`,
	"old_string":  `"old"`,
	"oldString":   `"old"`,
	"old_text":    `"old"`,
	"oldText":     `"old"`,
	"search":      `"old"`,
	"target":      `"old"`,
	"file_path":   `"path"`,
	"filePath":    `"path"`,
	"file":        `"path"`,
	"filename":    `"path"`,
	"replace_all": `"replaceAll"`,
}

var patchFieldAliases = map[string]string{
	"diff":       `"patch"`,
	"unified":    `"patch"`,
	"input":      `"patch"`,
	"file_path":  `"path"`,
	"filePath":   `"path"`,
	"rename_to":  `"renameTo"`,
	"new_path":   `"renameTo"`,
	"move_to":    `"renameTo"`,
	"old_string": `"old"`,
	"oldString":  `"old"`,
	"new_string": `"new"`,
	"newString":  `"new"`,
}

type editArgs struct {
	Path       string  `json:"path"`
	Old        string  `json:"old"`
	New        *string `json:"new"`
	Create     bool    `json:"create"`
	Overwrite  bool    `json:"overwrite"`
	ReplaceAll bool    `json:"replaceAll"`
}

func (a editArgs) validate() error {
	if strings.TrimSpace(a.Path) == "" || a.New == nil {
		return errors.New("path and new are required")
	}
	if a.Create && a.Overwrite {
		return errors.New("create and overwrite cannot both be true")
	}
	if a.Create && a.Old != "" {
		return errors.New("create does not accept old text (omit old when creating a new file)")
	}
	if a.Overwrite && a.Old != "" {
		return errors.New("overwrite does not accept old text (omit old when overwriting a file)")
	}
	if (a.Create || a.Overwrite) && a.ReplaceAll {
		return errors.New("replaceAll only applies when replacing old text in an existing file")
	}
	if !a.Create && !a.Overwrite && a.Old == "" {
		return errors.New("old is required when replacing text in an existing file")
	}
	return nil
}

type patchArgs struct {
	Patch string                `json:"patch"`
	Files []workspace.FilePatch `json:"files"`
}

func (a patchArgs) validate() error {
	hasText := strings.TrimSpace(a.Patch) != ""
	if hasText == (len(a.Files) > 0) {
		return errors.New("provide exactly one of patch or files")
	}
	files := a.Files
	if hasText {
		parsed, err := workspace.ParseUnifiedPatch(a.Patch)
		if err != nil {
			return err
		}
		files = parsed
	}
	return workspace.ValidateFilePatches(files)
}

var lowFreqBuiltinTools = map[string]bool{
	"start_terminal": true,
	"read_terminal":  true,
	"write_terminal": true,
	"close_terminal": true,
	"skill_manage":   true,
	"web_fetch":      true,
	"web_search":     true,
	"memory":         true,
}

type lspToolArgs struct {
	Action             string `json:"action"`
	Path               string `json:"path"`
	Line               int    `json:"line"`
	Col                int    `json:"col"`
	Query              string `json:"query"`
	IncludeDeclaration *bool  `json:"includeDeclaration"`
}

func (a lspToolArgs) validate() error {
	switch a.Action {
	case "diagnostics", "documentSymbol":
		if strings.TrimSpace(a.Path) == "" {
			return fmt.Errorf("%s requires a workspace-relative path", a.Action)
		}
	case "definition", "references", "hover":
		if strings.TrimSpace(a.Path) == "" {
			return fmt.Errorf("%s requires a workspace-relative path", a.Action)
		}
		if a.Line < 1 || a.Col < 1 {
			return fmt.Errorf("%s requires 1-based line and col >= 1", a.Action)
		}
	case "workspaceSymbol":
		// query may be empty for servers supporting unfiltered workspace symbol listing;
		// path is optional (file path or language/extension hint such as "go" or ".ts").
	default:
		return fmt.Errorf("unsupported lsp action %q (want diagnostics, definition, references, hover, documentSymbol, or workspaceSymbol)", a.Action)
	}
	return nil
}

func newLSPTool(mgr *lsp.Manager) agent.Tool {
	return defineChecked("lsp", agent.ReadOnly,
		"Query a local language server (gopls, typescript-language-server, pyright-langserver, rust-analyzer, or lsp.servers overrides) for file diagnostics, go-to-definition, symbol references, type/doc hover, file symbol outline (documentSymbol), or cross-workspace symbol search (workspaceSymbol). Line and col are 1-based.",
		`{"action":{"type":"string","enum":["diagnostics","definition","references","hover","documentSymbol","workspaceSymbol"]},"path":{"type":"string","description":"Workspace-relative file path (required except for workspaceSymbol, where it is an optional file path or language/extension hint such as \"go\" or \".ts\")"},"line":{"type":"integer","minimum":1,"description":"1-based line (for definition/references/hover)"},"col":{"type":"integer","minimum":1,"description":"1-based column (for definition/references/hover)"},"query":{"type":"string","description":"Symbol name query substring (for workspaceSymbol)"},"includeDeclaration":{"type":"boolean","description":"Include declaration in references (default true)"}}`,
		`["action"]`,
		"",
		nil,
		lspToolArgs.validate,
		func(ctx context.Context, a lspToolArgs) (string, error) {
			switch a.Action {
			case "diagnostics":
				return mgr.Diagnostics(ctx, a.Path)
			case "definition":
				return mgr.Definition(ctx, a.Path, a.Line, a.Col)
			case "references":
				inc := a.IncludeDeclaration == nil || *a.IncludeDeclaration
				return mgr.References(ctx, a.Path, a.Line, a.Col, inc)
			case "hover":
				return mgr.Hover(ctx, a.Path, a.Line, a.Col)
			case "documentSymbol":
				return mgr.DocumentSymbol(ctx, a.Path)
			case "workspaceSymbol":
				return mgr.WorkspaceSymbol(ctx, a.Query, a.Path)
			default:
				return "", fmt.Errorf("unsupported lsp action %q", a.Action)
			}
		})
}

func newSearchToolsTool(setPtr **agent.Toolset) agent.Tool {
	return define("search_tools", agent.ReadOnly, "Activate deferred built-in or MCP tools by keyword so their schemas appear on the next turn.", `{"query":{"type":"string","description":"Keywords matching tool names/descriptions, or *"},"limit":{"type":"integer","minimum":1,"maximum":20}}`, `["query"]`,
		func(_ context.Context, a struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}) (string, error) {
			set := *setPtr
			if set == nil {
				return "No deferred tools available.", nil
			}
			limit := a.Limit
			if limit <= 0 {
				limit = 8
			}
			limit = min(limit, 20)
			terms := strings.Fields(strings.ToLower(strings.TrimSpace(a.Query)))
			type hit struct {
				spec  agent.Spec
				score int
			}
			var hits []hit
			for _, sp := range set.ModelSpecs() {
				if !sp.Deferred {
					continue
				}
				hay := strings.ToLower(sp.Name + " " + sp.Description)
				if len(terms) == 0 || (len(terms) == 1 && terms[0] == "*") {
					hits = append(hits, hit{spec: sp, score: 1})
					continue
				}
				score := 0
				for _, term := range terms {
					if strings.Contains(strings.ToLower(sp.Name), term) {
						score += 3
					} else if strings.Contains(hay, term) {
						score += 1
					}
				}
				if score > 0 {
					hits = append(hits, hit{spec: sp, score: score})
				}
			}
			sort.Slice(hits, func(i, j int) bool {
				if hits[i].score != hits[j].score {
					return hits[i].score > hits[j].score
				}
				return hits[i].spec.Name < hits[j].spec.Name
			})
			if len(hits) == 0 {
				return fmt.Sprintf("No deferred tools matched %q.", a.Query), nil
			}
			if len(hits) > limit {
				hits = hits[:limit]
			}
			names := make([]string, len(hits))
			var b strings.Builder
			fmt.Fprintf(&b, "%d matching tool(s) available on the next turn:\n", len(hits))
			for i, h := range hits {
				names[i] = h.spec.Name
				fmt.Fprintf(&b, "- %s: %s\n", h.spec.Name, strings.Join(strings.Fields(h.spec.Description), " "))
			}
			set.Activate(names...)
			return strings.TrimSpace(b.String()), nil
		})
}

func toClientServers(list []app.MCPServer) []mcpclient.Server {
	out := make([]mcpclient.Server, 0, len(list))
	for _, s := range list {
		var oauth *mcpclient.OAuthConfig
		if s.OAuth != nil {
			oauth = &mcpclient.OAuthConfig{
				AuthorizationURL: s.OAuth.AuthorizationURL,
				TokenURL:         s.OAuth.TokenURL,
				RegistrationURL:  s.OAuth.RegistrationURL,
				Resource:         s.OAuth.Resource,
				ClientID:         s.OAuth.ClientID,
				ClientSecret:     s.OAuth.ClientSecret,
				RefreshToken:     s.OAuth.RefreshToken,
				Scopes:           s.OAuth.Scopes,
				AccessToken:      s.OAuth.AccessToken,
				ExpiresAt:        s.OAuth.ExpiresAt,
			}
		}
		out = append(out, mcpclient.Server{
			Name:      s.Name,
			Transport: s.Transport,
			Enabled:   s.Enabled,
			Command:   s.Command,
			Args:      s.Args,
			Env:       s.Env,
			URL:       s.URL,
			Headers:   s.Headers,
			OAuth:     oauth,
			Source:    s.Source,
		})
	}
	return out
}

func fromClientServers(list []mcpclient.Server) []app.MCPServer {
	out := make([]app.MCPServer, 0, len(list))
	for _, s := range list {
		var oauth *app.MCPOAuth
		if s.OAuth != nil {
			oauth = &app.MCPOAuth{
				AuthorizationURL: s.OAuth.AuthorizationURL,
				TokenURL:         s.OAuth.TokenURL,
				RegistrationURL:  s.OAuth.RegistrationURL,
				Resource:         s.OAuth.Resource,
				ClientID:         s.OAuth.ClientID,
				ClientSecret:     s.OAuth.ClientSecret,
				RefreshToken:     s.OAuth.RefreshToken,
				Scopes:           s.OAuth.Scopes,
				AccessToken:      s.OAuth.AccessToken,
				ExpiresAt:        s.OAuth.ExpiresAt,
			}
		}
		out = append(out, app.MCPServer{
			Name:      s.Name,
			Transport: s.EffectiveTransport(),
			Enabled:   s.Enabled,
			Command:   s.Command,
			Args:      s.Args,
			Env:       s.Env,
			URL:       s.URL,
			Headers:   s.Headers,
			OAuth:     oauth,
			Source:    s.Source,
		})
	}
	return out
}

type extHooksAdapter struct{ hooks *extension.Hooks }

func effectName(e agent.Effect) string {
	switch e {
	case agent.ReadOnly:
		return "read_only"
	case agent.Writes:
		return "writes"
	default:
		return "external"
	}
}

func (a extHooksAdapter) BeforeToolCall(ctx context.Context, sessionID, runID string, ch agent.Check) (agent.Decision, error) {
	return a.hooks.BeforeToolCall(ctx, extension.BeforeToolCallEvent{
		SessionID: sessionID,
		RunID:     runID,
		Tool:      ch.Call.Name,
		Effect:    effectName(ch.Spec.Effect),
		Args:      ch.Call.Args,
		Approved:  ch.Approved,
	})
}

func (a extHooksAdapter) AfterToolCall(ctx context.Context, sessionID, runID string, c agent.Call, res agent.Result) string {
	return a.hooks.AfterToolCall(ctx, extension.AfterToolCallEvent{
		SessionID: sessionID,
		RunID:     runID,
		Tool:      c.Name,
		CallID:    c.ID,
		Status:    string(res.Status),
		Args:      c.Args,
		Text:      res.Text,
	})
}

func (a extHooksAdapter) OnCompaction(ctx context.Context, sessionID, runID string, cp agent.Checkpoint, stats agent.CompactStats) {
	a.hooks.OnCompaction(ctx, extension.CompactionEvent{
		SessionID: sessionID,
		RunID:     runID,
		Through:   cp.Through,
		Reason:    stats.Reason,
		Estimate:  stats.Estimate,
		Budget:    stats.Budget,
	})
}

func (a extHooksAdapter) OnRunFinish(ctx context.Context, sessionID, runID, state, detail string) {
	a.hooks.OnRunFinish(ctx, extension.RunFinishEvent{
		SessionID: sessionID,
		RunID:     runID,
		State:     state,
		Error:     detail,
	})
}

func (a extHooksAdapter) Stop(ctx context.Context, sessionID, runID string, turns int, replyText string) string {
	return a.hooks.Stop(ctx, extension.StopEvent{
		SessionID: sessionID,
		RunID:     runID,
		Turns:     turns,
		ReplyText: replyText,
	})
}

func (a extHooksAdapter) UserPromptSubmit(ctx context.Context, sessionID, runID, prompt string) {
	a.hooks.UserPromptSubmit(ctx, extension.UserPromptEvent{
		SessionID: sessionID,
		RunID:     runID,
		Prompt:    prompt,
	})
}

func (a extHooksAdapter) SessionStart(ctx context.Context, sessionID, runID string) {
	a.hooks.SessionStart(ctx, extension.SessionStartEvent{
		SessionID: sessionID,
		RunID:     runID,
	})
}

func (a extHooksAdapter) ContextTransform(ctx context.Context, sessionID, runID, instructions string, messages []agent.Message) (string, []agent.Message) {
	return a.hooks.ContextTransform(ctx, extension.ContextTransformEvent{
		SessionID:    sessionID,
		RunID:        runID,
		Instructions: instructions,
		Messages:     messages,
	})
}

// ResetCaches closes idle pooled MCP sessions on /reload.
func (f Factory) ResetCaches() {
	if f.MCPPool != nil {
		f.MCPPool.ResetIdle()
	}
}

func (f Factory) Build(ctx context.Context, dir string, opts app.BuildOptions) (app.Environment, error) {
	ws, err := workspace.Open(dir)
	if err != nil {
		return app.Environment{}, err
	}
	closeResources := []func(){func() { _ = ws.Close() }}
	cleanup := sync.OnceFunc(func() {
		for i := len(closeResources) - 1; i >= 0; i-- {
			closeResources[i]()
		}
	})
	ready := false
	defer func() {
		if !ready {
			cleanup()
		}
	}()
	if opts.SpillDir != "" {
		_ = ws.SetSpillDir(opts.SpillDir)
	}
	if len(opts.ExtraReadDirs) > 0 {
		ws.SetExtraReadDirs(opts.ExtraReadDirs, f.HomeDir)
	}
	if len(opts.PreReadPaths) > 0 {
		ws.MarkRead(opts.PreReadPaths...)
	}
	mode := opts.Mode
	if mode == "" {
		mode = workspace.ModeWorkspaceWrite
	}
	cmdOpts := workspace.CommandOptions{
		Sandbox:       mode,
		AllowNetwork:  opts.AllowNetwork,
		HomeDir:       f.HomeDir,
		ExtraReadDirs: opts.ExtraReadDirs,
		WritablePaths: opts.WritablePaths,
		SpillDir:      opts.SpillDir,
	}
	terms := workspace.NewTerminalManager(dir, cmdOpts)
	closeResources = append(closeResources, terms.CloseAll)
	// Lightweight lazy-started LSP manager (diagnostics / definition / references / hover / symbols).
	var lspMgr, autoDiagMgr *lsp.Manager
	lspEnabled := opts.LSP == nil || opts.LSP.Enabled == nil || *opts.LSP.Enabled
	if lspEnabled {
		var overrides map[string]lsp.ServerConfig
		if opts.LSP != nil && len(opts.LSP.Servers) > 0 {
			overrides = make(map[string]lsp.ServerConfig, len(opts.LSP.Servers))
			for k, v := range opts.LSP.Servers {
				overrides[k] = lsp.ServerConfig{Command: v.Command, Args: append([]string(nil), v.Args...)}
			}
		}
		lspMgr = lsp.NewSandboxedManager(dir, overrides, cmdOpts)
		closeResources = append(closeResources, func() { _ = lspMgr.Close() })
		if opts.LSP == nil || opts.LSP.AutoDiagnostics == nil || *opts.LSP.AutoDiagnostics {
			autoDiagMgr = lspMgr
		}
	}
	tracker := workspace.NewSubdirTracker(dir, f.HomeDir)
	all := coreWithTracker(ws, cmdOpts, terms, tracker, opts.RequireReadBefore, autoDiagMgr)
	if lspMgr != nil {
		all = append(all, newLSPTool(lspMgr))
	}

	// Web tools (web_fetch out-of-the-box with SSRF protection; web_search hidden unless configured).
	if ft := web.NewFetchTool(opts.WebFetch); ft != nil {
		all = append(all, ft)
	}
	if st := web.NewSearchTool(opts.WebSearch); st != nil {
		all = append(all, st)
	}

	// Persistent transparent Markdown memory.
	memIndex := ""
	if opts.MemoryEnabled {
		memStore := memory.NewStore(f.HomeDir, dir, opts.RunID)
		memIndex = memStore.BuildIndex(opts.MemoryMaxIndexBytes)
		all = append(all, memStore.Tool())
	}

	// Cross-ecosystem skills + procedural skill_manage (default RequireApproval).
	skillsDir := f.SkillsDir
	if skillsDir == "" && f.HomeDir != "" {
		skillsDir = filepath.Join(f.HomeDir, "skills")
	}
	skillBundle := skill.LoadWithOptions(skill.LoadOptions{
		WorkspaceDir:      dir,
		GlobalSkillsDir:   skillsDir,
		IncludeUserCompat: opts.IncludeUserSkills,
		TrustProject:      opts.TrustProject,
	})
	closeResources = append(closeResources, skillBundle.Cleanup)
	if skillBundle.Tool != nil {
		all = append(all, skillBundle.Tool)
	}
	if skillsDir != "" || dir != "" {
		all = append(all, skill.NewManageTool(dir, skillsDir, opts.TrustProject))
	}

	// Project MCP servers load ONLY when workspace is explicitly trusted!
	var projMCP []mcpclient.Server
	if opts.TrustProject {
		projMCP, err = mcpclient.LoadProjectConfig(dir)
		if err != nil {
			return app.Environment{}, err
		}
	}
	mergedMCP := withMCPSandbox(mcpclient.Merge(toClientServers(app.EffectiveMCPServers(opts.MCP, opts.MCPServers)), projMCP), cmdOpts)
	var (
		mcpBundle   *mcpclient.Bundle
		external    []agent.Tool
		mcpWarnings []string
		closeMCP    func()
	)
	tokenStore := f.mcpTokenStore()
	if f.MCPPool != nil {
		if tokenStore != nil {
			f.MCPPool.SetTokenStore(tokenStore)
		}
		mcpBundle, mcpWarnings, closeMCP = f.MCPPool.AcquireBundle(ctx, dir, mergedMCP)
	} else {
		mcpBundle, mcpWarnings, closeMCP = mcpclient.ConnectBundleBestEffort(ctx, dir, mergedMCP, tokenStore)
	}
	if mcpBundle != nil {
		external = mcpBundle.Tools
		if mcpBundle.HasResources {
			all = append(all, newMCPResourceTools(mcpBundle)...)
		}
	}
	if closeMCP != nil {
		closeResources = append(closeResources, closeMCP)
	}

	// Project extensions load ONLY when workspace is explicitly trusted!
	extBundle, err := extension.Load(dir, f.HomeDir, opts.TrustProject, cmdOpts)
	if err != nil {
		return app.Environment{}, err
	}
	var hooks app.LifecycleHooks
	if extBundle != nil && extBundle.Hooks.HasAny() {
		hooks = extHooksAdapter{hooks: extBundle.Hooks}
	}

	// Defer low-frequency built-in tools and >20 MCP tools behind search_tools to save prompt tokens.
	var setRef *agent.Toolset
	var deferredBuiltins []string
	if opts.DeferBuiltinTools {
		for _, t := range all {
			sp := t.Spec()
			if lowFreqBuiltinTools[sp.Name] {
				deferredBuiltins = append(deferredBuiltins, sp.Name)
			}
		}
		sort.Strings(deferredBuiltins)
	}
	var deferredMCP []string
	if len(external) > deferredMCPThreshold {
		deferredMCP = make([]string, 0, len(external))
		for _, t := range external {
			deferredMCP = append(deferredMCP, t.Spec().Name)
		}
	}
	if opts.DeferBuiltinTools || len(deferredMCP) > 0 {
		all = append(all, newSearchToolsTool(&setRef))
	}

	candidates := make([]agent.Tool, 0, len(all)+len(external)+len(extBundle.Tools))
	candidates = append(candidates, all...)
	candidates = append(candidates, external...)
	candidates = append(candidates, extBundle.Tools...)
	var enabled []agent.Tool
	for _, t := range candidates {
		spec := t.Spec()
		disabled := false
		ch := agent.Check{Call: agent.Call{Name: spec.Name}, Spec: spec}
		for _, rule := range opts.Disabled {
			if rule == spec.Name || app.MatchesRule(rule, ch) {
				disabled = true
				break
			}
		}
		if !disabled {
			enabled = append(enabled, t)
		}
	}
	set, err := agent.NewToolset(enabled)
	if err != nil {
		return app.Environment{}, err
	}
	setRef = set
	set.Defer(deferredBuiltins...)
	set.Defer(deferredMCP...)
	if mode == workspace.ModeReadOnly {
		set.FilterModelTools(func(spec agent.Spec) bool { return spec.Effect != agent.Writes })
	}

	parts := []string{
		BuildSystemInstructions(ctx, PromptContext{
			Workspace:        dir,
			Mode:             mode,
			AllowNetwork:     opts.AllowNetwork,
			Protocol:         opts.Protocol,
			ModelName:        opts.ModelName,
			TrustProject:           opts.TrustProject,
			HasProjectConfig:       opts.HasProjectConfig,
			IgnoredUntrusted:       opts.IgnoredUntrusted,
			SkippedUntrustedSkills: skillBundle.SkippedUntrusted,
			MCPWarnings:            mcpWarnings,
		}),
	}
	if projectInstructions := workspace.DiscoverInstructions(dir, f.HomeDir); projectInstructions != "" {
		parts = append(parts, projectInstructions)
	}
	if memIndex != "" {
		parts = append(parts, memIndex)
	}
	if skillBundle.Instructions != "" {
		parts = append(parts, skillBundle.Instructions)
	}
	var skillCatalog app.SkillCatalog
	if skillBundle.Catalog != nil {
		skillCatalog = skillCatalogAdapter{catalog: skillBundle.Catalog}
	}
	ready = true
	return app.Environment{
		Tools:        set,
		Skills:       skillCatalog,
		Instructions: strings.Join(parts, "\n\n"),
		ToolInstructions: func(specs []agent.Spec) string {
			active := make(map[string]bool, len(specs))
			for _, sp := range specs {
				active[sp.Name] = true
			}
			var pendingBuiltins []string
			pendingMCP := 0
			for _, sp := range set.ModelSpecs() {
				if !sp.Deferred || active[sp.Name] {
					continue
				}
				if strings.HasPrefix(sp.Name, "mcp_") {
					pendingMCP++
				} else {
					pendingBuiltins = append(pendingBuiltins, sp.Name)
				}
			}
			sort.Strings(pendingBuiltins)
			return renderToolInstructions(toolPromptOptions{
				Protocol:         opts.Protocol,
				Model:            opts.ModelName,
				Mode:             mode,
				Profiles:         opts.Profiles,
				DeferredBuiltins: pendingBuiltins,
				DeferredMCPCount: pendingMCP,
			}, specs)
		},
		Hooks:   hooks,
		Cleanup: cleanup,
	}, nil
}

func (f Factory) Diff(ctx context.Context, dir string) (string, error) {
	return workspace.Diff(ctx, dir)
}

func (f Factory) ListFiles(ctx context.Context, dir, query string, limit int) ([]string, error) {
	return workspace.ListWorkspaceFiles(ctx, dir, query, limit)
}

func (f Factory) UndoSnapshots(ctx context.Context, dir string) (run.UndoSnapshots, error) {
	snapshots, err := workspace.OpenGitSnapshots(ctx, dir, f.HomeDir)
	if snapshots == nil {
		return nil, err
	}
	return snapshots, err
}

func (f Factory) RestoreSnapshot(dir, manifest string, blobs app.BlobStore) ([]string, []string, error) {
	return workspace.RestoreSnapshot(dir, manifest, blobs, f.HomeDir)
}

func (f Factory) RestoreCheckpoints(ctx context.Context, dir string, manifests []string, blobs app.BlobStore) ([]string, []string, error) {
	if len(manifests) == 0 {
		return nil, nil, errors.New("no checkpoint to restore")
	}
	if !workspace.IsGitUndo(manifests[0]) {
		return f.RestoreSnapshot(dir, manifests[0], blobs)
	}
	snapshots, err := workspace.OpenGitSnapshots(ctx, dir, f.HomeDir)
	if err != nil {
		return nil, nil, err
	}
	if snapshots == nil {
		return nil, nil, errors.New("Git snapshot workspace is unavailable")
	}
	return snapshots.Restore(ctx, manifests)
}

func (f Factory) CreateWorktree(ctx context.Context, repoDir, label string) (worktreePath, repoRoot, branch string, err error) {
	baseDir := ""
	if f.HomeDir != "" {
		baseDir = filepath.Join(f.HomeDir, "worktrees")
	}
	return workspace.CreateWorktree(ctx, repoDir, baseDir, label)
}

func (f Factory) MergeWorktree(ctx context.Context, repoRoot, worktreePath, branch string) (string, error) {
	return workspace.MergeWorktree(ctx, repoRoot, worktreePath, branch)
}

func (f Factory) RemoveWorktree(ctx context.Context, repoRoot, worktreePath, branch string) error {
	return workspace.RemoveWorktree(ctx, repoRoot, worktreePath, branch)
}

func (f Factory) ListMCPServers(dir string, global []app.MCPServer) ([]app.MCPServer, error) {
	proj, err := mcpclient.LoadProjectConfig(dir)
	if err != nil {
		return nil, err
	}
	return fromClientServers(mcpclient.Merge(toClientServers(global), proj)), nil
}

func (f Factory) MCPHealth(ctx context.Context, dir string, global []app.MCPServer, opts app.MCPReadOptions) ([]app.MCPServerStatus, error) {
	proj, err := mcpclient.LoadProjectConfig(dir)
	if err != nil {
		return nil, err
	}
	toCheck := toClientServers(global)
	blocked := proj
	if opts.TrustProject {
		toCheck = mcpclient.Merge(toCheck, proj)
		blocked = nil
	}
	toCheck = withMCPSandbox(toCheck, workspace.CommandOptions{
		Sandbox: workspace.ModeReadOnly, HomeDir: f.HomeDir, ExtraReadDirs: opts.ExtraReadDirs,
	})
	raw := mcpclient.HealthCheckWithTokens(ctx, dir, toCheck, f.mcpTokenStore())
	out := make([]app.MCPServerStatus, 0, len(raw)+len(blocked))
	seen := make(map[string]bool, len(raw))
	for _, s := range raw {
		seen[s.Name] = true
		out = append(out, app.MCPServerStatus{
			Name:          s.Name,
			Transport:     s.Transport,
			Source:        s.Source,
			Enabled:       s.Enabled,
			Healthy:       s.Healthy,
			Tools:         s.Tools,
			ResourceCount: s.ResourceCount,
			PromptCount:   s.PromptCount,
			Authenticated: s.Authenticated,
			Error:         s.Error,
			LatencyMs:     s.LatencyMs,
		})
	}
	for _, p := range blocked {
		if seen[p.Name] {
			continue
		}
		transport := p.Transport
		if transport == "" {
			if p.URL != "" {
				transport = "http"
			} else {
				transport = "stdio"
			}
		}
		src := p.Source
		if src == "" {
			src = "project"
		}
		out = append(out, app.MCPServerStatus{
			Name:      p.Name,
			Transport: transport,
			Source:    src,
			Enabled:   false,
			Healthy:   false,
			Error:     "untrusted workspace (run /trust or pass --trust to enable project MCP servers)",
		})
	}
	return out, nil
}

func (f Factory) ListExtensions(dir string) ([]app.ExtensionInfo, error) {
	bundle, err := extension.Load(dir, f.HomeDir, true, workspace.CommandOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]app.ExtensionInfo, 0, len(bundle.Info))
	for _, info := range bundle.Info {
		cmds := make([]app.ExtensionCommand, len(info.Commands))
		for i, c := range info.Commands {
			cmds[i] = app.ExtensionCommand{Name: c.Name, Description: c.Description, Prompt: c.Prompt}
		}
		out = append(out, app.ExtensionInfo{
			Name:        info.Name,
			Version:     info.Version,
			Description: info.Description,
			Source:      info.Source,
			Enabled:     info.Enabled,
			Tools:       info.Tools,
			Commands:    cmds,
			Hooks:       info.Hooks,
		})
	}
	return out, nil
}

func toSkillSpec(e skill.Entry) app.SkillSpec {
	return app.SkillSpec{
		Name:               e.Meta.Name,
		Context:            e.Meta.Context,
		Model:              e.Meta.Model,
		AllowedTools:       e.Meta.AllowedToolList(),
		UserInvocable:      e.Meta.IsUserInvocable(),
		HasSupportingFiles: e.HasSupportingFiles,
	}
}

type skillCatalogAdapter struct {
	catalog *skill.Catalog
}

func (a skillCatalogAdapter) Lookup(name string) (app.SkillSpec, bool) {
	e, ok := a.catalog.Lookup(name)
	if !ok {
		return app.SkillSpec{}, false
	}
	return toSkillSpec(e), true
}

func (a skillCatalogAdapter) Expand(name, args string) (string, app.SkillSpec, error) {
	body, e, err := a.catalog.Expand(name, args)
	if err != nil {
		return "", app.SkillSpec{}, err
	}
	return body, toSkillSpec(e), nil
}

func (a skillCatalogAdapter) Bind(ctrl app.SkillController) {
	if ctrl == nil {
		a.catalog.Bind(nil)
		return
	}
	a.catalog.Bind(skillControllerBridge{ctrl: ctrl})
}

type skillControllerBridge struct {
	ctrl app.SkillController
}

func (b skillControllerBridge) RunFork(ctx context.Context, act skill.Activation) (agent.Result, error) {
	return b.ctrl.RunFork(ctx, app.SkillActivation{
		CallID:    act.CallID,
		Spec:      toSkillSpec(act.Entry),
		Body:      act.Body,
		Arguments: act.Arguments,
	})
}

func (b skillControllerBridge) ActivateInline(act skill.Activation) (string, error) {
	return b.ctrl.ActivateInline(app.SkillActivation{
		CallID:    act.CallID,
		Spec:      toSkillSpec(act.Entry),
		Body:      act.Body,
		Arguments: act.Arguments,
	})
}

func (b skillControllerBridge) IsActive(name string) bool {
	return b.ctrl.IsActive(name)
}

func (f Factory) ListSkills(dir string, trustProject bool) ([]app.SkillInfo, error) {
	b := skill.LoadWithOptions(skill.LoadOptions{
		WorkspaceDir:      dir,
		GlobalSkillsDir:   f.SkillsDir,
		IncludeUserCompat: f.HomeDir != "",
		TrustProject:      trustProject,
	})
	defer b.Cleanup()
	out := make([]app.SkillInfo, 0, len(b.Entries))
	for _, e := range b.Entries {
		out = append(out, app.SkillInfo{
			Name:                   e.Meta.Name,
			Description:            e.Meta.Description,
			Source:                 e.Source,
			Context:                e.Meta.Context,
			Model:                  e.Meta.Model,
			AllowedTools:           e.Meta.AllowedToolList(),
			ArgumentHint:           e.Meta.ArgumentHint,
			UserInvocable:          e.Meta.IsUserInvocable(),
			DisableModelInvocation: e.Meta.DisableModelInvocation,
		})
	}
	return out, nil
}

func (f Factory) ExpandSkill(dir, name, args string, trustProject bool) (app.ExpandedSkill, error) {
	b := skill.LoadWithOptions(skill.LoadOptions{
		WorkspaceDir:      dir,
		GlobalSkillsDir:   f.SkillsDir,
		IncludeUserCompat: f.HomeDir != "",
		TrustProject:      trustProject,
	})
	defer b.Cleanup()
	for _, e := range b.Entries {
		if e.Meta.Name != name {
			continue
		}
		if !e.Meta.IsUserInvocable() {
			return app.ExpandedSkill{}, app.InputError("skill " + name + " is not user-invocable")
		}
		prompt, err := skill.ExpandInvocation(e, args)
		if err != nil {
			return app.ExpandedSkill{}, err
		}
		return app.ExpandedSkill{
			Name:         e.Meta.Name,
			Prompt:       prompt,
			Context:      e.Meta.Context,
			Model:        e.Meta.Model,
			AllowedTools: e.Meta.AllowedToolList(),
		}, nil
	}
	if !trustProject && skill.HasProjectSkill(dir, name) {
		return app.ExpandedSkill{}, app.InputError("workspace is untrusted; run /trust allow to enable project skill " + name)
	}
	return app.ExpandedSkill{}, app.ErrNotFound
}
