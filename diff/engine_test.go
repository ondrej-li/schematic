package diff_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/openapi"
	"github.com/ondrej-li/schematic/snapshot"
	"github.com/ondrej-li/schematic/sqlgen"
)

func TestKitchensinkInitialReleaseOrderingAndPhases(t *testing.T) {
	v1Path := filepath.Join("..", "examples", "kitchensink", "master.v1.openapi.yaml")
	v1, err := openapi.ParseFile(v1Path)
	if err != nil {
		t.Fatalf("ParseFile v1 failed: %v", err)
	}
	v1.Release = "v0.1.0"

	plan := diff.Compare(snapshot.Empty(), v1)
	if plan.IsEmpty() {
		t.Fatal("expected non-empty initial plan")
	}
	if plan.HasDestructive() {
		t.Fatalf("initial plan should not have destructive ops: %+v", plan.DestructiveOps())
	}

	// Verify FK dependency ordering: users must be created before timber_lots.
	var usersIdx, lotsIdx = -1, -1
	for i, op := range plan.Operations {
		if op.Kind == diff.OpCreateTable && op.Table == "users" {
			usersIdx = i
		}
		if op.Kind == diff.OpCreateTable && op.Table == "timber_lots" {
			lotsIdx = i
		}
	}
	if usersIdx < 0 || lotsIdx < 0 || usersIdx > lotsIdx {
		t.Fatalf("expected users table (%d) to be created before timber_lots (%d)", usersIdx, lotsIdx)
	}

	script := sqlgen.Render(plan)
	sqlText := script.RenderSQL()

	for _, want := range []string{
		`CREATE EXTENSION IF NOT EXISTS "postgis";`,
		`CREATE OR REPLACE FUNCTION "set_updated_at"()`,
		`CREATE TABLE "users"`,
		`CREATE TABLE "timber_lots"`,
		`geography(Point, 4326)`,
		`CREATE INDEX CONCURRENTLY IF NOT EXISTS "idx_timber_lots_location_gist" ON "timber_lots" USING gist (location_point);`,
		`CREATE INDEX CONCURRENTLY IF NOT EXISTS "idx_timber_lots_published_created" ON "timber_lots" (created_at) WHERE (status = 'published');`,
	} {
		if !strings.Contains(sqlText, want) {
			t.Errorf("rendered SQL missing expected fragment:\n  want: %s\n  sql:\n%s", want, sqlText)
		}
	}
}

func TestKitchensinkV1ToV2Evolution(t *testing.T) {
	v1, err := openapi.ParseFile(filepath.Join("..", "examples", "kitchensink", "master.v1.openapi.yaml"))
	if err != nil {
		t.Fatalf("parse v1: %v", err)
	}
	v1.Release = "v0.1.0"

	v2, err := openapi.ParseFile(filepath.Join("..", "examples", "kitchensink", "master.v2.openapi.yaml"))
	if err != nil {
		t.Fatalf("parse v2: %v", err)
	}
	v2.Release = "v0.2.0"

	plan := diff.Compare(v1, v2)
	script := sqlgen.Render(plan)
	sqlText := script.RenderSQL()

	// 1. Explicit safe rename (x-db-renamed-from)
	if !strings.Contains(sqlText, `ALTER TABLE "timber_lots" RENAME COLUMN "estimated_volume_m3" TO "indicative_volume_m3";`) {
		t.Errorf("expected RENAME COLUMN in SQL:\n%s", sqlText)
	}

	// 2. Bundled ALTER TABLE (2 new columns + integer->bigint widening in a SINGLE ALTER TABLE)
	var alterBundleCount int
	for _, op := range plan.Operations {
		if op.Kind == diff.OpAlterTableBundle && op.Table == "timber_lots" && !op.Destructive {
			alterBundleCount++
			if len(op.Actions) != 3 {
				t.Errorf("expected 3 bundled actions (2 adds + 1 safe widening), got %d: %+v", len(op.Actions), op.Actions)
			}
		}
	}
	if alterBundleCount != 1 {
		t.Errorf("expected exactly 1 bundled safe ALTER TABLE on timber_lots, got %d", alterBundleCount)
	}

	// 3. Enum CHECK constraint evolution: NOT VALID in Phase A + VALIDATE CONSTRAINT in Phase B
	if !strings.Contains(sqlText, `CHECK (status IN ('draft', 'published', 'reserved', 'closed', 'archived')) NOT VALID;`) {
		t.Errorf("expected NOT VALID enum CHECK in Phase A:\n%s", sqlText)
	}
	if !strings.Contains(sqlText, `ALTER TABLE "timber_lots" VALIDATE CONSTRAINT "chk_timber_lots_status_enum";`) {
		t.Errorf("expected VALIDATE CONSTRAINT in Phase B:\n%s", sqlText)
	}
	if strings.Contains(sqlText, `VALIDATE CONSTRAINT "chk_users_locale_enum"`) {
		t.Errorf("unchanged constraint should not emit spurious VALIDATE CONSTRAINT:\n%s", sqlText)
	}

	// 4. Destructive DROP COLUMN guardrail
	if !plan.HasDestructive() {
		t.Fatal("expected destructive op for dropped deprecated_note column")
	}
	if !strings.Contains(sqlText, `ALTER TABLE "timber_lots" DROP COLUMN "deprecated_note";`) {
		t.Errorf("expected DROP COLUMN in SQL:\n%s", sqlText)
	}

	// 5. Phase B concurrent partial index + Phase C backfill
	if !strings.Contains(sqlText, `CREATE INDEX CONCURRENTLY IF NOT EXISTS "idx_timber_lots_eudr_parcel"`) {
		t.Errorf("expected concurrent index in Phase B:\n%s", sqlText)
	}
	if len(script.PhaseC) != 1 || script.PhaseC[0].BackfillID != "backfill_timber_lots_eudr_defaults_v020" {
		t.Errorf("expected 1 Phase C backfill, got %+v", script.PhaseC)
	}
}

