# Chronicle Tape — Design System & Aesthetic Charter (`pkg/tui`)

> *A terminal interface should feel like a Leica rangefinder or an architectural drafting table — calm, optically precise, quiet until it moves, and unmistakable at a glance.*

This charter codifies the visual grammar, spatial geometry, material elevation, and interaction laws of `pkg/tui`. Both human contributors and AI agents extending `pkg/tui` or applications built on it (such as `cobo-tui`) must treat these rules as binding contracts.

---

## 1. The Seven Iron Laws

1. **Surface Elevation Over Wireframes**
   Never wrap regions in four-sided ASCII cages (`┌──┐`). Separate surfaces through micro-stepped luminance planes (`Canvas → Recess → Plane → Float`) paired with a single left semantic rail (`┃` or `▎`) that signals focus, state, or intent.

2. **Single Focal Pulse**
   At most one element on screen animates rhythmically at a time (typically the active tool `●` or status LED). Never pulse labels, titles, or multiple simultaneous indicators; typography remains steady so live agency stands out effortlessly.

3. **Single-Axis Vertical Spine**
   Every block in the conversation stage aligns along one shared geometric spine (`StageGrid`), using cohesive single-cell geometric marks (never generic tree triangles `▸`/`▾`):
   - `┃` `01` — User turn anchor (elevated `Plane` band + bold primary text)
   - `◇` / `◈` — Subtle thought anchor (`◇ Thought · 2.4s`) & collapsed/expanded exploration groups
   - `▪` / `▫` — Standalone action milestones (file edits, shell commands, subagent runs)
   - `✕` — Unresolved error (stays open with diagnostic echo)
   - `●` — Active in-flight work (single breathing accent dot)
   - `◆` — Assistant response anchor (`BrandMid` mark on line 0 of prose)

4. **Dark / Light / Glass Parity**
   Every surface, shadow, scrim, rail, and highlight must be verified across `Phosphor Moss` (dark), `Paper Draft` (light), and `Transparent` (glass). Never stack opaque or dark scrim rings that create muddy halos on light themes (`t.Light`).

5. **Zero Machine Leakage**
   Never expose raw internal UUIDs (`call_41aa...`, `run 712b...`), raw database sequence numbers (`seq 4`), raw snake_case enum tokens (`allow_once`), raw UTC timestamps, or mixed-locale status strings in user-facing surfaces.

6. **Right-Budget Reservation**
   Metadata suffixes (`· 14 lines · 230ms`, `· failed`), keyboard shortcut names, and right-aligned tags always reserve width first; only variable middle payloads (long paths, long shell scripts, prose previews) truncate with `…`.

7. **Zero Silent Loss & Zero Height Jump (Content-First Overflow Discipline)**
   Single-line truncation (`…`) is acceptable only on intentionally collapsed overview rows — never as an information dead-end, and never paired with a conditional bottom strip that bounces modal height on `↑`/`↓`:
   - **Floating Selection Lists & Popovers** (`SelectList`, `CommandPalette`, `listDialog`, `findDialog`, `subagentsOverlay`, `CompletionPopover`, `OpenListDialog`, `HelpModal`, `textViewerOverlay`) expand to exact content width up to the 102-col Swiss stage ceiling; any item that still exceeds one row wraps cleanly onto continuation lines (or switches to full-width stacked rows on narrow viewports) so **every item is readable in full with zero `…` and zero modal height jitter** while navigating.
   - **Decision & Expanded Surfaces** (`ApprovalDock` commands/reasons, `QuestionWizard` questions/options, expanded `TodoStrip`, error `Toast`s, `Form` errors/subtitles, `ThemePicker` descriptions) wrap across multiple lines so users never approve a truncated command or answer a half-visible question.
   - **Single-Line Inputs** (`Form`, search wells, inline notes) use cursor-following horizontal viewports (`text.VisibleWindow`) with subtle `‹`/`›` cues so typed text never disappears off the right edge.

