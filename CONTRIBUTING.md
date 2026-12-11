# Contributing to Cobo

Thank you for considering contributing to Cobo! This guide covers our architecture boundaries, verification gates, and coding standards.

---

## Development Setup

Requirements:
- **Go 1.26+**
- **macOS** or **Linux** (Linux sandbox tests require `bubblewrap` / `bwrap` with unprivileged user namespaces)
- Optional: **Node.js 22+** for `make demo` and JS extension tests

```sh
git clone https://github.com/xcfyl/cobo.git
cd cobo
make build
make test
```

---

## Architecture Boundaries

Please preserve these core invariants in every pull request:

1. **Pure Go (`CGO_ENABLED=0`)**: Production builds (`make build`) must compile with `CGO_ENABLED=0` and zero C compiler dependencies.
2. **Standalone `pkg/tui` purity**: `pkg/tui` is an independent Go module (`github.com/xcfyl/cobo/pkg/tui`) with only 3 external dependencies. It must never import `internal/`, read `COBO_*` environment variables, or hardcode non-English UI text outside `pkg/tui/i18n/`. This is enforced automatically by `pkg/tui/arch_test.go`.
3. **Protocol single source of truth**: When changing HTTP routes or JSON/SSE payload structs in `internal/app` or `internal/httpapi`, regenerate the OpenAPI schema with `make proto-gen` and verify with `make proto-check`.
4. **Sandbox fail-closed**: Never weaken OS sandbox boundaries (`~/.cobo`, `~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.config/gh`, `~/.netrc`, `~/.git-credentials`, `.git`) or workspace trust gating.
5. **Visual parity in `pkg/tui`**: Any UI change should follow [`pkg/tui/DESIGN.md`](pkg/tui/DESIGN.md) and look clean across dark (`phosphor-moss`), light (`paper-draft`), and transparent glass modes.

---

## Verification Checklist Before Opening a PR

```sh
make build
make test              # go test -race ./... ./pkg/tui/...
go vet ./... ./pkg/tui/...
make proto-check
make eval-offline      # 8/8 offline reliability suite
make eval-bench        # 24/24 deterministic coding benchmarks
```

If you modified `pkg/tui`, also run standalone verification:

```sh
cd pkg/tui && GOWORK=off go test -race ./...
```

---

## Commit & Pull Request Style

- Use concise, descriptive Conventional Commit subjects (e.g., `feat(sandbox): ...`, `fix(tui): ...`, `docs: ...`).
- Keep PRs focused on a single concern and include deterministic unit or integration tests (all tests run offline with local mock servers — never require real API keys).
- Include before/after screenshots or SVG captures (`cobo-tui --demo --svg ...`) for TUI visual changes.
