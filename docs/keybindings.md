# Keybindings & Slash Commands

Cobo's Chronicle Tape TUI is keyboard-first with full mouse support (click to expand tools/thoughts, hover/select to copy, drag-and-drop image paths or reference `@image.png` directly in your prompt).

---

## Global Shortcuts

| Key | Action |
| --- | --- |
| `Ctrl+P` | Open Command Palette (includes Language, Workspace trust, Search, Logs) |
| `Ctrl+O` | Models & providers (`/model`) |
| `Shift+Tab` | Cycle permission mode (`read-only` → `workspace-write` → `full-access`) |
| `Ctrl+R` | Toggle thinking / reasoning blocks and exploration details |
| `Ctrl+L` | Inspect full tool output & `@spill/` logs |
| `Ctrl+D` | Open Git Diff viewer (adaptive split / unified) |
| `Ctrl+B` | Toggle Session Status overview (`/status`) |
| `Ctrl+F` | Search messages and tool outputs in current session |
| `Ctrl+T` | Live theme preview (`g` toggles transparent glass) |
| `Tab` | Toggle Steer mode (`»`) while a run is active |
| `↑` / `↓` | Browse persistent input history |
| `Ctrl+J` or `\` + `Enter` | Insert newline in composer |
| `Home` / `End` | Jump to top / bottom of transcript |
| `?` | Toggle Help & mouse capture switch |
| `Esc` × 2 | Cancel active run |
| `Ctrl+C` | Layered guard: copy selection → close overlay → clear draft → double-press to exit |

---

## Leader Chords (`Ctrl+X` followed by key)

| Chord | Action |
| --- | --- |
| `Ctrl+X p` | Open Command Palette |
| `Ctrl+X s` | Switch, create, rename, or archive sessions (`/sessions`) |
| `Ctrl+X a` | Inspect delegated agents, live logs, and roles (`/agents`) |
| `Ctrl+X b` | Toggle Session Status overview (`/status`) |
| `Ctrl+X d` | Open Git Diff inspector (`/diff`) |
| `Ctrl+X f` | Search within current session |
| `Ctrl+X l` | Inspect full tool output logs |
| `Ctrl+X r` | Toggle thinking & details |
| `Ctrl+X o` | Expand / collapse all tool groups |
| `Ctrl+X u` | Expand / collapse inline Todo strip |
| `Ctrl+X w` | Withdraw latest queued follow-up input |
| `Ctrl+X y` | Copy latest assistant response (`/copy`) |
| `Ctrl+X m` | Cycle permission mode |
| `Ctrl+X t` | Theme picker (`/theme`) |
| `Ctrl+X e` | Edit prompt draft in external `$EDITOR` (`/editor`) |
| `Ctrl+X c` | Clear staged image attachments |
| `Ctrl+X k` | Cancel active run |
| `Ctrl+X q` | Exit TUI (leaves `cobod` running) |

---

## Composer Prefixes & Escapes

- **`/command`** — Run any canonical slash command below, direct `/<skill-name>`, `/mcp:<server>:<prompt>`, or loaded extension command. Unrecognized `/...` inputs are blocked with a spelling suggestion instead of leaking silently to the LLM.
- **`//...`** — Escape a literal leading `/` when sending normal text to the agent.
- **`@path`** — Autocomplete workspace files; referencing local PNG / JPEG / WebP / GIF files (`@screenshot.png`) auto-attaches them as multimodal images on submit.
- **`!<shell command>`** — Run a quick local shell command in the current workspace and inspect output in a viewer overlay.

---

## Slash Commands (37 Canonical Commands, Zero Aliases)

### Session & Timeline

