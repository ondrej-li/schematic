# Agent Instructions (`AGENTS.md`)

> **MANDATORY MAINTENANCE RULE:** Keep this document up to date with **every** change. Whenever you add, rename, or modify packages, CLI commands/flags, Go library APIs, supported database dialects, CI jobs, GitHub workflows, repository settings, dependencies, or coding conventions, you **must** update `AGENTS.md` in the same PR.

This file is the canonical reference for coding agents (Antigravity, Claude Code, Codex, Copilot, Cursor, etc.) working in `github.com/ondrej-li/schematic`.

---

## 1. Project Overview & Core Invariants

`schematic` is a snapshot-driven, multi-database (**PostgreSQL/PostGIS**, **MySQL/MariaDB**, **SQLite**) schema extraction, diff, and live-safe synchronization engine with bidirectional **OpenAPI 3.1 (`x-db-*`)** support.

Follow these non-negotiable architectural invariants on every change:

1. **Two-Mode Parity (Library First):** All core functionality belongs in the embeddable Go library (`github.com/ondrej-li/schematic` and its subpackages). `cmd/schematic` must stay a thin CLI wrapper around library APIs.
2. **CLI Dry-Run by Default:** `schematic sync` and `schematic apply` default to **dry-run mode** and must never mutate a database unless `--execute` or `--dry-run=false` is explicitly passed.
3. **Pure-Go, Zero-CGO Cross-Compilation & Minimal Dependencies:** Keep `go.mod` minimal and strictly permissively licensed (MIT, Apache-2.0, BSD-2/3-Clause). All database drivers (`pgx/v5`, `go-sql-driver/mysql`, `modernc.org/sqlite`) must remain pure Go so `CGO_ENABLED=0` cross-builds (`linux/amd64`, `linux/arm64`, `darwin/arm64`, `windows/amd64`) succeed without C toolchains.
4. **Canonical Zero-Drift Normalization:** Snapshots built from OpenAPI 3.1 specs and snapshots introspected from live databases must normalize (`snapshot.Normalize()`) to identical canonical structures and SHA-256 digests. When transforming SQL expressions (e.g., `CanonicalCheckExpr`, `CanonicalWhereExpr`), always use quote-aware parsing so string literals (such as `'forest_truck_40t'`) are never corrupted.
5. **Live-Safety & Destructive Guardrails:**
   - Never rely on native PostgreSQL `ENUM` types (use `TEXT` + named `CHECK` constraints).
   - Destructive drops and incompatible type changes must be blocked/skipped unless explicitly opted in (`--allow-destructive` / `Options.AllowDestructive`).
   - Preserve dialect-specific locking & execution safety: PostgreSQL session `pg_advisory_lock` + three-phase (Phase A transactional, Phase B `CONCURRENTLY`/`VALIDATE CONSTRAINT`, Phase C `schema_backfills`), MySQL pinned-session `GET_LOCK`/`RELEASE_LOCK` + retry on `1205`/`1213`, and SQLite `PRAGMA busy_timeout` + 12-step table rebuilds with `PRAGMA foreign_key_check`.

---

## 2. Repository Architecture

| Path | Responsibility |
| :--- | :--- |
| `schematic.go`, `source.go`, `doc.go` | Public Go library entrypoints (`Extract*`, `Diff`, `Sync*`, `ApplyPlan*`, `Verify*`, `BuildSnapshot`, `CutRelease`, `ExportOpenAPI*`, `RenderSchemaSQL`, `Source` constructors) |
| `cmd/schematic/` | Standalone CLI (`main.go`, `cmd_extract.go`, `cmd_diff.go`, `cmd_apply.go`, `cmd_snapshot.go`, `cmd_release.go`, `main_test.go`) |
| `snapshot/` | Canonical schema model (`model.go`), dialect normalization & SHA-256 digest (`normalize.go`), release manifest store (`store.go`) |
| `openapi/` | OpenAPI 3.1 `x-db-*` schema extensions (`extensions.go`), spec-to-snapshot parser (`parser.go`), snapshot-to-OpenAPI exporter (`export.go`) |
| `introspect/` | DSN dialect detection & dispatcher (`introspect.go`) and live introspectors (`postgres.go`, `mysql.go`, `sqlite.go`) |
| `diff/` | Dialect-aware snapshot diff engine (`engine.go`), operation/plan model (`plan.go`), destructive safety classifier (`safety.go`) |
| `sqlgen/` | Dialect SQL diff & standalone schema rendering (`sqlgen.go`, `postgres.go`, `mysql.go`, `sqlite.go`) |
| `runner/` | Advisory-locked live-safe DDL & Phase C backfill executors (`executor.go` for Postgres, `mysql.go`, `sqlite.go`) |
| `examples/embedded/` | Runnable `//go:embed` library example (smoke-tested in CI) |
| `examples/kitchensink/` | `master.v1.openapi.yaml` and `master.v2.openapi.yaml` fixtures exercised by unit and live integration tests |
| `integration_test.go` | End-to-end live lifecycle tests for PostgreSQL/PostGIS, SQLite (zero-setup), and MySQL |

