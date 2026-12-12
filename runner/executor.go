package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/snapshot"
	"github.com/ondrej-li/schematic/sqlgen"
)

const (
	DefaultAdvisoryLockKey = "schematic_lock"
	pgErrLockNotAvailable  = "55P03"
)

// Options controls live-safe execution behavior.
type Options struct {
	Dialect            snapshot.Dialect
	Schema             string
	DryRun             bool
	AllowDestructive   bool
	Strict             bool
	DefaultLockTimeout time.Duration
	MaxLockRetries     int
	LockRetryBaseDelay time.Duration
	AdvisoryLockKey    string
	Logger             *slog.Logger
}

func (o *Options) withDefaults() Options {
	out := *o
	if out.DefaultLockTimeout <= 0 {
		out.DefaultLockTimeout = 2 * time.Second
	}
	if out.MaxLockRetries <= 0 {
		out.MaxLockRetries = 5
	}
	if out.LockRetryBaseDelay <= 0 {
		out.LockRetryBaseDelay = 250 * time.Millisecond
	}
	if out.AdvisoryLockKey == "" {
		out.AdvisoryLockKey = DefaultAdvisoryLockKey
	}
	if out.Logger == nil {
		out.Logger = slog.Default()
	}
	return out
}

// Tx abstracts a PostgreSQL transaction for testability.
type Tx interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// DB abstracts a PostgreSQL connection for testability.
type DB interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (Tx, error)
}

// pgxConnAdapter wraps *pgx.Conn to satisfy DB.
type pgxConnAdapter struct {
	conn *pgx.Conn
}

func (a *pgxConnAdapter) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return a.conn.Exec(ctx, sql, args...)
}

func (a *pgxConnAdapter) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return a.conn.QueryRow(ctx, sql, args...)
}

func (a *pgxConnAdapter) Begin(ctx context.Context) (Tx, error) {
	return a.conn.Begin(ctx)
}

// Result summarizes what was executed or skipped during Apply.
type Result struct {
	DryRun           bool          `json:"dry_run"`
	ExecutedPhaseA   int           `json:"executed_phase_a"`
	ExecutedPhaseB   int           `json:"executed_phase_b"`
	ExecutedPhaseC   int           `json:"executed_phase_c"`
	SkippedDestruct  int           `json:"skipped_destructive"`
	SkippedBackfills int           `json:"skipped_backfills"`
	Script           sqlgen.Script `json:"script"`
}

// AdaptPGXConn wraps an existing *pgx.Conn to satisfy DB.
// Callers using a *pgxpool.Pool should acquire a dedicated *pgxpool.Conn first
// and pass poolConn.Conn() so session-level advisory locks remain pinned to a
// single PostgreSQL backend connection.
func AdaptPGXConn(conn *pgx.Conn) DB {
	return &pgxConnAdapter{conn: conn}
}

// ApplyToConn executes plan safely over an existing *pgx.Conn.
func ApplyToConn(ctx context.Context, conn *pgx.Conn, plan *diff.Plan, opts Options) (*Result, error) {
	if opts.Dialect == "" {
		opts.Dialect = snapshot.DialectPostgres
	}
	return Apply(ctx, AdaptPGXConn(conn), plan, opts)
}

// ApplyToSQLDB executes plan safely over an existing *sql.DB for MySQL or SQLite.
func ApplyToSQLDB(ctx context.Context, db *sql.DB, dialect snapshot.Dialect, plan *diff.Plan, opts Options) (*Result, error) {
	opts.Dialect = dialect
	if opts.DryRun {
		return dryRunPlan(plan, opts)
	}
	if db == nil {
		return nil, errors.New("sql.DB is nil")
	}
	switch dialect {
	case snapshot.DialectMySQL:
		return applyMySQL(ctx, db, plan, opts)
	case snapshot.DialectSQLite:
		return applySQLite(ctx, db, plan, opts)
	default:
		return nil, fmt.Errorf("ApplyToSQLDB supports mysql and sqlite (got %q; use ApplyToConn for pgx PostgreSQL)", dialect)
	}
}

