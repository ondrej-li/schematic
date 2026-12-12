package introspect

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/ondrej-li/schematic/snapshot"
	_ "modernc.org/sqlite"
)

// NormalizeSQLiteDSN strips sqlite:// or sqlite3:// prefixes so modernc.org/sqlite
// receives a valid file path, file: URI, or :memory:.
func NormalizeSQLiteDSN(raw string) string {
	s := strings.TrimSpace(raw)
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "sqlite3://") {
		return s[len("sqlite3://"):]
	}
	if strings.HasPrefix(low, "sqlite://") {
		return s[len("sqlite://"):]
	}
	return s
}

// FromSQLiteDSN opens a SQLite database via dsn, introspects sqlite_master and PRAGMAs,
// and returns a normalized Snapshot.
func FromSQLiteDSN(ctx context.Context, dsn string, opts Options) (*snapshot.Snapshot, error) {
	db, err := sql.Open("sqlite", NormalizeSQLiteDSN(dsn))
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("connect sqlite: %w", err)
	}
	return FromSQLiteDB(ctx, db, opts)
}

// FromSQLiteDB introspects a SQLite schema over an existing *sql.DB.
func FromSQLiteDB(ctx context.Context, db *sql.DB, opts Options) (*snapshot.Snapshot, error) {
	if opts.ExcludeTables == nil {
		opts.ExcludeTables = DefaultOptions().ExcludeTables
	}
	schema := strings.TrimSpace(opts.Schema)
	if schema == "" {
		schema = "main"
	}

	snap := &snapshot.Snapshot{
		FormatVersion: snapshot.CurrentFormatVersion,
		Dialect:       snapshot.DialectSQLite,
		Source:        snapshot.SourceSQLite,
		CreatedAt:     time.Now().UTC(),
	}

	tables, err := querySQLiteTables(ctx, db, schema, opts.ExcludeTables)
	if err != nil {
		return nil, err
	}
	snap.Tables = tables

	backfills, err := querySQLiteAppliedBackfills(ctx, db)
	if err != nil {
		return nil, err
	}
	snap.AppliedBackfills = backfills

	snap.Normalize()
	return snap, nil
}

func querySQLiteTables(ctx context.Context, db *sql.DB, schema string, exclude map[string]bool) ([]snapshot.Table, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT name, COALESCE(sql, '')
		FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%'
		ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("introspect sqlite_master tables: %w", err)
	}
	defer rows.Close()

	type rawTbl struct {
		name string
		sql  string
	}
	var rawTables []rawTbl
	for rows.Next() {
		var rt rawTbl
		if err := rows.Scan(&rt.name, &rt.sql); err != nil {
			return nil, fmt.Errorf("scan sqlite_master tables: %w", err)
		}
		if exclude[rt.name] {
			continue
		}
		rawTables = append(rawTables, rt)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	tables := make([]snapshot.Table, 0, len(rawTables))
	for _, rt := range rawTables {
		parsedDDL := parseSQLiteCreateTableDDL(rt.name, rt.sql)

		cols, pkCols, err := querySQLiteColumns(ctx, db, rt.name, parsedDDL)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}

		var constraints []snapshot.Constraint
		if len(pkCols) > 0 {
			pkName := parsedDDL.pkName
			if pkName == "" {
				pkName = fmt.Sprintf("pk_%s", rt.name)
			}
			constraints = append(constraints, snapshot.Constraint{
				Name:    pkName,
				Type:    snapshot.ConstraintPrimaryKey,
				Columns: pkCols,
			})
		}

		fks, err := querySQLiteForeignKeys(ctx, db, rt.name, parsedDDL)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}
		constraints = append(constraints, fks...)

		indexes, uniques, err := querySQLiteIndexes(ctx, db, rt.name, parsedDDL)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}
		constraints = append(constraints, uniques...)
		constraints = append(constraints, parsedDDL.checks...)

		triggers, err := querySQLiteTriggers(ctx, db, rt.name)
		if err != nil {
			return nil, fmt.Errorf("table %s: %w", rt.name, err)
		}

		tables = append(tables, snapshot.Table{
			Name:        rt.name,
			Schema:      schema,
			Columns:     cols,
			Constraints: constraints,
			Indexes:     indexes,
			Triggers:    triggers,
		})
	}
	return tables, nil
}

