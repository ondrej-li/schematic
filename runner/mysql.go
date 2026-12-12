package runner

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/snapshot"
	"github.com/ondrej-li/schematic/sqlgen"
)

func applyMySQL(ctx context.Context, db *sql.DB, plan *diff.Plan, opts Options) (*Result, error) {
	opts = opts.withDefaults()
	script := sqlgen.RenderForDialect(plan, snapshot.DialectMySQL)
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
			"dialect", snapshot.DialectMySQL,
			"phase_a", len(script.PhaseA),
			"phase_c", len(script.PhaseC))
		return res, nil
	}

	// Pin a single session connection so GET_LOCK and RELEASE_LOCK share one MySQL session.
	conn, err := db.Conn(ctx)
	if err != nil {
		return res, fmt.Errorf("acquire mysql session connection: %w", err)
	}
	defer conn.Close()

	lockWaitSec := max(int(math.Ceil(opts.DefaultLockTimeout.Seconds())), 1)
	var lockAcquired sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", opts.AdvisoryLockKey, lockWaitSec*opts.MaxLockRetries).Scan(&lockAcquired); err != nil {
		return res, fmt.Errorf("acquire mysql advisory lock: %w", err)
	}
	if !lockAcquired.Valid || lockAcquired.Int64 != 1 {
		return res, fmt.Errorf("timed out acquiring mysql advisory lock %q", opts.AdvisoryLockKey)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var released sql.NullInt64
		_ = conn.QueryRowContext(unlockCtx, "SELECT RELEASE_LOCK(?)", opts.AdvisoryLockKey).Scan(&released)
	}()

	_, _ = conn.ExecContext(ctx, "SET SESSION lock_wait_timeout = ?", lockWaitSec)

	if err := ensureMySQLMetaTables(ctx, conn); err != nil {
		return res, err
	}

	for _, stmt := range script.PhaseA {
		if stmt.Destructive && !opts.AllowDestructive {
			res.SkippedDestruct++
			opts.Logger.Warn("skipping destructive mysql DDL statement", "summary", stmt.Summary)
			continue
		}
		for _, sub := range stmt.EffectiveStatements() {
			if err := execWithLockRetry(ctx, opts, isMySQLLockErr, func() error {
				_, err := conn.ExecContext(ctx, sub)
				return err
			}); err != nil {
				return res, fmt.Errorf("phase A (%s): %w", stmt.Summary, err)
			}
		}
		res.ExecutedPhaseA++
	}

	for _, stmt := range script.PhaseC {
		var count int
		if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM `schema_backfills` WHERE `id` = ?", stmt.BackfillID).Scan(&count); err != nil {
			return res, fmt.Errorf("check mysql backfill %q: %w", stmt.BackfillID, err)
		}
		if count > 0 {
			res.SkippedBackfills++
			opts.Logger.Info("backfill already applied; skipping", "backfill_id", stmt.BackfillID)
			continue
		}
		if _, err := conn.ExecContext(ctx, stmt.SQL); err != nil {
			return res, fmt.Errorf("phase C backfill %q: %w", stmt.BackfillID, err)
		}
		if _, err := conn.ExecContext(ctx, "INSERT INTO `schema_backfills` (`id`, `applied_at`) VALUES (?, CURRENT_TIMESTAMP(6))", stmt.BackfillID); err != nil {
			return res, fmt.Errorf("record mysql backfill %q: %w", stmt.BackfillID, err)
		}
		res.ExecutedPhaseC++
	}

	if plan.ToDigest != "" {
		if _, err := conn.ExecContext(ctx,
			"INSERT INTO `schema_releases` (`release_version`, `digest`, `applied_at`) VALUES (?, ?, CURRENT_TIMESTAMP(6))",
			plan.ToRelease, plan.ToDigest); err != nil {
			return res, fmt.Errorf("record mysql schema_releases: %w", err)
		}
	}

	return res, nil
}

func ensureMySQLMetaTables(ctx context.Context, conn *sql.Conn) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS ` + "`schema_releases`" + ` (
			` + "`id`" + ` BIGINT AUTO_INCREMENT PRIMARY KEY,
			` + "`release_version`" + ` VARCHAR(255) NOT NULL DEFAULT '',
			` + "`digest`" + ` VARCHAR(128) NOT NULL,
			` + "`applied_at`" + ` DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
		)`,
		`CREATE TABLE IF NOT EXISTS ` + "`schema_backfills`" + ` (
			` + "`id`" + ` VARCHAR(255) PRIMARY KEY,
			` + "`applied_at`" + ` DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6)
		)`,
	}
	for _, s := range stmts {
		if _, err := conn.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("ensure mysql schematic metadata tables: %w", err)
		}
	}
	return nil
}

func isMySQLLockErr(err error) bool {
	var myErr *mysql.MySQLError
	if errors.As(err, &myErr) {
		// 1205 = ER_LOCK_WAIT_TIMEOUT, 1213 = ER_LOCK_DEADLOCK
		return myErr.Number == 1205 || myErr.Number == 1213
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "lock wait timeout") || strings.Contains(msg, "deadlock")
}
