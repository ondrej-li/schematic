package schematic

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"

	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/openapi"
	"github.com/ondrej-li/schematic/snapshot"
)

// Source loads a canonical database Snapshot from an OpenAPI specification,
// a stored snapshot JSON, an empty baseline, or a live database (PostgreSQL, MySQL, or SQLite).
type Source interface {
	Load(ctx context.Context) (*snapshot.Snapshot, error)
}

// SourceFunc adapts a plain function to the Source interface.
type SourceFunc func(ctx context.Context) (*snapshot.Snapshot, error)

// Load invokes f(ctx).
func (f SourceFunc) Load(ctx context.Context) (*snapshot.Snapshot, error) {
	return f(ctx)
}

// FromEmpty returns a Source representing an empty database.
func FromEmpty() Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return snapshot.Empty(), nil
	})
}

// FromSnapshot wraps an already constructed Snapshot as a Source.
func FromSnapshot(snap *snapshot.Snapshot) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		if snap == nil {
			return snapshot.Empty(), nil
		}
		snap.Normalize()
		return snap, nil
	})
}

// FromOpenAPIFile compiles an OpenAPI 3.1 YAML specification from disk.
func FromOpenAPIFile(path string) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return openapi.ParseFile(path)
	})
}

// FromOpenAPIFileForDialect compiles an OpenAPI 3.1 YAML specification for a specific SQL dialect.
func FromOpenAPIFileForDialect(path string, dialect snapshot.Dialect) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return openapi.ParseFileForDialect(path, dialect)
	})
}

// FromOpenAPIBytes compiles raw OpenAPI 3.1 YAML bytes (ideal for //go:embed []byte).
func FromOpenAPIBytes(data []byte) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return openapi.ParseBytes(data)
	})
}

// FromOpenAPIBytesForDialect compiles raw OpenAPI 3.1 YAML bytes for a specific SQL dialect.
func FromOpenAPIBytesForDialect(data []byte, dialect snapshot.Dialect) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return openapi.ParseBytesForDialect(data, dialect)
	})
}

// FromOpenAPIFS compiles an OpenAPI 3.1 YAML file from an fs.FS (ideal for //go:embed embed.FS).
func FromOpenAPIFS(fsys fs.FS, path string) Source {
	return FromOpenAPIFSForDialect(fsys, path, "")
}

// FromOpenAPIFSForDialect compiles an OpenAPI 3.1 YAML file from an fs.FS for a specific SQL dialect.
func FromOpenAPIFSForDialect(fsys fs.FS, path string, dialect snapshot.Dialect) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		b, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, fmt.Errorf("read embedded openapi spec %s: %w", path, err)
		}
		return openapi.ParseBytesForDialect(b, dialect)
	})
}

// FromSnapshotFile loads a previously compiled canonical snapshot JSON file from disk.
func FromSnapshotFile(path string) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return snapshot.Load(path)
	})
}

// FromSnapshotBytes unmarshals a canonical snapshot JSON payload from memory.
func FromSnapshotBytes(data []byte) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return snapshot.ParseBytes(data)
	})
}

// FromSnapshotFS loads a canonical snapshot JSON file from an fs.FS (e.g. embed.FS).
func FromSnapshotFS(fsys fs.FS, path string) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		b, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, fmt.Errorf("read embedded snapshot %s: %w", path, err)
		}
		return snapshot.ParseBytes(b)
	})
}

// FromDSN introspects a live PostgreSQL, MySQL, or SQLite database via dsn.
// Dialect is auto-detected from dsn unless opts.Dialect is specified.
func FromDSN(dsn string, opts ...introspect.Options) Source {
	return SourceFunc(func(ctx context.Context) (*snapshot.Snapshot, error) {
		if dsn == "" {
			return nil, errors.New("database DSN is required")
		}
		io := introspect.DefaultOptions()
		if len(opts) > 0 {
			io = mergeIntrospectOptions(opts[0])
		}
		return introspect.FromDSN(ctx, dsn, io)
	})
}

