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

func TestOpenAPIExportRoundTripZeroDrift(t *testing.T) {
	specPath := filepath.Join("..", "examples", "kitchensink", "master.v1.openapi.yaml")
	orig, err := openapi.ParseFile(specPath)
	if err != nil {
		t.Fatalf("ParseFile failed: %v", err)
	}

	yamlBytes, err := openapi.ExportYAML(orig, openapi.ExportOptions{Title: "RoundTrip", Version: "1.0.0"})
	if err != nil {
		t.Fatalf("ExportYAML failed: %v", err)
	}

	reparsed, err := openapi.ParseBytes(yamlBytes)
	if err != nil {
		t.Fatalf("re-parse exported YAML failed: %v\n%s", err, string(yamlBytes))
	}

	if orig.Digest != reparsed.Digest {
		t.Fatalf("expected zero-drift round-trip digest:\n  orig:     %s\n  reparsed: %s\nexported yaml:\n%s",
			orig.Digest, reparsed.Digest, string(yamlBytes))
	}

	jsonBytes, err := openapi.ExportJSON(orig, openapi.ExportOptions{Title: "RoundTripJSON", Version: "1.0.0"})
	if err != nil {
		t.Fatalf("ExportJSON failed: %v", err)
	}
	if !strings.Contains(string(jsonBytes), `"openapi": "3.1.0"`) {
		t.Fatalf("unexpected ExportJSON output:\n%s", string(jsonBytes))
	}
}

func TestParserAllOfNumericEnumStructuredDefaultAndDuplicates(t *testing.T) {
	const spec = `openapi: 3.1.0
info:
  title: EdgeCases
  version: 1.0.0
components:
  schemas:
    AuditMixin:
      type: object
      required: [created_at]
      properties:
        created_at:
          type: string
          format: date-time
      x-db-indexes:
        - name: idx_audit_created_at
          columns: [created_at]
    Item:
      x-db-table: items
      allOf:
        - $ref: "#/components/schemas/AuditMixin"
      required: [id, priority]
      properties:
        id:
          type: integer
          x-db-pk: true
          x-db-auto-increment: true
        priority:
          type: integer
          enum: [1, 2, 3]
        tags:
          type: array
          default: ["a", "b"]
`
	snap, err := openapi.ParseBytes([]byte(spec))
	if err != nil {
		t.Fatalf("ParseBytes failed: %v", err)
	}
	tbl := snap.FindTable("items")
	if tbl == nil {
		t.Fatal("expected items table")
	}
	if len(tbl.Indexes) != 1 || tbl.Indexes[0].Name != "idx_audit_created_at" {
		t.Fatalf("expected inherited allOf index, got %+v", tbl.Indexes)
	}
	prio := tbl.FindColumn("priority")
	if prio == nil || prio.Type != "integer" {
		t.Fatalf("expected integer type for numeric enum, got %+v", prio)
	}
	var foundPrioCheck bool
	for _, c := range tbl.Constraints {
		if c.Name == "chk_items_priority_enum" && c.Expression == "priority IN (1, 2, 3)" {
			foundPrioCheck = true
		}
	}
	if !foundPrioCheck {
		t.Fatalf("expected numeric enum CHECK expression, got %+v", tbl.Constraints)
	}
	tags := tbl.FindColumn("tags")
	if tags == nil || tags.Default != `'["a","b"]'::jsonb` {
		t.Fatalf("expected JSON-marshaled array default, got %+v", tags)
	}
	idCol := tbl.FindColumn("id")
	if idCol == nil || !idCol.AutoIncrement {
		t.Fatalf("expected AutoIncrement on id, got %+v", idCol)
	}

	// Duplicate table name should fail.
	const dupSpec = `openapi: 3.1.0
info: { title: Dup, version: 1.0.0 }
components:
  schemas:
    A:
      x-db-table: same
      properties: { id: { type: integer, x-db-pk: true } }
    B:
      x-db-table: same
      properties: { id: { type: integer, x-db-pk: true } }
`
	if _, err := openapi.ParseBytes([]byte(dupSpec)); err == nil {
		t.Fatal("expected duplicate table error")
	}
}
