# Configuration

Cobo stores global state and configuration in **`~/.cobo/`** (overridable via `--home` or `$COBO_HOME`). Configuration uses **JSONC** (`config.json` with `//`, `/* */` comments, and trailing commas).

---

## Precedence (Lowest to Highest)

```text
Built-in defaults
  < ~/.cobo/config.json                (global user settings)
  < <repo>/.cobo/config.json           (project settings — gated by workspace trust)
  < <repo>/.cobo/config.local.json     (local gitignored overrides — gated by workspace trust)
  < COBO_* environment variables
  < CLI flags
```

### Managing Config from the CLI

```sh
cobo config path                                    # Print effective config file paths
cobo config list                                    # Inspect merged configuration
cobo config get mode                                # Query one key
cobo config set reasoningEffort high                # Update project/global setting
cobo config set web.search.provider tavily --global # Configure global web search
cobo config validate                                # Validate JSONC syntax and schema
cobo config edit                                    # Open config in $EDITOR
```

---

## Model Providers & Protocols

Configure providers interactively inside the TUI via **`/model add`** (or **`/model`** → `n`), or manage them through the HTTP API. API keys are persisted atomically in **`~/.cobo/credentials.json`** (`0600` file permissions inside `0700` directory), never inside project repositories.

Supported wire protocols:

| Protocol | Compatible Backends | Highlights |
| --- | --- | --- |
| `chat-completions` | OpenAI-compatible APIs, DeepSeek, MiniMax, Qwen, Moonshot/Kimi, Ollama, vLLM | Declarative compatibility registry, reasoning-stream isolation, leaked DSML recovery, prompt cache accounting |
| `responses` | OpenAI Responses API | Native reasoning effort, prompt cache keys, structured tool streaming |
| `anthropic` | Anthropic Messages API | Prompt caching breakpoints, extended thinking, multimodal tool images |

### Reasoning Effort & Role Overrides

- Adjust reasoning depth per session with **`/effort [inherit|off|low|medium|high|max]`** (or press `g` in the picker / set `reasoningEffort` in `config.json` for global default).
- Override effort per subagent role via `roleReasoning` (defaults to `explore: "off"` so fast read-only exploration never wastes reasoning tokens).

---

## Runtime Guardrails & Cost Controls

| Key | Default | Description |
| --- | --- | --- |
| `mode` | `"workspace-write"` | Default session execution mode (`read-only`, `workspace-write`, `full-access`) |
| `autoStartDaemon` | `true` | Automatically spawn `cobod` when `cobo` cannot reach a running daemon |
| `doomLoopThreshold` | `3` | Halt or nudge identical stagnant tool loops and consecutive tool failures |
| `maxRunCostUSD` | `0` (unlimited) | Server-enforced hard USD cap per run (also `--max-budget-usd` in `cobo exec`) |
| `maxDailyCostUSD` | `0` (unlimited) | Server-enforced hard USD cap across all runs per UTC day |
| `deferBuiltinTools` | `false` | Defer low-frequency built-in tools behind on-demand `search_tools` |
| `snapshot` | `true` | Enable automatic per-turn Git rewind checkpoints (set `false` in local scope to disable) |
| `sandbox.allowNetwork` | `false` | Permit outbound network access inside sandboxed shell commands |
| `sandbox.extraReadDirs` | `[]` | Additional read-only directories exposed to sandboxed tools and `read_file` (also manageable via `/add-dir`) |
| `sandbox.writablePaths` | `[]` | Additional writable paths in `workspace-write` mode (also manageable via `/add-dir <path> --write`) |
| `web.search` | disabled | Enable `web_search` via `tavily`, `brave`, `exa`, `firecrawl`, or `searxng` |

---

## Running `cobod` as a Background Daemon

### Homebrew (macOS / Linux)

```sh
brew services start cobo
```

### macOS LaunchAgent (Source Builds)

```sh
make install-agent     # Install LaunchAgent (local.cobo.agent, data dir ~/.cobo)
make uninstall-agent   # Remove LaunchAgent while preserving ~/.cobo data
```

After rebuilding from source, restart the LaunchAgent cleanly once active runs finish:

```sh
launchctl kill SIGTERM gui/$(id -u)/local.cobo.agent
```
