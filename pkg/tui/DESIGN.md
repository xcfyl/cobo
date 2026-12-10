# Chronicle Tape — Design System & Aesthetic Charter (`pkg/tui`)

> *A terminal interface should feel like a Leica rangefinder or an architectural drafting table — calm, optically precise, quiet until it moves, and unmistakable at a glance.*

This charter codifies the visual grammar, spatial geometry, material elevation, and interaction laws of `pkg/tui`. Both human contributors and AI agents extending `pkg/tui` or applications built on it (such as `cobo-tui`) must treat these rules as binding contracts.

---

## 1. The Six Iron Laws

1. **Surface Elevation Over Wireframes (明度平面律)**
   Never wrap regions in four-sided ASCII cages (`┌──┐`). Separate surfaces through micro-stepped luminance planes (`Canvas → Recess → Plane → Float`) paired with a single left semantic rail (`┃` or `▎`) that signals focus, state, or intent.

2. **Single Focal Pulse (一屏一光点律)**
   At most one element on screen animates rhythmically at a time (typically the active tool `●` or status LED). Never pulse labels, titles, or multiple simultaneous indicators; typography remains steady so live agency stands out effortlessly.

3. **Single-Axis Vertical Spine (单轴秩序律)**
   Every block in the conversation stage aligns along one shared geometric spine (`StageGrid`):
   - `01 ›` — User turn anchor (elevated `Plane` band + bold primary text)
   - `▸` — Collapsed reasoning & completed tool trail (quiet `TextMuted` / `TextSecondary`)
   - `●` — Active in-flight work (single breathing accent dot + `├─ └─` rail tree)
   - `◆` — Assistant response anchor (`BrandMid` mark on line 0 of prose)

4. **Dark / Light / Glass Parity (暗/亮/透三态等权律)**
   Every surface, shadow, scrim, rail, and highlight must be verified across `Phosphor Moss` (dark), `Paper Draft` (light), and `Transparent` (glass). Never stack opaque or dark scrim rings that create muddy halos on light themes (`t.Light`).

5. **Zero Machine Leakage (零机器字段律)**
   Never expose raw internal UUIDs (`call_41aa...`, `run 712b...`), raw database sequence numbers (`seq 4`), raw snake_case enum tokens (`allow_once`), raw UTC timestamps, or mixed-locale status strings in user-facing surfaces.

6. **Right-Budget Reservation (关键信息不被截断律)**
   Metadata suffixes (`· 14 行 · 230ms`, `· 失败`), keyboard shortcut names, and right-aligned tags always reserve width first; only variable middle payloads (long paths, long shell scripts, prose previews) truncate with `…`.

---

## 2. Hybrid Gallery Stage Geometry (`StageGrid`)

Layout proportions come from a single source of truth (`agentkit.ComputeTapeGrid`):

| Viewport Width | Stage Behavior | Diff Breakout | Margins |
|---|---|---|---|
| **Narrow** (`< 64` cols) | Full-bleed compact stage | Unified inline diff | `PadX = 1`, `SpineOff = 0`, `TextOff = 2` |
| **Standard** (`64–120` cols) | Full width minus crisp side margins | Split diff when `>= 60` inner cols | `PadX = 3`, `SpineOff = 3`, `TextOff = 6` |
| **Wide** (`> 120` cols) | **Centered editorial gallery stage** (`max 114` cols) for TopBar, Welcome, Prose, Timeline, and Composer Dock | **Breakout centered split diff** (up to `144` cols) | Symmetrical horizontal breathing margins |

Every top-level band (`TopBar`, `WelcomeView`, `TranscriptView`, `ComposerDock`, `StatusFooter`, `ApprovalDock`, `QuestionWizard`, `Toast`) reads its horizontal anchors from `StageGrid` so left and right edges stay locked into one crisp architectural column.

---

## 3. Material Planes & Color Discipline

Themes define four quiet luminance surfaces plus one disciplined signal accent:

- `Canvas` — Deepest stage behind the reading flow (`color.None` in transparent glass mode)
- `Recess` — Subtle recessed well for morphed docks (`ApprovalDock`, `QuestionWizard`)
- `Plane` — Elevated anchor surface for user turn bands, frameless code wells, and the Composer Cockpit
- `Float` — Elevated surface for floating modals, popovers, and toasts
- `BrandTop → BrandMid → BrandDeep` — 3-stop vertical brand gradient reserved for the Welcome geometric wordmark and editorial response anchors
- `Accent` / `Warning` / `Danger` / `Success` — Reserved strictly for focus rails, active agency, shell/steer mode cues, approvals, and semantic diffs