---

## 2. Hybrid Gallery Stage Geometry (`StageGrid`)

Layout proportions come from a single source of truth (`agentkit.ComputeTapeGrid`):

| Viewport Width | Stage Behavior | Diff Card Geometry | Margins |
|---|---|---|---|
| **Narrow** (`< 64` cols) | Full-bleed compact stage | Unified inline diff + horizontal pan | `PadX = 1`, `SpineOff = 0`, `TextOff = 2` |
| **Standard** (`64–108` cols) | Full width minus crisp side margins | Adaptive Auto Unified/Split (`102`-col flush) + horizontal pan | `PadX = 3`, `SpineOff = 3`, `TextOff = 5` |
| **Wide** (`> 108` cols) | **Centered Swiss editorial stage** (`max 102` cols) for TopBar, Welcome, Prose, Timeline, Diff Card, Toasts, and Composer Dock | **Strictly flush `102`-col Swiss silhouette** (zero horizontal belly bulge; Scheme A auto Unified for long lines, auto Split for short lines, 1-click mode pill + sticky-gutter horizontal swipe) | Symmetrical horizontal breathing margins |

Every top-level band (`TopBar`, `WelcomeView`, `TranscriptView`, `ComposerDock`, `StatusFooter`, `ApprovalDock`, `QuestionWizard`, `Toast`) reads its horizontal anchors from `StageGrid` so left and right edges stay locked into one crisp architectural column.

---

## 3. Material Planes & Color Discipline

Themes define four quiet luminance surfaces plus one disciplined signal accent:

- `Canvas` — Deepest stage behind the reading flow (`color.None` in transparent glass mode)
- `Recess` — Subtle recessed well for morphed docks (`ApprovalDock`, `QuestionWizard`)
- `Plane` — Elevated anchor surface for user turn bands, frameless code wells, and the Composer Cockpit
- `Float` — Distinctly lifted surface for floating modals, popovers, semantic notices, and toasts (enforced minimum luminance lift above `Plane` in `theme_test.go` so floating chrome never melts into underlying `Plane` cards)
- `BrandTop → BrandMid → BrandDeep` — 3-stop vertical brand gradient reserved for the Welcome geometric wordmark and editorial response anchors
- `Accent` / `Info` / `Success` / `Warning` / `Danger` — Dedicated 4-signal semantic palette (`Info` never collides with `Success`) reserved strictly for focus rails, active agency, notifications, approvals, and semantic diffs

All built-in themes are enforced by `pkg/tui/theme/theme_test.go` for WCAG contrast floors, surface luminance separation, and complete 3-stop brand gradients.

---

## 4. Core Component Contracts

### Open-Source Layer Boundaries (`pkg/tui`)
- **`pkg/tui/widget`** — Domain-agnostic visual primitives reusable by *any* Go TUI application:
  - `PaintDialogFrame` & `PaintDialogFooter`: seamless 45° top-left specular rounded bezel (`╭─╮ / │ │ / ╰─╯`), sub-cell feathered drop shadow (`▀`/`▄` half-block elevation with 2-stage penumbra), single uniform backdrop scrim (zero rectangular double-scrim halos), and intact bottom border with an interior recessed keycap footer bar (`PaintKeyHints`).
  - `DrawRailSurface`: frameless elevated surface plane (`bg`) paired with a 1-cell left semantic light rail (`┃`).
  - `SelectList`: precision 1/4-width `▎` active indicator bar on tinted `Selected` plane, clean separated palette swatches (`● ● ●` / framed pill without row-to-row dark collisions), and CJK-safe column alignment.
  - `DrawBrandMark` / `MeasureBrandMark`: 3-row architectural half-block (`▀▄█`) geometric wordmark rendered with the theme's 3-stop vertical gradient (`BrandTop → BrandMid → BrandDeep`) for any short ASCII brand name.
  - `DrawFineMeter`: optical hairline meter (`━` over `─`).
  - `DiffCard` & `DiffView` (`pkg/tui/widget/diffcard.go`, `devviews.go`, backed by `pkg/tui/diffview`): reusable two-tone architectural diff component shared across inline transcripts, approval previews, `/diff` inspector, and gallery — featuring anti-confetti word-diff suppression on rewritten prose/comments, Scheme A content-adaptive Unified/Split selection with 1-click header mode pill, and 60fps sticky-gutter horizontal panning (`MouseWheelLeft/Right`, `Shift+Wheel`, `←/→`) with `◂ / ▸` chevrons and Vernier pan bar.
  - `VirtualList`: Fenwick-tree virtualized list with zero-idle-tick auto-fade `'▕'` overlay scrollbar, `ScrollProgress()`, coordinate-aware `VirtualItemClickAtHandler`, and `VirtualItemHorizontalWheelHandler`.
