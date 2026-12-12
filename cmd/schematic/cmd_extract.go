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
	"github.com/ondrej-li/schematic/openapi"
	"github.com/ondrej-li/schematic/snapshot"
)

func runExtract(ctx context.Context, args []string, stdout, stderr io.Writer, logger *slog.Logger) error {
	fs := flag.NewFlagSet("extract", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsn := fs.String("dsn", os.Getenv("DATABASE_URL"), "Database DSN: PostgreSQL, MySQL, or SQLite (default: $DATABASE_URL)")
	dialectFlag := fs.String("dialect", "", "Database dialect override: postgres | mysql | sqlite (auto-detected from DSN)")
	schema := fs.String("schema", "", "Database schema/namespace to introspect (default: dialect standard)")
	format := fs.String("format", "sql", "Output format: sql | openapi | openapi-json | json")
	title := fs.String("title", "", "OpenAPI info.title (used when --format=openapi or openapi-json)")
	apiVersion := fs.String("api-version", "", "OpenAPI info.version (used when --format=openapi or openapi-json)")
	outPath := fs.String("out", "", "Write output to file instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dsn) == "" {
		return errors.New("--dsn or DATABASE_URL is required")
	}

	var dialect snapshot.Dialect
	if strings.TrimSpace(*dialectFlag) != "" {
		parsed, err := snapshot.ParseDialect(*dialectFlag)
		if err != nil {
			return err
		}
		dialect = parsed
	}

	snap, err := schematic.ExtractDSN(ctx, *dsn, schematic.Options{
		Dialect: dialect,
		Schema:  *schema,
		Logger:  logger,
	})
	if err != nil {
		return err
	}

	var output []byte
	switch strings.ToLower(strings.TrimSpace(*format)) {
	case "sql":
		output = []byte(schematic.RenderSchemaSQL(snap, snap.EffectiveDialect()))
	case "openapi", "openapi-yaml", "yaml":
		output, err = schematic.ExportOpenAPIYAML(snap, openapi.ExportOptions{
			Title:   *title,
			Version: *apiVersion,
		})
		if err != nil {
			return err
		}
	case "openapi-json":
		output, err = schematic.ExportOpenAPIJSON(snap, openapi.ExportOptions{
			Title:   *title,
			Version: *apiVersion,
		})
		if err != nil {
			return err
		}
	case "json", "snapshot":
		b, err := json.MarshalIndent(snap, "", "  ")
		if err != nil {
			return err
		}
		output = append(b, '\n')
	default:
		return fmt.Errorf("unsupported --format %q (expected sql, openapi, openapi-json, or json)", *format)
	}

	if *outPath != "" {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(*outPath, output, 0o644); err != nil {
			return err
		}
		logger.Info("schema extracted",
			"path", *outPath,
			"dialect", snap.EffectiveDialect(),
			"format", *format,
			"tables", len(snap.Tables),
			"digest", snap.Digest)
		return nil
	}

	_, err = stdout.Write(output)
	return err
}
