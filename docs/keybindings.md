# Keybindings & Slash Commands

Cobo's Chronicle Tape TUI is keyboard-first with full mouse support (click to expand tools/thoughts, hover/select to copy, drag-and-drop image paths to `/attach`).

---

## Global Shortcuts

| Key | Action |
| --- | --- |
| `Ctrl+P` | Open Command Palette |
| `Ctrl+O` | Quick-switch model profile |
| `Shift+Tab` | Cycle execution mode (`read-only` → `workspace-write` → `full-access`) |
| `Ctrl+R` | Toggle thinking / reasoning blocks |
| `Ctrl+L` | Inspect full tool output & `@spill/` logs |
| `Ctrl+D` | Open Git Diff viewer (adaptive split / unified) |
| `Ctrl+B` | Toggle Session Inspector (context, cost, todos, changes, MCP) |
| `Ctrl+F` | Search within current session (`/find`) |
| `Ctrl+T` | Live theme preview (`g` toggles transparent glass) |
| `Tab` | Toggle Steer mode while a run is active |
| `↑` / `↓` | Browse persistent input history |
| `Ctrl+J` or `\` + `Enter` | Insert newline in composer |
| `Home` / `End` | Jump to top / bottom of transcript |
| `?` | Toggle Help & mouse capture switch |
| `Ctrl+C` | Layered guard: copy selection → close overlay → clear draft → double-press to exit |

---

## Leader Chords (`Ctrl+X` followed by key)

| Chord | Action |
| --- | --- |
| `Ctrl+X p` | Open Command Palette |
| `Ctrl+X s` | Switch or create session |
| `Ctrl+X a` | Inspect active & recent subagents |
| `Ctrl+X u` | Expand / collapse inline Todo strip |
| `Ctrl+X w` | Withdraw queued follow-up input |
| `Ctrl+X y` | Copy latest assistant response to clipboard |
| `Ctrl+X o` | Expand / collapse all tool cards |
| `Ctrl+X m` | Cycle execution mode |
| `Ctrl+X e` | Edit prompt in external `$EDITOR` |
| `Ctrl+X c` | Clear staged image attachments |
| `Ctrl+X k` | Cancel active run |
| `Ctrl+X q` | Quit TUI (leaves `cobod` running) |

---

## Slash Commands

| Command | Description |
| --- | --- |
| `/setup` | Interactive provider & API key onboarding wizard |
| `/model` | Switch active model profile for the session |
| `/mode [read\|write\|full]` | Switch execution mode immediately (opens picker if omitted) |
| `/think [off\|low\|medium\|high\|max]` | Set reasoning effort level |
| `/policy` | View and edit tool approval / deny rules |
| `/trust` | Review or approve workspace trust hash pin |
| `/diff` | Inspect workspace Git diff |
| `/undo [run-id]` | Restore a previous per-turn Git checkpoint |
| `/fork [seq] [--worktree]` | Fork conversation at a checkpoint (optionally into a Git worktree) |
| `/worktree` | Merge or clean up the current Git worktree |
| `/compact [focus]` | Manually compact conversation context with optional focus note |
| `/steer <instruction>` | Steer an active run, skipping remaining tool calls |
| `/agents` | View subagent tree and background results |
| `/triggers` | View and manage scheduled triggers |
| `/mcp` | Inspect MCP server health, tools, and OAuth status |
| `/extensions` | Inspect loaded extensions and hooks |
| `/skill:<name> [args]` | Expand and run a discovered `SKILL.md` |
| `/reload` | Hot-reload config, skills, extensions, and custom roles |
| `/config` | Inspect layered effective configuration |
| `/attach <path>` | Attach a local image or screenshot |
| `/logs` | Inspect full spilled tool logs |
| `/find <query>` | Search messages in the current session |
| `/copy` | Copy the latest assistant reply |
| `/theme` | Switch color theme or transparent glass |
| `/lang` | Switch UI language (English / 简体中文) |
| `/init` | Analyze the repository and generate `AGENTS.md` |
| `/info` | Toggle session overview inspector |
| `/help` | Show keyboard shortcuts and commands |
| `/quit` (`/q`) | Exit TUI |