- **`pkg/tui/agentkit`** — Coding-agent orchestration built purely on `widget` primitives: `StageGrid` (`ComputeTapeGrid`), `Shell` with unified morphing docks (`ComposerCockpit` + `OpticalFooter` / `ApprovalDock` / `QuestionWizard`), `WelcomeView`, `TranscriptView`, and `CompletionPopover`.
- **Application layer (e.g. `internal/cobotui`)** — Domain wiring, daemon client, localized copy, and session overlays consuming `pkg/tui` contracts without leaking raw IDs or hardcoded coordinates.

### Composer Cockpit & Optical Telemetry Footer
- **Cockpit**: Frameless elevated `Plane` surface spanning `StageW` with a left semantic light rail (`┃`): `Accent` in standard chat, `Warning` amber (+ `SHELL` tag) when input begins with `!`, `AccentSoft` (+ `STEER` tag) in `Tab` steer mode, and `Rail` when unfocused.
- **Optical Footer**: Single `Canvas` line anchored below the cockpit so the input never feels sliced off at `y = H - 1`. Left shows steady model/mode beside a single breathing LED; center shows the fine hairline context meter (`━━━───── 17%`) or morphs cleanly into `↓ Jump to bottom · End` when scrolled up; right shows 2 context-sensitive micro-hints.

### Auto-Fade Overlay Scrollbar (`▕`)
- Completely invisible when resting at the bottom (`AtBottom()`) so idle reading has zero edge noise.
- Fades in smoothly via `PushOpacity` when scrolled or hovered, using the slender right-aligned `'▕'` glyph with 1-row top/bottom clearance and capped thumb proportion.

### Unified Floating Dialogs & Popovers (Optical Precision Craft)
- All modals share `widget.PaintDialogFrame`: **continuous rounded bezel (`╭ ╮ ╰ ╯`)** with 45° directional specular rim lighting (subtle brighter top/left bevel, softer right/bottom edge — zero broken `┃─` corners), **feathered sub-cell drop shadow** (`DrawDropShadow` with 2-stage right penumbra, `▄` top-right onset, and `▀` half-row bottom elevation), and a single unified scene scrim (never double-scrimmed rectangular cutouts).
- Footer hints sit inside an interior 1-row recessed footer band (`PaintDialogFooter`) above the intact `╰───╯` bottom rule using two-tone keycap typography (bright keys + muted action labels) — never chopping holes into the bottom border.
- Search inputs inside modals sit in a subtly recessed well (`Recess`) with a crisp `▎` left bar; list selection rows use a precision `▎` indicator bar rather than coarse `>` arrows; theme swatches render as cleanly spaced color tokens rather than colliding solid black columns.
- Every overlay that accepts text input implements `scene.CursorOwner` backed by `edit.Buffer` so OS CJK IME candidate windows anchor accurately to the hardware cursor.
- Toasts render at `y = 1` flush to the `102`-col editorial right edge with feathered drop shadow (`DrawDropShadow`), semantically tinted `Float` surface glaze, distinct per-tone icons (`◇` Info / `✓` OK / `▲` Warn / `✕` Error), and keyed in-place replacement (`ShowToastKey`) so async workflows (`reload`, `probe`, `oauth`, `preflight`) transition cleanly inside a single bar instead of stacking duplicates.

