## Summary

<!-- Describe what this PR changes and why. -->

## Related Issues

<!-- Closes #123 -->

## Checklist

- [ ] Changes keep Standalone CLI (`cmd/schematic`) and Embedded Library (`github.com/ondrej-li/schematic`) in parity where applicable.
- [ ] Unit tests added or updated (and live PostgreSQL/PostGIS, MySQL, or SQLite integration tests if touching SQL/introspection/execution).
- [ ] Documentation updated (`AGENTS.md`, `README.md`, GoDoc comments, `CHANGELOG.md` if user-facing).
- [ ] `make check` passes cleanly (`gofmt -s`, `goimports`, `go fix`, `go vet`, `staticcheck`, `govulncheck`, `go test`, `go build`).
- [ ] No new copyleft or unnecessary third-party dependencies introduced.