All built-in themes are enforced by `pkg/tui/theme/theme_test.go` for WCAG contrast floors, surface luminance separation, and complete 3-stop brand gradients.

---

## 4. Core Component Contracts

### Open-Source Layer Boundaries (`pkg/tui`)
- **`pkg/tui/widget`** — Domain-agnostic visual primitives reusable by *any* Go TUI application:
  - `PaintDialogFrame`: dark / light / glass-aware floating modal frame (left accent rail, crisp `Rail` closing edges, light-aware subtle shadow without muddy double-scrim rings).
  - `DrawRailSurface`: frameless elevated surface plane (`bg`) paired with a 1-cell left semantic light rail (`┃`).
  - `DrawBrandMark` / `MeasureBrandMark`: 3-row architectural half-block (`▀▄█`) geometric wordmark rendered with the theme's 3-stop vertical gradient (`BrandTop → BrandMid → BrandDeep`) for any short ASCII brand name.
  - `DrawFineMeter`: optical hairline meter (`━` over `─`).
  - `VirtualList`: Fenwick-tree virtualized list with zero-idle-tick auto-fade `'▕'` overlay scrollbar and `ScrollProgress()`.
- **`pkg/tui/agentkit`** — Coding-agent orchestration built purely on `widget` primitives: `StageGrid` (`ComputeTapeGrid`), `Shell` with unified morphing docks (`ComposerCockpit` + `OpticalFooter` / `ApprovalDock` / `QuestionWizard`), `WelcomeView`, `TranscriptView`, and `CompletionPopover`.
- **Application layer (e.g. `internal/cobotui`)** — Domain wiring, daemon client, localized copy, and session overlays consuming `pkg/tui` contracts without leaking raw IDs or hardcoded coordinates.

### Composer Cockpit & Optical Telemetry Footer
- **Cockpit**: Frameless elevated `Plane` surface spanning `StageW` with a left semantic light rail (`┃`): `Accent` in standard chat, `Warning` amber (+ `SHELL` tag) when input begins with `!`, `AccentSoft` (+ `转向` tag) in `Tab` steer mode, and `Rail` when unfocused.
- **Optical Footer**: Single `Canvas` line anchored below the cockpit so the input never feels sliced off at `y = H - 1`. Left shows steady model/mode beside a single breathing LED; center shows the fine hairline context meter (`━━━───── 17%`) or morphs cleanly into `↓ 回到底部 · End` when scrolled up; right shows 2 context-sensitive micro-hints.

### Auto-Fade Overlay Scrollbar (`▕`)
- Completely invisible when resting at the bottom (`AtBottom()`) so idle reading has zero edge noise.
- Fades in smoothly via `PushOpacity` when scrolled or hovered, using the slender right-aligned `'▕'` glyph with 1-row top/bottom clearance and capped thumb proportion.

### Unified Floating Dialogs & Popovers
- All modals share `widget.PaintDialogFrame`: left `Accent` rail, crisp `Rail` closing edges, light-theme-aware subtle drop shadow (no double-scrim muddy frame on light themes), header counter (`N 项`) separated from row shortcut tags, dynamic column widths measured across visible items (CJK-safe), and an embedded bottom hint bar.
- Every overlay that accepts text input implements `scene.CursorOwner` backed by `edit.Buffer` so OS CJK IME candidate windows anchor accurately to the hardware cursor.
- Toasts render at `y = 2` aligned to the stage right edge, never overlapping the `TopBar` header or divider.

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
   - Session state separates content revisions (`ContentVersion`) from telemetry/usage updates (`MetaVersion`), and high-frequency streaming/tool preview updates mutate the tail in `O(log N)` without rebuilding earlier transcript rows.

5. **Observable Zero-Flicker Verification (`F12 DevTools`)**
   - The integrated `F12` DevTools HUD reports `SYNC2026`, `CUR_RST` (steady-state cursor style/visibility resets — must stay `0`), `OOB_WR` (out-of-band writes — must stay `0`), `FULL` (non-resize full repaints — must stay `0`), `MAX_B`, and rolling frame latency (`µs`).

---

## 6. Living Workbench × Distilled Chronicle (Agent Interaction Model)