// ApplyToDSN connects to PostgreSQL, MySQL, or SQLite via dsn and executes plan safely.
func ApplyToDSN(ctx context.Context, dsn string, plan *diff.Plan, opts Options) (*Result, error) {
	dialect := opts.Dialect
	if dialect == "" && dsn != "" {
		if detected, err := introspect.DetectDialect(dsn); err == nil {
			dialect = detected
		}
	}
	if dialect == "" && plan != nil && plan.Dialect != "" {
		dialect = plan.Dialect
	}
	if dialect == "" {
		dialect = snapshot.DialectPostgres
	}
	opts.Dialect = dialect

	if opts.DryRun {
		return dryRunPlan(plan, opts)
	}
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("database DSN is required")
	}

	switch dialect {
	case snapshot.DialectMySQL:
		db, err := sql.Open("mysql", introspect.NormalizeMySQLDSN(dsn))
		if err != nil {
			return nil, fmt.Errorf("open mysql: %w", err)
		}
		defer db.Close()
		if err := db.PingContext(ctx); err != nil {
			return nil, fmt.Errorf("connect mysql: %w", err)
		}
		return applyMySQL(ctx, db, plan, opts)

	case snapshot.DialectSQLite:
		db, err := sql.Open("sqlite", introspect.NormalizeSQLiteDSN(dsn))
		if err != nil {
			return nil, fmt.Errorf("open sqlite: %w", err)
		}
		defer db.Close()
		if err := db.PingContext(ctx); err != nil {
			return nil, fmt.Errorf("connect sqlite: %w", err)
		}
		return applySQLite(ctx, db, plan, opts)

	default:
		conn, err := pgx.Connect(ctx, dsn)
		if err != nil {
			return nil, fmt.Errorf("connect postgres: %w", err)
		}
		defer conn.Close(ctx)
		return ApplyToConn(ctx, conn, plan, opts)
	}
}

func dryRunPlan(plan *diff.Plan, opts Options) (*Result, error) {
	opts = opts.withDefaults()
	dialect := opts.Dialect
	if dialect == "" && plan != nil {
		dialect = plan.Dialect
	}
	script := sqlgen.RenderForDialect(plan, dialect)
	res := &Result{
		DryRun: true,
		Script: script,
	}
	if plan == nil || plan.IsEmpty() {
		opts.Logger.Info("schema is already up to date", "digest", script.ToDigest)
		return res, nil
	}
	if err := checkDestructiveGuardrail(plan, opts); err != nil {
		return res, err
	}
	opts.Logger.Info("dry-run enabled; no statements executed",
		"dialect", script.Dialect,
		"phase_a", len(script.PhaseA),
		"phase_b", len(script.PhaseB),
		"phase_c", len(script.PhaseC))
	return res, nil
}

func checkDestructiveGuardrail(plan *diff.Plan, opts Options) error {
	if plan.HasDestructive() && !opts.AllowDestructive {
		if opts.Strict {
			return fmt.Errorf("plan contains %d destructive operation(s); re-run with --allow-destructive to execute", len(plan.DestructiveOps()))
		}
		opts.Logger.Warn("destructive operations detected and will be skipped (pass --allow-destructive to execute)",
			"count", len(plan.DestructiveOps()))
	}
	return nil
}

