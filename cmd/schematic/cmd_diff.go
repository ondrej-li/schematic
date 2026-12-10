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
	"path/filepath"
	"strings"

	"github.com/ondrej-li/schematic"
	"github.com/ondrej-li/schematic/introspect"
)

func runDiff(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fromSrc := fs.String("from", "empty", "Source schema: 'empty', 'db', snapshot .json path, or OpenAPI .yaml path")
	toSrc := fs.String("to", "", "Target schema: OpenAPI .yaml path or snapshot .json path (required)")
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "PostgreSQL DSN (used when --from=db or --to=db)")
	schema := fs.String("schema", "public", "PostgreSQL schema when introspecting live DB")
	format := fs.String("format", "sql", "Output format: sql | json | text")
	outPath := fs.String("out", "", "Write output to file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *toSrc == "" {
		return errors.New("--to is required")
	}

	fromSource, err := resolveSource(*fromSrc, *dsn, *schema)
	if err != nil {
		return fmt.Errorf("load --from (%s): %w", *fromSrc, err)
	}
	toSource, err := resolveSource(*toSrc, *dsn, *schema)
	if err != nil {
		return fmt.Errorf("load --to (%s): %w", *toSrc, err)
	}

	plan, err := schematic.Diff(ctx, fromSource, toSource)
	if err != nil {
		return err
	}

	var output string
	switch strings.ToLower(*format) {
	case "sql":
		output = schematic.RenderSQL(plan)
	case "json":
		b, err := json.MarshalIndent(plan, "", "  ")
		if err != nil {
			return err
		}
		output = string(b) + "\n"
	case "text":
		output = schematic.RenderText(plan)
	default:
		return fmt.Errorf("unsupported --format %q (expected sql, json, or text)", *format)
	}

	if *outPath != "" {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(*outPath, []byte(output), 0o644); err != nil {
			return err
		}
		logger.Info("diff written", "path", *outPath, "operations", len(plan.Operations), "destructive", plan.HasDestructive())
		return nil
	}

	_, err = io.WriteString(stdout, output)
	return err
}

func resolveSource(src, dsn, pgSchema string) (schematic.Source, error) {
	switch strings.ToLower(strings.TrimSpace(src)) {
	case "", "empty":
		return schematic.FromEmpty(), nil
	case "db", "postgres":
		if dsn == "" {
			return nil, errors.New("--dsn or DATABASE_URL is required when source is 'db'")
		}
		opts := introspect.DefaultOptions()
		opts.Schema = pgSchema
		return schematic.FromPostgresDSN(dsn, opts), nil
	}

	ext := strings.ToLower(filepath.Ext(src))
	if ext == ".yaml" || ext == ".yml" {
		return schematic.FromOpenAPIFile(src), nil
	}
	return schematic.FromSnapshotFile(src), nil
}
