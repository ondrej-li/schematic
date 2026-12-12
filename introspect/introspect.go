package introspect

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/ondrej-li/schematic/snapshot"
)

// Options configures live database catalog introspection across PostgreSQL, MySQL, and SQLite.
type Options struct {
	Dialect       snapshot.Dialect
	Schema        string
	ExcludeTables map[string]bool
}

// DefaultOptions returns introspection defaults, excluding PostGIS system tables
// and schematic metadata tables. Schema defaults to each dialect's standard namespace
// ("public" for PostgreSQL, current database for MySQL, "main" for SQLite).
func DefaultOptions() Options {
	return Options{
		ExcludeTables: map[string]bool{
			"spatial_ref_sys":   true,
			"schema_releases":   true,
			"schema_backfills":  true,
			"data_sync_history": true,
		},
	}
}

// DetectDialect infers the SQL database dialect from a DSN string.
func DetectDialect(dsn string) (snapshot.Dialect, error) {
	s := strings.TrimSpace(dsn)
	if s == "" {
		return "", errors.New("database DSN is empty")
	}
	low := strings.ToLower(s)
	switch {
	case strings.HasPrefix(low, "postgres://"), strings.HasPrefix(low, "postgresql://"):
		return snapshot.DialectPostgres, nil
	case strings.HasPrefix(low, "mysql://"), strings.HasPrefix(low, "mariadb://"):
		return snapshot.DialectMySQL, nil
	case strings.HasPrefix(low, "sqlite://"), strings.HasPrefix(low, "sqlite3://"),
		strings.HasPrefix(low, "file:"), low == ":memory:":
		return snapshot.DialectSQLite, nil
	case strings.Contains(low, "@tcp("), strings.Contains(low, "@unix("):
		return snapshot.DialectMySQL, nil
	case strings.HasSuffix(low, ".db"), strings.HasSuffix(low, ".sqlite"), strings.HasSuffix(low, ".sqlite3"):
		return snapshot.DialectSQLite, nil
	case strings.Contains(low, "host="), strings.Contains(low, "dbname="):
		return snapshot.DialectPostgres, nil
	default:
		return "", fmt.Errorf("cannot detect database dialect from DSN (specify --dialect postgres|mysql|sqlite)")
	}
}

// FromDSN connects to a PostgreSQL, MySQL, or SQLite database via dsn,
// introspects its live schema, and returns a normalized Snapshot.
func FromDSN(ctx context.Context, dsn string, opts Options) (*snapshot.Snapshot, error) {
	dialect := opts.Dialect
	if dialect == "" {
		detected, err := DetectDialect(dsn)
		if err != nil {
			return nil, err
		}
		dialect = detected
	}
	opts.Dialect = dialect

	switch dialect {
	case snapshot.DialectPostgres:
		return FromPostgresDSN(ctx, dsn, opts)
	case snapshot.DialectMySQL:
		return FromMySQLDSN(ctx, dsn, opts)
	case snapshot.DialectSQLite:
		return FromSQLiteDSN(ctx, dsn, opts)
	default:
		return nil, fmt.Errorf("unsupported dialect %q", dialect)
	}
}

// FromSQLDB introspects a live schema from an existing standard *sql.DB connection.
func FromSQLDB(ctx context.Context, db *sql.DB, dialect snapshot.Dialect, opts Options) (*snapshot.Snapshot, error) {
	if db == nil {
		return nil, errors.New("sql.DB is nil")
	}
	opts.Dialect = dialect
	switch dialect {
	case snapshot.DialectMySQL:
		return FromMySQLDB(ctx, db, opts)
	case snapshot.DialectSQLite:
		return FromSQLiteDB(ctx, db, opts)
	default:
		return nil, fmt.Errorf("FromSQLDB supports mysql and sqlite (got %q; use FromConn for pgx PostgreSQL)", dialect)
	}
}