func querySQLiteColumns(ctx context.Context, db *sql.DB, tableName string, parsed sqliteParsedTableDDL) ([]snapshot.Column, []string, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_xinfo(%s)`, quoteSQLiteIdent(tableName)))
	if err != nil {
		return nil, nil, fmt.Errorf("PRAGMA table_xinfo: %w", err)
	}
	defer rows.Close()

	type pkEntry struct {
		ord  int
		name string
	}
	var pkEntries []pkEntry
	var cols []snapshot.Column

	for rows.Next() {
		var (
			cid     int
			name    string
			colType string
			notNull int
			dflt    sql.NullString
			pk      int
			hidden  int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk, &hidden); err != nil {
			return nil, nil, fmt.Errorf("scan PRAGMA table_xinfo: %w", err)
		}
		if hidden != 0 {
			continue
		}
		c := snapshot.Column{
			Name:          name,
			Type:          colType,
			Nullable:      notNull == 0 && pk == 0,
			PrimaryKey:    pk > 0,
			AutoIncrement: parsed.autoIncCols[strings.ToLower(name)],
		}
		if dflt.Valid {
			c.Default = dflt.String
		}
		if pk > 0 {
			pkEntries = append(pkEntries, pkEntry{ord: pk, name: name})
		}
		cols = append(cols, c)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	sort.Slice(pkEntries, func(i, j int) bool { return pkEntries[i].ord < pkEntries[j].ord })
	pkCols := make([]string, 0, len(pkEntries))
	for _, e := range pkEntries {
		pkCols = append(pkCols, e.name)
	}
	return cols, pkCols, nil
}

func querySQLiteForeignKeys(ctx context.Context, db *sql.DB, tableName string, parsed sqliteParsedTableDDL) ([]snapshot.Constraint, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA foreign_key_list(%s)`, quoteSQLiteIdent(tableName)))
	if err != nil {
		return nil, fmt.Errorf("PRAGMA foreign_key_list: %w", err)
	}
	defer rows.Close()

	type fkPart struct {
		seq      int
		from     string
		to       string
		refTable string
		onUpdate string
		onDelete string
	}
	grouped := make(map[int][]fkPart)
	var ids []int

	for rows.Next() {
		var (
			id, seq                         int
			refTable, from, onUpdate, onDel string
			to                              sql.NullString
			match                           string
		)
		if err := rows.Scan(&id, &seq, &refTable, &from, &to, &onUpdate, &onDel, &match); err != nil {
			return nil, fmt.Errorf("scan PRAGMA foreign_key_list: %w", err)
		}
		if _, exists := grouped[id]; !exists {
			ids = append(ids, id)
		}
		toCol := to.String
		if toCol == "" {
			toCol = from
		}
		grouped[id] = append(grouped[id], fkPart{
			seq:      seq,
			from:     from,
			to:       toCol,
			refTable: refTable,
			onUpdate: onUpdate,
			onDelete: onDel,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	slices.Sort(ids)
	var out []snapshot.Constraint
	for _, id := range ids {
		parts := grouped[id]
		sort.Slice(parts, func(i, j int) bool { return parts[i].seq < parts[j].seq })

		var cols, refCols []string
		for _, p := range parts {
			cols = append(cols, p.from)
			refCols = append(refCols, p.to)
		}
		sig := fkSignature(cols, parts[0].refTable, refCols)
		name := parsed.fkNames[sig]
		if name == "" {
			name = fmt.Sprintf("fk_%s_%s", tableName, strings.Join(cols, "_"))
		}
		onDel := strings.ToUpper(strings.TrimSpace(parts[0].onDelete))
		if onDel == "NO ACTION" {
			onDel = ""
		}
		onUpd := strings.ToUpper(strings.TrimSpace(parts[0].onUpdate))
		if onUpd == "NO ACTION" {
			onUpd = ""
		}
		out = append(out, snapshot.Constraint{
			Name:       name,
			Type:       snapshot.ConstraintForeignKey,
			Columns:    cols,
			RefTable:   parts[0].refTable,
			RefColumns: refCols,
			OnDelete:   onDel,
			OnUpdate:   onUpd,
		})
	}
	return out, nil
}

func querySQLiteIndexes(ctx context.Context, db *sql.DB, tableName string, parsed sqliteParsedTableDDL) ([]snapshot.Index, []snapshot.Constraint, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA index_list(%s)`, quoteSQLiteIdent(tableName)))
	if err != nil {
		return nil, nil, fmt.Errorf("PRAGMA index_list: %w", err)
	}
	defer rows.Close()

	type rawIdx struct {
		name    string
		unique  bool
		origin  string
		partial bool
	}
	var rawIdxs []rawIdx
	for rows.Next() {
		var (
			seq, unique, partial int
			name, origin         string
		)
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			return nil, nil, fmt.Errorf("scan PRAGMA index_list: %w", err)
		}
		rawIdxs = append(rawIdxs, rawIdx{
			name:    name,
			unique:  unique != 0,
			origin:  origin,
			partial: partial != 0,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}

	var indexes []snapshot.Index
	var uniques []snapshot.Constraint

	for _, ri := range rawIdxs {
		if ri.origin == "pk" {
			continue
		}
		cols, err := querySQLiteIndexColumns(ctx, db, ri.name)
		if err != nil {
			return nil, nil, err
		}
		if len(cols) == 0 {
			continue
		}
		if ri.origin == "u" {
			sig := strings.ToLower(strings.Join(cols, ","))
			conName := parsed.uniqueNames[sig]
			if conName == "" {
				conName = fmt.Sprintf("uq_%s_%s", tableName, strings.Join(cols, "_"))
			}
			uniques = append(uniques, snapshot.Constraint{
				Name:    conName,
				Type:    snapshot.ConstraintUnique,
				Columns: cols,
			})
			continue
		}

		whereClause := ""
		if ri.partial {
			var idxSQL sql.NullString
			_ = db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?`, ri.name).Scan(&idxSQL)
			if idxSQL.Valid {
				whereClause = extractSQLiteWhereClause(idxSQL.String)
			}
		}
		indexes = append(indexes, snapshot.Index{
			Name:    ri.name,
			Method:  "btree",
			Columns: cols,
			Unique:  ri.unique,
			Where:   whereClause,
		})
	}

	return indexes, uniques, nil
}

