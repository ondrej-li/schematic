package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/ondrej-li/schematic"
	"github.com/ondrej-li/schematic/snapshot"
)

func runRelease(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet("release", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.String("version", "", "New release version identifier, e.g. v0.1.0 (required)")
	specPath := fs.String("spec", "", "Path to master.openapi.yaml (required)")
	dialectFlag := fs.String("dialect", "", "Target SQL dialect: postgres | mysql | sqlite (default: postgres or x-db-dialect)")
	dir := fs.String("dir", "schema/snapshots", "Directory storing release snapshots and manifest.json")
	allowEmpty := fs.Bool("allow-empty", false, "Allow cutting a release even when no schema changes occurred")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *version == "" {
		return errors.New("--version is required")
	}
	if *specPath == "" {
		return errors.New("--spec is required")
	}

	var target schematic.Source
	if strings.TrimSpace(*dialectFlag) != "" {
		d, err := snapshot.ParseDialect(*dialectFlag)
		if err != nil {
			return err
		}
		target = schematic.FromOpenAPIFileForDialect(*specPath, d)
	} else {
		target = schematic.FromOpenAPIFile(*specPath)
	}

	res, err := schematic.CutRelease(ctx, schematic.ReleaseRequest{
		Version:    *version,
		Target:     target,
		Dir:        *dir,
		AllowEmpty: *allowEmpty,
	})
	if err != nil {
		return err
	}

	logger.Info("release snapshot created",
		"version", res.Version,
		"parent", res.Parent,
		"dialect", res.Plan.Dialect,
		"operations", len(res.Plan.Operations),
		"destructive", res.Plan.HasDestructive(),
		"snapshot", res.SnapshotPath,
		"diff", res.DiffPath)

	fmt.Fprintf(stdout, "Created release %s (%d operations)\n  snapshot: %s\n  diff:     %s\n",
		res.Version, len(res.Plan.Operations), res.SnapshotPath, res.DiffPath)
	return nil
}
