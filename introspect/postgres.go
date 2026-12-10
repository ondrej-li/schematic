package introspect

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ondrej-li/schematic/snapshot"
)

// Options configures PostgreSQL pg_catalog introspection.
type Options struct {
	Schema        string
	ExcludeTables map[string]bool
}

// DefaultOptions returns introspection defaults for the public schema,
// excluding PostGIS system tables and schematic metadata tables.
func DefaultOptions() Options {
	return Options{
		Schema: "public",
		ExcludeTables: map[string]bool{
			"spatial_ref_sys":   true,
			"schema_releases":   true,
			"schema_backfills":  true,
			"data_sync_history": true,
		},
	}
}

// Queryer abstracts pgx.Conn / pgx.Tx for testability.
type Queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// FromDSN connects to PostgreSQL via dsn, introspects pg_catalog, and returns a normalized Snapshot.
func FromDSN(ctx context.Context, dsn string, opts Options) (*snapshot.Snapshot, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	defer conn.Close(ctx)
	return FromConn(ctx, conn, opts)
}

// FromConn introspects pg_catalog over an existing pgx connection or transaction.
func FromConn(ctx context.Context, q Queryer, opts Options) (*snapshot.Snapshot, error) {
	if opts.Schema == "" {
		opts.Schema = "public"
	}
	if opts.ExcludeTables == nil {
		opts.ExcludeTables = DefaultOptions().ExcludeTables
	}

	snap := &snapshot.Snapshot{
		FormatVersion: snapshot.CurrentFormatVersion,
		Source:        snapshot.SourcePostgres,
		CreatedAt:     time.Now().UTC(),
	}

	exts, err := queryExtensions(ctx, q)
	if err != nil {
		return nil, err
	}
	snap.Extensions = exts

	fns, err := queryFunctions(ctx, q, opts.Schema)
	if err != nil {
		return nil, err
	}
	snap.Functions = fns

	tables, err := queryTables(ctx, q, opts)
	if err != nil {
		return nil, err
	}
	snap.Tables = tables

	backfills, err := queryAppliedBackfills(ctx, q)
	if err != nil {
		return nil, err
	}
	snap.AppliedBackfills = backfills

	snap.Normalize()
	return snap, nil
}

func queryExtensions(ctx context.Context, q Queryer) ([]snapshot.Extension, error) {
	const sql = `
		SELECT e.extname, n.nspname
		FROM pg_extension e
		JOIN pg_namespace n ON n.oid = e.extnamespace
		WHERE e.extname <> 'plpgsql'
		ORDER BY e.extname`

	rows, err := q.Query(ctx, sql)
	if err != nil {
		return nil, fmt.Errorf("introspect pg_extension: %w", err)
	}
	defer rows.Close()

	var out []snapshot.Extension
	for rows.Next() {
		var ext snapshot.Extension
		if err := rows.Scan(&ext.Name, &ext.Schema); err != nil {
			return nil, fmt.Errorf("scan pg_extension: %w", err)
		}
		out = append(out, ext)
	}
	return out, rows.Err()
}

func queryFunctions(ctx context.Context, q Queryer, schema string) ([]snapshot.Function, error) {
	const sql = `
		SELECT
			p.proname,
			n.nspname,
			pg_get_function_identity_arguments(p.oid),
			pg_get_function_result(p.oid),
			l.lanname,
			CASE p.provolatile WHEN 'i' THEN 'IMMUTABLE' WHEN 's' THEN 'STABLE' ELSE 'VOLATILE' END,
			p.prosrc,
			pg_get_functiondef(p.oid)
		FROM pg_proc p
		JOIN pg_namespace n ON n.oid = p.pronamespace
		JOIN pg_language l ON l.oid = p.prolang
		WHERE n.nspname = $1
		  AND p.prokind = 'f'
		  AND NOT EXISTS (
			  SELECT 1 FROM pg_depend d
			  WHERE d.objid = p.oid AND d.deptype = 'e'
		  )
		ORDER BY p.proname`

	rows, err := q.Query(ctx, sql, schema)
	if err != nil {
		return nil, fmt.Errorf("introspect pg_proc: %w", err)
	}
	defer rows.Close()

	var out []snapshot.Function
	for rows.Next() {
		var fn snapshot.Function
		if err := rows.Scan(
			&fn.Name, &fn.Schema, &fn.Args, &fn.Returns,
			&fn.Language, &fn.Volatility, &fn.Body, &fn.Definition,
		); err != nil {
			return nil, fmt.Errorf("scan pg_proc: %w", err)
		}
		out = append(out, fn)
	}
	return out, rows.Err()
}

