# schematic

[![CI](https://github.com/ondrej-li/schematic/actions/workflows/ci.yml/badge.svg)](https://github.com/ondrej-li/schematic/actions/workflows/ci.yml)
[![CodeQL](https://github.com/ondrej-li/schematic/actions/workflows/codeql.yml/badge.svg)](https://github.com/ondrej-li/schematic/actions/workflows/codeql.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/ondrej-li/schematic.svg)](https://pkg.go.dev/github.com/ondrej-li/schematic)
[![Go Report Card](https://goreportcard.com/badge/github.com/ondrej-li/schematic)](https://goreportcard.com/report/github.com/ondrej-li/schematic)
[![Release](https://img.shields.io/github/v/release/ondrej-li/schematic)](https://github.com/ondrej-li/schematic/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/ondrej-li/schematic)](go.mod)
[![License: MIT](https://img.shields.io/github/license/ondrej-li/schematic)](LICENSE)

**Snapshot-driven, multi-database (PostgreSQL/PostGIS, MySQL, SQLite) schema extraction, diff, and live-safe synchronization engine with bidirectional OpenAPI 3.1 support.**

`schematic` bridges live databases and OpenAPI 3.1 specifications (`x-db-*` extensions) without handwritten migration files:

- **Schema Extraction (`extract`)**: Connect to **PostgreSQL**, **MySQL**, or **SQLite** and output either a standalone **SQL schema**, an **OpenAPI 3.1** specification (YAML/JSON), or a canonical **snapshot JSON**.
- **Schema Diffs (`diff`)**: Compare any two sources (`empty`, live DB, OpenAPI `.yaml`, snapshot `.json`, or two live DBs via `--from-dsn`/`--to-dsn`) and emit dialect-accurate **SQL migration scripts**, JSON plans, or concise text summaries.
- **Live-Safe Sync (`sync` / `apply`)**: Diff a live database against a target schema and apply changes safely—with **dry-run enabled by default in the CLI** (pass `--execute` or `--dry-run=false` to apply).

It runs in **two first-class modes**:
1. **Standalone CLI (`cmd/schematic`)** — Run from your terminal, CI/CD pipelines, or Kubernetes init containers.
2. **Embedded Go Library (`github.com/ondrej-li/schematic`)** — Embed your OpenAPI spec via `//go:embed` and synchronize schemas directly on application startup using `*pgxpool.Pool`, `*pgx.Conn`, `*sql.DB`, or a DSN.

---

## Supported Databases

| Database | Driver | Introspection | Diff & Sync Features |
| :--- | :--- | :--- | :--- |
| **PostgreSQL / PostGIS** | `github.com/jackc/pgx/v5` (pure Go) | `pg_catalog` (extensions, functions, PostGIS, invalid indexes, `NOT VALID` constraints) | Session `pg_advisory_lock`, `set_config('lock_timeout', ...)`, retries on `55P03`, Phase A transactional DDL, Phase B `CONCURRENTLY` & `VALIDATE CONSTRAINT`, Phase C backfills |
| **MySQL / MariaDB** | `github.com/go-sql-driver/mysql` (pure Go) | `information_schema` (`TABLES`, `COLUMNS`, `TABLE_CONSTRAINTS`, `CHECK_CONSTRAINTS`, `STATISTICS`, `TRIGGERS`) | Pinned session `GET_LOCK`/`RELEASE_LOCK`, `lock_wait_timeout`, retries on `1205`/`1213`, bundled `MODIFY COLUMN`, constraint-type-aware drops, Phase C backfills |
| **SQLite** | `modernc.org/sqlite` (pure Go, **zero CGO**) | `sqlite_master` + `PRAGMA table_xinfo` / `foreign_key_list` / `index_list` / `index_info` | `PRAGMA busy_timeout`, native `ALTER TABLE` where supported, automatic **12-step table rebuild** (`PRAGMA foreign_keys = OFF`, data copy with renames, `PRAGMA foreign_key_check`) for column/constraint changes, Phase C backfills |

---

## Mode 1: Standalone CLI

### Build & Run

```bash
go build -o bin/schematic ./cmd/schematic
./bin/schematic --help
```

### Commands

```bash
# 1. Extract schema from PostgreSQL, MySQL, or SQLite as SQL or OpenAPI 3.1
schematic extract --dsn "postgres://user:pass@localhost:5432/app" --format sql --out schema.sql
schematic extract --dsn "mysql://root:pass@127.0.0.1:3306/app" --format openapi --out schema.openapi.yaml
schematic extract --dsn "sqlite://./app.db" --format openapi --out schema.openapi.yaml

# 2. Diff any two sources (empty, live DB, snapshot .json, OpenAPI .yaml, or DB-to-DB)
schematic diff --from empty --to examples/kitchensink/master.v1.openapi.yaml --format sql
schematic diff --from db --to schema.openapi.yaml --dsn "sqlite://./app.db" --format sql
schematic diff --from db --to db --from-dsn "$STAGING_URL" --to-dsn "$PROD_URL" --format text

# 3. Sync against PostgreSQL, MySQL, or SQLite (DRY-RUN IS DEFAULT IN CLI!)
schematic sync --dsn "$DATABASE_URL" --to examples/kitchensink/master.v1.openapi.yaml
schematic sync --dsn "$DATABASE_URL" --to examples/kitchensink/master.v1.openapi.yaml --execute --strict
schematic sync --dsn "$DATABASE_URL" --to examples/kitchensink/master.v2.openapi.yaml --execute --allow-destructive

# (`apply` is a compatible alias for `sync`, also dry-run by default)
schematic apply --dsn "$DATABASE_URL" --to examples/kitchensink/master.v1.openapi.yaml --dry-run=false

# 4. Verify zero drift in CI/CD
schematic verify --dsn "$DATABASE_URL" --target examples/kitchensink/master.v2.openapi.yaml

# 5. Compile snapshots and cut versioned releases
schematic snapshot build --spec examples/kitchensink/master.v1.openapi.yaml --out v0.1.0.snapshot.json
schematic snapshot pull --dsn "$DATABASE_URL" --out live.snapshot.json
schematic release --version v0.1.0 --spec examples/kitchensink/master.v1.openapi.yaml --dir schema/snapshots
```

Use `--log-format json` before any subcommand for structured JSON logs (`log/slog`).

---

## Mode 2: Embedded Go Library

Embed your OpenAPI spec directly in your Go binary and sync on startup using `*pgxpool.Pool`, `*sql.DB`, or any PostgreSQL/MySQL/SQLite DSN:

```go
package main

import (
	"context"
	_ "embed"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ondrej-li/schematic"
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

### Key Library APIs (`github.com/ondrej-li/schematic`)

- **Sources:** `FromDSN`, `FromPostgresDSN`, `FromPostgresConn`, `FromMySQLDSN`, `FromSQLiteDSN`, `FromSQLDB`, `FromOpenAPIFile`, `FromOpenAPIFileForDialect`, `FromOpenAPIBytes`, `FromOpenAPIBytesForDialect`, `FromOpenAPIFS`, `FromSnapshotFile`, `FromSnapshotBytes`, `FromSnapshotFS`, `FromSnapshot`, `FromEmpty`, `WithRelease`
- **Extraction & Export:** `ExtractDSN`, `ExtractSQLDB`, `RenderSchemaSQL`, `ExportOpenAPIYAML`, `ExportOpenAPIJSON`
- **Sync & Apply:** `SyncDSN`, `SyncSQLDB`, `SyncPool`, `SyncConn`, `ApplyPlanDSN`, `ApplyPlanSQLDB`, `ApplyPlanPool`, `ApplyPlanConn`
- **Diff & Verify:** `BuildSnapshot`, `Diff`, `RenderSQL`, `RenderSQLForDialect`, `RenderText`, `VerifyDSN`, `VerifySQLDB`, `VerifyPool`, `VerifyConn`
- **Release Automation:** `CutRelease`

---

## OpenAPI `x-db-*` Extension Reference

| Scope | Extension | Description |
| :--- | :--- | :--- |
| Document | `x-db-dialect` | Target SQL dialect (`postgres`, `mysql`, `sqlite`) |
| Document | `x-db-extensions` | PostgreSQL extensions (e.g., `postgis`, `pgcrypto`) |
| Document | `x-db-functions` | SQL/PLpgSQL functions (e.g., trigger functions) |
| Schema | `x-db-table` | Table name (string or `{name, schema}`) |
| Schema | `x-db-indexes` | Composite, partial, unique, or GiST/GIN indexes |
| Schema | `x-db-constraints` | Table-level `PRIMARY KEY`, `CHECK`, `UNIQUE`, or `FOREIGN KEY` constraints |
| Schema | `x-db-triggers` | Table triggers |
| Schema | `x-db-backfills` | Idempotent Phase C expand-and-contract SQL backfills (ordered by `depends_on`) |
| Property | `x-db-pk` | Primary key column (`true`) |
| Property | `x-db-auto-increment` | Auto-increment / identity column (`true`) |
| Property | `x-db-type` | Explicit SQL/PostGIS type (e.g., `geometry(Point, 4326)`, `varchar(255)`) |
| Property | `x-db-fk` | Foreign key shorthand (`users(id) ON DELETE CASCADE`) or object |
| Property | `x-db-default` | SQL default expression (e.g., `gen_random_uuid()`, `now()`, `CURRENT_TIMESTAMP`) |
| Property | `x-db-unique` | Single-column unique constraint (`true`) |
| Property | `x-db-index` | Single-column index (`true` or `{name, method, unique, where}`) |
| Property | `x-db-renamed-from` | Explicit column rename tracking (avoids destructive drop+add) |

---

## Development & Testing

```bash
# Run unit tests + zero-setup live SQLite integration tests
go test -race -v ./...

# Run live PostgreSQL 17 + PostGIS integration tests
SCHEMATIC_TEST_DATABASE_URL="postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable" \
  go test -race -v ./...

# Run live MySQL integration tests
SCHEMATIC_TEST_MYSQL_DSN="mysql://root:root@127.0.0.1:3306/schematic_test" \
  go test -race -v ./...

# Run all local hygiene checks (fmt, imports, fix, vet, staticcheck, govulncheck, test, build)
make check
```

## Contributing, Security & License

- Contributions are welcome — please read [CONTRIBUTING.md](CONTRIBUTING.md) and our [Code of Conduct](CODE_OF_CONDUCT.md).
- Release history is tracked in [CHANGELOG.md](CHANGELOG.md).
- To report a security issue privately, see [SECURITY.md](SECURITY.md).
- Licensed under the [MIT License](LICENSE).
