package localtool

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

type PromptContext struct {
	Workspace        string
	Mode             string
	AllowNetwork     bool
	Protocol         string
	ModelName        string
	Profiles         []string // concise "id (name: model)" entries for run_subagent
	TrustProject     bool
	HasProjectConfig bool
	IgnoredUntrusted []string
	MCPWarnings      []string
	DeferredBuiltins []string
	DeferredMCPCount int
}

const stableGuidance = `## Tool & Engineering Discipline
- **Read before edit**: Always inspect target files with read_file before calling edit_file or apply_patch. Check the [lines X-Y of Z | truncated] header when reading long files; use start/end or tail for large logs.
- **Prefer dedicated tools**: Use glob to locate files, search (ripgrep, with outputMode="files_with_matches" when scanning broadly) for text lookup, lsp (diagnostics/definition/references when a language server is available) for symbol checks, read_file for reading, and edit_file/apply_patch for edits. Reserve shell for builds, tests, git operations, and pipelines.
- **Batch independent reads**: Issue multiple read-only calls (read_file, search, glob, git_diff, read-only run_subagent) in the same turn so they execute in parallel.
- **Edit precision**: Make the smallest clean change matching surrounding style and naming. Prefer apply_patch for coordinated multi-hunk or multi-file changes (supports JSON files[] or Codex unified diff patch text, plus file renames).
- **Truncated outputs**: Oversized outputs show head+tail and may reference @spill/<id>.log; call read_file on that @spill/ path if you need omitted lines.
- **Persistent terminals**: Use start_terminal/read_terminal/write_terminal/close_terminal for dev servers or interactive CLIs. Close sessions when finished.
- **Subagent delegation**: Use run_subagent (explore/review run concurrently in read-only mode; task can use isolation="worktree" for parallel edits) to isolate large codebase scans or independent subtasks. For background subagents or follow-ups via send_subagent_message, call wait_subagent to collect their results.
- **Planning & clarification**: For multi-step tasks (3+ distinct steps), maintain progress with todo. When requirements are genuinely ambiguous with meaningful trade-offs, ask concise choices via ask_user instead of guessing.
- **Memory & skills**: Use read_skill when a skill matches the task. Use memory and session_search to recall or persist durable cross-session conventions; never store secrets in memory.
- **Verification**: Run the relevant build/test/lint checks after editing. Report exact command results honestly; do not claim tests passed without running them.`

func modelFamilyHint(protocol, modelName string) string {
	m := strings.ToLower(strings.TrimSpace(modelName))
	switch {
	case strings.Contains(m, "deepseek"):
		return "Emit strictly valid single-object JSON for every tool call (no prose or markdown inside arguments). Copy `old` text verbatim from `read_file` when editing, batch independent read-only calls together in one turn, keep tool calls minimal, and verify once with `shell` before answering."
	case strings.Contains(m, "gemini"):
		return "Issue parallel read-only tool calls when inspecting multiple files; keep patches small and verify with targeted commands before reporting completion."
	case protocol == "responses" || strings.Contains(m, "gpt-5") || strings.Contains(m, "codex"):
		return "Prefer concise, direct updates. For multi-file edits, apply_patch accepts either `patch` (unified `*** Begin Patch` format) or structured `files`."
	case protocol == "anthropic" || strings.Contains(m, "claude"):
		return "Think concisely before acting; emit parallel read-only tool calls together when exploring unrelated files."
	default:
		return "Keep tool arguments strictly valid JSON matching each tool schema; keep changes minimal and verify with shell."
	}
}

func gitSnapshot(ctx context.Context, dir string) string {
	gctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	runGit := func(args ...string) string {
		cmd := exec.CommandContext(gctx, "git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	branch := runGit("rev-parse", "--abbrev-ref", "HEAD")
	if branch == "" {
		return "Git: not a git repository"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Git branch: %s", branch)
	if st := runGit("status", "--short", "--", "."); st != "" {
		lines := strings.Split(st, "\n")
		if len(lines) > 12 {
			lines = append(lines[:12], fmt.Sprintf("... (%d more modified files)", len(lines)-12))
		}
		fmt.Fprintf(&b, "\nGit status:\n%s", strings.Join(lines, "\n"))
	} else {
		b.WriteString(" (clean)")
	}
	if logOut := runGit("log", "-n", "5", "--oneline"); logOut != "" {
		fmt.Fprintf(&b, "\nRecent commits:\n%s", logOut)
	}
	return b.String()
}

// BuildSystemInstructions constructs a cache-friendly prompt with stable rules first
// followed by per-run environment metadata (date truncated to YYYY-MM-DD for prompt caching).
func BuildSystemInstructions(ctx context.Context, pc PromptContext) string {
	var parts []string
	parts = append(parts, stableGuidance+"\n- "+modelFamilyHint(pc.Protocol, pc.ModelName))

	var env strings.Builder
	env.WriteString("## Runtime Environment\n")
	fmt.Fprintf(&env, "- Date: %s\n", time.Now().Format("2006-01-02"))
	fmt.Fprintf(&env, "- OS/Arch: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&env, "- Workspace: %s\n", pc.Workspace)
	modeDesc := pc.Mode
	switch pc.Mode {
	case "read-only":
		modeDesc = "read-only (Plan Mode — inspect and propose a clear plan; write tools are blocked and shell filesystem writes are kernel-denied)"
	case "workspace-write":
		modeDesc = "workspace-write (writes restricted to workspace, /tmp, and build caches; .git/.cobo writes and credential reads denied by OS sandbox)"
	case "full-access":
		modeDesc = "full-access (OS sandbox disabled; exercise extra caution with destructive commands)"
	}
	fmt.Fprintf(&env, "- Execution mode: %s\n", modeDesc)
	fmt.Fprintf(&env, "- Outbound shell network: %v\n", pc.AllowNetwork)
	if pc.ModelName != "" {
		fmt.Fprintf(&env, "- Active model: %s (%s)\n", pc.ModelName, pc.Protocol)
	}
	if len(pc.Profiles) > 0 {
		fmt.Fprintf(&env, "- Available model profiles (for run_subagent profileId): %s\n", strings.Join(pc.Profiles, "; "))
	}
	if pc.HasProjectConfig && !pc.TrustProject {
		env.WriteString("- Workspace trust: UNTRUSTED — project .cobo/mcp.json, .mcp.json, .cobo/extensions, and privileged .cobo/config.json fields were skipped. Tell the user to run `/trust allow` if needed.\n")
	}
	if len(pc.IgnoredUntrusted) > 0 {
		fmt.Fprintf(&env, "- Ignored untrusted config fields: %s\n", strings.Join(pc.IgnoredUntrusted, ", "))
	}
	if len(pc.DeferredBuiltins) > 0 {
		fmt.Fprintf(&env, "- Deferred built-in tools (call search_tools to activate full schemas): %s\n", strings.Join(pc.DeferredBuiltins, ", "))
	}
	if pc.DeferredMCPCount > 0 {
		fmt.Fprintf(&env, "- Deferred MCP tools: %d additional MCP tools are registered; call search_tools(query=...) to discover and activate relevant ones.\n", pc.DeferredMCPCount)
	}
	if len(pc.MCPWarnings) > 0 {
		fmt.Fprintf(&env, "- Degraded MCP servers (skipped due to connection errors): %s\n", strings.Join(pc.MCPWarnings, "; "))
	}
	if gs := gitSnapshot(ctx, pc.Workspace); gs != "" {
		env.WriteString(gs)
		env.WriteByte('\n')
	}
	parts = append(parts, strings.TrimRight(env.String(), "\n"))
	return strings.Join(parts, "\n\n")
}
