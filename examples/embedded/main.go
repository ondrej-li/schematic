// Command embedded demonstrates embedding schematic directly inside a Go
// service using //go:embed and a *pgxpool.Pool.
//
// Run without a database (dry-run SQL preview):
//
//	go run ./examples/embedded
//
// Run against a live PostgreSQL 17 + PostGIS database:
//
//	DATABASE_URL=postgres://user:pass@127.0.0.1:5432/mydb?sslmode=disable go run ./examples/embedded
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ondrej-li/schematic"
)

//go:embed schema.openapi.yaml
var embeddedOpenAPISpec []byte

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	target := schematic.WithRelease(schematic.FromOpenAPIBytes(embeddedOpenAPISpec), "v1.0.0")

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		// No database provided: compute and print the initial migration SQL.
		plan, err := schematic.Diff(ctx, schematic.FromEmpty(), target)
		if err != nil {
			logger.Error("failed to compute schema diff", "err", err)
			os.Exit(1)
		}
		fmt.Print(schematic.RenderSQL(plan))
		return
	}

	// Production / service boot pattern: reuse your app's *pgxpool.Pool.
	// SyncPool acquires a dedicated connection for the duration of the migration
	// so PostgreSQL's session-level advisory lock is safely held and released on
	// the same backend connection.
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		logger.Error("failed to connect to postgres", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	res, err := schematic.SyncPool(ctx, pool, target, schematic.Options{
		AdvisoryLockKey:    "my_app_schema_sync",
		Strict:             true,
		DefaultLockTimeout: 2 * time.Second,
		Logger:             logger,
	})
	if err != nil {
		logger.Error("schema sync failed", "err", err)
		os.Exit(1)
	}

	logger.Info("schema synced successfully",
		"digest", res.ToDigest,
		"phase_a", res.Apply.ExecutedPhaseA,
		"phase_b", res.Apply.ExecutedPhaseB,
		"phase_c", res.Apply.ExecutedPhaseC,
	)

	// Optional post-migration zero-drift verification.
	verify, err := schematic.VerifyPool(ctx, pool, target, schematic.Options{})
	if err != nil {
		logger.Error("schema verification failed", "err", err)
		os.Exit(1)
	}
	if !verify.InSync {
		logger.Error("unexpected schema drift", "operations", len(verify.Plan.Operations))
		os.Exit(1)
	}
	fmt.Printf("Database schema verified in sync (digest %s)\n", verify.TargetDigest)
}
