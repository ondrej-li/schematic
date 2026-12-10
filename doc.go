// Package schematic provides a live-safe, snapshot-driven OpenAPI 3.1 to
// PostgreSQL/PostGIS schema diff and migration engine.
//
// schematic is designed to work seamlessly in two modes:
//
//  1. Standalone CLI (`cmd/schematic`): run `schematic snapshot`, `diff`,
//     `release`, `apply`, and `verify` from local machines, CI pipelines, or
//     init containers.
//  2. Embedded Go Library (`github.com/ondrej-li/schematic`): embed your OpenAPI 3.1 spec (e.g.
//     via `//go:embed`) and run live-safe schema synchronization directly on
//     application startup using an existing `*pgxpool.Pool`, `*pgx.Conn`, or
//     PostgreSQL DSN.
//
// # Live-Safe Execution Model
//
// When syncing against PostgreSQL, schematic:
//   - Acquires a session-level `pg_advisory_lock` to serialize concurrent
//     application replicas (including Kubernetes rolling updates).
//   - Executes DDL in three phases:
//     Phase A (transactional DDL with short `SET LOCAL lock_timeout` and
//     exponential backoff retries on lock contention),
//     Phase B (non-transactional `CREATE/DROP INDEX CONCURRENTLY` and
//     `VALIDATE CONSTRAINT`), and
//     Phase C (idempotent expand-and-contract backfills tracked in
//     `schema_backfills`).
//   - Blocks destructive drops and incompatible column type changes by default
//     unless explicitly opted into via `Options.AllowDestructive`.
//
// # Low-Level Subpackages
//
// For advanced workflows, the underlying pipeline stages are also publicly
// importable:
//   - `snapshot`: canonical normalized schema model, SHA-256 digest, and release manifest store
//   - `openapi`: OpenAPI 3.1 `x-db-*` specification compiler
//   - `introspect`: live PostgreSQL `pg_catalog` & PostGIS introspector
//   - `diff`: deterministic snapshot comparison and safety classifier
//   - `sqlgen`: PostgreSQL/PostGIS three-phase SQL generator
//   - `runner`: advisory-locked transactional/concurrent DDL executor
package schematic