func querySQLiteIndexColumns(ctx context.Context, db *sql.DB, indexName string) ([]string, error) {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(`PRAGMA index_info(%s)`, quoteSQLiteIdent(indexName)))
	if err != nil {
		return nil, fmt.Errorf("PRAGMA index_info(%s): %w", indexName, err)
	}
	defer rows.Close()

	type idxCol struct {
		seq  int
		name string
	}
	var entries []idxCol
	for rows.Next() {
		var (
			seqno, cid int
			name       sql.NullString
		)
		if err := rows.Scan(&seqno, &cid, &name); err != nil {
			return nil, fmt.Errorf("scan PRAGMA index_info: %w", err)
		}
		if name.Valid && name.String != "" {
			entries = append(entries, idxCol{seq: seqno, name: name.String})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].seq < entries[j].seq })
	cols := make([]string, 0, len(entries))
	for _, e := range entries {
		cols = append(cols, e.name)
	}
	return cols, nil
}

var sqliteTriggerRe = regexp.MustCompile(`(?is)CREATE\s+(?:TEMP\s+|TEMPORARY\s+)?TRIGGER\s+(?:IF\s+NOT\s+EXISTS\s+)?\S+\s+(BEFORE|AFTER|INSTEAD\s+OF)\s+(INSERT|UPDATE|DELETE)(?:\s+OF\s+[^\n]+?)?\s+ON\s+\S+(?:\s+FOR\s+EACH\s+ROW)?(?:\s+WHEN\s+(.+?))?\s+(BEGIN\s+.+\s+END)\s*;?\s*$`)

