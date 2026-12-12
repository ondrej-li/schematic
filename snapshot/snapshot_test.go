package snapshot_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/ondrej-li/schematic/snapshot"
)

func TestCanonicalNormalizationAndDigestDeterminism(t *testing.T) {
	s1 := &snapshot.Snapshot{
		Source:    snapshot.SourceOpenAPI,
		Release:   "v0.1.0",
		CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Extensions: []snapshot.Extension{
			{Name: "pgcrypto"},
			{Name: "POSTGIS"},
		},
		Tables: []snapshot.Table{
			{
				Name: "timber_lots",
				Columns: []snapshot.Column{
					{Name: "volume", Type: "float8", Nullable: true, RenamedFrom: "old_vol"},
					{Name: "location", Type: "geography(Point,4326)", Nullable: false},
					{Name: "status", Type: "character varying", Default: "('draft'::text)"},
					{Name: "created_at", Type: "timestamp with time zone", Default: "now()"},
					{Name: "seq", Type: "int4"},
				},
			},
		},
	}

	s2 := &snapshot.Snapshot{
		Source:    snapshot.SourcePostgres,
		Release:   "v9.9.9",
		CreatedAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		Extensions: []snapshot.Extension{
			{Name: "postgis", Schema: "public"},
			{Name: "pgcrypto", Schema: "public"},
		},
		Tables: []snapshot.Table{
			{
				Name:   "timber_lots",
				Schema: "public",
				Columns: []snapshot.Column{
					{Name: "created_at", Type: "timestamptz", Default: "now()"},
					{Name: "location", Type: "geography(Point, 4326)", Nullable: false},
					{Name: "seq", Type: "integer"},
					{Name: "status", Type: "text", Default: "'draft'"},
					{Name: "volume", Type: "double precision", Nullable: true},
				},
			},
		},
	}

	s1.Normalize()
	s2.Normalize()

	if s1.Digest == "" {
		t.Fatal("expected non-empty digest")
	}
	if s1.Digest != s2.Digest {
		t.Fatalf("expected identical structural digests for OpenAPI vs Postgres snapshots:\ns1=%s\ns2=%s", s1.Digest, s2.Digest)
	}

	loc := s1.FindTable("timber_lots").FindColumn("location")
	if loc.Type != "geography(Point, 4326)" {
		t.Fatalf("unexpected canonical geography type: %q", loc.Type)
	}
	status := s1.FindTable("timber_lots").FindColumn("status")
	if status.Type != "text" || status.Default != "'draft'" {
		t.Fatalf("unexpected canonical column normalization: type=%q default=%q", status.Type, status.Default)
	}
}

