package runner_test

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/runner"
	"github.com/ondrej-li/schematic/snapshot"
)

type fakeRow struct {
	val bool
}

func (r fakeRow) Scan(dest ...any) error {
	*(dest[0].(*bool)) = r.val
	return nil
}

type mockTx struct {
	db        *mockDB
	committed bool
	rolled    bool
}

func (t *mockTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	t.db.execLog = append(t.db.execLog, "TX: "+sql)
	if t.db.failLockOnce && strings.Contains(sql, "CREATE TABLE") {
		t.db.failLockOnce = false
		return pgconn.CommandTag{}, &pgconn.PgError{Code: "55P03", Message: "canceling statement due to lock timeout"}
	}
	return pgconn.CommandTag{}, nil
}

func (t *mockTx) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row { return fakeRow{} }
func (t *mockTx) Commit(_ context.Context) error {
	t.committed = true
	t.db.execLog = append(t.db.execLog, "TX: COMMIT")
	return nil
}
func (t *mockTx) Rollback(_ context.Context) error {
	t.rolled = true
	return nil
}

type mockDB struct {
	execLog      []string
	failLockOnce bool
	doneBackfill map[string]bool
}

func (m *mockDB) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	m.execLog = append(m.execLog, sql)
	return pgconn.CommandTag{}, nil
}

func (m *mockDB) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	id, _ := args[0].(string)
	return fakeRow{val: m.doneBackfill[id]}
}

func (m *mockDB) Begin(_ context.Context) (runner.Tx, error) {
	m.execLog = append(m.execLog, "TX: BEGIN")
	return &mockTx{db: m}, nil
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestApplyAdvisoryLockLockRetryAndPhases(t *testing.T) {
	plan := &diff.Plan{
		ToRelease: "v0.2.0",
		ToDigest:  "abc123",
		Operations: []diff.Operation{
			{
				Kind:    diff.OpCreateTable,
				Phase:   diff.PhaseA,
				Schema:  "public",
				Table:   "lots",
				Summary: "CREATE TABLE lots",
				TableDef: &snapshot.Table{
					Name:    "lots",
					Schema:  "public",
					Columns: []snapshot.Column{{Name: "id", Type: "uuid", PrimaryKey: true}},
				},
			},
			{
				Kind:        diff.OpDropColumn,
				Phase:       diff.PhaseA,
				Schema:      "public",
				Table:       "lots",
				ColumnName:  "old_col",
				Destructive: true,
				Summary:     "DROP COLUMN old_col",
			},
			{
				Kind:    diff.OpCreateIndex,
				Phase:   diff.PhaseB,
				Schema:  "public",
				Table:   "lots",
				Summary: "CREATE INDEX CONCURRENTLY idx_lots_id",
				Index:   &snapshot.Index{Name: "idx_lots_id", Columns: []string{"id"}, Concurrently: true},
			},
			{
				Kind:     diff.OpBackfill,
				Phase:    diff.PhaseC,
				Summary:  "BACKFILL bf_done",
				Backfill: &snapshot.Backfill{ID: "bf_done", SQL: "SELECT 1"},
			},
			{
				Kind:     diff.OpBackfill,
				Phase:    diff.PhaseC,
				Summary:  "BACKFILL bf_new",
				Backfill: &snapshot.Backfill{ID: "bf_new", SQL: "UPDATE lots SET id = id"},
			},
		},
	}

	// 1. Strict mode rejects destructive op without --allow-destructive.
	db := &mockDB{}
	_, err := runner.Apply(context.Background(), db, plan, runner.Options{
		Strict: true,
		Logger: discardLogger(),
	})
	if err == nil {
		t.Fatal("expected strict mode to fail on destructive operation")
	}
	if len(db.execLog) != 0 {
		t.Fatalf("expected zero DB calls when strict guardrail blocks, got %v", db.execLog)
	}

	// 2. Dry-run executes nothing.
	resDry, err := runner.Apply(context.Background(), db, plan, runner.Options{
		DryRun: true,
		Logger: discardLogger(),
	})
	if err != nil || !resDry.DryRun || len(db.execLog) != 0 {
		t.Fatalf("unexpected dry-run result: err=%v res=%+v log=%v", err, resDry, db.execLog)
	}

	// 3. Live apply with simulated lock_timeout retry, skipped destructive op, and idempotent Phase C backfill.
	db = &mockDB{
		failLockOnce: true,
		doneBackfill: map[string]bool{"bf_done": true},
	}
	res, err := runner.Apply(context.Background(), db, plan, runner.Options{
		LockRetryBaseDelay: time.Millisecond,
		MaxLockRetries:     3,
		Logger:             discardLogger(),
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if res.ExecutedPhaseA != 1 || res.SkippedDestruct != 1 || res.ExecutedPhaseB != 1 || res.ExecutedPhaseC != 1 || res.SkippedBackfills != 1 {
		t.Fatalf("unexpected Apply counts: %+v", res)
	}

	joined := strings.Join(db.execLog, "\n")
	for _, want := range []string{
		"pg_advisory_lock",
		"SET LOCAL lock_timeout",
		"CREATE INDEX CONCURRENTLY",
		"INSERT INTO schema_backfills",
		"INSERT INTO schema_releases",
		"pg_advisory_unlock",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("execution log missing %q:\n%s", want, joined)
		}
	}
}
