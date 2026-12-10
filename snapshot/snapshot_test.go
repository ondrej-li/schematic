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
	if got := snapshot.CanonicalWhereExpr("(status = 'published'::text)"); got != "status = 'published'" {
		t.Fatalf("unexpected CanonicalWhereExpr: %q", got)
	}
	if got := snapshot.CanonicalTriggerFunction("public.set_updated_at()"); got != "set_updated_at()" {
		t.Fatalf("unexpected CanonicalTriggerFunction: %q", got)
	}
}
