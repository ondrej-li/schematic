package main

import (
	"bytes"
	"context"
	"database/sql"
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

func TestCLISQLiteExtractDiffSyncDryRunDefault(t *testing.T) {
	ctx := context.Background()
	workDir := t.TempDir()
	db1Path := filepath.Join(workDir, "app.sqlite")
	db2Path := filepath.Join(workDir, "clone.sqlite")
	dsn1 := "sqlite://" + db1Path
	dsn2 := "sqlite://" + db2Path

	// Seed an initial SQLite database directly.
	db1, err := sql.Open("sqlite", db1Path)
	if err != nil {
		t.Fatalf("open sqlite db1: %v", err)
	}
	const seedSQL = `
CREATE TABLE users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	email TEXT NOT NULL,
	status TEXT NOT NULL DEFAULT 'active',
	CONSTRAINT uq_users_email UNIQUE (email),
	CONSTRAINT chk_users_status_enum CHECK (status IN ('active', 'suspended'))
);
INSERT INTO users (email, status) VALUES ('alice@example.com', 'active');
`
	if _, err := db1.Exec(seedSQL); err != nil {
		t.Fatalf("seed db1: %v", err)
	}
	db1.Close()

	// 1. Extract SQL schema from db1 -> apply to fresh db2 -> verify zero drift via DB-to-DB diff.
	sqlSchemaPath := filepath.Join(workDir, "schema.sql")
	var stdout, stderr bytes.Buffer
	code := run(ctx, []string{"extract", "--dsn", dsn1, "--format", "sql", "--out", sqlSchemaPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("extract --format sql failed (code=%d): stderr=%s", code, stderr.String())
	}
	extractedSQL, err := os.ReadFile(sqlSchemaPath)
	if err != nil {
		t.Fatalf("read extracted SQL: %v", err)
	}
	db2, err := sql.Open("sqlite", db2Path)
	if err != nil {
		t.Fatalf("open sqlite db2: %v", err)
	}
	if _, err := db2.Exec(string(extractedSQL)); err != nil {
		t.Fatalf("apply extracted SQL to db2 failed: %v\nSQL:\n%s", err, string(extractedSQL))
	}
	db2.Close()

	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"diff", "--from", "db", "--to", "db", "--from-dsn", dsn1, "--to-dsn", dsn2, "--format", "text"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("db-to-db diff failed (code=%d): stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "No schema changes detected.") {
		t.Fatalf("expected zero drift between original and SQL-cloned DB:\n%s", stdout.String())
	}

	// 2. Extract OpenAPI 3.1 YAML from db1 -> verify zero drift against db1!
	oaPath := filepath.Join(workDir, "extracted.openapi.yaml")
	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"extract", "--dsn", dsn1, "--format", "openapi", "--out", oaPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("extract --format openapi failed (code=%d): stderr=%s", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"verify", "--dsn", dsn1, "--target", oaPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("verify against extracted OpenAPI failed (code=%d): stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// 3. Evolve OpenAPI spec (add column + add index) and run `sync` WITHOUT --execute.
	//    CLI MUST default to dry-run and leave the database completely untouched!
	const evolvedSpec = `openapi: 3.1.0
info:
  title: Evolved
  version: 2.0.0
x-db-dialect: sqlite
components:
  schemas:
    Users:
      type: object
      x-db-table: users
      required: [id, email, status]
      properties:
        id:
          type: integer
          x-db-pk: true
          x-db-auto-increment: true
        email:
          type: string
          x-db-unique: true
        status:
          type: string
          enum: [active, suspended, archived]
          x-db-default: "'active'"
        nickname:
          type: [string, "null"]
      x-db-indexes:
        - name: idx_users_status
          columns: [status]
`
	evolvedPath := filepath.Join(workDir, "evolved.openapi.yaml")
	if err := os.WriteFile(evolvedPath, []byte(evolvedSpec), 0o644); err != nil {
		t.Fatalf("write evolved spec: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"sync", "--dsn", dsn1, "--to", evolvedPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("default dry-run sync failed (code=%d): stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "dry-run mode (default)") {
		t.Fatalf("expected dry-run default notice on stderr, got: %s", stderr.String())
	}
	if !strings.Contains(stdout.String(), `CREATE INDEX IF NOT EXISTS "idx_users_status"`) {
		t.Fatalf("expected planned SQL on stdout:\n%s", stdout.String())
	}

	// Confirm db1 was NOT mutated by default dry-run (`verify` against original oaPath must STILL pass!).
	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"verify", "--dsn", dsn1, "--target", oaPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("expected db1 to remain unchanged after default dry-run sync: stdout=%s stderr=%s", stdout.String(), stderr.String())
	}

	// Conflicting --execute --dry-run=true must fail cleanly.
	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"sync", "--dsn", dsn1, "--to", evolvedPath, "--execute", "--dry-run=true"}, &stdout, &stderr)
	if code == 0 {
		t.Fatal("expected conflicting --execute and --dry-run=true to fail")
	}

	// 4. Execute live sync with --execute -> DB is updated, existing data preserved, zero drift!
	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"sync", "--dsn", dsn1, "--to", evolvedPath, "--execute"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("sync --execute failed (code=%d): stderr=%s", code, stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run(ctx, []string{"verify", "--dsn", dsn1, "--target", evolvedPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("verify after sync --execute failed (code=%d): stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}

	// Confirm existing row survived the SQLite 12-step table rebuild!
	dbCheck, err := sql.Open("sqlite", db1Path)
	if err != nil {
		t.Fatalf("reopen db1: %v", err)
	}
	defer dbCheck.Close()
	var email string
	if err := dbCheck.QueryRow(`SELECT email FROM users WHERE id = 1`).Scan(&email); err != nil || email != "alice@example.com" {
		t.Fatalf("expected alice@example.com to survive rebuild, got email=%q err=%v", email, err)
	}
}
