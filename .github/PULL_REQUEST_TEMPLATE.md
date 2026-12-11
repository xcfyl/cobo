## Summary

- What does this change do and why?

## Testing & Verification

- [ ] `make build` (`CGO_ENABLED=0`)
- [ ] `make test` (`go test -race ./... ./pkg/tui/...`)
- [ ] `go vet ./... ./pkg/tui/...`
- [ ] `make proto-check` (if HTTP/SSE types changed)
- [ ] `make eval-offline` and `make eval-bench`
- [ ] Visual check across Dark / Light / Glass themes (if `pkg/tui` or `internal/cobotui` changed)

## Screenshots / Notes (optional)
