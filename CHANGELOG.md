# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.1.0] - 2026-12-12

### Added
- Multi-database support across **PostgreSQL / PostGIS** (`pgx/v5`), **MySQL / MariaDB** (`go-sql-driver/mysql`), and **SQLite** (pure-Go `modernc.org/sqlite`, zero CGO) for introspection, diffing, SQL generation, and live-safe synchronization.
- Schema extraction (`schematic extract`, `ExtractDSN`, `ExtractSQLDB`) exporting live PostgreSQL, MySQL, or SQLite schemas to standalone SQL (`RenderSchemaSQL`), OpenAPI 3.1 YAML/JSON (`ExportOpenAPIYAML`, `ExportOpenAPIJSON`), or canonical snapshot JSON.
- Bidirectional OpenAPI 3.1 `x-db-*` support, including `x-db-dialect`, `x-db-auto-increment`, table-level `PRIMARY KEY` constraints, and `depends_on` backfill ordering.
- `schematic sync` CLI command (with `apply` as a compatible alias) and multi-source `schematic diff` supporting `empty`, live databases (`--from-dsn` / `--to-dsn`), OpenAPI specs, and snapshot JSONs.
- Dialect-specific safe execution: PostgreSQL `pg_advisory_lock` + three-phase transactional/concurrent DDL, MySQL session `GET_LOCK`/`RELEASE_LOCK` + retry on lock contention/deadlocks, and SQLite `PRAGMA busy_timeout` + automatic 12-step table rebuilds with foreign key verification.
- Dual-mode architecture supporting both **Standalone CLI** (`cmd/schematic`) and **Embedded Go Library** (`github.com/ondrej-li/schematic`) with `*pgxpool.Pool`, `*pgx.Conn`, `*sql.DB`, and DSN entrypoints.
- Build-time version injection (`-ldflags`) and `debug.ReadBuildInfo()` fallback for `schematic version`, plus `--lock-key` support.
- Open-source readiness artifacts: MIT `LICENSE`, `README.md`, `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, `SECURITY.md`, `.goreleaser.yaml`, GitHub issue/PR templates, declarative label taxonomy, Dependabot, CodeQL, and release workflows.

### Changed
- CLI `sync` / `apply` now runs in **dry-run mode by default**; pass `--execute` or `--dry-run=false` to apply changes to a database.
- Upgraded Go toolchain baseline in `go.mod` to Go 1.26.0.
