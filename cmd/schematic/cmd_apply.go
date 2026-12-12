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
	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/runner"
	"github.com/ondrej-li/schematic/snapshot"
)

func runApply(ctx context.Context, cmdName string, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet(cmdName, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "Database DSN: PostgreSQL, MySQL, or SQLite (default: $DATABASE_URL)")
	dialectFlag := fs.String("dialect", "", "Database dialect override: postgres | mysql | sqlite (auto-detected from DSN)")
	fromSrc := fs.String("from", "db", "Baseline schema: 'db' (default), 'empty', OpenAPI .yaml, or snapshot .json path")
	toSrc := fs.String("to", "", "Target schema: OpenAPI .yaml path or snapshot .json path (required)")
	schema := fs.String("schema", "", "Database schema/namespace to introspect when --from=db")
	dryRun := fs.Bool("dry-run", true, "Print the exact SQL plan without mutating the database (default: true)")
	execute := fs.Bool("execute", false, "Apply the migration plan to the database (disables default dry-run)")
	strict := fs.Bool("strict", false, "Fail immediately if destructive operations are present without --allow-destructive")
	allowDestructive := fs.Bool("allow-destructive", false, "Allow executing destructive drops, NOT NULL tightening, or incompatible type changes")
	lockTimeout := fs.Duration("lock-timeout", 2*time.Second, "Default lock timeout per DDL statement")
	lockKey := fs.String("lock-key", runner.DefaultAdvisoryLockKey, "Advisory lock key for serializing concurrent migrations")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *toSrc == "" {
		return errors.New("--to is required")
	}

	// Determine effective dry-run mode (CLI defaults to dry-run = true).
	var dryRunSet, executeSet bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "dry-run" {
			dryRunSet = true
		}
		if f.Name == "execute" {
			executeSet = true
		}
	})
	if executeSet && *execute && dryRunSet && *dryRun {
		return errors.New("cannot specify both --execute and --dry-run=true")
	}
	effectiveDryRun := *dryRun
	if executeSet && *execute {
		effectiveDryRun = false
	}

	if *dsn == "" && !effectiveDryRun {
		return errors.New("--dsn or DATABASE_URL is required when applying changes")
	}

	dialect, err := resolveDialect(*dialectFlag, *dsn)
	if err != nil {
		return err
	}

	opts := schematic.Options{
		Dialect:            dialect,
		Schema:             *schema,
		DryRun:             effectiveDryRun,
		AllowDestructive:   *allowDestructive,
		Strict:             *strict,
		DefaultLockTimeout: *lockTimeout,
		AdvisoryLockKey:    *lockKey,
		Logger:             logger,
	}

	toSource, err := resolveSource(*toSrc, *dsn, *schema, dialect)
	if err != nil {
		return fmt.Errorf("load --to: %w", err)
	}

	var res *runner.Result
	fromLower := strings.ToLower(strings.TrimSpace(*fromSrc))
	if isDBSource(fromLower) {
		if *dsn == "" {
			return errors.New("--dsn or DATABASE_URL is required when --from=db")
		}
		syncRes, syncErr := schematic.SyncDSN(ctx, *dsn, toSource, opts)
		if syncErr != nil {
			return syncErr
		}
		res = syncRes.Apply
	} else {
		fromSource, err := resolveSource(*fromSrc, *dsn, *schema, dialect)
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

	if effectiveDryRun {
		fmt.Fprintln(stderr, "dry-run mode (default): no changes applied; pass --execute or --dry-run=false to apply")
		_, err = io.WriteString(stdout, res.Script.RenderSQL())
		return err
	}

	fmt.Fprintf(stdout, "Applied migration (%s): phaseA=%d phaseB=%d phaseC=%d skippedDestructive=%d skippedBackfills=%d\n",
		res.Script.Dialect, res.ExecutedPhaseA, res.ExecutedPhaseB, res.ExecutedPhaseC, res.SkippedDestruct, res.SkippedBackfills)
	return nil
}

func runVerify(ctx context.Context, args []string, stdout, stderr io.Writer, _ *slog.Logger) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "Database DSN: PostgreSQL, MySQL, or SQLite (default: $DATABASE_URL)")
	dialectFlag := fs.String("dialect", "", "Database dialect override: postgres | mysql | sqlite (auto-detected from DSN)")
	targetSrc := fs.String("target", "", "Target snapshot .json or OpenAPI .yaml to verify against (required)")
	schema := fs.String("schema", "", "Database schema/namespace to introspect")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" {
		return errors.New("--dsn or DATABASE_URL is required")
	}
	if *targetSrc == "" {
		return errors.New("--target is required")
	}

	dialect, err := resolveDialect(*dialectFlag, *dsn)
	if err != nil {
		return err
	}

	target, err := resolveSource(*targetSrc, *dsn, *schema, dialect)
	if err != nil {
		return err
	}

	res, err := schematic.VerifyDSN(ctx, *dsn, target, schematic.Options{
		Dialect: dialect,
		Schema:  *schema,
	})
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

func resolveDialect(dialectFlag, dsn string) (snapshot.Dialect, error) {
	if strings.TrimSpace(dialectFlag) != "" {
		return snapshot.ParseDialect(dialectFlag)
	}
	if strings.TrimSpace(dsn) != "" {
		return introspect.DetectDialect(dsn)
	}
	return "", nil
}

func isDBSource(lower string) bool {
	return lower == "db" || lower == "postgres" || lower == "mysql" || lower == "sqlite"
}
