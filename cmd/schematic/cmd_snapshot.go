package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/ondrej-li/schematic"
	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/snapshot"
)

func runSnapshot(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	if len(args) == 0 {
		return errors.New("usage: schematic snapshot <build|pull> [flags]")
	}
	switch args[0] {
	case "build":
		return runSnapshotBuild(ctx, args[1:], stdout, stderr, logger)
	case "pull":
		return runSnapshotPull(ctx, args[1:], stdout, stderr, logger)
	default:
		return fmt.Errorf("unknown snapshot subcommand %q (expected build or pull)", args[0])
	}
}

func runSnapshotBuild(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet("snapshot build", flag.ContinueOnError)
	fs.SetOutput(stderr)
	specPath := fs.String("spec", "", "Path to master.openapi.yaml (required)")
	release := fs.String("release", "", "Optional release tag to stamp onto the snapshot")
	outPath := fs.String("out", "", "Output snapshot JSON file (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *specPath == "" {
		return errors.New("--spec is required")
	}

	snap, err := schematic.BuildSnapshot(ctx, schematic.WithRelease(schematic.FromOpenAPIFile(*specPath), *release))
	if err != nil {
		return err
	}

	return writeSnapshotOutput(snap, *outPath, stdout, logger)
}

func runSnapshotPull(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet("snapshot pull", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL connection DSN (default: $DATABASE_URL)")
	schema := fs.String("schema", "public", "PostgreSQL schema to introspect")
	release := fs.String("release", "", "Optional release tag to stamp onto the snapshot")
	outPath := fs.String("out", "", "Output snapshot JSON file (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" {
		return errors.New("--dsn or DATABASE_URL is required")
	}

	opts := introspect.DefaultOptions()
	opts.Schema = *schema

	snap, err := schematic.BuildSnapshot(ctx, schematic.WithRelease(schematic.FromPostgresDSN(*dsn, opts), *release))
	if err != nil {
		return err
	}

	return writeSnapshotOutput(snap, *outPath, stdout, logger)
}

func writeSnapshotOutput(snap *snapshot.Snapshot, outPath string, stdout io.Writer, logger *slog.Logger) error {
	if outPath != "" {
		if err := snapshot.Save(outPath, snap); err != nil {
			return err
		}
		logger.Info("snapshot written", "path", outPath, "tables", len(snap.Tables), "digest", snap.Digest)
		return nil
	}
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, string(b))
	return err
}
