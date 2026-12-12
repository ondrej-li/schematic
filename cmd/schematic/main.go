package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
)

// Build-time metadata injected via -ldflags by GoReleaser or Make.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

func resolveVersion() string {
	if version != "dev" {
		if commit != "none" && date != "unknown" {
			return fmt.Sprintf("%s (commit %s, built %s)", version, commit, date)
		}
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return version
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	logFormat := "text"
	// Extract global --log-format if provided before subcommand.
	for len(args) > 0 && strings.HasPrefix(args[0], "--log-format") {
		if after, ok := strings.CutPrefix(args[0], "--log-format="); ok {
			logFormat = after
			args = args[1:]
		} else if len(args) >= 2 {
			logFormat = args[1]
			args = args[2:]
		} else {
			break
		}
	}

	logger := newLogger(stderr, logFormat)

	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	cmd := args[0]
	rest := args[1:]

	var err error
	switch cmd {
	case "extract":
		err = runExtract(ctx, rest, stdout, stderr, logger)
	case "diff":
		err = runDiff(ctx, rest, stdout, stderr, logger)
	case "sync":
		err = runApply(ctx, "sync", rest, stdout, stderr, logger)
	case "apply":
		err = runApply(ctx, "apply", rest, stdout, stderr, logger)
	case "verify":
		err = runVerify(ctx, rest, stdout, stderr, logger)
	case "snapshot":
		err = runSnapshot(ctx, rest, stdout, stderr, logger)
	case "release":
		err = runRelease(ctx, rest, stdout, stderr, logger)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "schematic %s\n", resolveVersion())
		return 0
	case "help", "--help", "-h":
		printUsage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command: %q\n\n", cmd)
		printUsage(stderr)
		return 2
	}

	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func newLogger(w io.Writer, format string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	if strings.EqualFold(format, "json") {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `schematic — Multi-database (PostgreSQL, MySQL, SQLite) schema extraction, diff & sync tool

Usage:
  schematic [--log-format text|json] <command> [flags]

Commands:
  extract          Extract a live PostgreSQL, MySQL, or SQLite schema as SQL, OpenAPI 3.1, or JSON
  diff             Compare two schemas (empty, live DB, OpenAPI spec, or snapshot) and emit SQL/JSON/text
  sync             Diff live DB against target and apply safely (DRY-RUN BY DEFAULT; pass --execute to apply)
  apply            Alias for sync (DRY-RUN BY DEFAULT; pass --execute to apply)
  verify           Compare a live database schema against a target snapshot or OpenAPI spec
  snapshot build   Compile an OpenAPI 3.1 spec into a canonical snapshot JSON
  snapshot pull    Introspect a live database into a canonical snapshot JSON
  release          Cut a new versioned release snapshot + SQL diff script in a snapshots directory
  version          Print CLI version

Run 'schematic <command> --help' for command-specific flags.
`)
}