func TestInvalidIndexCleanupAndTypeSafety(t *testing.T) {
	live := &snapshot.Snapshot{
		Tables: []snapshot.Table{
			{
				Name: "lots",
				Columns: []snapshot.Column{
					{Name: "id", Type: "uuid", PrimaryKey: true},
					{Name: "count", Type: "bigint"},
				},
				Constraints: []snapshot.Constraint{
					{Name: "chk_count", Type: snapshot.ConstraintCheck, Expression: "count >= 0", NotValid: true},
				},
				Indexes: []snapshot.Index{
					{Name: "idx_lots_broken", Method: "btree", Columns: []string{"count"}, Concurrently: true, Invalid: true},
				},
			},
		},
	}
	target := &snapshot.Snapshot{
		Tables: []snapshot.Table{
			{
				Name: "lots",
				Columns: []snapshot.Column{
					{Name: "id", Type: "uuid", PrimaryKey: true},
					{Name: "count", Type: "integer"}, // narrowing -> destructive
				},
				Constraints: []snapshot.Constraint{
					{Name: "chk_count", Type: snapshot.ConstraintCheck, Expression: "count >= 0"},
				},
				Indexes: []snapshot.Index{
					{Name: "idx_lots_broken", Method: "btree", Columns: []string{"count"}, Concurrently: true},
				},
			},
		},
	}

	plan := diff.Compare(live, target)
	if !plan.HasDestructive() {
		t.Fatal("expected bigint -> integer narrowing to be marked destructive")
	}

	var sawDropInvalid, sawRecreate, sawValidate bool
	for _, op := range plan.Operations {
		if op.Kind == diff.OpDropIndex && op.Phase == diff.PhaseB && op.Index.Name == "idx_lots_broken" {
			sawDropInvalid = true
		}
		if op.Kind == diff.OpCreateIndex && op.Phase == diff.PhaseB && op.Index.Name == "idx_lots_broken" {
			sawRecreate = true
		}
		if op.Kind == diff.OpValidateConstraint && op.Phase == diff.PhaseB && op.Constraint.Name == "chk_count" {
			sawValidate = true
		}
	}
	if !sawDropInvalid || !sawRecreate {
		t.Fatalf("expected invalid index to be dropped and rebuilt in Phase B: %+v", plan.Operations)
	}
	if !sawValidate {
		t.Fatalf("expected NOT VALID constraint to trigger Phase B VALIDATE: %+v", plan.Operations)
	}

	if !diff.IsSafeTypeWidening("integer", "bigint") || !diff.IsSafeTypeWidening("varchar(50)", "text") {
		t.Fatal("expected widening conversions to be safe")
	}
	if diff.IsSafeTypeWidening("bigint", "integer") || diff.IsSafeTypeWidening("text", "uuid") {
		t.Fatal("expected narrowing/incompatible conversions to be unsafe")
	}
}
