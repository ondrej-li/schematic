package openapi_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrej-li/schematic/openapi"
	"github.com/ondrej-li/schematic/snapshot"
)

func TestParseKitchensinkV1(t *testing.T) {
	specPath := filepath.Join("..", "examples", "kitchensink", "master.v1.openapi.yaml")
	snap, err := openapi.ParseFile(specPath)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}

	if len(snap.Extensions) != 2 {
		t.Fatalf("expected 2 extensions, got %d", len(snap.Extensions))
	}
	if len(snap.Functions) != 1 || snap.Functions[0].Name != "set_updated_at" {
		t.Fatalf("expected set_updated_at function, got %+v", snap.Functions)
	}
	if len(snap.Tables) != 2 {
		t.Fatalf("expected 2 persistent tables (HealthResponse skipped), got %d", len(snap.Tables))
	}

	users := snap.FindTable("users")
	if users == nil {
		t.Fatal("expected users table")
	}
	if users.FindColumn("display_badge") != nil {
		t.Fatal("api-only property display_badge should not appear in DB snapshot")
	}
	if users.FindColumn("password_hash") == nil {
		t.Fatal("db-only property password_hash must appear in DB snapshot")
	}

	lots := snap.FindTable("timber_lots")
	if lots == nil {
		t.Fatal("expected timber_lots table")
	}
	if lots.FindColumn("distance_km") != nil {
		t.Fatal("api-only property distance_km should not appear in DB snapshot")
	}
	if col := lots.FindColumn("location_point"); col == nil || col.Type != "geography(Point, 4326)" || col.Nullable {
		t.Fatalf("unexpected location_point column: %+v", col)
	}

	// Verify canonical enum -> TEXT + named CHECK constraint (never native Postgres ENUM).
	statusCol := lots.FindColumn("status")
	if statusCol == nil || statusCol.Type != "text" || statusCol.Default != "'draft'" {
		t.Fatalf("unexpected status column: %+v", statusCol)
	}
	var foundEnumCheck, foundFK bool
	for _, c := range lots.Constraints {
		if c.Name == "chk_timber_lots_status_enum" && c.Type == snapshot.ConstraintCheck {
			foundEnumCheck = true
			if !strings.Contains(c.Expression, "'published'") {
				t.Fatalf("unexpected enum check expression: %q", c.Expression)
			}
		}
		if c.Type == snapshot.ConstraintForeignKey && c.RefTable == "users" && c.OnDelete == "CASCADE" {
			foundFK = true
		}
	}
	if !foundEnumCheck {
		t.Fatal("expected chk_timber_lots_status_enum CHECK constraint")
	}
	if !foundFK {
		t.Fatal("expected foreign key from timber_lots.owner_id to users(id) ON DELETE CASCADE")
	}

	// Verify GIST, GIN, partial btree, and owner_id property index.
	if len(lots.Indexes) != 4 {
		t.Fatalf("expected 4 indexes on timber_lots, got %d: %+v", len(lots.Indexes), lots.Indexes)
	}
}

func TestParseKitchensinkV2Extensions(t *testing.T) {
	specPath := filepath.Join("..", "examples", "kitchensink", "master.v2.openapi.yaml")
	snap, err := openapi.ParseFile(specPath)
	if err != nil {
		t.Fatalf("ParseFile v2 failed: %v", err)
	}

	lots := snap.FindTable("timber_lots")
	if lots == nil {
		t.Fatal("expected timber_lots table")
	}
	vol := lots.FindColumn("indicative_volume_m3")
	if vol == nil || vol.RenamedFrom != "estimated_volume_m3" {
		t.Fatalf("expected x-db-renamed-from on indicative_volume_m3, got %+v", vol)
	}
	if parcel := lots.FindColumn("cadastral_parcel_id"); parcel == nil || !parcel.Nullable {
		t.Fatalf("expected OpenAPI 3.1 nullable type array for cadastral_parcel_id, got %+v", parcel)
	}
	if len(lots.Backfills) != 1 || lots.Backfills[0].ID != "backfill_timber_lots_eudr_defaults_v020" {
		t.Fatalf("expected 1 Phase C backfill, got %+v", lots.Backfills)
	}
	if lots.Migration == nil || lots.Migration.LockTimeout != "1500ms" {
		t.Fatalf("expected x-migration lock_timeout 1500ms, got %+v", lots.Migration)
	}
}
