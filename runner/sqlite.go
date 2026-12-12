package runner

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/snapshot"
	"github.com/ondrej-li/schematic/sqlgen"
)

func applySQLite(ctx context.Context, db *sql.DB, plan *diff.Plan, opts Options) (*Result, error) {
	opts = opts.withDefaults()
	script := sqlgen.RenderForDialect(plan, snapshot.DialectSQLite)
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
			"dialect", snapshot.DialectSQLite,
			"phase_a", len(script.PhaseA),
			"phase_c", len(script.PhaseC))
		return res, nil
	}

	// Pin a single connection so PRAGMA settings and transactions stay scoped to one session.
	conn, err := db.Conn(ctx)
	if err != nil {
		return res, fmt.Errorf("acquire sqlite connection: %w", err)
	}
	defer conn.Close()

	busyMs := max(int(opts.DefaultLockTimeout.Milliseconds()), 100)
	_, _ = conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout = %d", busyMs))

	if err := ensureSQLiteMetaTables(ctx, conn); err != nil {
		return res, err
	}

	// Determine whether any active Phase A statement requires foreign_keys = OFF (12-step table rebuild).
	needsFKOff := false
	for _, stmt := range script.PhaseA {
		if stmt.Destructive && !opts.AllowDestructive {
			continue
		}
		if stmt.RequiresFKOff {
			needsFKOff = true
			break
		}
	}

	if len(script.PhaseA) > 0 {
		executed, skipped, err := runSQLitePhaseA(ctx, conn, script.PhaseA, opts, needsFKOff)
		res.ExecutedPhaseA = executed
		res.SkippedDestruct += skipped
		if err != nil {
			return res, fmt.Errorf("phase A failed: %w", err)
		}
	}

	for _, stmt := range script.PhaseC {
		var count int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM "schema_backfills" WHERE "id" = ?`, stmt.BackfillID).Scan(&count); err != nil {
			return res, fmt.Errorf("check sqlite backfill %q: %w", stmt.BackfillID, err)
		}
		if count > 0 {
			res.SkippedBackfills++
			opts.Logger.Info("backfill already applied; skipping", "backfill_id", stmt.BackfillID)
			continue
		}
		if _, err := conn.ExecContext(ctx, stmt.SQL); err != nil {
			return res, fmt.Errorf("phase C backfill %q: %w", stmt.BackfillID, err)
		}
		if _, err := conn.ExecContext(ctx, `INSERT INTO "schema_backfills" ("id", "applied_at") VALUES (?, CURRENT_TIMESTAMP)`, stmt.BackfillID); err != nil {
			return res, fmt.Errorf("record sqlite backfill %q: %w", stmt.BackfillID, err)
		}
		res.ExecutedPhaseC++
	}

	if plan.ToDigest != "" {
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO "schema_releases" ("release_version", "digest", "applied_at") VALUES (?, ?, CURRENT_TIMESTAMP)`,
			plan.ToRelease, plan.ToDigest); err != nil {
			return res, fmt.Errorf("record sqlite schema_releases: %w", err)
		}
	}

	return res, nil
}

func runSQLitePhaseA(ctx context.Context, conn *sql.Conn, stmts []sqlgen.Statement, opts Options, needsFKOff bool) (executed int, skipped int, err error) {
	if needsFKOff {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
			return 0, 0, fmt.Errorf("disable sqlite foreign_keys for table rebuild: %w", err)
		}
		defer func() {
			_, _ = conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
		}()
	}

	err = execWithLockRetry(ctx, opts, isSQLiteBusyErr, func() error {
		executed = 0
		skipped = 0
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		for _, stmt := range stmts {
			if stmt.Destructive && !opts.AllowDestructive {
				skipped++
				opts.Logger.Warn("skipping destructive sqlite DDL statement", "summary", stmt.Summary)
				continue
			}
			for _, sub := range stmt.EffectiveStatements() {
				if _, err := tx.ExecContext(ctx, sub); err != nil {
					return fmt.Errorf("%s: %w", stmt.Summary, err)
				}
			}
			executed++
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return executed, skipped, err
	}

	if needsFKOff {
		rows, err := conn.QueryContext(ctx, "PRAGMA foreign_key_check")
		if err != nil {
			return executed, skipped, fmt.Errorf("sqlite foreign_key_check: %w", err)
		}
		defer rows.Close()
		if rows.Next() {
			var tbl, parent string
			var rowid, fkid sql.NullInt64
			_ = rows.Scan(&tbl, &rowid, &parent, &fkid)
			return executed, skipped, fmt.Errorf("sqlite foreign_key_check failed on table %q referencing %q", tbl, parent)
		}
	}

	return executed, skipped, nil
}

func ensureSQLiteMetaTables(ctx context.Context, conn *sql.Conn) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS "schema_releases" (
			"id" INTEGER PRIMARY KEY AUTOINCREMENT,
			"release_version" TEXT NOT NULL DEFAULT '',
			"digest" TEXT NOT NULL,
			"applied_at" TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS "schema_backfills" (
			"id" TEXT PRIMARY KEY,
			"applied_at" TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
	}
	for _, s := range stmts {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("ensure sqlite schematic metadata tables: %w", err)
		}
	}
	return nil
}

func isSQLiteBusyErr(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") || strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "sqlite_locked")
}
