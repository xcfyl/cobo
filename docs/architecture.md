# Architecture

Cobo separates the long-lived **durable agent daemon** (`cobod`) from its **stateless clients** (`cobo` TUI, `cobo exec` headless CLI, or any OpenAPI client). Closing a terminal window never terminates an in-flight run, and reconnecting replays the exact event stream from the last cursor.

---

## High-Level Runtime Flow

```mermaid
flowchart TB
    subgraph Clients
        TUI["cobo TUI\n(internal/cobotui + pkg/tui)"]
        CLI["cobo CLI\n(exec / run / config / mcp / trigger)"]
    end

    subgraph Daemon ["cobod (Local Authenticated Daemon)"]
        API["internal/httpapi\nJSON REST + Cursor SSE"]
        APP["internal/app\nSession · Run · Model · Trust · Triggers"]
        LOOP["internal/agent\nDurable Loop · Compaction · Doom-Loop Guard"]
        DB[("internal/adapters/sqlite\nPure-Go SQLite WAL + FTS5")]
    end

    subgraph Execution ["Adapters"]
        PROV["provider\nChat Completions · Responses · Anthropic\nDeclarative Compat Registry"]
        WS["workspace\nSeatbelt · Bubblewrap · PTY · Patch · Git Undo"]
        MCP["mcpclient\nPooled stdio & Streamable HTTP + PKCE OAuth"]
        EXT["skill · extension · lsp · memory · web"]
    end

    TUI --> API
    CLI --> API
    API --> APP
    APP --> LOOP
    APP --> DB
    LOOP --> PROV
    LOOP --> WS
    LOOP --> MCP
    LOOP --> EXT
```

---

## Core Design Invariants

### 1. Durable Transactional Loop (`internal/agent`)
- Every assistant reply, tool start (`Begin`), tool completion (`Finish`), approval pause (`Await`), and compaction checkpoint is persisted transactionally into SQLite (`modernc.org/sqlite`, WAL mode).
- Tools declare a side-effect class (`ReadOnly`, `Writes`, `External`), allowing safe recovery after an abrupt `SIGKILL` without blindly repeating non-idempotent side effects.
- Waiting for user approval or `ask_user` input immediately releases the worker slot and persists state across daemon restarts.

### 2. Multi-Tier Context Compaction
- **Micro-compaction**: Lazily compacts verbose tool outputs while preserving byte-identical cached prefixes so provider prompt caching stays hot.
- **Work-ledger & structured summary compaction**: Extracts a durable work ledger (verified edits, open errors, active todos, live mode) when approaching context window limits, with automatic overflow retry and recovery.

### 3. Single-Source-of-Truth Protocol (`protocol/openapi.json`)
- `internal/protocolgen` reflects directly on Cobo's Go HTTP handlers and domain structs to emit [`protocol/openapi.json`](../protocol/openapi.json).
- CI enforces `make proto-check` so the HTTP/SSE schema never drifts from implementation.
- Event replay parity is verified against [`protocol/fixtures/session_events.json`](../protocol/fixtures/session_events.json).

### 4. Standalone Pure-Go TUI Engine (`pkg/tui`)
- `pkg/tui` is an independent Go module (`github.com/xcfyl/cobo/pkg/tui`) with a strict 4-layer DAG verified by [`pkg/tui/arch_test.go`](../pkg/tui/arch_test.go):
  - **Layer 0** (`color`, `hitgrid`, `anim`, `text`, `input`, `term`, `buffer`, `render`, `image`): Zero-allocation SoA framebuffer, damage bitsets, shortest-SGR diff renderer, DEC `?2026`/`?2027`/`?2048`/`?2031` terminal protocols.
  - **Layer 1** (`state`, `i18n`, `theme`, `layout`, `scene`, `ui`): Glitch-free reactive `Signal[T]` runtime, retained tree, overlays, popovers, focus scopes.
  - **Layer 2** (`syntax`, `diffview`, `markdown`, `edit`, `selection`, `toolrender`, `widget`): 20-language lexers, Patience+Myers diff, streaming Markdown AST, gap-buffer editor, virtualized lists.
  - **Layer 3** (`agentkit`, `gallery`, `testkit`, facade `tui`): Domain-agnostic Coding Agent UI kit, Storybook gallery, and headless SVG/text test harness.

---

## Package Layout

| Path | Responsibility |
| --- | --- |
| `cmd/cobod` | Local-first background daemon binary (`CGO_ENABLED=0`) |
| `cmd/cobo` | Unified interactive TUI + headless CLI client (`exec`, `run`, `config`, `mcp`, `reload`, `trigger`) |
| `cmd/cobo-eval` | Offline reliability & 24-task coding benchmark runner |
| `cmd/cobo-tui` | Standalone offline TUI preview & `pkg/tui` Storybook gallery |
| `cmd/proto-gen` | OpenAPI 3.1 schema generator and drift checker |
| `internal/agent` | Pure agent execution loop, toolset, hooks, compaction, doom-loop protection |
| `internal/app` | Sessions, concurrent job workers, live mode state, budgets, triggers, trust |
| `internal/config` | Layered JSONC configuration loader and untrusted-project sanitizer |
| `internal/httpapi` | Authenticated local HTTP API and cursor-resumable SSE streams |
| `internal/cobotui` | Cobo's Chronicle Tape TUI wired to `cobod` over HTTP/SSE |
| `internal/adapters/*` | Pluggable implementations: `provider`, `workspace`, `localtool`, `sqlite`, `mcpclient`, `skill`, `extension`, `lsp`, `memory`, `web`, `credentials` |
| `pkg/tui` | Standalone reusable pure-Go TUI engine and `agentkit` |
