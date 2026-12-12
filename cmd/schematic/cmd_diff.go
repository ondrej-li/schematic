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
	"github.com/ondrej-li/schematic/snapshot"
)

func runDiff(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fromSrc := fs.String("from", "empty", "Source schema: 'empty', 'db', snapshot .json path, or OpenAPI .yaml path")
	toSrc := fs.String("to", "", "Target schema: OpenAPI .yaml path, snapshot .json path, or 'db' (required)")
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "Database DSN (used when --from=db or --to=db)")
	fromDSN := fs.String("from-dsn", "", "Optional override DSN when --from=db (for DB-to-DB diffs)")
	toDSN := fs.String("to-dsn", "", "Optional override DSN when --to=db (for DB-to-DB diffs)")
	dialectFlag := fs.String("dialect", "", "Database dialect override: postgres | mysql | sqlite (auto-detected from DSN)")
	schema := fs.String("schema", "", "Database schema/namespace when introspecting live DB")
	format := fs.String("format", "sql", "Output format: sql | json | text")
	outPath := fs.String("out", "", "Write output to file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *toSrc == "" {
		return errors.New("--to is required")
	}

	effFromDSN := *fromDSN
	if effFromDSN == "" {
		effFromDSN = *dsn
	}
	effToDSN := *toDSN
	if effToDSN == "" {
		effToDSN = *dsn
	}

	var dialect snapshot.Dialect
	if strings.TrimSpace(*dialectFlag) != "" {
		parsed, err := snapshot.ParseDialect(*dialectFlag)
		if err != nil {
			return err
		}
		dialect = parsed
	} else {
		// Infer dialect if either side is a live DB with a DSN.
		if isDBSource(strings.ToLower(strings.TrimSpace(*fromSrc))) && effFromDSN != "" {
			if d, err := introspect.DetectDialect(effFromDSN); err == nil {
				dialect = d
			}
		} else if isDBSource(strings.ToLower(strings.TrimSpace(*toSrc))) && effToDSN != "" {
			if d, err := introspect.DetectDialect(effToDSN); err == nil {
				dialect = d
			}
		}
	}

	fromSource, err := resolveSource(*fromSrc, effFromDSN, *schema, dialect)
	if err != nil {
		return fmt.Errorf("load --from (%s): %w", *fromSrc, err)
	}
	toSource, err := resolveSource(*toSrc, effToDSN, *schema, dialect)
	if err != nil {
		return fmt.Errorf("load --to (%s): %w", *toSrc, err)
	}

	plan, err := schematic.Diff(ctx, fromSource, toSource)
	if err != nil {
		return err
	}

	renderDialect := dialect
	if renderDialect == "" {
		renderDialect = plan.Dialect
	}

	var output string
	switch strings.ToLower(*format) {
	case "sql":
		output = schematic.RenderSQLForDialect(plan, renderDialect)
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
		logger.Info("diff written", "path", *outPath, "dialect", renderDialect, "operations", len(plan.Operations), "destructive", plan.HasDestructive())
		return nil
	}

	_, err = io.WriteString(stdout, output)
	return err
}

func resolveSource(src, dsn, dbSchema string, dialect snapshot.Dialect) (schematic.Source, error) {
	lower := strings.ToLower(strings.TrimSpace(src))
	switch lower {
	case "", "empty":
		return schematic.FromEmpty(), nil
	case "db", "postgres", "mysql", "sqlite":
		if dsn == "" {
			return nil, errors.New("--dsn or DATABASE_URL is required when source is 'db'")
		}
		opts := introspect.DefaultOptions()
		opts.Schema = dbSchema
		if lower != "db" {
			d, err := snapshot.ParseDialect(lower)
			if err != nil {
				return nil, err
			}
			opts.Dialect = d
		} else if dialect != "" {
			opts.Dialect = dialect
		}
		return schematic.FromDSN(dsn, opts), nil
	}

	ext := strings.ToLower(filepath.Ext(src))
	if ext == ".yaml" || ext == ".yml" {
		if dialect != "" {
			return schematic.FromOpenAPIFileForDialect(src, dialect), nil
		}
		return schematic.FromOpenAPIFile(src), nil
	}
	return schematic.FromSnapshotFile(src), nil
}
