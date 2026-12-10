package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/ondrej-li/schematic"
	"github.com/ondrej-li/schematic/runner"
)

func runApply(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL DSN (default: $DATABASE_URL)")
	fromSrc := fs.String("from", "db", "Baseline schema: 'db' (default), 'empty', or snapshot .json path")
	toSrc := fs.String("to", "", "Target schema: OpenAPI .yaml path or snapshot .json path (required)")
	schema := fs.String("schema", "public", "PostgreSQL schema to introspect when --from=db")
	dryRun := fs.Bool("dry-run", false, "Print the exact SQL plan without mutating PostgreSQL")
	strict := fs.Bool("strict", false, "Fail immediately if destructive operations are present without --allow-destructive")
	allowDestructive := fs.Bool("allow-destructive", false, "Allow executing destructive drops / incompatible type changes")
	lockTimeout := fs.Duration("lock-timeout", 2*time.Second, "Default SET LOCAL lock_timeout per Phase A statement")
	lockKey := fs.String("lock-key", runner.DefaultAdvisoryLockKey, "PostgreSQL advisory lock key for serializing concurrent migrations")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *toSrc == "" {
		return errors.New("--to is required")
	}
	if *dsn == "" && !*dryRun {
		return errors.New("--dsn or DATABASE_URL is required (unless --dry-run with non-db --from)")
	}

	opts := schematic.Options{
		Schema:             *schema,
		DryRun:             *dryRun,
		AllowDestructive:   *allowDestructive,
		Strict:             *strict,
		DefaultLockTimeout: *lockTimeout,
		AdvisoryLockKey:    *lockKey,
		Logger:             logger,
	}

	toSource, err := resolveSource(*toSrc, *dsn, *schema)
	if err != nil {
		return fmt.Errorf("load --to: %w", err)
	}

	var res *runner.Result
	fromLower := strings.ToLower(strings.TrimSpace(*fromSrc))
	if (fromLower == "db" || fromLower == "postgres") && !*dryRun {
		syncRes, syncErr := schematic.SyncDSN(ctx, *dsn, toSource, opts)
		if syncErr != nil {
			return syncErr
		}
		res = syncRes.Apply
	} else {
		fromSource, err := resolveSource(*fromSrc, *dsn, *schema)
		if err != nil {
			return fmt.Errorf("load --from: %w", err)
		}
		plan, err := schematic.Diff(ctx, fromSource, toSource)
		if err != nil {
			return err
		}
		res, err = schematic.ApplyPlanDSN(ctx, *dsn, plan, opts)
		if err != nil {
			return err
		}
	}

	if *dryRun {
		_, err = io.WriteString(stdout, res.Script.RenderSQL())
		return err
	}

	fmt.Fprintf(stdout, "Applied migration: phaseA=%d phaseB=%d phaseC=%d skippedDestructive=%d skippedBackfills=%d\n",
		res.ExecutedPhaseA, res.ExecutedPhaseB, res.ExecutedPhaseC, res.SkippedDestruct, res.SkippedBackfills)
	return nil
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer, _ *slog.Logger) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL DSN (default: $DATABASE_URL)")
	targetSrc := fs.String("target", "", "Target snapshot .json or OpenAPI .yaml to verify against (required)")
	schema := fs.String("schema", "public", "PostgreSQL schema to introspect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" {
		return errors.New("--dsn or DATABASE_URL is required")
	}
	if *targetSrc == "" {
		return errors.New("--target is required")
	}

	target, err := resolveSource(*targetSrc, *dsn, *schema)
	if err != nil {
		return err
	}

	res, err := schematic.VerifyDSN(ctx, *dsn, target, schematic.Options{Schema: *schema})
	if err != nil {
		return err
	}
	if res.InSync {
		fmt.Fprintf(stdout, "OK: live database matches target snapshot (digest %s)\n", res.TargetDigest)
		return nil
	}

	fmt.Fprintf(stdout, "DRIFT DETECTED (%d operations required to match target):\n%s", len(res.Plan.Operations), schematic.RenderText(res.Plan))
	return fmt.Errorf("database schema drift detected (%d operations)", len(res.Plan.Operations))
}