// Apply executes plan against a PostgreSQL DB using advisory locking, lock_timeout retries,
// destructive guardrails, and three-phase (Phase A/B/C) execution.
func Apply(ctx context.Context, db DB, plan *diff.Plan, opts Options) (*Result, error) {
	opts = opts.withDefaults()
	dialect := opts.Dialect
	if dialect == "" && plan != nil && plan.Dialect != "" {
		dialect = plan.Dialect
	}
	if dialect == "" {
		dialect = snapshot.DialectPostgres
	}
	script := sqlgen.RenderForDialect(plan, dialect)
	res := &Result{
		DryRun: opts.DryRun,
		Script: script,
	}

	if plan == nil || plan.IsEmpty() {
		opts.Logger.Info("schema is already up to date", "digest", script.ToDigest)
		return res, nil
	}

	if err := checkDestructiveGuardrail(plan, opts); err != nil {
		return res, err
	}

	if opts.DryRun {
		opts.Logger.Info("dry-run enabled; no statements executed",
			"dialect", script.Dialect,
			"phase_a", len(script.PhaseA),
			"phase_b", len(script.PhaseB),
			"phase_c", len(script.PhaseC))
		return res, nil
	}

	pgSchema := opts.Schema
	if pgSchema == "" {
		pgSchema = "public"
	}

	// Acquire session-level advisory lock to serialize concurrent Kubernetes replica boots.
	if _, err := db.Exec(ctx, "SELECT pg_advisory_lock(hashtext($1))", opts.AdvisoryLockKey); err != nil {
		return res, fmt.Errorf("acquire advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = db.Exec(unlockCtx, "SELECT pg_advisory_unlock(hashtext($1))", opts.AdvisoryLockKey)
	}()

	if err := ensureMetaTables(ctx, db, pgSchema); err != nil {
		return res, err
	}

	// Phase A: Transactional DDL with short lock_timeout and bounded retries.
	if len(script.PhaseA) > 0 {
		executed, skipped, err := runPhaseA(ctx, db, script.PhaseA, opts)
		res.ExecutedPhaseA = executed
		res.SkippedDestruct += skipped
		if err != nil {
			return res, fmt.Errorf("phase A failed: %w", err)
		}
	}

	// Phase B: Non-transactional DDL (CREATE/DROP INDEX CONCURRENTLY, VALIDATE CONSTRAINT).
	for _, stmt := range script.PhaseB {
		if stmt.Destructive && !opts.AllowDestructive {
			res.SkippedDestruct++
			opts.Logger.Warn("skipping destructive phase B statement", "summary", stmt.Summary)
			continue
		}
		if err := execWithLockRetry(ctx, opts, isLockTimeoutErr, func() error {
			_, err := db.Exec(ctx, stmt.SQL)
			return err
		}); err != nil {
			return res, fmt.Errorf("phase B (%s): %w", stmt.Summary, err)
		}
		res.ExecutedPhaseB++
	}

	backfillsTbl := pgMetaTable(pgSchema, "schema_backfills")
	releasesTbl := pgMetaTable(pgSchema, "schema_releases")

	// Phase C: Optional expand-and-contract backfills tracked in schema_backfills.
	for _, stmt := range script.PhaseC {
		var alreadyDone bool
		err := db.QueryRow(ctx, fmt.Sprintf("SELECT EXISTS(SELECT 1 FROM %s WHERE id = $1)", backfillsTbl), stmt.BackfillID).Scan(&alreadyDone)
		if err != nil {
			return res, fmt.Errorf("check backfill %q: %w", stmt.BackfillID, err)
		}
		if alreadyDone {
			res.SkippedBackfills++
			opts.Logger.Info("backfill already applied; skipping", "backfill_id", stmt.BackfillID)
			continue
		}
		if _, err := db.Exec(ctx, stmt.SQL); err != nil {
			return res, fmt.Errorf("phase C backfill %q: %w", stmt.BackfillID, err)
		}
		if _, err := db.Exec(ctx, fmt.Sprintf("INSERT INTO %s (id, applied_at) VALUES ($1, now())", backfillsTbl), stmt.BackfillID); err != nil {
			return res, fmt.Errorf("record backfill %q: %w", stmt.BackfillID, err)
		}
		res.ExecutedPhaseC++
	}

	// Record applied release/digest in schema_releases.
	if plan.ToDigest != "" {
		_, err := db.Exec(ctx,
			fmt.Sprintf("INSERT INTO %s (release_version, digest, applied_at) VALUES ($1, $2, now())", releasesTbl),
			plan.ToRelease, plan.ToDigest)
		if err != nil {
			return res, fmt.Errorf("record schema_releases: %w", err)
		}
	}

	return res, nil
}

func runPhaseA(ctx context.Context, db DB, stmts []sqlgen.Statement, opts Options) (executed int, skipped int, err error) {
	err = execWithLockRetry(ctx, opts, isLockTimeoutErr, func() error {
		executed = 0
		skipped = 0
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()

		for _, stmt := range stmts {
			if stmt.Destructive && !opts.AllowDestructive {
				skipped++
				opts.Logger.Warn("skipping destructive phase A statement", "summary", stmt.Summary)
				continue
			}
			timeout := opts.DefaultLockTimeout.String()
			if valid, ok := sqlgen.ValidateLockTimeout(stmt.LockTimeout); ok {
				timeout = valid
			} else if strings.TrimSpace(stmt.LockTimeout) != "" {
				return fmt.Errorf("invalid lock_timeout %q on %s", stmt.LockTimeout, stmt.Summary)
			}
			if _, err := tx.Exec(ctx, "SELECT set_config('lock_timeout', $1, true)", timeout); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, stmt.SQL); err != nil {
				return fmt.Errorf("%s: %w", stmt.Summary, err)
			}
			executed++
		}
		return tx.Commit(ctx)
	})
	return executed, skipped, err
}

func ensureMetaTables(ctx context.Context, db DB, schema string) error {
	releasesTbl := pgMetaTable(schema, "schema_releases")
	backfillsTbl := pgMetaTable(schema, "schema_backfills")
	ddl := fmt.Sprintf(`
		CREATE TABLE IF NOT EXISTS %s (
			id BIGSERIAL PRIMARY KEY,
			release_version TEXT NOT NULL DEFAULT '',
			digest TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE TABLE IF NOT EXISTS %s (
			id TEXT PRIMARY KEY,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		);`, releasesTbl, backfillsTbl)
	if _, err := db.Exec(ctx, ddl); err != nil {
		return fmt.Errorf("ensure schematic metadata tables: %w", err)
	}
	return nil
}

func pgMetaTable(schema, table string) string {
	if schema == "" || schema == "public" {
		return table
	}
	return `"` + strings.ReplaceAll(schema, `"`, `""`) + `"."` + table + `"`
}

func execWithLockRetry(ctx context.Context, opts Options, isRetryable func(error) bool, fn func() error) error {
	var lastErr error
	for attempt := 1; attempt <= opts.MaxLockRetries; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		lastErr = err
		if !isRetryable(err) || attempt == opts.MaxLockRetries {
			return err
		}
		delay := opts.LockRetryBaseDelay * time.Duration(1<<(attempt-1))
		opts.Logger.Warn("lock contention encountered; retrying",
			"attempt", attempt,
			"max_retries", opts.MaxLockRetries,
			"backoff", delay.String())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return lastErr
}

func isLockTimeoutErr(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == pgErrLockNotAvailable
	}
	return false
}
