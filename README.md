<div align="center">

# Cobo

**A local-first, durable coding agent & zero-flicker pure-Go terminal workbench.**

Single static binary (`CGO_ENABLED=0`) · Durable SQLite daemon (`cobod`) · OS-level Seatbelt & Bubblewrap sandbox · Sub-microsecond optical TUI engine

**English** · [简体中文](README.zh-CN.md)

[![CI](https://github.com/xcfyl/cobo/actions/workflows/ci.yml/badge.svg)](https://github.com/xcfyl/cobo/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/xcfyl/cobo?color=4ade9a)](https://github.com/xcfyl/cobo/releases/latest)
[![Go Version](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Platform](https://img.shields.io/badge/Platform-macOS%20%7C%20Linux-555555)](#install)

<br/>

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/cobo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/cobo-light.svg">
  <img alt="Cobo Chronicle Tape Terminal UI — Phosphor Moss & Paper Draft themes" src="docs/assets/cobo-dark.svg" width="100%">
</picture>

</div>

---

## Why Cobo?

Most terminal coding agents are short-lived scripts coupled to your terminal session, runtime dependencies, or a single model vendor. Cobo is engineered from first principles around five invariants:

| Pillar | What Cobo Ships |
| --- | --- |
| **Durable Local Daemon** | `cobod` holds sessions, runs, approvals, undo checkpoints, and FTS5 search in transactional pure-Go SQLite (`modernc.org/sqlite`). Close your terminal mid-task, reopen later, and resume seamlessly from cursor-replayed SSE events. |
| **OS-Level Sandbox + Live `/permission`** | Every shell command, PTY terminal, LSP, extension hook, and local stdio MCP runs inside **macOS Seatbelt** or **Linux Bubblewrap** (`read-only`, `workspace-write`, `full-access`). Switch permission modes live mid-run with `Shift+Tab` or `/permission full`. |
| **Zero-Flicker Optical TUI (`pkg/tui`)** | Built on our standalone pure-Go retained TUI engine: SoA framebuffer, `0.29 µs` / `0 alloc` diffing, DEC `?2026` sync output, 6 calibrated dark/light/glass themes, adaptive split/unified syntax diffs, and zero scroll jitter. |
| **Model-Agnostic & Cross-Ecosystem** | Native streaming for **OpenAI Chat Completions**, **OpenAI Responses**, and **Anthropic Messages** with a declarative provider compatibility registry. Reads `AGENTS.md`, `CLAUDE.md`, `.claude`/`.codex`/`.agents` Skills, MCP (stdio + Streamable HTTP + PKCE OAuth), and local extensions. |
| **Verifiable Reliability** | Ships with an automated `cobo-eval` gate: **8/8** offline crash/compaction/sandbox reliability scenarios and **24/24** deterministic coding benchmarks — all runnable locally with zero API keys. |

---

## Install

### Homebrew (macOS & Linux)

```sh
brew install xcfyl/tap/cobo
cobo
```

Optional background daemon managed by Homebrew:

```sh
brew upgrade cobo
brew services start cobo
```

### Go Install (Go 1.26+)

```sh
go install github.com/xcfyl/cobo/cmd/cobod@latest
go install github.com/xcfyl/cobo/cmd/cobo@latest
cobo
```

### Build from Source

```sh
git clone https://github.com/xcfyl/cobo.git
cd cobo
make build          # Pure-Go CGO_ENABLED=0 binaries -> ./build/{cobo,cobod,cobo-eval,cobo-tui}
./build/cobo        # Auto-starts cobod on first launch; run /model add to configure a provider
```

> **Requirements**: macOS or Linux. Building from source requires **Go 1.26+** (`CGO_ENABLED=0`, no C compiler needed). Linux restricted sandbox modes require [Bubblewrap](https://github.com/containers/bubblewrap) (`bwrap`) with unprivileged user namespaces.

---

## Try It in 10 Seconds (No API Key Required)

```sh
# 1. Explore the Chronicle Tape TUI & 6 optical themes offline
./build/cobo-tui --demo

# 2. Launch the interactive pkg/tui Storybook component gallery (press t: theme, g: glass, F12: DevTools)
./build/cobo-tui --gallery

# 3. Run the end-to-end reconnectable daemon demo (requires Node.js 22+)
make demo
```

---

## Headless CLI & Scheduled Automation

Use `cobo` interactively in your terminal or non-interactively in scripts, CI pipelines, and cron triggers:

```sh
# One-shot autonomous task with structured JSON output and hard cost cap
cobo exec --workspace . --auto-approve --trust "Fix failing tests and summarize changes"
cobo exec --output-schema ./schema.json --max-budget-usd 0.50 --image ./bug.png --json "Analyze screenshot"

# Continue an existing session
cobo run --session last "Add edge-case unit tests"

# Zero-token preflight scheduled trigger (only wakes the LLM when preflight outputs changes)
cobo trigger add --name watch-ci --schedule '*/10 * * * *' --preflight 'git status -s' --prompt 'Review changes: {{output}}'

# Layered JSONC configuration CLI
cobo config set reasoningEffort high
cobo config set web.search.provider tavily --global
```

---

## Architecture

```mermaid
flowchart LR
    TUI["cobo TUI\n(pkg/tui Chronicle Tape)"] --> API["cobod Local HTTP + Cursor SSE API\n(OpenAPI 3.1 Single Source of Truth)"]
    CLI["cobo Headless CLI\n(exec / run / trigger / config)"] --> API
    API --> APP["Application Layer\n(Sessions · Workers · Trust · Budgets · Triggers)"]
    APP --> LOOP["Agent Loop\n(Durable Journal · Compaction · Doom-Loop Guard)"]
    APP --> DB[("Pure-Go SQLite WAL\nState · Events · Approvals · Undo · FTS5")]
    LOOP --> PROV["Multi-Protocol Providers\n(Chat Completions · Responses · Anthropic)"]
    LOOP --> TOOLS["Sandboxed Toolchain\n(Seatbelt / bwrap · PTY · LSP · MCP Pool · Skills · Worktrees)"]
```

See [docs/architecture.md](docs/architecture.md) for transactional crash recovery, protocol generation, and package boundaries.

---

## Standalone Pure-Go TUI Engine (`pkg/tui`)

Cobo's terminal UI engine lives in its own zero-CGO Go submodule ([`github.com/xcfyl/cobo/pkg/tui`](pkg/tui/README.md)) with only 3 external dependencies (`rivo/uniseg`, `golang.org/x/sys`, `golang.org/x/term`), enforcing strict architectural isolation via [`arch_test.go`](pkg/tui/arch_test.go).

<div align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/cobo-gallery-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="docs/assets/cobo-gallery-light.svg">
  <img alt="pkg/tui Standalone Component Gallery" src="docs/assets/cobo-gallery-dark.svg" width="100%">
</picture>
</div>

| Benchmark (Apple M1 Pro, `CGO_ENABLED=0`) | Latency | Allocations |
| --- | ---: | ---: |
| `BenchmarkDiff200x60SwapSingleRow` | **0.29 µs/op** (`292 ns`) | `0 B/op · 0 allocs` |
| `BenchmarkDiff200x60SteadySingleSpinner` | **0.30 µs/op** (`299 ns`) | `0 B/op · 0 allocs` |
| `BenchmarkVirtualList100K` (variable heights) | **32.9 ns/op** | `0 B/op · 0 allocs` |
| `BenchmarkMarkdown100TurnsCached` | **13.6 µs/op** | `0 B/op · 0 allocs` |
| `BenchmarkStreaming500Turns` (1,001 blocks, 120×40) | **0.17 ms/frame** | `36 KB · 175 allocs` |
| `BenchmarkDiff10KLines` (Myers + Patience) | **1.10–1.25 ms/op** | `2.1–2.6 MB` |

Read [`pkg/tui/README.md`](pkg/tui/README.md) for quickstart snippets and [`pkg/tui/DESIGN.md`](pkg/tui/DESIGN.md) for the Chronicle Tape design charter.

---

## Verification & Benchmarks

Every pull request is gated on macOS and Linux CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)):

```sh
make build         # Pure-Go CGO_ENABLED=0 build (cobod, cobo, cobo-eval, cobo-tui)
make test          # Full race detector test suite across repo + pkg/tui
make eval-offline  # 8/8 deterministic reliability suite (crash recovery, compaction, sandbox, undo)
make eval-bench    # 24/24 coding benchmark suite (bugfix, refactor, debugging, multi-hunk patch)
make proto-check   # Verify protocol/openapi.json matches Go definitions
make bench-tui     # Run pkg/tui microbenchmarks
```

---

## Documentation

| Guide | Description |
| --- | --- |
| [Architecture](docs/architecture.md) | Daemon lifecycle, durable transactional loop, SSE cursor replay, and package layering |
| [Configuration](docs/configuration.md) | Layered JSONC `~/.cobo/config.json`, `cobo config`, providers, reasoning effort, and cost budgets |
| [Sandbox & Security](docs/sandbox-security.md) | macOS Seatbelt & Linux Bubblewrap policies, live `/permission` switching, trust gating, and `/rewind` checkpoints |
| [Tools, Skills, MCP & Extensions](docs/tools-and-skills.md) | Built-in tools, `AGENTS.md`/`CLAUDE.md`, cross-ecosystem Skills, MCP OAuth pool, hooks, subagents, and triggers |
| [Keybindings & Slash Commands](docs/keybindings.md) | Complete TUI keyboard shortcuts, leader chords, and slash commands |
| [`pkg/tui` Engine Guide](pkg/tui/README.md) | Using Cobo's pure-Go retained TUI engine & `agentkit` standalone |
| [`pkg/tui` Design Charter](pkg/tui/DESIGN.md) | Chronicle Tape visual grammar, luminance planes, and layout geometry |

---

## Contributing & License

Contributions, bug reports, and ideas are welcome! Please read [CONTRIBUTING.md](CONTRIBUTING.md) before opening a pull request, and [SECURITY.md](SECURITY.md) for reporting vulnerabilities.

Released under the [MIT License](LICENSE).
