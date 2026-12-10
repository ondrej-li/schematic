# schematic

**Snapshot-driven, live-safe OpenAPI 3.1 to PostgreSQL/PostGIS schema diff and migration engine.**

`schematic` turns your OpenAPI 3.1 specification (`x-db-*` extensions) into a single source of truth for PostgreSQL 17+ and PostGIS schemas—without handwritten migration files, without native Postgres `ENUM` lock hazards, and without downtime on rolling deployments.

It runs in **two first-class modes**:
1. **Standalone CLI (`cmd/schematic`)** — Run from your terminal, CI/CD pipelines, or Kubernetes init containers.
2. **Embedded Go Library (`github.com/ondrej-li/schematic`)** — Embed your OpenAPI spec via `//go:embed` and synchronize schemas directly on application startup using an existing `*pgxpool.Pool`, `*pgx.Conn`, or DSN.

---

## Why schematic?

- **Single Source of Truth:** Declare tables, columns, enums (`TEXT` + named `CHECK` constraints), PostGIS geometries, indexes, foreign keys, triggers, functions, renames, and backfills directly alongside your OpenAPI 3.1 models.
- **Live-Safe Three-Phase Execution:**
  - **Phase A (Transactional DDL):** Extensions, functions, tables, bundled `ALTER TABLE` statements, and `NOT VALID` constraints executed under short `SET LOCAL lock_timeout` with exponential backoff retries on lock contention (`55P03`).
  - **Phase B (Non-Transactional DDL):** `CREATE/DROP INDEX CONCURRENTLY` and `VALIDATE CONSTRAINT` outside transactions to avoid blocking reads/writes.
  - **Phase C (Expand-and-Contract Backfills):** Idempotent data backfills tracked in `schema_backfills`.
- **Kubernetes-Ready Concurrency:** Serializes concurrent replica startups via PostgreSQL session-level `pg_advisory_lock`.
- **Destructive Guardrails:** Destructive drops and incompatible type changes are blocked or skipped by default unless explicitly enabled (`--allow-destructive` / `Options.AllowDestructive`).
- **Zero-Drift Introspection:** Compiles canonical SHA-256 normalized snapshots from both OpenAPI specs and live `pg_catalog` (including PostGIS types, invalid indexes, and `NOT VALID` constraints).

---

## Mode 1: Standalone CLI

### Build & Run

```bash
go build -o bin/schematic ./cmd/schematic
./bin/schematic --help
```

### Commands

```bash
# 1. Compile an OpenAPI 3.1 spec into a canonical snapshot JSON
schematic snapshot build --spec examples/kitchensink/master.v1.openapi.yaml --out v0.1.0.snapshot.json

# 2. Introspect a live PostgreSQL/PostGIS database into a snapshot JSON
schematic snapshot pull --dsn "$DATABASE_URL" --out live.snapshot.json

# 3. Diff any two sources (empty, db, snapshot .json, or OpenAPI .yaml) as SQL, JSON, or text
schematic diff --from empty --to examples/kitchensink/master.v1.openapi.yaml --format sql
schematic diff --from v0.1.0.snapshot.json --to examples/kitchensink/master.v2.openapi.yaml --format text

# 4. Cut immutable versioned release snapshots + SQL diff scripts
schematic release --version v0.1.0 --spec examples/kitchensink/master.v1.openapi.yaml --dir schema/snapshots
schematic release --version v0.2.0 --spec examples/kitchensink/master.v2.openapi.yaml --dir schema/snapshots

# 5. Dry-run or apply safely against PostgreSQL
schematic apply --dsn "$DATABASE_URL" --to examples/kitchensink/master.v1.openapi.yaml --dry-run
schematic apply --dsn "$DATABASE_URL" --to examples/kitchensink/master.v1.openapi.yaml --strict
schematic apply --dsn "$DATABASE_URL" --to examples/kitchensink/master.v2.openapi.yaml --allow-destructive

# 6. Verify zero drift in CI/CD
schematic verify --dsn "$DATABASE_URL" --target examples/kitchensink/master.v2.openapi.yaml
```

Use `--log-format json` before any subcommand for structured JSON logs (`log/slog`).

---

## Mode 2: Embedded Go Library

Embed your OpenAPI spec directly in your Go binary and sync on startup using your existing `*pgxpool.Pool`:

