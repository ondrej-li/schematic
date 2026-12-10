package schematic_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ondrej-li/schematic"
	"github.com/ondrej-li/schematic/snapshot"
)

func TestLibrarySourcesDiffAndDryRun(t *testing.T) {
	ctx := context.Background()

	v1Path := filepath.Join("examples", "kitchensink", "master.v1.openapi.yaml")
	v2Path := filepath.Join("examples", "kitchensink", "master.v2.openapi.yaml")

	v1Bytes, err := os.ReadFile(v1Path)
	if err != nil {
		t.Fatalf("read v1 spec: %v", err)
	}
	v2Bytes, err := os.ReadFile(v2Path)
	if err != nil {
		t.Fatalf("read v2 spec: %v", err)
	}

	// Simulate //go:embed with an in-memory fs.FS.
	embeddedFS := fstest.MapFS{
		"specs/v1.openapi.yaml": &fstest.MapFile{Data: v1Bytes},
		"specs/v2.openapi.yaml": &fstest.MapFile{Data: v2Bytes},
	}

	// BuildSnapshot from embedded FS with release tag.
	v1Snap, err := schematic.BuildSnapshot(ctx, schematic.WithRelease(schematic.FromOpenAPIFS(embeddedFS, "specs/v1.openapi.yaml"), "v0.1.0"))
	if err != nil {
		t.Fatalf("BuildSnapshot v1: %v", err)
	}
	if v1Snap.Release != "v0.1.0" || len(v1Snap.Tables) == 0 || v1Snap.Digest == "" {
		t.Fatalf("unexpected v1 snapshot: release=%q tables=%d digest=%q", v1Snap.Release, len(v1Snap.Tables), v1Snap.Digest)
	}

	// Diff between in-memory snapshot and OpenAPI bytes.
	plan, err := schematic.Diff(ctx, schematic.FromSnapshot(v1Snap), schematic.FromOpenAPIBytes(v2Bytes))
	if err != nil {
		t.Fatalf("Diff v1->v2: %v", err)
	}
	if plan.IsEmpty() || !plan.HasDestructive() {
		t.Fatalf("expected non-empty destructive plan for v1->v2, got ops=%d destructive=%v", len(plan.Operations), plan.HasDestructive())
	}

	sqlOut := schematic.RenderSQL(plan)
	if !strings.Contains(sqlOut, `RENAME COLUMN "estimated_volume_m3" TO "indicative_volume_m3"`) {
		t.Fatalf("expected rename in SQL output:\n%s", sqlOut)
	}

	textOut := schematic.RenderText(plan)
	if !strings.Contains(textOut, "[DESTRUCTIVE]") {
		t.Fatalf("expected [DESTRUCTIVE] marker in text output:\n%s", textOut)
	}

	// Strict dry-run should fail when destructive operations exist without AllowDestructive.
	_, err = schematic.ApplyPlanDSN(ctx, "", plan, schematic.Options{
		DryRun: true,
		Strict: true,
	})
	if err == nil {
		t.Fatal("expected strict dry-run to fail on destructive plan")
	}

	// Dry-run with AllowDestructive should succeed without connecting to Postgres.
	res, err := schematic.ApplyPlanDSN(ctx, "", plan, schematic.Options{
		DryRun:           true,
		AllowDestructive: true,
	})
	if err != nil {
		t.Fatalf("dry-run with AllowDestructive failed: %v", err)
	}
	if !res.DryRun || len(res.Script.PhaseA) == 0 {
		t.Fatalf("unexpected dry-run result: %+v", res)
	}
}

func TestLibraryCutReleaseAndSnapshotFS(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	v1Path := filepath.Join("examples", "kitchensink", "master.v1.openapi.yaml")
	v2Path := filepath.Join("examples", "kitchensink", "master.v2.openapi.yaml")

	r1, err := schematic.CutRelease(ctx, schematic.ReleaseRequest{
		Version: "v0.1.0",
		Target:  schematic.FromOpenAPIFile(v1Path),
		Dir:     dir,
	})
	if err != nil {
		t.Fatalf("CutRelease v0.1.0: %v", err)
	}
	if r1.Parent != "initial" || r1.Digest == "" {
		t.Fatalf("unexpected r1 result: %+v", r1)
	}

	r2, err := schematic.CutRelease(ctx, schematic.ReleaseRequest{
		Version: "v0.2.0",
		Target:  schematic.FromOpenAPIFile(v2Path),
		Dir:     dir,
	})
	if err != nil {
		t.Fatalf("CutRelease v0.2.0: %v", err)
	}
	if r2.Parent != "v0.1.0" || !r2.Plan.HasDestructive() {
		t.Fatalf("unexpected r2 result: %+v", r2)
	}

	// Verify FromSnapshotBytes and FromSnapshotFS round-trip cleanly.
	snapBytes, err := os.ReadFile(r2.SnapshotPath)
	if err != nil {
		t.Fatalf("read saved snapshot: %v", err)
	}
	fromBytes, err := schematic.BuildSnapshot(ctx, schematic.FromSnapshotBytes(snapBytes))
	if err != nil {
		t.Fatalf("FromSnapshotBytes: %v", err)
	}
	fromFS, err := schematic.BuildSnapshot(ctx, schematic.FromSnapshotFS(os.DirFS(dir), "v0.2.0.snapshot.json"))
	if err != nil {
		t.Fatalf("FromSnapshotFS: %v", err)
	}
	if fromBytes.Digest != r2.Digest || fromFS.Digest != r2.Digest {
		t.Fatalf("digest mismatch: bytes=%s fs=%s want=%s", fromBytes.Digest, fromFS.Digest, r2.Digest)
	}

	m, err := snapshot.LoadManifest(dir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if m.CurrentRelease != "v0.2.0" || len(m.Releases) != 2 {
		t.Fatalf("unexpected manifest: %+v", m)
	}
}
