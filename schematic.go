package schematic

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/introspect"
	"github.com/ondrej-li/schematic/runner"
	"github.com/ondrej-li/schematic/snapshot"
	"github.com/ondrej-li/schematic/sqlgen"
)

// Options configures introspection and live-safe migration execution.
type Options struct {
	// Schema is the PostgreSQL schema to introspect (default: "public").
	Schema string
	// ExcludeTables overrides the default set of ignored system/metadata tables.
	// If nil, introspect.DefaultOptions().ExcludeTables is used.
	ExcludeTables map[string]bool
	// DryRun computes the diff and SQL script without mutating PostgreSQL.
	DryRun bool
	// AllowDestructive permits destructive drops and incompatible type changes.
	AllowDestructive bool
	// Strict fails immediately if destructive operations are present without AllowDestructive.
	Strict bool
	// DefaultLockTimeout sets SET LOCAL lock_timeout for Phase A DDL (default: 2s).
	DefaultLockTimeout time.Duration
	// MaxLockRetries controls bounded retries on PostgreSQL lock_timeout (default: 5).
	MaxLockRetries int
	// LockRetryBaseDelay sets the exponential backoff base delay (default: 250ms).
	LockRetryBaseDelay time.Duration
	// AdvisoryLockKey identifies the session-level pg_advisory_lock (default: "schematic_lock").
	AdvisoryLockKey string
	// Logger receives structured progress logs (default: slog.Default()).
	Logger *slog.Logger
}

func (o Options) introspectOptions() introspect.Options {
	return mergeIntrospectOptions(introspect.Options{
		Schema:        o.Schema,
		ExcludeTables: o.ExcludeTables,
	})
}

func (o Options) runnerOptions() runner.Options {
	return runner.Options{
		DryRun:             o.DryRun,
		AllowDestructive:   o.AllowDestructive,
		Strict:             o.Strict,
		DefaultLockTimeout: o.DefaultLockTimeout,
		MaxLockRetries:     o.MaxLockRetries,
		LockRetryBaseDelay: o.LockRetryBaseDelay,
		AdvisoryLockKey:    o.AdvisoryLockKey,
		Logger:             o.Logger,
	}
}

// SyncResult reports both the computed migration Plan and execution Result.
type SyncResult struct {
	Plan       *diff.Plan     `json:"plan"`
	Apply      *runner.Result `json:"apply"`
	FromDigest string         `json:"from_digest"`
	ToDigest   string         `json:"to_digest"`
}

// VerifyResult summarizes drift detection between a live database and a target Source.
type VerifyResult struct {
	InSync       bool       `json:"in_sync"`
	LiveDigest   string     `json:"live_digest"`
	TargetDigest string     `json:"target_digest"`
	Plan         *diff.Plan `json:"plan"`
}

// ReleaseRequest configures programmatic release snapshot generation.
type ReleaseRequest struct {
	Version    string
	Target     Source
	Dir        string
	AllowEmpty bool
}

// ReleaseResult describes the generated release snapshot and SQL diff files.
type ReleaseResult struct {
	Version      string
	Parent       string
	SnapshotPath string
	DiffPath     string
	Digest       string
	Plan         *diff.Plan
}

// BuildSnapshot loads and normalizes a Snapshot from src.
func BuildSnapshot(ctx context.Context, src Source) (*snapshot.Snapshot, error) {
	if src == nil {
		return nil, errors.New("schema source is nil")
	}
	return src.Load(ctx)
}

// Diff loads from and to sources and computes a deterministic migration Plan.
func Diff(ctx context.Context, from, to Source) (*diff.Plan, error) {
	if from == nil {
		return nil, errors.New("from source is nil")
	}
	if to == nil {
		return nil, errors.New("to source is nil")
	}
	fromSnap, err := from.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load baseline schema: %w", err)
	}
	toSnap, err := to.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load target schema: %w", err)
	}
	return diff.Compare(fromSnap, toSnap), nil
}

// RenderSQL renders plan as a human-readable, three-phase PostgreSQL SQL script.
func RenderSQL(plan *diff.Plan) string {
	return sqlgen.Render(plan).RenderSQL()
}

