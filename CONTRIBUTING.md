# Contributing to schematic

Thank you for your interest in contributing to `schematic`!

## Development Prerequisites

- **Go 1.26+** (CI runs the latest patched Go 1.26.x toolchain)
- **PostgreSQL 17 + PostGIS 3.5** and/or **MySQL 8.4** (optional; SQLite live integration tests run out of the box with zero setup)
- `make` (optional convenience wrapper)

## Local Setup

1. Install the repository Git hooks to catch formatting/linting issues before pushing:
   ```bash
   make install-hooks
   ```
2. Run the full verification suite:
   ```bash
   make check
   ```
3. Run live PostgreSQL + PostGIS integration tests (e.g., with Docker):
   ```bash
   docker run --rm -d --name schematic-pg \
     -e POSTGRES_USER=schematic \
     -e POSTGRES_PASSWORD=schematic \
     -e POSTGRES_DB=postgres \
     -p 5432:5432 \
     postgis/postgis:17-3.5

   SCHEMATIC_TEST_DATABASE_URL="postgres://schematic:schematic@127.0.0.1:5432/postgres?sslmode=disable" \
     go test -race -v ./...
   ```

## Coding Standards

- **Zero unnecessary dependencies:** Keep `go.mod` minimal and strictly permissively licensed (MIT, Apache-2.0, BSD-2/3-Clause).
- **Formatting & Linting:** All code must pass `gofmt -s`, `goimports`, `go fix`, `go vet`, `staticcheck`, and `govulncheck`.
- **Two-mode parity:** Any new core capability should live in `github.com/ondrej-li/schematic` (embeddable library) first, with `cmd/schematic` (standalone CLI) acting as a thin wrapper.
- **Tests:** Every bug fix or feature must include unit tests (and live PostgreSQL/MySQL/SQLite integration tests when touching SQL generation, introspection, or execution).
- **Agent Instructions (`AGENTS.md`):** Automated coding agents must read [AGENTS.md](AGENTS.md) before making changes and keep it updated with every change affecting architecture, commands, workflows, or conventions.

## Commit & PR Conventions

- Use [Conventional Commits](https://www.conventionalcommits.org/) (`feat:`, `fix:`, `docs:`, `test:`, `refactor:`, `chore:`, `ci:`).
- Keep PRs focused and well-scoped.
- Fill out the PR template checklist before requesting review.
