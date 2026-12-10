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

## 5. Visual Verification Workflow

Before shipping any TUI change, verify both automated invariants and rendered frames across the visual matrix:
1. Run `go test ./...` (including `pkg/tui/theme` contrast contracts and `pkg/tui/agentkit` layout tests).
2. Inspect rendered frames across **dark (`Phosphor Moss`) + light (`Paper Draft`)** and **wide (`156×34`) + standard (`116×30`) + narrow (`62×24`)** via `cobo-tui --dump --svg` and interactive PTY verification.