// RenderText renders plan as a concise, human-readable operation summary.
func RenderText(plan *diff.Plan) string {
	if plan == nil || plan.IsEmpty() {
		return "No schema changes detected.\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Operations: %d (destructive: %d)\n", len(plan.Operations), len(plan.DestructiveOps()))
	for i, op := range plan.Operations {
		tag := ""
		if op.Destructive {
			tag = " [DESTRUCTIVE]"
		}
		fmt.Fprintf(&b, "  %2d. [%s] %s%s\n", i+1, op.Phase, op.Summary, tag)
	}
	return b.String()
}

// SyncDSN connects to PostgreSQL via dsn, introspects the live schema, diffs it
// against target, and executes the resulting migration plan safely.
func SyncDSN(ctx context.Context, dsn string, target Source, opts Options) (*SyncResult, error) {
	if dsn == "" {
		return nil, errors.New("postgres DSN is required")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	defer conn.Close(ctx)
	return SyncConn(ctx, conn, target, opts)
}

// SyncPool acquires a dedicated PostgreSQL connection from pool so session-level
// advisory locks remain pinned to one backend session, introspects the live
// schema, diffs it against target, and executes the migration plan safely.
func SyncPool(ctx context.Context, pool *pgxpool.Pool, target Source, opts Options) (*SyncResult, error) {
	if pool == nil {
		return nil, errors.New("pgxpool.Pool is nil")
	}
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire postgres connection from pool: %w", err)
	}
	defer poolConn.Release()
	return SyncConn(ctx, poolConn.Conn(), target, opts)
}

// SyncConn introspects the live schema over conn, diffs it against target, and
// executes the migration plan safely over the same connection.
func SyncConn(ctx context.Context, conn *pgx.Conn, target Source, opts Options) (*SyncResult, error) {
	if conn == nil {
		return nil, errors.New("pgx.Conn is nil")
	}
	if target == nil {
		return nil, errors.New("target schema source is nil")
	}

	liveSnap, err := introspect.FromConn(ctx, conn, opts.introspectOptions())
	if err != nil {
		return nil, fmt.Errorf("introspect live schema: %w", err)
	}
	targetSnap, err := target.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load target schema: %w", err)
	}

	plan := diff.Compare(liveSnap, targetSnap)
	applyRes, err := runner.ApplyToConn(ctx, conn, plan, opts.runnerOptions())
	res := &SyncResult{
		Plan:       plan,
		Apply:      applyRes,
		FromDigest: liveSnap.Digest,
		ToDigest:   targetSnap.Digest,
	}
	if err != nil {
		return res, err
	}
	return res, nil
}

// ApplyPlanDSN connects to PostgreSQL via dsn and executes a pre-computed plan.
func ApplyPlanDSN(ctx context.Context, dsn string, plan *diff.Plan, opts Options) (*runner.Result, error) {
	if opts.DryRun {
		return runner.Apply(ctx, nil, plan, opts.runnerOptions())
	}
	if dsn == "" {
		return nil, errors.New("postgres DSN is required")
	}
	return runner.ApplyToDSN(ctx, dsn, plan, opts.runnerOptions())
}

// ApplyPlanPool acquires a dedicated connection from pool and executes plan safely.
func ApplyPlanPool(ctx context.Context, pool *pgxpool.Pool, plan *diff.Plan, opts Options) (*runner.Result, error) {
	if opts.DryRun {
		return runner.Apply(ctx, nil, plan, opts.runnerOptions())
	}
	if pool == nil {
		return nil, errors.New("pgxpool.Pool is nil")
	}
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire postgres connection from pool: %w", err)
	}
	defer poolConn.Release()
	return runner.ApplyToConn(ctx, poolConn.Conn(), plan, opts.runnerOptions())
}

// ApplyPlanConn executes a pre-computed plan safely over conn.
func ApplyPlanConn(ctx context.Context, conn *pgx.Conn, plan *diff.Plan, opts Options) (*runner.Result, error) {
	if opts.DryRun {
		return runner.Apply(ctx, nil, plan, opts.runnerOptions())
	}
	if conn == nil {
		return nil, errors.New("pgx.Conn is nil")
	}
	return runner.ApplyToConn(ctx, conn, plan, opts.runnerOptions())
}