---

## 3. Development, Linting & Testing

- **Go Toolchain:** Go `1.26.0` baseline in `go.mod` (CI runs latest `1.26.x`).
- **Install Local Git Hooks:**
  ```bash
  make install-hooks
  ```
  This sets `core.hooksPath = .githooks`, blocking accidental direct pushes to `main` and running Go hygiene checks on `pre-push`.

- **Standard Verification Commands:**
  ```bash
  # Full local hygiene & test suite (matches CI)
  make check

  # Individual fast checks
  go fmt ./...
  gofmt -s -l .
  go fix ./...
  go vet ./...
  go test -v ./...             # Includes zero-setup live SQLite integration tests
  go run ./examples/embedded   # Embedded library smoke test
  ```

- **Live Database Integration Tests:**
  - **SQLite:** Runs automatically with `go test ./...`.
  - **PostgreSQL 17 + PostGIS 3.5:** Set `SCHEMATIC_TEST_DATABASE_URL` (e.g., `postgres://schematic:schematic@127.0.0.1:5432/postgres?sslmode=disable`).
  - **MySQL 8.4:** Set `SCHEMATIC_TEST_MYSQL_DSN` (e.g., `mysql://root:root@127.0.0.1:3306/schematic_test`).

- **CI & Static-Analysis Gotchas:**
  - CI fails if `gofmt -s`, `goimports@v0.42.0`, `go fix ./...`, or `go mod tidy` produces any diff.
  - CI runs `staticcheck@2026.1` and `govulncheck@v1.1.4`.
  - Use `omitzero` (not `omitempty`) on struct fields in `encoding/json` tags so `go fix` stays clean.
  - Avoid unchecked `int64` -> `int` narrowing conversions (CodeQL flags them as high-severity integer conversion alerts).
  - Verify `CGO_ENABLED=0` builds cleanly across `linux/amd64`, `linux/arm64`, `darwin/arm64`, and `windows/amd64` when touching dependencies or platform code.

---

## 4. Git, CI, Branch Protection & Release Workflow

- **Protected `main` Branch:**
  - Direct pushes, force pushes, and deletions on `main` are blocked for everyone (`enforce_admins: true`).
  - Linear history is required (`required_linear_history: true`), and the repository enforces **squash merges only** (`PR_TITLE` + `PR_BODY`).
  - **Auto-merge** (`allow_auto_merge: true`) and **delete branch on merge** are enabled: agents/maintainers may enable squash auto-merge on PRs so GitHub merges automatically once required checks pass.
  - Required up-to-date status checks before merge:
    1. **`Go Hygiene, Unit & Live DB Tests`** (`.github/workflows/ci.yml` — runs Go hygiene, unit tests, live PostGIS 17-3.5, live MySQL 8.4, live SQLite, embedded example smoke test, and cross-compilation).
    2. **`Analyze (Go)`** (`.github/workflows/codeql.yml` — CodeQL static security analysis; zero open CodeQL alerts required).
  - All review conversations must be resolved before merge.

- **Branches & Commits:**
  - Always create a descriptive branch from up-to-date `main` (e.g., `feat/...`, `fix/...`, `docs/...`, `ci/...`).
  - Follow [Conventional Commits](https://www.conventionalcommits.org/) (`feat:`, `fix:`, `docs:`, `test:`, `refactor:`, `chore:`, `ci:`).

- **GitHub Actions Conventions:**
  - Do **not** use `pull_request_target` (blocked by default on public repositories and triggers `startup_failure`). Use `pull_request` with a same-repo guard when write permissions are needed (see `.github/workflows/labeler.yml`).
  - Keep actions on Node 24-compatible major versions (`actions/checkout@v7`, `actions/setup-go@v7`, `actions/labeler@v7`, `goreleaser/goreleaser-action@v7`).

- **Releases & Immutable Tags:**
  - `refs/tags/v*` tags are protected by the **`Protect release tags (v*)`** repository ruleset (no deletion, update, or force-push) to preserve Go module proxy immutability.
  - Pushing an annotated `v*` tag triggers GoReleaser (`.github/workflows/release.yml` + `.goreleaser.yaml`). Always update `CHANGELOG.md` before cutting a release.

---

## 5. Pre-PR Agent Checklist

Before pushing and opening a PR, verify all of the following:

- [ ] Library (`github.com/ondrej-li/schematic`) and CLI (`cmd/schematic`) remain in parity.
- [ ] Unit tests (and live DB integration tests when touching introspection, diff, SQLgen, or runner) are added/updated and passing.
- [ ] `go fmt`, `gofmt -s`, `go fix ./...`, `go vet ./...`, and `go test ./...` pass with zero diffs.
- [ ] **`AGENTS.md` is updated** if any package, command, API, dialect, workflow, dependency, or convention changed.
- [ ] `README.md`, `doc.go`, and `CHANGELOG.md` are updated for user-facing changes.
- [ ] PR targets `main` from a feature branch with a Conventional Commit PR title (used as the squash commit message).
