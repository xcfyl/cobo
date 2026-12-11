# Changelog

All notable changes to Cobo are documented in this file. See [GitHub Releases](https://github.com/xcfyl/cobo/releases) for prebuilt binaries and checksums.

---

## [v0.1.15] — 2026-12-11

### Added
- **Zero-Silent-Loss TUI Overflow Architecture** (`pkg/tui` Law 7):
  - Added grapheme-safe cursor-following horizontal viewport `text.VisibleWindow` (`‹`/`›` edge cues) across `Form`, `CommandPalette`, `findDialog`, `ApprovalDock` inline notes, and `QuestionWizard` custom inputs.
  - Added content-aware `SelectList.IdealWidth` / `SelectedOverflow` and hairline-separated `DetailStrip` across `CommandPalette`, `listDialog`, `findDialog`, `subagentsOverlay`, and `AgentComposer` completion popovers (expands up to the 102-col Swiss stage ceiling; reveals full wrapped text on narrow viewports).
  - Multi-line semantic wrapping across `ApprovalDock` (commands & details), `QuestionWizard` (questions & options with wrapped mouse hit-testing), expanded `TodoStrip`, `Form` subtitles/errors, scrollable adaptive `HelpModal`, and multi-line `Toast` cards.
- **Open-Source Storefront & Module Readiness**:
  - Migrated root Go module from `cobo.local/agent` to `github.com/xcfyl/cobo` (enabling `go install github.com/xcfyl/cobo/cmd/cobo@latest`).
  - Added MIT `LICENSE` (root + `pkg/tui`), bilingual `README.md` / `README.zh-CN.md` with auto-switching Dark/Light vector SVG showcases, structured `docs/` guides, `CONTRIBUTING.md`, `SECURITY.md`, GitHub Issue/PR/Release templates, and GoDoc `doc.go` comments across all 47 packages.

### Changed
- Removed stale internal drafts (`IMPLEMENTATION_PLAN.md`, `ROADMAP.md`), semantically renamed internal sprint-numbered source/test files, sanitized personal paths in demo/tests, and bundled `LICENSE` in release tarballs and the Homebrew Formula.

---

## [v0.1.14] — 2026-12-11

### Fixed
- **macOS Seatbelt + Homebrew/MacPorts Git**: Allow read-only access to `/opt/homebrew/etc/gitconfig`, `/usr/local/etc/gitconfig`, `/opt/local/etc/gitconfig`, `$HOMEBREW_PREFIX/etc/gitconfig`, `$XDG_CONFIG_HOME/git`, and `$GIT_CONFIG_{SYSTEM,GLOBAL}` so Homebrew-installed `git` binaries never fail with `exit 128` (`EPERM`).

---

## [v0.1.13] — 2026-12-11

### Added
- **Live dynamic `/mode` switching**: Switching between `read-only`, `workspace-write`, and `full-access` takes effect immediately mid-run, on paused approval resumes, across `shell`/PTY, toolset write visibility, policy guards, undo checkpoints, subagents, skills, and per-turn prompt instructions. Added short aliases (`/mode read|write|full`).
- **`full-access` external file tools**: Unlocked explicit external host paths in `read_file`, `write_file`, `edit_file`, `apply_patch`, and `shell` `cwd` while preserving `.git` metadata and `~/.cobo` guardrails (including across symlinks).
- **Run-scoped persistent `$TMPDIR` + cleanup**: Reuses a per-run `ScratchDir` (`cobo-run-*`) across consecutive shell calls, exports `TMPDIR`/`TMP`/`TEMP`/`TMPPREFIX` in both restricted modes (fixing `zsh` heredocs), enables `/tmp` (`--tmpfs /tmp` on Linux) in `workspace-write`, and prunes stale spill logs and orphaned temp directories in the background.

### Fixed
- **macOS `git` zero-popup execution**: Injects `<CLT>/usr/bin` ahead of `/usr/bin` and exports `DEVELOPER_DIR` so sandboxed `git` bypasses Apple's `xcrun` CLT download dialog and `xcrun_db` errors, while explicitly blocking `~/.git-credentials`.
- **MCP stdio pool isolation**: Marked `CommandOptions.ModeFunc` with `json:"-"` and hashed the resolved effective sandbox mode so `read-only` and `workspace-write` never share a pooled stdio server process.

---

## [v0.1.12] — 2026-12-11

### Added
- **Declarative provider compatibility registry**: Replaced scattered vendor patches with a clean protocol/provider compatibility table.
- **First-tier tool system**: Improved tool parameter ergonomics, fuzzy 3-tier `edit_file` matching, multi-hunk `apply_patch` clarity, and prompt guidance (24/24 live `deepseek-flash` benchmark pass rate, 100% file-tool success).

---

## [v0.1.8 – v0.1.11] — 2026-12-10

### Added
- **Zero-flicker Chronicle Tape TUI polish**: Dual-channel causal thinking eyebrow, strict per-step reasoning isolation, zero-jump transcript virtualization, full expanded command/error wrapping, adaptive split/unified diff cards with sticky-gutter horizontal pan, and leaked DeepSeek DSML tool-call recovery.

---

## [v0.1.0 – v0.1.7] — 2026-12-05 – 2026-12-10

### Added
- Initial public releases of Cobo's pure-Go durable daemon (`cobod`), standalone zero-CGO optical TUI engine (`pkg/tui`), macOS Seatbelt & Linux Bubblewrap sandboxing, layered JSONC config (`~/.cobo/config.json`), multi-protocol LLM streaming (Chat Completions, Responses, Anthropic), cross-ecosystem Skills, MCP pool with PKCE OAuth, local Extensions/Hooks, LSP tool, Worktree Subagents, scheduled Triggers, and automated `cobo-eval` reliability & benchmark suites.
