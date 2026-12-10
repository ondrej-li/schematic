package schematic

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/openapi"
	"github.com/ondrej-li/schematic/snapshot"
)

// Source loads a canonical database Snapshot from an OpenAPI specification,
// a stored snapshot JSON, an empty baseline, or a live PostgreSQL database.
type Source interface {
	Load(ctx context.Context) (*snapshot.Snapshot, error)
}

// SourceFunc adapts a plain function to the Source interface.
type SourceFunc func(ctx context.Context) (*snapshot.Snapshot, error)

// Load invokes f(ctx).
func (f SourceFunc) Load(ctx context.Context) (*snapshot.Snapshot, error) {
	return f(ctx)
}

// FromEmpty returns a Source representing an empty PostgreSQL database.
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

// FromOpenAPIBytes compiles raw OpenAPI 3.1 YAML bytes (ideal for //go:embed []byte).
func FromOpenAPIBytes(data []byte) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		return openapi.ParseBytes(data)
	})
}

// FromOpenAPIFS compiles an OpenAPI 3.1 YAML file from an fs.FS (ideal for //go:embed embed.FS).
func FromOpenAPIFS(fsys fs.FS, path string) Source {
	return SourceFunc(func(context.Context) (*snapshot.Snapshot, error) {
		b, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, fmt.Errorf("read embedded openapi spec %s: %w", path, err)
		}
		return openapi.ParseBytes(b)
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
		return introspect.FromDSN(ctx, dsn, io)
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
	if in.Schema != "" {
		out.Schema = in.Schema
	}
	if in.ExcludeTables != nil {
		out.ExcludeTables = in.ExcludeTables
	}
	return out
}