```go
package main

import (
	"context"
	_ "embed"
	"log/slog"
	"os"
	"time"

	"github.com/ondrej-li/schematic"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.openapi.yaml
var openAPISpec []byte

func main() {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		panic(err)
	}
	defer pool.Close()

	target := schematic.WithRelease(schematic.FromOpenAPIBytes(openAPISpec), "v1.0.0")

	res, err := schematic.SyncPool(ctx, pool, target, schematic.Options{
		AdvisoryLockKey:    "my_service_schema_sync",
		Strict:             true,
		DefaultLockTimeout: 2 * time.Second,
		Logger:             slog.Default(),
	})
	if err != nil {
		panic(err)
	}

	slog.Info("schema synced", "digest", res.ToDigest, "phase_a", res.Apply.ExecutedPhaseA)
}
```

> **Pool Locking Safety:** `schematic.SyncPool` acquires a dedicated `*pgxpool.Conn` for the duration of the sync so PostgreSQL's session-level `pg_advisory_lock` and `pg_advisory_unlock` always execute on the exact same backend connection.

See [`examples/embedded`](examples/embedded/main.go) for a complete runnable program (`go run ./examples/embedded`).

### Key Library APIs (`github.com/ondrej-li/schematic`)

- **Sources:** `FromOpenAPIFile`, `FromOpenAPIBytes`, `FromOpenAPIFS`, `FromSnapshotFile`, `FromSnapshotBytes`, `FromSnapshotFS`, `FromSnapshot`, `FromEmpty`, `FromPostgresDSN`, `FromPostgresConn`, `WithRelease`
- **Sync & Apply:** `SyncDSN`, `SyncPool`, `SyncConn`, `ApplyPlanDSN`, `ApplyPlanPool`, `ApplyPlanConn`
- **Diff & Verify:** `BuildSnapshot`, `Diff`, `RenderSQL`, `RenderText`, `VerifyDSN`, `VerifyPool`, `VerifyConn`
- **Release Automation:** `CutRelease`

Low-level pipeline stages (`snapshot`, `openapi`, `introspect`, `diff`, `sqlgen`, `runner`) are also exported as subpackages under `github.com/ondrej-li/schematic/`.

---

## OpenAPI `x-db-*` Extension Reference

| Scope | Extension | Description |
| :--- | :--- | :--- |
| Document | `x-db-extensions` | PostgreSQL extensions (e.g., `postgis`, `pgcrypto`) |
| Document | `x-db-functions` | SQL/PLpgSQL functions (e.g., trigger functions) |
| Schema | `x-db-table` | Table name (string or `{name, schema}`) |
| Schema | `x-db-indexes` | Composite, partial, unique, or GiST/GIN indexes |
| Schema | `x-db-constraints` | Table-level `CHECK`, `UNIQUE`, or `FOREIGN KEY` constraints |
| Schema | `x-db-triggers` | Table triggers bound to `x-db-functions` |
| Schema | `x-db-backfills` | Idempotent Phase C expand-and-contract SQL backfills |
| Property | `x-db-pk` | Primary key column (`true`) |
| Property | `x-db-type` | Explicit PostgreSQL/PostGIS type (e.g., `geometry(Point, 4326)`) |
| Property | `x-db-fk` | Foreign key shorthand (`users(id) ON DELETE CASCADE`) or object |
| Property | `x-db-default` | SQL default expression (e.g., `gen_random_uuid()`, `now()`) |
| Property | `x-db-unique` | Single-column unique constraint (`true`) |
| Property | `x-db-index` | Single-column index (`true` or `{name, method, unique, where}`) |
| Property | `x-db-renamed-from` | Explicit column rename tracking (avoids destructive drop+add) |

See [`examples/kitchensink`](examples/kitchensink/) for full v1 and v2 examples including PostGIS geometry, enum evolution, renames, partial indexes, triggers, and Phase C backfills.

---

## Development & Testing

```bash
# Run all local hygiene checks (fmt, imports, fix, vet, staticcheck, govulncheck, test, build)
make check

# Run unit tests only
go test -v ./...

# Run live PostgreSQL 17 + PostGIS integration tests
SCHEMATIC_TEST_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable" \
  go test -race -v ./...
```

## Contributing & License

Contributions are welcome! Please read [CONTRIBUTING.md](CONTRIBUTING.md), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), and [SECURITY.md](SECURITY.md).

Licensed under the [MIT License](LICENSE).