func querySQLiteTriggers(ctx context.Context, db *sql.DB, tableName string) ([]snapshot.Trigger, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT name, COALESCE(sql, '')
		FROM sqlite_master
		WHERE type = 'trigger' AND tbl_name = ?
		ORDER BY name`, tableName)
	if err != nil {
		return nil, fmt.Errorf("introspect sqlite triggers: %w", err)
	}
	defer rows.Close()

	var triggers []snapshot.Trigger
	for rows.Next() {
		var name, def string
		if err := rows.Scan(&name, &def); err != nil {
			return nil, fmt.Errorf("scan sqlite triggers: %w", err)
		}
		triggers = append(triggers, parseSQLiteTriggerDef(name, def))
	}
	return triggers, rows.Err()
}

func parseSQLiteTriggerDef(name, def string) snapshot.Trigger {
	tr := snapshot.Trigger{
		Name:    name,
		ForEach: "ROW",
	}
	m := sqliteTriggerRe.FindStringSubmatch(strings.TrimSpace(def))
	if len(m) == 5 {
		tr.Timing = strings.ToUpper(snapshot.NormalizeWhitespace(m[1]))
		tr.Events = []string{strings.ToUpper(strings.TrimSpace(m[2]))}
		tr.When = strings.TrimSpace(m[3])
		tr.Function = strings.TrimSpace(m[4])
	}
	return tr
}

type sqliteParsedTableDDL struct {
	pkName      string
	autoIncCols map[string]bool
	uniqueNames map[string]string // lower(col1,col2) -> constraint name
	fkNames     map[string]string // fkSignature -> constraint name
	checks      []snapshot.Constraint
}

var (
	sqliteAutoIncRe      = regexp.MustCompile(`(?i)^["` + "`" + `]?([a-zA-Z0-9_]+)["` + "`" + `]?\s+INTEGER\b[^,]*\bPRIMARY\s+KEY\s+AUTOINCREMENT\b`)
	sqliteNamedPKRe      = regexp.MustCompile(`(?i)^CONSTRAINT\s+["` + "`" + `]?([^"` + "`" + `\s]+)["` + "`" + `]?\s+PRIMARY\s+KEY\b`)
	sqliteNamedUniqueRe  = regexp.MustCompile(`(?i)^CONSTRAINT\s+["` + "`" + `]?([^"` + "`" + `\s]+)["` + "`" + `]?\s+UNIQUE\s*\(([^)]+)\)`)
	sqliteNamedFKRe      = regexp.MustCompile(`(?i)^CONSTRAINT\s+["` + "`" + `]?([^"` + "`" + `\s]+)["` + "`" + `]?\s+FOREIGN\s+KEY\s*\(([^)]+)\)\s+REFERENCES\s+["` + "`" + `]?([^"` + "`" + `\s(]+)["` + "`" + `]?\s*\(([^)]+)\)`)
	sqliteNamedCheckRe   = regexp.MustCompile(`(?i)^CONSTRAINT\s+["` + "`" + `]?([^"` + "`" + `\s]+)["` + "`" + `]?\s+CHECK\s*\((.+)\)$`)
	sqliteUnnamedCheckRe = regexp.MustCompile(`(?i)^CHECK\s*\((.+)\)$`)
	sqliteInlineCheckRe  = regexp.MustCompile(`(?i)\bCHECK\s*\(`)
	sqliteWhereClauseRe  = regexp.MustCompile(`(?is)\bWHERE\s+(.+)$`)
)

func parseSQLiteCreateTableDDL(tableName, ddl string) sqliteParsedTableDDL {
	res := sqliteParsedTableDDL{
		autoIncCols: make(map[string]bool),
		uniqueNames: make(map[string]string),
		fkNames:     make(map[string]string),
	}
	openIdx := strings.IndexByte(ddl, '(')
	closeIdx := strings.LastIndexByte(ddl, ')')
	if openIdx < 0 || closeIdx <= openIdx {
		return res
	}
	body := ddl[openIdx+1 : closeIdx]
	items := splitTopLevelCSV(body)

	unnamedCheckIdx := 0
	for _, rawItem := range items {
		item := strings.TrimSpace(rawItem)
		if item == "" {
			continue
		}
		if m := sqliteAutoIncRe.FindStringSubmatch(item); len(m) == 2 {
			res.autoIncCols[strings.ToLower(m[1])] = true
		}
		if m := sqliteNamedPKRe.FindStringSubmatch(item); len(m) == 2 {
			res.pkName = m[1]
			continue
		}
		if m := sqliteNamedUniqueRe.FindStringSubmatch(item); len(m) == 3 {
			cols := parseIdentList(m[2])
			res.uniqueNames[strings.ToLower(strings.Join(cols, ","))] = m[1]
			continue
		}
		if m := sqliteNamedFKRe.FindStringSubmatch(item); len(m) == 5 {
			cols := parseIdentList(m[2])
			refCols := parseIdentList(m[4])
			res.fkNames[fkSignature(cols, m[3], refCols)] = m[1]
			continue
		}
		if m := sqliteNamedCheckRe.FindStringSubmatch(item); len(m) == 3 {
			expr := strings.TrimSpace(m[2])
			res.checks = append(res.checks, snapshot.Constraint{
				Name:       m[1],
				Type:       snapshot.ConstraintCheck,
				Expression: expr,
			})
			continue
		}
		if m := sqliteUnnamedCheckRe.FindStringSubmatch(item); len(m) == 2 {
			unnamedCheckIdx++
			expr := strings.TrimSpace(m[1])
			res.checks = append(res.checks, snapshot.Constraint{
				Name:       inferSQLiteCheckName(tableName, expr, unnamedCheckIdx),
				Type:       snapshot.ConstraintCheck,
				Expression: expr,
			})
			continue
		}
		// Inline column CHECK (...) clause
		if loc := sqliteInlineCheckRe.FindStringIndex(item); loc != nil {
			if expr, ok := extractBalancedExpr(item[loc[1]-1:]); ok {
				unnamedCheckIdx++
				res.checks = append(res.checks, snapshot.Constraint{
					Name:       inferSQLiteCheckName(tableName, expr, unnamedCheckIdx),
					Type:       snapshot.ConstraintCheck,
					Expression: expr,
				})
			}
		}
	}
	return res
}

func inferSQLiteCheckName(tableName, expr string, idx int) string {
	norm := snapshot.CanonicalCheckExpr(expr)
	if col, _, ok := strings.Cut(norm, " IN ("); ok {
		col = strings.Trim(strings.TrimSpace(col), `"`+"`")
		if col != "" && !strings.ContainsAny(col, " ()") {
			return fmt.Sprintf("chk_%s_%s_enum", tableName, col)
		}
	}
	return fmt.Sprintf("chk_%s_%d", tableName, idx)
}

func extractBalancedExpr(s string) (string, bool) {
	if !strings.HasPrefix(s, "(") {
		return "", false
	}
	depth := 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote {
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					i++
				} else {
					inQuote = false
				}
			}
			continue
		}
		switch ch {
		case '\'':
			inQuote = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return strings.TrimSpace(s[1:i]), true
			}
		}
	}
	return "", false
}

func extractSQLiteWhereClause(idxSQL string) string {
	m := sqliteWhereClauseRe.FindStringSubmatch(strings.TrimSpace(idxSQL))
	if len(m) == 2 {
		return strings.TrimSpace(strings.TrimSuffix(m[1], ";"))
	}
	return ""
}

func splitTopLevelCSV(s string) []string {
	var parts []string
	var cur strings.Builder
	depth := 0
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inSingle {
			cur.WriteByte(ch)
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					cur.WriteByte(s[i+1])
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if inDouble {
			cur.WriteByte(ch)
			if ch == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					cur.WriteByte(s[i+1])
					i++
				} else {
					inDouble = false
				}
			}
			continue
		}
		switch ch {
		case '\'':
			inSingle = true
			cur.WriteByte(ch)
		case '"':
			inDouble = true
			cur.WriteByte(ch)
		case '(':
			depth++
			cur.WriteByte(ch)
		case ')':
			if depth > 0 {
				depth--
			}
			cur.WriteByte(ch)
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(cur.String()))
				cur.Reset()
				continue
			}
			cur.WriteByte(ch)
		default:
			cur.WriteByte(ch)
		}
	}
	if rem := strings.TrimSpace(cur.String()); rem != "" {
		parts = append(parts, rem)
	}
	return parts
}

func parseIdentList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		id := strings.Trim(strings.TrimSpace(p), `"`+"`[]")
		if id != "" {
			out = append(out, id)
		}
	}
	return out
}

func fkSignature(cols []string, refTable string, refCols []string) string {
	return strings.ToLower(strings.Join(cols, ",") + "->" + strings.Trim(refTable, `"`+"`") + "(" + strings.Join(refCols, ",") + ")")
}

func quoteSQLiteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func querySQLiteAppliedBackfills(ctx context.Context, db *sql.DB) ([]string, error) {
	var count int
	err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_backfills'`).Scan(&count)
	if err != nil || count == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM "schema_backfills" ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("introspect sqlite schema_backfills: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
