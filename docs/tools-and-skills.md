# Tools, Skills, MCP & Extensions

Cobo provides a curated first-tier toolset designed for high first-attempt success rates, low token overhead, and cross-ecosystem compatibility.

---

## Built-In Tools

| Category | Tools | Key Capabilities |
| --- | --- | --- |
| **Inspection** | `read_file`, `glob`, `search`, `list_files`, `git_diff`, `lsp` | `LINE\|CONTENT` slices, `tail`, `@spill/<callId>.log` reading, multimodal image reads, ripgrep + built-in fallback, on-demand pure-Go LSP (`diagnostics`, `definition`, `references`, `hover`, `documentSymbol`, `workspaceSymbol`) |
| **Editing** | `edit_file`, `write_file`, `apply_patch` | Stale-read verification, 3-tier exact/whitespace/indent unique matching, multi-hunk JSON `files[]` & Codex unified diff patches, atomic rename/create/delete |
| **Execution** | `shell`, `start_terminal`, `read_terminal`, `write_terminal`, `close_terminal` | Sandboxed pipes/redirects, `cwd` support, head+tail truncation with full `@spill` log capture, persistent native PTY sessions |
| **Delegation** | `run_subagent`, `send_subagent_message`, `wait_subagent` | Parallel read-only `explore`/`review` subagents, `isolation="worktree"` parallel edits, `background=true` async runs, custom `.cobo/agents/*.md` & `.claude/agents/*.md` roles |
| **Knowledge & Web** | `memory`, `session_search`, `web_fetch`, `web_search` | Transparent Markdown `MEMORY.md`, SQLite FTS5 BM25 + CJK session search, SSRF-hardened `web_fetch`, pluggable `web_search` |
| **Workflow** | `todo`, `ask_user`, `read_skill`, `skill_manage`, `search_tools` | Live todo tracking, multi-question interactive cards, skill management (`requireApproval` by default), automatic deferred tool activation when >20 MCP tools are connected |

---

## Project Instructions (`AGENTS.md` / `CLAUDE.md`)

Cobo automatically discovers and budget-injects instruction files from both global and project roots:
- Filenames: `AGENTS.override.md`, `AGENTS.md`, `CLAUDE.md`, `CLAUDE.local.md`
- Global roots: `~/.cobo/`, `~/.agents/`, `~/.claude/`, `~/.codex/`
- Supports `@relative/path` file imports, path-scoped `rules/*.md` conditions, and lazy subdirectory instruction loading.

---

## Cross-Ecosystem Skills (`SKILL.md`)

Cobo scans project and global skill directories across ecosystems:
- `.cobo/skills/`, `.agents/skills/`, `.claude/skills/`, `.codex/skills/` (symlinks supported)
- Full YAML frontmatter support: `allowed-tools`, `disable-model-invocation`, `user-invocable`, `argument-hint`, `context: fork`, `model`.
- Browse discovered skills with **`/skills [query]`** and invoke directly in the TUI with **`/<name> [arguments]`** (or explicit `/skill:<name> [arguments]` if a built-in command uses the same name; expands `$ARGUMENTS`).

---

## MCP (Model Context Protocol)

Configure servers globally in `~/.cobo/config.json` or per-project in `.cobo/mcp.json` / `.mcp.json` (requires workspace trust):
- **Daemon-scoped warm pool**: Reuses live connections across runs with strict per-sandbox-mode isolation (`read-only` vs `workspace-write` never share a stdio process).
- **Transports**: Sandboxed `stdio` and `Streamable HTTP` with browser PKCE OAuth, token refresh, `list_changed` hot refresh, MCP resources, and prompts.
- **Deferred discovery**: Automatically switches to on-demand `search_tools` when more than 20 MCP tools are connected.

```sh
cobo mcp list
cobo mcp health
cobo mcp login <server>
```

---

## Local Extensions & Lifecycle Hooks

Trusted workspaces and `~/.cobo/extensions/` can ship lightweight local extensions (see [`examples/extensions/`](../examples/extensions)):
- Register custom tools, custom slash commands, and sandboxed lifecycle hooks:
  - `beforeToolCall` (fail-closed by default; supports `updatedArgs` rewriting)
  - `afterToolCall` (supports `additionalContext` injection)
  - `contextTransform` (non-destructive per-turn prompt/message transforms)
  - `stop` (up to 2 continuation intercepts)
  - `userPromptSubmit` & `sessionStart`
- Hot-reload configuration, skills, extensions, and roles without restarting `cobod` via **`/reload`** or `cobo reload`.

---

## Scheduled Triggers (Zero-Token Preflight)

Run recurring background checks that only spend LLM tokens when a local preflight command detects work:

```sh
cobo trigger add \
  --name watch-ci \
  --schedule '*/10 * * * *' \
  --preflight 'git status -s' \
  --prompt 'Inspect uncommitted changes: {{output}}'

cobo trigger list
cobo trigger run <trigger-id>
```

Inspect and manage triggers interactively in the TUI with **`/triggers`**.