---

## 5. Provable Zero-Flicker & Extreme Performance Architecture

A terminal interface must **never flicker under any condition** — not during high-speed token streaming, not during rapid trackpad scrolling, not during window drag-resizing, and not during overlay open/close. `pkg/tui` enforces **five binding physical invariants** plus observable DevTools probes:

1. **Atomic Frame Boundaries (`?2026` Always-On for Modern Terminals)**
   - Known modern terminals (`iTerm.app`, Ghostty, WezTerm, Kitty, Alacritty, Foot, VS Code, Warp, Windows Terminal) enable DEC Mode 2026 (`CSI ? 2026 h` ... `CSI ? 2026 l`) directly from environment capability detection so a single startup probe timeout can never silently degrade into unsynchronized raw writes. Only explicit dumb/legacy terminals (`TERM=dumb`, `linux`) omit `?2026`.
   - Out-of-band terminal control sequences (such as `OSC 2` window title updates) are queued into the renderer and emitted **inside the exact same synchronized frame write**, achieving **zero out-of-band PTY writes** during rendering.

2. **Idempotent Hardware Cursor (Zero Cursor Thrashing)**
   - `DECSCUSR` (`CSI Ps SP q`) is emitted **strictly when the cursor style actually changes** (or on the first frame), never repeatedly on steady-state frames.
   - When `SyncOutput2026` is active and the hardware cursor remains visible across consecutive frames, the renderer omits redundant `\x1b[?25l` / `\x1b[?25h` toggles so terminal GPU cursor layers and OS CJK IME candidate windows remain completely undisturbed.

3. **Zero PTY Floods & Strict Input/Animation Coalescing**
   - Full-screen alpha-fade scrim animations are forbidden (rewriting full-viewport truecolor RGB at 60 FPS floods the small macOS PTY buffer). Overlays open crisply in a single frame.
   - Keyboard text input flushes with zero added latency; burst mouse wheel / drag / SSE background updates strictly coalesce inside `minFrameInterval` (`16ms` / 60 FPS ceiling) so rapid trackpad momentum scrolling collapses into a single net repaint.
   - Idle and waiting-for-approval states perform **0 ticks and emit 0 bytes**. Active phosphor LED breathing (`widget.PulseColor`) is quantized into calm discrete steps (`~200ms`) so tickable widgets only invalidate when the rendered RGB actually advances, and **auto-quiets to static reduced-motion LEDs** on legacy/non-`?2026` terminals (`Apple_Terminal`, unconfirmed SSH/tmux) to avoid timer-driven `?25l` cursor dimming.
   - `render.DiffRenderer` applies VT100 `EL` (`\x1b[K`, BCE-aware) trailing-blank compression and VT102 `DECSTBM` (`\x1b[t;br`) + `DL`/`IL` (`\x1b[nM`/`\x1b[nL`) hardware scroll-region shifting so scrolling and full-screen transitions shrink into a single PTY read chunk even on terminals without `?2026` and over high-latency SSH.

