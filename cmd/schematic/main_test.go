package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ondrej-li/schematic/snapshot"
)

func TestCLIEndToEndReleaseAndDiffWorkflow(t *testing.T) {
	workDir := t.TempDir()
	snapsDir := filepath.Join(workDir, "snapshots")
	v1Spec := filepath.Join("..", "..", "examples", "kitchensink", "master.v1.openapi.yaml")
	v2Spec := filepath.Join("..", "..", "examples", "kitchensink", "master.v2.openapi.yaml")

	// 1. Cut release v0.1.0 from empty baseline.
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"release", "--version", "v0.1.0", "--spec", v1Spec, "--dir", snapsDir,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("release v0.1.0 failed (code=%d): stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Created release v0.1.0") {
		t.Fatalf("unexpected stdout: %s", stdout.String())
	}

	// 2. Cut release v0.2.0 against v0.1.0 snapshot.
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{
		"release", "--version", "v0.2.0", "--spec", v2Spec, "--dir", snapsDir,
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("release v0.2.0 failed (code=%d): stderr=%s", code, stderr.String())
	}

	// Verify manifest and generated artifacts.
	m, err := snapshot.LoadManifest(snapsDir)
	if err != nil {
		t.Fatalf("LoadManifest failed: %v", err)
	}
	if m.CurrentRelease != "v0.2.0" || len(m.Releases) != 2 {
		t.Fatalf("unexpected manifest: %+v", m)
	}
	diffBytes, err := os.ReadFile(filepath.Join(snapsDir, m.Releases[1].DiffFile))
	if err != nil {
		t.Fatalf("read v0.1.0->v0.2.0 diff failed: %v", err)
	}
	if !strings.Contains(string(diffBytes), `RENAME COLUMN "estimated_volume_m3" TO "indicative_volume_m3"`) {
		t.Fatalf("diff file missing expected rename:\n%s", string(diffBytes))
	}

	// 3. Run `diff --format text` between stored v0.1.0 snapshot and v2 OpenAPI spec.
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{
		"diff", "--from", filepath.Join(snapsDir, "v0.1.0.snapshot.json"), "--to", v2Spec, "--format", "text",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("diff text failed (code=%d): stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "[DESTRUCTIVE]") {
		t.Fatalf("expected [DESTRUCTIVE] marker in text plan:\n%s", stdout.String())
	}

	// 4. Run `apply --dry-run --strict` against v0.1.0 -> v0.2.0 (must fail because v0.2.0 drops deprecated_note).
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{
		"apply", "--from", filepath.Join(snapsDir, "v0.1.0.snapshot.json"), "--to", v2Spec, "--dry-run", "--strict",
	}, &stdout, &stderr)
	if code == 0 {
		t.Fatalf("expected --strict apply to fail on destructive v0.2.0 drop, stdout=%s", stdout.String())
	}

	// 5. Run `apply --dry-run --allow-destructive` -> succeeds and prints SQL.
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), []string{
		"apply", "--from", filepath.Join(snapsDir, "v0.1.0.snapshot.json"), "--to", v2Spec, "--dry-run", "--allow-destructive",
	}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected --dry-run --allow-destructive to succeed (code=%d): stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Phase C: Expand-and-Contract Backfills") {
		t.Fatalf("expected Phase C section in dry-run SQL:\n%s", stdout.String())
	}
}