func TestStoreSaveLoadAndManifest(t *testing.T) {
	dir := t.TempDir()

	snap := snapshot.Empty()
	snap.Release = "v0.1.0"
	snap.Extensions = []snapshot.Extension{{Name: "postgis"}}
	snapPath := filepath.Join(dir, "v0.1.0.snapshot.json")

	if err := snapshot.Save(snapPath, snap); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := snapshot.Load(snapPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Digest != snap.Digest {
		t.Fatalf("digest mismatch after round-trip: %s != %s", loaded.Digest, snap.Digest)
	}

	m, err := snapshot.LoadManifest(dir)
	if err != nil {
		t.Fatalf("LoadManifest on empty dir failed: %v", err)
	}
	if m.CurrentRelease != "" {
		t.Fatalf("expected empty CurrentRelease, got %q", m.CurrentRelease)
	}

	m.CurrentRelease = "v0.1.0"
	m.Releases = append(m.Releases, snapshot.ReleaseEntry{
		Version:      "v0.1.0",
		SnapshotFile: "v0.1.0.snapshot.json",
		Digest:       snap.Digest,
		CreatedAt:    time.Now().UTC(),
	})
	if err := snapshot.SaveManifest(dir, m); err != nil {
		t.Fatalf("SaveManifest failed: %v", err)
	}

	latest, loadedManifest, err := snapshot.LatestSnapshot(dir)
	if err != nil {
		t.Fatalf("LatestSnapshot failed: %v", err)
	}
	if loadedManifest.CurrentRelease != "v0.1.0" || latest.Digest != snap.Digest {
		t.Fatalf("unexpected latest snapshot: release=%q digest=%s", loadedManifest.CurrentRelease, latest.Digest)
	}
}

func TestPostgresExpressionCanonicalization(t *testing.T) {
	if got := snapshot.CanonicalCheckExpr("((status = ANY (ARRAY['draft'::text, 'published'::text, 'closed'::text])))"); got != "status IN ('draft', 'published', 'closed')" {
		t.Fatalf("unexpected CanonicalCheckExpr: %q", got)
	}
	if got := snapshot.CanonicalCheckExpr("((label = ANY (ARRAY['a, b'::text, 'c''d'::text])))"); got != "label IN ('a, b', 'c''d')" {
		t.Fatalf("unexpected CanonicalCheckExpr with commas/quotes: %q", got)
	}
	if got := snapshot.CanonicalCheckExpr("(`status` in (_utf8mb4'draft',_utf8mb4'published'))"); got != "status IN ('draft', 'published')" {
		t.Fatalf("unexpected MySQL CanonicalCheckExpr: %q", got)
	}
	wantUnderscore := "road_access_class IN ('forest_truck_40t', 'tractor_trailer', 'pickup_4x4', 'hand_carry')"
	if got := snapshot.CanonicalCheckExpr(wantUnderscore); got != wantUnderscore {
		t.Fatalf("CanonicalCheckExpr corrupted underscored literals: got %q, want %q", got, wantUnderscore)
	}
	if got := snapshot.CanonicalCheckExpr("(`road_access_class` in (_utf8mb4'forest_truck_40t',_utf8mb4'tractor_trailer',_utf8mb4'pickup_4x4',_utf8mb4'hand_carry'))"); got != wantUnderscore {
		t.Fatalf("unexpected MySQL CanonicalCheckExpr with underscores: got %q, want %q", got, wantUnderscore)
	}
	if got := snapshot.CanonicalWhereExpr("(status = 'published'::text)"); got != "status = 'published'" {
		t.Fatalf("unexpected CanonicalWhereExpr: %q", got)
	}
	if got := snapshot.CanonicalTriggerFunction("public.set_updated_at()"); got != "set_updated_at()" {
		t.Fatalf("unexpected CanonicalTriggerFunction: %q", got)
	}
}

func TestFunctionDigestParityAndDialectTypes(t *testing.T) {
	sOpenAPI := &snapshot.Snapshot{
		Source:  snapshot.SourceOpenAPI,
		Dialect: snapshot.DialectPostgres,
		Functions: []snapshot.Function{
			{
				Name:       "set_updated_at",
				Schema:     "public",
				Returns:    "trigger",
				Language:   "plpgsql",
				Volatility: "VOLATILE",
				Body:       "BEGIN\n  NEW.updated_at = now();\n  RETURN NEW;\nEND;",
			},
		},
	}
	sLive := &snapshot.Snapshot{
		Source:  snapshot.SourcePostgres,
		Dialect: snapshot.DialectPostgres,
		Functions: []snapshot.Function{
			{
				Name:       "set_updated_at",
				Schema:     "public",
				Returns:    "trigger",
				Language:   "plpgsql",
				Volatility: "VOLATILE",
				Body:       "BEGIN NEW.updated_at = now(); RETURN NEW; END;",
				Definition: "CREATE OR REPLACE FUNCTION public.set_updated_at() RETURNS trigger LANGUAGE plpgsql AS $function$ BEGIN NEW.updated_at = now(); RETURN NEW; END; $function$",
			},
		},
	}
	sOpenAPI.Normalize()
	sLive.Normalize()
	if sOpenAPI.Digest != sLive.Digest {
		t.Fatalf("expected identical digest for OpenAPI vs live Postgres function: %s != %s", sOpenAPI.Digest, sLive.Digest)
	}

	if got := snapshot.CanonicalTypeForDialect(snapshot.DialectMySQL, "int(11)"); got != "int" {
		t.Fatalf("expected mysql int(11) -> int, got %q", got)
	}
	if got := snapshot.CanonicalTypeForDialect(snapshot.DialectMySQL, "tinyint(1)"); got != "boolean" {
		t.Fatalf("expected mysql tinyint(1) -> boolean, got %q", got)
	}
	if got := snapshot.CanonicalTypeForDialect(snapshot.DialectSQLite, "BIGINT"); got != "integer" {
		t.Fatalf("expected sqlite BIGINT -> integer, got %q", got)
	}
	if got := snapshot.CanonicalTypeForDialect(snapshot.DialectPostgres, "character varying(120)"); got != "varchar(120)" {
		t.Fatalf("expected postgres character varying(120) -> varchar(120), got %q", got)
	}
}