4. **O(Changed) Double-Buffered Pipeline & Resize Mutual Exclusion**
   - `scene.App` drives `ui.Runtime.PaintDamaged` + `render.DiffRenderer.RenderSwap` for steady-state partial frames (O(dirty region) clearing, layout culling, and pointer swap instead of full-buffer clear & copy), preserving full 2-frame double-buffer invariants (`curDamage ∪ prevDamage`).
   - When DEC Mode `2048` (`InBandResize2048`) is active, duplicate asynchronous `SIGWINCH` resizes are suppressed so window drag-resizing never suffers double-resize jitter.
   - Session state separates content revisions (`ContentVersion`) from telemetry/usage updates (`MetaVersion`), and `TranscriptView.SyncBlocks` reconciles every update in `O(changed log N)` via structural prefix-diffing, sparse in-place `UpdateBlock`, and `VirtualList` viewport scrollback anchor locking (`CaptureScrollAnchor` / `RestoreScrollAnchor`) — never rebuilding unchanged prefixes, dropping hover state, or shifting scrollback under the reader.
   - **Universal Zero-Jump Layout Invariants**:
     1. **Causal Tool State Monotonicity**: Fresh tool calls arriving on `message.added` before `tool.pending`/`tool.started` start immediately in `pending` (and `run_subagent` initializes directly as `BlockSubagentTree`), preventing 1-frame `completed → running → completed` morph bounces (such as premature `BlockDiff` expansion/collapse).
     2. **Persistent Monotonic Tail Heartbeat**: One fixed 2-row in-flow pulse (`● Thinking…`) stays permanently mounted at the timeline tail across ALL active tool types (`Read`, `Search`, `List`, `Edit`, `Shell`, `MCP`, `Subagent`) until prose begins streaming or the run terminates, eliminating `-2 / +2` unmount/remount vertical seesaws while enforcing the Single Focal Pulse Law (running tools/subagents above use calm steady `Accent` markers).
     3. **Monotonic Live Surface & Preview Well**: Silent running commands stay on `Canvas` until live stdout arrives (zero 15ms `Plane`↔`Canvas` flash), and `TranscriptView.previewHighWater` keeps streaming preview boxes monotonically non-shrinking (`0 → 1 → 2 → 3`) during execution.
     4. **Zero Spurious Strip Invalidation**: `TodoStrip.SetItems` / `QueueStrip.SetItems` short-circuit identical slices without triggering `DirtyLayout`, and transcript-owned runs suppress transient `TodoStrip` fallback pulses between final prose commit and `run.completed`.

5. **Observable Zero-Flicker Verification (`F12 DevTools`)**
   - The integrated `F12` DevTools HUD reports `SYNC2026`, `CUR_RST` (steady-state cursor style/visibility resets — must stay `0`), `OOB_WR` (out-of-band writes — must stay `0`), `FULL` (non-resize full repaints — must stay `0`), `MAX_B`, and rolling frame latency (`µs`).

---

## 6. First-Principles Single-Stage Chronicle (Agent Interaction Model)

> *Grounded in primary-source synthesis of Claude Code (tool-contract dual representation & read/search grouping), OpenCode (zero-shift 1-line thinking, flicker-free status labels & uncluttered planar craft), and Codex (3.5s status hysteresis & concrete exploration transparency).*

1. **Single Chronological Stage & Persistent Tail Heartbeat (Zero Spatial Split, Zero Bounce)**
   - **In-Place Growth**: Active exploration, shell commands, and edits grow and settle **in place at the tail of the single transcript timeline** — never extracted into a separate bottom card separated by 20 lines of empty void.
   - **Persistent Monotonic 1-Line Live Pulse**: Throughout an active run (until prose streams or the run settles), one fixed-height 2-row heartbeat (`● Thinking…` / `● Compacting context…` / `● Retrying (attempt N)…`) stays permanently mounted at the tail of the timeline across every tool type — never unmounting/remounting `-2 / +2` rows between consecutive commands or reads, and falling back above the Composer only on an empty Welcome screen. Underlying protocol states (`requesting` and `thinking`) merge into one human state (`Thinking…`) — **never exposing API jargon (`Waiting for first token`) or flickering raw CoT fragments (`│ Let`)**.
   - **Persistent Drawers Only**: Multi-row recessed bottom docks are reserved strictly for persistent/interruptive surfaces: **Todo checklist**, **Approval card**, and **Question wizard**.