// FromPostgresDSN introspects a live PostgreSQL/PostGIS database via dsn.
func FromPostgresDSN(dsn string, opts ...introspect.Options) Source {
	return SourceFunc(func(ctx context.Context) (*snapshot.Snapshot, error) {
		if dsn == "" {
			return nil, errors.New("postgres DSN is required")
		}
		io := introspect.DefaultOptions()
		if len(opts) > 0 {
			io = mergeIntrospectOptions(opts[0])
		}
		io.Dialect = snapshot.DialectPostgres
		return introspect.FromPostgresDSN(ctx, dsn, io)
	})
}

// FromMySQLDSN introspects a live MySQL/MariaDB database via dsn.
func FromMySQLDSN(dsn string, opts ...introspect.Options) Source {
	return SourceFunc(func(ctx context.Context) (*snapshot.Snapshot, error) {
		if dsn == "" {
			return nil, errors.New("mysql DSN is required")
		}
		io := introspect.DefaultOptions()
		if len(opts) > 0 {
			io = mergeIntrospectOptions(opts[0])
		}
		io.Dialect = snapshot.DialectMySQL
		return introspect.FromMySQLDSN(ctx, dsn, io)
	})
}

// FromSQLiteDSN introspects a live SQLite database via dsn or file path.
func FromSQLiteDSN(dsn string, opts ...introspect.Options) Source {
	return SourceFunc(func(ctx context.Context) (*snapshot.Snapshot, error) {
		if dsn == "" {
			return nil, errors.New("sqlite DSN is required")
		}
		io := introspect.DefaultOptions()
		if len(opts) > 0 {
			io = mergeIntrospectOptions(opts[0])
		}
		io.Dialect = snapshot.DialectSQLite
		return introspect.FromSQLiteDSN(ctx, dsn, io)
	})
}

// FromSQLDB introspects a live MySQL or SQLite database over an existing *sql.DB.
func FromSQLDB(db *sql.DB, dialect snapshot.Dialect, opts ...introspect.Options) Source {
	return SourceFunc(func(ctx context.Context) (*snapshot.Snapshot, error) {
		if db == nil {
			return nil, errors.New("sql.DB is nil")
		}
		io := introspect.DefaultOptions()
		if len(opts) > 0 {
			io = mergeIntrospectOptions(opts[0])
		}
		io.Dialect = dialect
		return introspect.FromSQLDB(ctx, db, dialect, io)
	})
}

// FromPostgresConn introspects a live PostgreSQL/PostGIS database over an existing connection.
func FromPostgresConn(q introspect.Queryer, opts ...introspect.Options) Source {
	return SourceFunc(func(ctx context.Context) (*snapshot.Snapshot, error) {
		if q == nil {
			return nil, errors.New("postgres connection is nil")
		}
		io := introspect.DefaultOptions()
		if len(opts) > 0 {
			io = mergeIntrospectOptions(opts[0])
		}
		io.Dialect = snapshot.DialectPostgres
		return introspect.FromConn(ctx, q, io)
	})
}

// WithRelease wraps src and stamps release onto the loaded Snapshot.
func WithRelease(src Source, release string) Source {
	return SourceFunc(func(ctx context.Context) (*snapshot.Snapshot, error) {
		snap, err := src.Load(ctx)
		if err != nil {
			return nil, err
		}
		snap.Release = release
		return snap, nil
	})
}

func mergeIntrospectOptions(in introspect.Options) introspect.Options {
	out := introspect.DefaultOptions()
	if in.Dialect != "" {
		out.Dialect = in.Dialect
	}
	if in.Schema != "" {
		out.Schema = in.Schema
	}
	if in.ExcludeTables != nil {
		out.ExcludeTables = in.ExcludeTables
	}
	return out
}
