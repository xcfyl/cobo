# Sandbox & Security Model

Cobo enforces defense-in-depth at the operating system level so agents can work autonomously without constant approval prompts — while preventing credential leaks, unintended host writes, and untrusted repository supply-chain attacks.

---

## Execution Modes & Live Switching

Switch permission modes at any time via **`Shift+Tab`**, **`Ctrl+X m`**, or **`/permission <read|write|full>`** (or `/plan` for read-only planning). Permission changes take effect **immediately** — even mid-run, across subagents, tool visibility, rewind checkpoints, and paused approval resumes.

| Mode | Aliases | OS Sandbox | Filesystem Writes | External Paths | Outbound Network |
| --- | --- | --- | --- | --- | --- |
| `read-only` | `read`, `ro`, `plan` | Active (Seatbelt / `bwrap`) | Private run `$TMPDIR` only | Read-only via `extraReadDirs` | Blocked |
| `workspace-write` | `write`, `sandbox`, `workspace` | Active (Seatbelt / `bwrap`) | Workspace, `/tmp`, private `$TMPDIR`, build caches, `writablePaths` | Read-only via `extraReadDirs` | Off by default (`sandbox.allowNetwork`) |
| `full-access` | `full`, `unrestricted` | Disabled | Full host access (`.git` & `~/.cobo` file-tool guardrails remain active) | Allowed in file tools & `shell` `cwd` | Allowed |

---

## OS-Level Sandbox Implementations

### macOS — Seatbelt (`sandbox-exec`)
- Default-deny filesystem reads outside the workspace, system runtimes, developer toolchains, build caches, and `sandbox.extraReadDirs`.
- **Zero-popup Git support**: Dynamically resolves `xcode-select -p`, places `<CLT>/usr/bin` ahead of Apple's `/usr/bin/git` `xcrun` shim, exports `DEVELOPER_DIR`, scopes `xcrun_db.*` cache access to `_CS_DARWIN_USER_TEMP_DIR`, and allows read-only system/user gitconfig files (`/etc/gitconfig`, `/opt/homebrew/etc/gitconfig`, `/usr/local/etc/gitconfig`, `~/.gitconfig`, `~/.config/git`, `$XDG_CONFIG_HOME/git`).
- **Temp & Heredoc safety**: Exports `TMPDIR`, `TMP`, `TEMP`, and `TMPPREFIX` to a run-scoped private `ScratchDir` (`cobo-run-*`) so consecutive shell calls share `$TMPDIR` state and `zsh <<'EOF'` heredocs work in both `read-only` and `workspace-write`. Stale spill logs (`>7d`) and orphaned scratch dirs (`>24h`) are pruned automatically in the background.
- **Protected read-only paths**: Workspace `.git` and `.cobo` remain read-only even in `workspace-write` (including through symlinks).

### Linux — Bubblewrap (`bwrap`)
- Constructs an empty isolated root mounting only required runtime directories, the workspace, build caches, git configuration, and explicit `extraReadDirs` / `writablePaths`.
- Uses `--tmpfs /tmp` in `workspace-write` and a private writable `ScratchDir` in both `read-only` and `workspace-write`.
- Isolates network namespaces (`--unshare-net`) whenever `sandbox.allowNetwork` is `false`.
- Fails closed if `bwrap` cannot start in restricted modes.

---

## Credential & Data Protection

Even inside sandboxed commands, Cobo explicitly blocks reads to sensitive credential directories and files:
- `~/.cobo` (and configured `$COBO_HOME`, except managed `<coboHome>/worktrees/<active>`)
- `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.config/gh`, `~/.netrc`, `~/.git-credentials`

Even in **`full-access`** mode, Cobo's built-in file tools (`read_file`, `write_file`, `edit_file`, `apply_patch`) continue to protect `.git` metadata and `~/.cobo` data directories (including symlink traversal checks).

---

## Workspace Trust Gating

Opening an untrusted repository automatically isolates potentially executable or privileged project files:
- Ignored until trusted: `.cobo/mcp.json`, `.mcp.json`, `.cobo/extensions/`, project skills, custom project agents, and privileged `.cobo/config.json` / `.cobo/config.local.json` fields (`lsp.servers`, budget overrides, sandbox expansions).
- Approve workspace trust via the TUI untrusted banner, **`Ctrl+P` → Workspace trust**, or pass **`--trust`** to `cobo exec` to hash-pin and trust a workspace.
- Modifying any protected project file invalidates the hash pin and re-prompts for trust.

---

## Graded Tool Policies & Rewind Checkpoints

- **Approval rules**: Configure `allow`, `requireApproval`, and `deny` patterns (e.g., `shell:git push`, `skill_manage`, `mcp:remote`) via **`/config policy`** (or press `p` inside `/permission`) or `config.json`. Extension `beforeToolCall` hooks fail closed by default.
- **Incremental Git `/rewind`**: Git repositories automatically capture isolated per-turn snapshots without polluting your Git index or commit history. Roll back files, conversation history, or both cleanly with **`/rewind`**.
