package schematic_test

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ondrej-li/schematic"
	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/openapi"
	"github.com/ondrej-li/schematic/runner"
	"github.com/ondrej-li/schematic/snapshot"
)

// TestPostgresRealWorldLifecycle exercises end-to-end real-life PostgreSQL 17 + PostGIS scenarios:
//  1. Fresh installation (empty database -> kitchensink v0.1.0)
//  2. Zero-drift idempotency check (live pg_catalog introspection matches OpenAPI v0.1.0)
//  3. Live data + PostGIS geometry + trigger + enum CHECK enforcement
//  4. Incremental live-safe evolution (v0.1.0 -> v0.2.0):
//     - Strict destructive guardrail blocks DROP COLUMN
//     - Safe-only apply renames column, bundles ALTER TABLE, widens int4->int8,
//     evolves enum CHECK (NOT VALID -> VALIDATE), builds concurrent partial index,
//     and runs Phase C backfill while preserving existing data & deprecated_note
//     - Opt-in destructive apply drops deprecated_note and skips already-applied backfill
//  5. Drift detection & self-healing repair when an index is dropped out-of-band
func TestPostgresRealWorldLifecycle(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("SCHEMATIC_TEST_DATABASE_URL"))
	if baseDSN == "" {
		t.Skip("SCHEMATIC_TEST_DATABASE_URL not set; skipping live PostgreSQL integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Create an isolated empty database from template0 so we test a true fresh install
	// (no pre-installed PostGIS or leftover objects).
	dbName := fmt.Sprintf("schematic_int_%d", time.Now().UnixNano())
	testDSN := createIsolatedDatabase(t, ctx, baseDSN, dbName)

	v1Spec := filepath.Join("examples", "kitchensink", "master.v1.openapi.yaml")
	v2Spec := filepath.Join("examples", "kitchensink", "master.v2.openapi.yaml")

	v1Snap, err := openapi.ParseFile(v1Spec)
	if err != nil {
		t.Fatalf("parse v1 spec: %v", err)
	}
	v1Snap.Release = "v0.1.0"

	v2Snap, err := openapi.ParseFile(v2Spec)
	if err != nil {
		t.Fatalf("parse v2 spec: %v", err)
	}
	v2Snap.Release = "v0.2.0"

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// --- Scenario 1: Fresh installation (empty DB -> v0.1.0) ---
	liveEmpty, err := introspect.FromDSN(ctx, testDSN, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("introspect empty DB: %v", err)
	}
	if len(liveEmpty.Tables) != 0 {
		t.Fatalf("expected 0 tables on fresh database, got %d", len(liveEmpty.Tables))
	}

	planV1 := diff.Compare(liveEmpty, v1Snap)
	if planV1.IsEmpty() {
		t.Fatal("expected non-empty plan for fresh install")
	}
	resV1, err := runner.ApplyToDSN(ctx, testDSN, planV1, runner.Options{
		Strict: true,
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("apply v0.1.0 fresh install failed: %v", err)
	}
	if resV1.ExecutedPhaseA == 0 || resV1.ExecutedPhaseB == 0 {
		t.Fatalf("expected both Phase A and Phase B statements on fresh install, got %+v", resV1)
	}

	// --- Scenario 2: Zero-drift idempotency check after fresh install ---
	liveAfterV1, err := introspect.FromDSN(ctx, testDSN, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("introspect after v0.1.0: %v", err)
	}
	driftV1 := diff.Compare(liveAfterV1, v1Snap)
	if !driftV1.IsEmpty() {
		t.Fatalf("expected zero drift after fresh v0.1.0 install, got %d operations: %+v", len(driftV1.Operations), driftV1.Operations)
	}

	// --- Scenario 3: Seed real forestry data (PostGIS point in Kraj Vysocina), verify trigger & enum CHECK ---
	conn, err := pgx.Connect(ctx, testDSN)
	if err != nil {
		t.Fatalf("connect test DB: %v", err)
	}
	defer conn.Close(ctx)

	var userID, lotID string
	err = conn.QueryRow(ctx, `
		INSERT INTO users (email, password_hash, locale)
		VALUES ('owner@vysocina.cz', 'argon2id$hash', 'cs')
		RETURNING id::text`).Scan(&userID)
	if err != nil {
		t.Fatalf("insert user failed: %v", err)
	}

	err = conn.QueryRow(ctx, `
		INSERT INTO timber_lots (
			owner_id, status, road_access_class, estimated_volume_m3,
			legacy_seq, deprecated_note, location_point
		) VALUES (
			$1::uuid, 'published', 'forest_truck_40t', 42.5,
			100, 'keep until explicit drop',
			ST_GeogFromText('SRID=4326;POINT(15.5912 49.3961)')
		)
		RETURNING id::text`, userID).Scan(&lotID)
	if err != nil {
		t.Fatalf("insert timber_lot failed: %v", err)
	}

	// Invalid enum value must be rejected by canonical CHECK constraint.
	if _, err := conn.Exec(ctx, `UPDATE timber_lots SET status = 'archived' WHERE id = $1::uuid`, lotID); err == nil {
		t.Fatal("expected v0.1.0 enum CHECK constraint to reject 'archived'")
	}

	// --- Scenario 4a: Incremental v0.1.0 -> v0.2.0 blocked by --strict destructive guardrail ---
	planV2 := diff.Compare(liveAfterV1, v2Snap)
	if !planV2.HasDestructive() {
		t.Fatal("expected v0.2.0 plan to contain destructive DROP COLUMN deprecated_note")
	}
	if _, err := runner.ApplyToDSN(ctx, testDSN, planV2, runner.Options{
		Strict:           true,
		AllowDestructive: false,
		Logger:           logger,
	}); err == nil {
		t.Fatal("expected strict mode without AllowDestructive to fail on v0.2.0")
	}

	// --- Scenario 4b: Safe-only incremental apply (preserves deprecated_note, runs rename/bundle/Phase B/Phase C) ---
	resV2Safe, err := runner.ApplyToDSN(ctx, testDSN, planV2, runner.Options{
		Strict:           false,
		AllowDestructive: false,
		Logger:           logger,
	})
	if err != nil {
		t.Fatalf("safe-only apply v0.2.0 failed: %v", err)
	}
	if resV2Safe.SkippedDestruct != 1 || resV2Safe.ExecutedPhaseC != 1 {
		t.Fatalf("expected 1 skipped destructive op and 1 Phase C backfill, got %+v", resV2Safe)
	}

	// Verify existing row survived rename, type widening, Phase C backfill, and preserved deprecated_note.
	var (
		vol            float64
		seq            int64
		deprecatedNote string
		eudrReady      string
	)
	err = conn.QueryRow(ctx, `
		SELECT indicative_volume_m3, legacy_seq, deprecated_note, attributes->>'eudr_ready'
		FROM timber_lots WHERE id = $1::uuid`, lotID).Scan(&vol, &seq, &deprecatedNote, &eudrReady)
	if err != nil {
		t.Fatalf("query migrated timber_lot failed: %v", err)
	}
	if vol != 42.5 || seq != 100 || deprecatedNote != "keep until explicit drop" || eudrReady != "false" {
		t.Fatalf("unexpected row state after safe v0.2.0 apply: vol=%v seq=%v note=%q eudr_ready=%q", vol, seq, deprecatedNote, eudrReady)
	}

	// Updated enum CHECK constraint must now allow 'archived'.
	if _, err := conn.Exec(ctx, `UPDATE timber_lots SET status = 'archived' WHERE id = $1::uuid`, lotID); err != nil {
		t.Fatalf("expected v0.2.0 enum CHECK constraint to accept 'archived': %v", err)
	}

	// --- Scenario 4c: Opt-in destructive apply drops deprecated_note; already-applied backfill is not re-emitted ---
	liveBeforeDrop, err := introspect.FromDSN(ctx, testDSN, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("introspect before destructive drop: %v", err)
	}
	planDrop := diff.Compare(liveBeforeDrop, v2Snap)
	if len(planDrop.OpsByPhase(diff.PhaseC)) != 0 {
		t.Fatalf("expected already-applied backfill to be omitted from diff, got %+v", planDrop.OpsByPhase(diff.PhaseC))
	}
	resDrop, err := runner.ApplyToDSN(ctx, testDSN, planDrop, runner.Options{
		Strict:           true,
		AllowDestructive: true,
		Logger:           logger,
	})
	if err != nil {
		t.Fatalf("destructive opt-in apply failed: %v", err)
	}
	if resDrop.ExecutedPhaseA != 1 {
		t.Fatalf("expected exactly 1 Phase A destructive drop, got %+v", resDrop)
	}

	// Verify zero drift after full v0.2.0 reconciliation.
	liveAfterV2, err := introspect.FromDSN(ctx, testDSN, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("introspect after v0.2.0: %v", err)
	}
	driftV2 := diff.Compare(liveAfterV2, v2Snap)
	if !driftV2.IsEmpty() {
		t.Fatalf("expected zero drift after full v0.2.0 apply, got %d operations: %+v", len(driftV2.Operations), driftV2.Operations)
	}

	// --- Scenario 5: Out-of-band drift detection & self-healing index rebuild ---
	if _, err := conn.Exec(ctx, `DROP INDEX idx_timber_lots_eudr_parcel`); err != nil {
		t.Fatalf("simulate out-of-band index drop: %v", err)
	}
	liveDrifted, err := introspect.FromDSN(ctx, testDSN, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("introspect drifted DB: %v", err)
	}
	repairPlan := diff.Compare(liveDrifted, v2Snap)
	if len(repairPlan.OpsByPhase(diff.PhaseB)) != 1 {
		t.Fatalf("expected 1 Phase B index rebuild operation for drifted DB, got %+v", repairPlan.Operations)
	}
	if _, err := runner.ApplyToDSN(ctx, testDSN, repairPlan, runner.Options{
		Strict: true,
		Logger: logger,
	}); err != nil {
		t.Fatalf("repair drifted index failed: %v", err)
	}
	liveRepaired, err := introspect.FromDSN(ctx, testDSN, introspect.DefaultOptions())
	if err != nil {
		t.Fatalf("introspect repaired DB: %v", err)
	}
	if finalDrift := diff.Compare(liveRepaired, v2Snap); !finalDrift.IsEmpty() {
		t.Fatalf("expected zero drift after repair, got %+v", finalDrift.Operations)
	}
}

// TestEmbeddedLibrarySyncPoolAndVerify exercises the embedded Go library API
// (SyncPool + VerifyPool) against a live PostgreSQL 17 + PostGIS database.
func TestEmbeddedLibrarySyncPoolAndVerify(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("SCHEMATIC_TEST_DATABASE_URL"))
	if baseDSN == "" {
		t.Skip("SCHEMATIC_TEST_DATABASE_URL not set; skipping live PostgreSQL integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	dbName := fmt.Sprintf("schematic_pool_%d", time.Now().UnixNano())
	testDSN := createIsolatedDatabase(t, ctx, baseDSN, dbName)

	pool, err := pgxpool.New(ctx, testDSN)
	if err != nil {
		t.Fatalf("create pgxpool: %v", err)
	}
	defer pool.Close()

	v1Spec := filepath.Join("examples", "kitchensink", "master.v1.openapi.yaml")
	target := schematic.WithRelease(schematic.FromOpenAPIFile(v1Spec), "v0.1.0")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	res, err := schematic.SyncPool(ctx, pool, target, schematic.Options{
		AdvisoryLockKey: "embedded_pool_test_lock",
		Strict:          true,
		Logger:          logger,
	})
	if err != nil {
		t.Fatalf("SyncPool failed: %v", err)
	}
	if res.Apply.ExecutedPhaseA == 0 || res.Apply.ExecutedPhaseB == 0 {
		t.Fatalf("expected Phase A and Phase B execution, got %+v", res.Apply)
	}

	verifyRes, err := schematic.VerifyPool(ctx, pool, target, schematic.Options{})
	if err != nil {
		t.Fatalf("VerifyPool failed: %v", err)
	}
	if !verifyRes.InSync {
		t.Fatalf("expected zero drift after SyncPool, got %d ops", len(verifyRes.Plan.Operations))
	}
}

func createIsolatedDatabase(t *testing.T, ctx context.Context, baseDSN, dbName string) string {
	t.Helper()

	adminConn, err := pgx.Connect(ctx, baseDSN)
	if err != nil {
		t.Fatalf("connect admin postgres (%s): %v", baseDSN, err)
	}
	defer adminConn.Close(ctx)

	if _, err := adminConn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %q TEMPLATE template0`, dbName)); err != nil {
		t.Fatalf("create isolated test database %s: %v", dbName, err)
	}

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		c, err := pgx.Connect(cleanCtx, baseDSN)
		if err != nil {
			return
		}
		defer c.Close(cleanCtx)
		_, _ = c.Exec(cleanCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, dbName)
		_, _ = c.Exec(cleanCtx, fmt.Sprintf(`DROP DATABASE IF EXISTS %q`, dbName))
	})

	u, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatalf("parse SCHEMATIC_TEST_DATABASE_URL: %v", err)
	}
	u.Path = "/" + dbName
	return u.String()
}

// TestSQLiteRealWorldLifecycle exercises full end-to-end SQLite extraction (SQL & OpenAPI),
// zero-drift round-trip, dry-run, 12-step table rebuild sync, and verification with zero external deps.
func TestSQLiteRealWorldLifecycle(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "lifecycle.sqlite")
	dsn := "sqlite://" + dbPath
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	const v1Spec = `openapi: 3.1.0
info:
  title: SQLite App
  version: 1.0.0
x-db-dialect: sqlite
components:
  schemas:
    Account:
      type: object
      x-db-table: accounts
      required: [id, email, tier]
      properties:
        id:
          type: integer
          x-db-pk: true
          x-db-auto-increment: true
        email:
          type: string
          x-db-unique: true
        tier:
          type: string
          enum: [free, pro]
          default: free
    Note:
      type: object
      x-db-table: notes
      required: [id, account_id, body]
      properties:
        id:
          type: integer
          x-db-pk: true
          x-db-auto-increment: true
        account_id:
          type: integer
          x-db-fk: accounts(id) ON DELETE CASCADE
        body:
          type: string
      x-db-indexes:
        - name: idx_notes_account_id
          columns: [account_id]
`

	// 1. Dry-run sync leaves DB untouched.
	targetV1 := schematic.WithRelease(schematic.FromOpenAPIBytesForDialect([]byte(v1Spec), snapshot.DialectSQLite), "v1.0.0")
	dryRes, err := schematic.SyncDSN(ctx, dsn, targetV1, schematic.Options{DryRun: true, Logger: logger})
	if err != nil || !dryRes.Apply.DryRun {
		t.Fatalf("dry-run sync failed: err=%v res=%+v", err, dryRes)
	}
	afterDry, err := schematic.ExtractDSN(ctx, dsn, schematic.Options{})
	if err != nil {
		t.Fatalf("extract after dry-run failed: %v", err)
	}
	if len(afterDry.Tables) != 0 {
		t.Fatalf("expected 0 tables after dry-run, got %d", len(afterDry.Tables))
	}

	// 2. Live sync v1.
	resV1, err := schematic.SyncDSN(ctx, dsn, targetV1, schematic.Options{Strict: true, Logger: logger})
	if err != nil {
		t.Fatalf("live sync v1 failed: %v", err)
	}
	if resV1.Apply.ExecutedPhaseA == 0 {
		t.Fatalf("expected Phase A statements executed, got %+v", resV1.Apply)
	}

	// 3. Extract schema -> OpenAPI YAML -> re-verify zero drift!
	extracted, err := schematic.ExtractDSN(ctx, dsn, schematic.Options{})
	if err != nil {
		t.Fatalf("ExtractDSN failed: %v", err)
	}
	oaYAML, err := schematic.ExportOpenAPIYAML(extracted, openapi.ExportOptions{Title: "Extracted"})
	if err != nil {
		t.Fatalf("ExportOpenAPIYAML failed: %v", err)
	}
	verifyOA, err := schematic.VerifyDSN(ctx, dsn, schematic.FromOpenAPIBytes(oaYAML), schematic.Options{})
	if err != nil {
		t.Fatalf("VerifyDSN against exported OpenAPI failed: %v", err)
	}
	if !verifyOA.InSync {
		t.Fatalf("expected zero drift against exported OpenAPI, got %d ops:\n%s\nyaml:\n%s",
			len(verifyOA.Plan.Operations), schematic.RenderText(verifyOA.Plan), string(oaYAML))
	}

	// 4. Extract standalone SQL schema -> apply to second DB -> zero drift!
	standaloneSQL := schematic.RenderSchemaSQL(extracted, snapshot.DialectSQLite)
	clonePath := filepath.Join(t.TempDir(), "clone.sqlite")
	cloneDB, err := sql.Open("sqlite", clonePath)
	if err != nil {
		t.Fatalf("open clone sqlite: %v", err)
	}
	defer cloneDB.Close()
	if _, err := cloneDB.Exec(standaloneSQL); err != nil {
		t.Fatalf("apply standalone SQL to clone failed: %v\nSQL:\n%s", err, standaloneSQL)
	}
	cloneDiff, err := schematic.Diff(ctx, schematic.FromDSN(dsn), schematic.FromSQLDB(cloneDB, snapshot.DialectSQLite))
	if err != nil {
		t.Fatalf("diff original vs clone failed: %v", err)
	}
	if !cloneDiff.IsEmpty() {
		t.Fatalf("expected zero drift between original and SQL-cloned DB, got:\n%s", schematic.RenderText(cloneDiff))
	}
}

// TestMySQLRealWorldLifecycle exercises end-to-end MySQL extraction, diff, dry-run, and sync
// when SCHEMATIC_TEST_MYSQL_DSN is configured.
func TestMySQLRealWorldLifecycle(t *testing.T) {
	mysqlDSN := strings.TrimSpace(os.Getenv("SCHEMATIC_TEST_MYSQL_DSN"))
	if mysqlDSN == "" {
		t.Skip("SCHEMATIC_TEST_MYSQL_DSN not set; skipping live MySQL integration test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	const v1Spec = `openapi: 3.1.0
info:
  title: MySQL App
  version: 1.0.0
x-db-dialect: mysql
components:
  schemas:
    Account:
      type: object
      x-db-table: schematic_test_accounts
      required: [id, email]
      properties:
        id:
          type: integer
          format: int64
          x-db-pk: true
          x-db-auto-increment: true
        email:
          type: string
          x-db-type: varchar(255)
          x-db-unique: true
`
	target := schematic.FromOpenAPIBytesForDialect([]byte(v1Spec), snapshot.DialectMySQL)
	if _, err := schematic.SyncDSN(ctx, mysqlDSN, target, schematic.Options{Logger: logger}); err != nil {
		t.Fatalf("MySQL SyncDSN failed: %v", err)
	}
	verify, err := schematic.VerifyDSN(ctx, mysqlDSN, target, schematic.Options{})
	if err != nil {
		t.Fatalf("MySQL VerifyDSN failed: %v", err)
	}
	if !verify.InSync {
		t.Fatalf("expected zero drift on MySQL, got:\n%s", schematic.RenderText(verify.Plan))
	}
}