> *While an agent is working, humans need a calm live instrument panel; once a step settles, humans need an editorial chronicle — never raw machine traces fossilized 1:1 in the conversation stream.*

1. **Living Workbench (Hot State, Merged with Todo)**
   - In-flight thinking, first-token waits, retries, active tool execution, and active `Todo` progress converge into **one steady focal stage** anchored directly above the Composer Cockpit — eliminating stacked multi-strip height thrashing.
   - When an active `Todo` exists, its title serves directly as the authentic chapter headline (zero hallucinated copy) alongside a slender hairline gauge and shared-grammar micro-counters (`读 3 · 搜 2 · 跑 2 · 18s`).
   - Below the header, at most 1–2 live rows stream either the latest rolling reasoning sentence or the active tool command and tail preview.

2. **Distilled Chronicle (Cool State, Zero-Guesswork Evidence Pyramid & Original Geometric Spine)**
   - **Signature Geometric Spine** (strictly single-cell Unicode geometry, zero generic tree triangles): `┃` User Turn card · `◇` / `◈` Distilled WorkBeat (settled / X-Ray opened) · `▪` / `▫` Tier-3 Milestone (edit / standalone command) · `✕` Unresolved Failure · `◆` Assistant Prose · `●` Live Workbench LED.
   - **Tier 4 · Primary Voice**: Assistant prose (`◆`, emitted in true causal order before any same-step tool calls) and User turns (`┃ 01`) own the visual hierarchy with generous breathing room.
   - **Tier 3 · Hard Milestones (`▪` / `✕`)**: File edits (`edit_file`/`write_file`/`apply_patch`, paired immediately with inline diff), delegated subagent trees, **any unresolved error** (stays open with rose-red `✕` + `⎿` diagnostic echo), and **single standalone shell commands** (preferring the model's explicit `description` arg over raw command text, paired with factual `⎿` post-execution output echo).
   - **Tier 2 · Honest Cross-Step Work Beats (`◇` / `◈`)**: Consecutive intermediate steps (typed reads/searches/lists, multi-step shell commands, and recovered retries) fold across steps using deterministic structural rules with **zero bash keyword allowlists**. Purely typed read/search/list beats display `勘察…`; any beat containing shell commands honestly displays `执行过程…` (or the active `Todo` headline) — never falsely claiming arbitrary shell commands were read-only.
   - **Tier 1 · Raw Chain-of-Thought**: Hidden from the main settled spine by default (zero empty ghost beats) and attached to its beat, milestone, or prose; pressing `Ctrl+R` (X-Ray Audit Mode) unfolds every step and reasoning trail in place (`◈ 思考过程`).

3. **Attention Respect, Safety & Direct Manipulation**
   - **Attention Lock**: If the user manually opens a Workbench or Beat during execution, settling respects that focus instead of snapping it shut; **unresolved failures never auto-collapse**.
   - **In-Place Expansion & X-Ray Audit (`Ctrl+R`)**: Clicking any Work Beat expands its chronological steps in place (long reasoning folds softly at 12 lines with expand-all protection); `Ctrl+R` toggles global X-Ray Audit Mode across the entire session.
   - **Approval Anti-Misfire Guard**: Newly mounted `ApprovalDock` and `QuestionWizard` docks ignore premature buffered confirmation keys (`Enter` / `y` / `1..9`) during an initial `250ms` safety grace window.
   - **In-TUI Drag Selection & Logical Copy**: Left-button dragging inside `TranscriptView` highlights cells directly and copies logical lines on release (joining `Buffer.RowWrapped` soft-wrapped rows cleanly via native clipboard + `OSC 52`) without fighting wheel scroll or click-to-expand.

---

## 7. Visual & Performance Verification Workflow

Before shipping any TUI change, verify automated invariants, performance benchmarks, and rendered frames across the visual matrix:
1. Run `go test ./...` (including zero-flicker renderer invariants, `PaintDamaged`/`RenderSwap` equivalence, shell semantic classification, beat distillation, approval grace guard, drag selection, and `pkg/tui/theme` contrast contracts).
2. Run `go test -bench=. -benchmem ./pkg/tui/... ./internal/cobotui/...` to confirm 0-alloc steady-state diffing and sub-50µs incremental tail updates.
3. Inspect rendered frames across **dark (`Phosphor Moss`) + light (`Paper Draft`)** and **wide (`156×34`) + standard (`116×30`) + narrow (`62×24`)** via `cobo-tui --dump --svg` and interactive PTY verification.