| Command | Description |
| --- | --- |
| `/new [title]` | Create a new independent session in the current workspace and switch to it |
| `/clear` | Clear the active context window in-place (preserves session, model, permission, effort, goal, and Git worktree) |
| `/sessions [query]` | Browse, filter, switch, create, rename (`r`), or archive sessions |
| `/rename [title]` | Rename the current session title |
| `/compact [focus]` | Summarize conversation history to free context space with an optional focus instruction |
| `/fork [turn] [--worktree] [--branch name]` | Fork conversation from latest or any historical turn, optionally into an isolated Git worktree |
| `/rewind [run-id]` | Interactive rewind for workspace files (`f`), conversation history (`c`), or both (`Enter`), restoring prompt into draft |
| `/copy [code [N]]` | Copy the latest assistant reply or the Nth most recent fenced code block |
| `/export [path]` | Export the current active conversation as Markdown to a file or clipboard |

### Model & Workflow

| Command | Description |
| --- | --- |
| `/model [query \| add [preset]]` | Switch model profile, filter profiles by keyword, or add/configure a provider preset |
| `/effort [off\|low\|medium\|high\|max]` | Set reasoning effort for this session (or press `g` in picker to save global default) |
| `/plan [task]` | Toggle read-only Plan mode, or enter read-only Plan mode and submit a planning task |
| `/goal [objective \| clear]` | Set, inspect, edit, continue, or clear a persistent session goal (supports `--verify <cmd>`) |
| `/review [target]` | Run a structured read-only code review on uncommitted changes or a specified diff/branch |
| `/init` | Analyze the repository and generate or update `AGENTS.md` |
| `/btw <question>` | Ask an ephemeral, zero-tool side question using current context without mutating conversation history |

### Permission, Sandbox & Workspace

| Command | Description |
| --- | --- |
| `/permission [read\|write\|full]` | Switch sandbox permission mode immediately (`p` jumps to `/config policy` tool rules) |
| `/add-dir [path] [--write]` | Inspect, mount, or remove extra readable (`extraReadDirs`) or writable (`writablePaths`) sandbox directories |
| `/diff [file]` | Inspect working tree Git diff in adaptive split or unified view |
| `/worktree [status\|new\|switch\|merge\|cleanup]` | Inspect, create, switch, merge, or clean up isolated Git worktrees |

### Memory, Ecosystem & Automation

| Command | Description |
| --- | --- |
| `/memory` | Inspect `MEMORY.md` and project instructions (`AGENTS.md`/`CLAUDE.md`), open in `$EDITOR`, or append memory notes |
| `/skills [query]` | Browse discovered cross-ecosystem `SKILL.md` skills and trigger them directly (`/<skill>` or `/skill:<name>`) |
| `/mcp` | Inspect MCP server health & tool counts, toggle servers (`Space`/`Enter`), or run browser PKCE OAuth (`l`) |
| `/agents` | Inspect delegated subagents, stream live logs, send steering messages, and toggle available roles (`r`) |
| `/extensions` | Inspect loaded local extensions, custom tools, commands, and lifecycle hooks |
| `/triggers` | Create (`n`), toggle (`Space`), delete (`x`), and run zero-token preflight (`Enter`) on Cron triggers |

### Observability, Diagnostics & System

| Command | Description |
| --- | --- |
| `/status` | Unified session overview: model, permission, effort, active goal, context, cost, todos, diff, checkpoints, agents, MCP, daemon |
| `/context` | Token breakdown across system prompt, instructions, memory, goal, built-in tools, MCP tools, history, and free budget |
| `/cost` | Session token & prompt-cache savings report plus today's UTC spend vs `maxRunCostUSD` / `maxDailyCostUSD` limits |
| `/doctor` | One-shot environment diagnostics for daemon, OS sandbox, provider, MCP, ripgrep, LSP servers, and workspace trust |
| `/daemon` | Inspect `cobod` version, PID, health, logs, and perform graceful restart |
| `/reload` | Hot-reload config, skills, extensions, custom agent roles, and idle MCP connections |
| `/config [filter]` | Interactive layered JSONC configuration workbench (e.g. `/config policy`, `/config cost`) |
| `/theme` | Live-preview 6 optical themes and toggle transparent glass backdrop (`g`) |
| `/editor` | Edit the current prompt draft in `$EDITOR` |
| `/help` | Show keyboard shortcuts, mouse-capture toggle, and quick reference |
| `/exit` | Exit the TUI while keeping `cobod` and active runs alive |