func queryTables(ctx context.Context, q Queryer, opts Options) ([]snapshot.Table, error) {
	const tableSQL = `
		SELECT c.oid, c.relname, n.nspname, COALESCE(obj_description(c.oid, 'pg_class'), '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = $1
		  AND c.relkind IN ('r', 'p')
		ORDER BY c.relname`

	rows, err := q.Query(ctx, tableSQL, opts.Schema)
	if err != nil {
		return nil, fmt.Errorf("introspect pg_class: %w", err)
	}

	type rawTable struct {
		oid     uint32
		name    string
		schema  string
		comment string
	}
	var rawTables []rawTable
	for rows.Next() {
		var rt rawTable
		if err := rows.Scan(&rt.oid, &rt.name, &rt.schema, &rt.comment); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan pg_class: %w", err)
		}
		if opts.ExcludeTables[rt.name] {
			continue
		}
		rawTables = append(rawTables, rt)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	tables := make([]snapshot.Table, 0, len(rawTables))
	for _, rt := range rawTables {
		cols, err := queryColumns(ctx, q, rt.oid)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}
		constraints, pkCols, err := queryConstraints(ctx, q, rt.oid)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}
		for i := range cols {
			if pkCols[cols[i].Name] {
				cols[i].PrimaryKey = true
			}
		}
		indexes, err := queryIndexes(ctx, q, rt.oid)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}
		triggers, err := queryTriggers(ctx, q, rt.oid)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}

		tables = append(tables, snapshot.Table{
			Name:        rt.name,
			Schema:      rt.schema,
			Comment:     rt.comment,
			Columns:     cols,
			Constraints: constraints,
			Indexes:     indexes,
			Triggers:    triggers,
		})
	}
	return tables, nil
}