2. **Swiss Telemetry Grid & Unified Aperture Plate (Explicit Fold/Group Contract)**
   - **Original Cobo Visual Language (Zero Borrowed `⎿` Log Chrome)**:
     - Every transcript work item locks onto a 3-column Swiss architectural grid aligned to `ComputeTapeGrid` (`SpineOff=3, TextOff=5, MaxEditorialFrameW=102`):
       1. **Left Semantic Verb Column** (fixed optical width: 10 cols EN `Explored` / `Shell` / `Read` / `Search` / `Edit`, 6 cols ZH `勘察` / `命令` / `读取` / `搜索` / `修改`)
       2. **Center Object Column** (concrete filenames, cleaned commands, intent descriptions)
       3. **Right Tabular Telemetry Column** (flush-right to `FrameW`: plain-word `thinking` / `思考` signifier whenever the step carries attached reasoning, metrics/diff stats `+N -M`, and duration `38ms`)
     - **Two-Tier Architectural Plate Unity (Zero Visual Schism Across Cards)**:
       - **Quiet 1-line milestones** (`◇ Read`, `◇ Explored`, `◇ Thought`, `◇ Shell  N earlier commands`, silent 0-output commands) float cleanly on bare `Canvas` so the timeline stays airy.
       - **Every multi-line card** (`Edit`/`Create`/`apply_patch` Diff Card, `Shell` with output or live preview, `Subagent` batch, expanded `Todo` checklist, `Queue` strip, and expanded Aperture Inspection Plates) shares the **exact same full-width `stageX..stageRight` Two-Tone Architectural Plate**: `Plane` row-0 header + left `┃` semantic rail at `stageX`, and `Recess` interior + left `│` hairline at `stageX` with content aligned to `textX`. Expanding any card never shifts its left edge horizontally.
       - Semantic polarity stays disciplined across plates: `Edit` uses `Accent`, passing verification uses `Success`, explicit failure (`isFailed` or piped `FAIL` / `Error Trace:` / `panic:`) uses `Danger`, neutral shell output uses calm `Rail`. Internal engine steering notes (`[note] ...`) are stripped from human-facing telemetry wells.
   - **Explicit, Unambiguous Fold & Grouping Rules**:
     - **Thinking (Dual-Channel Causal Aperture — Zero Zebra Fatigue, True Cause → Effect)**:
       - Live thinking (no prose yet): 1 persistent in-flow pulse `● Thinking…` (+1 Canvas breathing row above Composer; zero raw CoT leaks).
       - Before Assistant Prose: independent 1-line `◇ Thought` (with right-aligned duration when ≥ 0.5s), clickable in-place.
       - Before Tool / Exploration / Diff: collapsed by default so `1 step = 1 row` (zero `thought → tool` alternation fatigue), explicitly tagged with a clickable `thinking` / `思考` indicator in the right telemetry column, and strictly scoped per step (never bleeding unrelated `todo` thoughts across steps).
         - **Click card body/header** → expands **ONLY** the action itself (full wrapped command + wrapped output / 80-line Diff / step list), keeping output 100% pure and never pushed down by thinking prose.
         - **Click the `thinking` tag** (or open eyebrow) → unfolds an airy **Causal Thinking Eyebrow** (`│ ◇ Thinking` + lines on bare `Canvas` directly **ABOVE** the card, its `│` rail flowing seamlessly into the card's `┃` rail — true Cause → Effect geometry!) while illuminating the ` thinking ` pill.
         - **`Ctrl+R`** toggles global X-Ray across every block's Causal Thinking Eyebrow without forcibly expanding tool output wells.
     - **Typed Read-Only Exploration (`read_file`, `grep`, `glob`, `list_files`, `git_diff`, `web_search`, `web_fetch`, `lsp`)**:
       - 1 consecutive call → standalone 1-line `◇ Read <path>`.
       - ≥ 2 consecutive calls → 1 calm, monotonic `◇ Explored <top 2 targets>` row with right-aligned `read X · search Y · 17ms` — never flashing `◇`↔`●` or `Explored`↔`Exploring`, never swapping targets mid-flight, and never unmounting the bottom `● Thinking…` heartbeat during fast 5–15ms reads/searches/edits (zero vertical bounce, zero strobe).
     - **Shell Commands (`shell` / `bash` / `run_command`)**:
       - 1–3 consecutive non-failing commands → each stands alone (preferring model `description`, otherwise stripping leading `cd <dir> &&` / `cd <dir>;`). Silent running commands stay calm on `Canvas` until live stdout arrives; commands with preview or settled output render inside the unified full-width Two-Tone Plate (`Plane` header + `┃` semantic rail, `Recess` interior + `│` hairline, right-aligned `+N lines` with 3-col breathing gap; `[note] ...` harness lines stripped).
       - **Lossless Expanded Command / Target Inspection**: Expanding any tool card whose header truncated a long command, multi-line heredoc, or long non-shell target (or used a `description` headline) reveals the complete wrapped payload inside the recessed Aperture body (`$ ` prompt + aligned continuation/heredoc lines up to 20 rows with right-aligned `+N lines` overflow, separated from output by a subtle `─` hairline) so no expanded card ever hides its command behind `…`.
       - ≥ 4 consecutive non-failing commands → earlier `N - 2` fold into `◇ Shell  N earlier commands`, always keeping the latest 2 (and any running command) visible; expanding the fold wraps overlong commands up to 4 lines cleanly.
     - **Edits, Patches, Creations & Unresolved Failures**: Never folded into exploration; `edit_file`, `write_file`, and `apply_patch` (single-file and multi-file, preserving real file line numbers when unified diff output is complete) render via the shared `widget.DiffCard` strictly flush to the `102`-col Swiss silhouette (Scheme A: auto Unified when changed lines exceed a split half-pane so 95% of code reads completely untruncated, auto Split for short lines, clickable `unified`/`split` header pill, sticky-gutter horizontal panning via trackpad swipe or `Shift+Wheel`, anti-confetti word-diff guard, 16 rows default, click body expands to 80 rows + `Thinking` rationale); unresolved failures stay open with red `✕`.

3. **International-First Bilingual Craft (`en` Default ↔ `zh` Live Switch)**
   - Default locale is clean, idiomatic English (`en-US`); users switch live between English and Simplified Chinese (`zh-CN`) via `/config` (`ui.language`) or Command Palette (`Ctrl+P` → Language), persisted in `~/.cobo/config.json` and overridable via `COBO_LANG`.
   - Zero machine-translated engineering jargon in either language.

4. **Attention Respect, Safety & Direct Manipulation**
   - **Attention Lock**: Manually expanded blocks stay open as turns settle; **unresolved failures never auto-collapse**.
   - **Approval Anti-Misfire Guard**: Newly mounted `ApprovalDock` and `QuestionWizard` docks ignore premature buffered confirmation keys during an initial `250ms` safety grace window.
   - **In-TUI Drag Selection & Logical Copy**: Left-button dragging inside `TranscriptView` highlights cells directly and copies logical lines on release (joining `Buffer.RowWrapped` soft-wrapped rows cleanly via native clipboard + `OSC 52`).

---

## 7. Visual & Performance Verification Workflow

Before shipping any TUI change, verify automated invariants, performance benchmarks, and rendered frames across the visual matrix:
1. Run `go test ./...` (including zero-flicker renderer invariants, `PaintDamaged`/`RenderSwap` equivalence, shell semantic classification, beat distillation, approval grace guard, drag selection, and `pkg/tui/theme` contrast contracts).
2. Run `go test -bench=. -benchmem ./pkg/tui/... ./internal/cobotui/...` to confirm 0-alloc steady-state diffing and sub-50µs incremental tail updates.
3. Inspect rendered frames across **dark (`Phosphor Moss`) + light (`Paper Draft`)** and **wide (`156×34`) + standard (`116×30`) + narrow (`62×24`)** via `cobo-tui --dump --svg` and interactive PTY verification.
