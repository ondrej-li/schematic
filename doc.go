// Package schematic provides a live-safe, snapshot-driven schema extraction,
// diff, and synchronization engine for PostgreSQL/PostGIS, MySQL, and SQLite
// with bidirectional OpenAPI 3.1 support.
//
// schematic is designed to work seamlessly in two modes:
//
//  1. Standalone CLI (`cmd/schematic`): run `schematic extract`, `diff`, `sync`
//     (dry-run by default), `apply`, `verify`, `snapshot`, and `release` from
//     local machines, CI pipelines, or init containers.
//  2. Embedded Go Library (`github.com/ondrej-li/schematic`): embed your OpenAPI
//     3.1 spec (e.g. via `//go:embed`) and run live-safe schema synchronization
//     directly on application startup using `*pgxpool.Pool`, `*pgx.Conn`,
//     `*sql.DB`, or a DSN.
//
// # Low-Level Subpackages
//
// For advanced workflows, the underlying pipeline stages are also publicly
// importable:
//   - `snapshot`: canonical normalized schema model, dialect normalization, SHA-256 digest, and atomic release manifest store
//   - `openapi`: OpenAPI 3.1 `x-db-*` specification parser and Snapshot-to-OpenAPI exporter
//   - `introspect`: live PostgreSQL (`pg_catalog`), MySQL (`information_schema`), and SQLite (`sqlite_master`/`PRAGMA`) introspectors
//   - `diff`: deterministic dialect-aware snapshot comparison and safety classifier
//   - `sqlgen`: PostgreSQL, MySQL, and SQLite diff SQL and standalone schema generator
//   - `runner`: advisory-locked transactional/concurrent DDL executor across PostgreSQL, MySQL, and SQLite
package schematic