func queryColumns(ctx context.Context, q Queryer, tableOID uint32) ([]snapshot.Column, error) {
	const sql = `
		SELECT
			a.attname,
			format_type(a.atttypid, a.atttypmod),
			NOT a.attnotnull,
			COALESCE(pg_get_expr(ad.adbin, ad.adrelid), ''),
			COALESCE(col_description(a.attrelid, a.attnum), '')
		FROM pg_attribute a
		LEFT JOIN pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
		WHERE a.attrelid = $1
		  AND a.attnum > 0
		  AND NOT a.attisdropped
		ORDER BY a.attnum`

	rows, err := q.Query(ctx, sql, tableOID)
	if err != nil {
		return nil, fmt.Errorf("introspect pg_attribute: %w", err)
	}
	defer rows.Close()

	var cols []snapshot.Column
	for rows.Next() {
		var c snapshot.Column
		if err := rows.Scan(&c.Name, &c.Type, &c.Nullable, &c.Default, &c.Comment); err != nil {
			return nil, fmt.Errorf("scan pg_attribute: %w", err)
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

func queryConstraints(ctx context.Context, q Queryer, tableOID uint32) ([]snapshot.Constraint, map[string]bool, error) {
	const sql = `
		SELECT
			con.conname,
			con.contype::text,
			COALESCE(ARRAY(
				SELECT a.attname
				FROM unnest(con.conkey) WITH ORDINALITY AS u(attnum, ord)
				JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = u.attnum
				ORDER BY u.ord
			), '{}'),
			COALESCE(refc.relname, ''),
			COALESCE(ARRAY(
				SELECT a.attname
				FROM unnest(con.confkey) WITH ORDINALITY AS u(attnum, ord)
				JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = u.attnum
				ORDER BY u.ord
			), '{}'),
			con.confdeltype::text,
			con.confupdtype::text,
			pg_get_constraintdef(con.oid),
			NOT con.convalidated
		FROM pg_constraint con
		LEFT JOIN pg_class refc ON refc.oid = con.confrelid
		WHERE con.conrelid = $1
		  AND con.contype IN ('p', 'u', 'f', 'c')
		ORDER BY con.conname`

	rows, err := q.Query(ctx, sql, tableOID)
	if err != nil {
		return nil, nil, fmt.Errorf("introspect pg_constraint: %w", err)
	}
	defer rows.Close()

	var out []snapshot.Constraint
	pkCols := make(map[string]bool)

	for rows.Next() {
		var (
			name, contype, refTable, delType, updType, def string
			cols, refCols                                  []string
			notValid                                       bool
		)
		if err := rows.Scan(&name, &contype, &cols, &refTable, &refCols, &delType, &updType, &def, &notValid); err != nil {
			return nil, nil, fmt.Errorf("scan pg_constraint: %w", err)
		}

		c := snapshot.Constraint{
			Name:     name,
			Columns:  cols,
			NotValid: notValid,
		}
		switch contype {
		case "p":
			c.Type = snapshot.ConstraintPrimaryKey
			for _, col := range cols {
				pkCols[col] = true
			}
		case "u":
			c.Type = snapshot.ConstraintUnique
		case "f":
			c.Type = snapshot.ConstraintForeignKey
			c.RefTable = refTable
			c.RefColumns = refCols
			c.OnDelete = decodeFKAction(delType)
			c.OnUpdate = decodeFKAction(updType)
		case "c":
			c.Type = snapshot.ConstraintCheck
			c.Expression = extractCheckExpr(def)
		}
		out = append(out, c)
	}
	return out, pkCols, rows.Err()
}

func queryIndexes(ctx context.Context, q Queryer, tableOID uint32) ([]snapshot.Index, error) {
	const sql = `
		SELECT
			ic.relname,
			am.amname,
			i.indisunique,
			NOT i.indisvalid,
			COALESCE(pg_get_expr(i.indpred, i.indrelid), ''),
			COALESCE(ARRAY(
				SELECT pg_get_indexdef(i.indexrelid, k, true)
				FROM generate_series(1, i.indnkeyatts) AS k
			), '{}')
		FROM pg_index i
		JOIN pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_am am ON am.oid = ic.relam
		WHERE i.indrelid = $1
		  AND NOT i.indisprimary
		  AND NOT EXISTS (
			  SELECT 1 FROM pg_constraint con
			  WHERE con.conindid = i.indexrelid
		  )
		ORDER BY ic.relname`

	rows, err := q.Query(ctx, sql, tableOID)
	if err != nil {
		return nil, fmt.Errorf("introspect pg_index: %w", err)
	}
	defer rows.Close()

	var out []snapshot.Index
	for rows.Next() {
		var idx snapshot.Index
		if err := rows.Scan(&idx.Name, &idx.Method, &idx.Unique, &idx.Invalid, &idx.Where, &idx.Columns); err != nil {
			return nil, fmt.Errorf("scan pg_index: %w", err)
		}
		idx.Concurrently = true
		out = append(out, idx)
	}
	return out, rows.Err()
}

var triggerDefRe = regexp.MustCompile(`(?i)CREATE TRIGGER \S+ (BEFORE|AFTER|INSTEAD OF) (.+?) ON \S+ FOR EACH (ROW|STATEMENT)(?: WHEN \((.+?)\))? EXECUTE (?:FUNCTION|PROCEDURE) (.+)$`)

func queryTriggers(ctx context.Context, q Queryer, tableOID uint32) ([]snapshot.Trigger, error) {
	const sql = `
		SELECT t.tgname, pg_get_triggerdef(t.oid)
		FROM pg_trigger t
		WHERE t.tgrelid = $1
		  AND NOT t.tgisinternal
		ORDER BY t.tgname`

	rows, err := q.Query(ctx, sql, tableOID)
	if err != nil {
		return nil, fmt.Errorf("introspect pg_trigger: %w", err)
	}
	defer rows.Close()

	var out []snapshot.Trigger
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			return nil, fmt.Errorf("scan pg_trigger: %w", err)
		}
		tr := ParseTriggerDef(name, def)
		out = append(out, tr)
	}
	return out, rows.Err()
}

// ParseTriggerDef extracts structured Trigger metadata from pg_get_triggerdef output.
func ParseTriggerDef(name, def string) snapshot.Trigger {
	tr := snapshot.Trigger{Name: name}
	m := triggerDefRe.FindStringSubmatch(strings.TrimSpace(def))
	if len(m) == 6 {
		tr.Timing = strings.ToUpper(strings.TrimSpace(m[1]))
		rawEvents := strings.SplitSeq(m[2], " OR ")
		for ev := range rawEvents {
			tr.Events = append(tr.Events, strings.ToUpper(strings.TrimSpace(ev)))
		}
		tr.ForEach = strings.ToUpper(strings.TrimSpace(m[3]))
		tr.When = strings.TrimSpace(m[4])
		tr.Function = strings.TrimSpace(m[5])
	}
	return tr
}

func queryAppliedBackfills(ctx context.Context, q Queryer) ([]string, error) {
	const checkSQL = `
		SELECT EXISTS (
			SELECT 1 FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'public' AND c.relname = 'schema_backfills'
		)`
	rows, err := q.Query(ctx, checkSQL)
	if err != nil {
		return nil, nil // non-fatal if mock or restricted catalog
	}
	var exists bool
	if rows.Next() {
		_ = rows.Scan(&exists)
	}
	rows.Close()
	if !exists {
		return nil, nil
	}

	bRows, err := q.Query(ctx, `SELECT id FROM schema_backfills ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("introspect schema_backfills: %w", err)
	}
	defer bRows.Close()

	var ids []string
	for bRows.Next() {
		var id string
		if err := bRows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan schema_backfills: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, bRows.Err()
}

func decodeFKAction(code string) string {
	switch code {
	case "c":
		return "CASCADE"
	case "n":
		return "SET NULL"
	case "d":
		return "SET DEFAULT"
	case "r":
		return "RESTRICT"
	default:
		return ""
	}
}

func extractCheckExpr(def string) string {
	s := strings.TrimSpace(def)
	s = strings.TrimPrefix(s, "CHECK ")
	s = strings.TrimSuffix(s, " NOT VALID")
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}
