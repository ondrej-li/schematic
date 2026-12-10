# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added
- Dual-mode architecture supporting both **Standalone CLI** (`cmd/schematic`) and **Embedded Go Library** (`github.com/ondrej-li/schematic`).
- Top-level `github.com/ondrej-li/schematic` library API with `Source` constructors (`FromOpenAPIFile`, `FromOpenAPIBytes`, `FromOpenAPIFS`, `FromSnapshotFile`, `FromSnapshotBytes`, `FromSnapshotFS`, `FromEmpty`, `FromPostgresDSN`, `FromPostgresConn`, `WithRelease`), `SyncDSN`, `SyncPool`, `SyncConn`, `ApplyPlan*`, `Verify*`, `Diff`, `BuildSnapshot`, and `CutRelease`.
- Session-pinned `*pgxpool.Pool` connection acquisition for safe `pg_advisory_lock` execution in embedded services.
- Runnable embedded library example in `examples/embedded` using `//go:embed`.
- Build-time version injection (`-ldflags`) and `debug.ReadBuildInfo()` fallback for `schematic version`.
- `--lock-key` flag on `schematic apply` for custom advisory lock keys.
- Open-source readiness artifacts: MIT `LICENSE`, `README.md`, `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, `SECURITY.md`, `.goreleaser.yaml`, GitHub issue/PR templates, declarative label taxonomy, Dependabot, CodeQL, and release workflows.
- Snapshot-driven OpenAPI 3.1 to PostgreSQL 17 / PostGIS diff engine with three-phase (Phase A/B/C) live-safe execution and destructive guardrails.