// VerifyDSN checks whether a live PostgreSQL database matches target with zero drift.
func VerifyDSN(ctx context.Context, dsn string, target Source, opts Options) (*VerifyResult, error) {
	if dsn == "" {
		return nil, errors.New("postgres DSN is required")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	defer conn.Close(ctx)
	return VerifyConn(ctx, conn, target, opts)
}

// VerifyPool checks whether a live PostgreSQL database matches target using pool.
func VerifyPool(ctx context.Context, pool *pgxpool.Pool, target Source, opts Options) (*VerifyResult, error) {
	if pool == nil {
		return nil, errors.New("pgxpool.Pool is nil")
	}
	return VerifyConn(ctx, pool, target, opts)
}

// VerifyConn checks whether a live PostgreSQL database matches target over q.
func VerifyConn(ctx context.Context, q introspect.Queryer, target Source, opts Options) (*VerifyResult, error) {
	if q == nil {
		return nil, errors.New("postgres queryer is nil")
	}
	if target == nil {
		return nil, errors.New("target schema source is nil")
	}

	liveSnap, err := introspect.FromConn(ctx, q, opts.introspectOptions())
	if err != nil {
		return nil, fmt.Errorf("introspect live schema: %w", err)
	}
	targetSnap, err := target.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load target schema: %w", err)
	}

	plan := diff.Compare(liveSnap, targetSnap)
	return &VerifyResult{
		InSync:       plan.IsEmpty(),
		LiveDigest:   liveSnap.Digest,
		TargetDigest: targetSnap.Digest,
		Plan:         plan,
	}, nil
}

// CutRelease creates a new immutable versioned snapshot and SQL diff file inside
// req.Dir, updating manifest.json atomically.
func CutRelease(ctx context.Context, req ReleaseRequest) (*ReleaseResult, error) {
	if strings.TrimSpace(req.Version) == "" {
		return nil, errors.New("release version is required")
	}
	if req.Target == nil {
		return nil, errors.New("target schema source is required")
	}
	if strings.TrimSpace(req.Dir) == "" {
		req.Dir = "schema/snapshots"
	}

	prevSnap, manifest, err := snapshot.LatestSnapshot(req.Dir)
	if err != nil {
		return nil, err
	}
	if manifest.HasRelease(req.Version) {
		return nil, fmt.Errorf("release %q already exists in %s", req.Version, filepath.Join(req.Dir, snapshot.ManifestFilename))
	}

	nextSnap, err := req.Target.Load(ctx)
	if err != nil {
		return nil, err
	}
	nextSnap.Release = req.Version

	plan := diff.Compare(prevSnap, nextSnap)
	if plan.IsEmpty() && !req.AllowEmpty {
		return nil, fmt.Errorf("no schema changes detected since %q (pass AllowEmpty to cut anyway)", manifest.CurrentRelease)
	}

	snapFile := req.Version + ".snapshot.json"
	snapFullPath := filepath.Join(req.Dir, snapFile)
	if err := snapshot.Save(snapFullPath, nextSnap); err != nil {
		return nil, err
	}

	prevLabel := manifest.CurrentRelease
	if prevLabel == "" {
		prevLabel = "initial"
	}
	diffRelPath := filepath.Join("diffs", fmt.Sprintf("%s_to_%s.sql", prevLabel, req.Version))
	diffFullPath := filepath.Join(req.Dir, diffRelPath)
	if err := os.MkdirAll(filepath.Dir(diffFullPath), 0o755); err != nil {
		return nil, err
	}
	sqlText := RenderSQL(plan)
	if err := os.WriteFile(diffFullPath, []byte(sqlText), 0o644); err != nil {
		return nil, err
	}

	manifest.Releases = append(manifest.Releases, snapshot.ReleaseEntry{
		Version:      req.Version,
		SnapshotFile: snapFile,
		DiffFile:     diffRelPath,
		Digest:       nextSnap.Digest,
		Parent:       manifest.CurrentRelease,
		CreatedAt:    time.Now().UTC(),
	})
	manifest.CurrentRelease = req.Version

	if err := snapshot.SaveManifest(req.Dir, manifest); err != nil {
		return nil, err
	}

	return &ReleaseResult{
		Version:      req.Version,
		Parent:       prevLabel,
		SnapshotPath: snapFullPath,
		DiffPath:     diffFullPath,
		Digest:       nextSnap.Digest,
		Plan:         plan,
	}, nil
}
