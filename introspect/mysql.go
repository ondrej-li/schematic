package introspect

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/ondrej-li/schematic/snapshot"
)

// NormalizeMySQLDSN converts a mysql:// or mariadb:// URI into the native
// go-sql-driver/mysql DSN format. Native DSNs (e.g. user:pass@tcp(host:3306)/db)
// are returned unchanged.
func NormalizeMySQLDSN(raw string) string {
	s := strings.TrimSpace(raw)
	low := strings.ToLower(s)
	if !strings.HasPrefix(low, "mysql://") && !strings.HasPrefix(low, "mariadb://") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	var b strings.Builder
	if u.User != nil {
		b.WriteString(u.User.Username())
		if pwd, ok := u.User.Password(); ok {
			b.WriteByte(':')
			b.WriteString(pwd)
		}
		b.WriteByte('@')
	}
	host := u.Host
	if host != "" {
		if !strings.Contains(host, ":") {
			host += ":3306"
		}
		fmt.Fprintf(&b, "tcp(%s)", host)
	}
	dbName := strings.TrimPrefix(u.Path, "/")
	b.WriteByte('/')
	b.WriteString(dbName)
	if u.RawQuery != "" {
		b.WriteByte('?')
		b.WriteString(u.RawQuery)
	}
	return b.String()
}

// FromMySQLDSN connects to MySQL/MariaDB via dsn, introspects information_schema,
// and returns a normalized Snapshot.
func FromMySQLDSN(ctx context.Context, dsn string, opts Options) (*snapshot.Snapshot, error) {
	db, err := sql.Open("mysql", NormalizeMySQLDSN(dsn))
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	defer db.Close()
	if err := db.PingContext(ctx); err != nil {
		return nil, fmt.Errorf("connect mysql: %w", err)
	}
	return FromMySQLDB(ctx, db, opts)
}

// FromMySQLDB introspects information_schema over an existing MySQL *sql.DB.
func FromMySQLDB(ctx context.Context, db *sql.DB, opts Options) (*snapshot.Snapshot, error) {
	if opts.ExcludeTables == nil {
		opts.ExcludeTables = DefaultOptions().ExcludeTables
	}

	schema := strings.TrimSpace(opts.Schema)
	if schema == "" {
		var cur sql.NullString
		if err := db.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&cur); err != nil {
			return nil, fmt.Errorf("resolve current mysql database: %w", err)
		}
		if !cur.Valid || cur.String == "" {
			return nil, fmt.Errorf("no default MySQL database selected in DSN (pass --schema or specify database in DSN)")
		}
		schema = cur.String
	}

	snap := &snapshot.Snapshot{
		FormatVersion: snapshot.CurrentFormatVersion,
		Dialect:       snapshot.DialectMySQL,
		Source:        snapshot.SourceMySQL,
		CreatedAt:     time.Now().UTC(),
	}

	tables, err := queryMySQLTables(ctx, db, schema, opts.ExcludeTables)
	if err != nil {
		return nil, err
	}
	snap.Tables = tables

	backfills, err := queryMySQLAppliedBackfills(ctx, db, schema)
	if err != nil {
		return nil, err
	}
	snap.AppliedBackfills = backfills

	snap.Normalize()
	return snap, nil
}

func queryMySQLTables(ctx context.Context, db *sql.DB, schema string, exclude map[string]bool) ([]snapshot.Table, error) {
	const tblSQL = `
		SELECT TABLE_NAME, COALESCE(TABLE_COMMENT, '')
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'
		ORDER BY TABLE_NAME`

	rows, err := db.QueryContext(ctx, tblSQL, schema)
	if err != nil {
		return nil, fmt.Errorf("introspect mysql TABLES: %w", err)
	}
	defer rows.Close()

	tableMap := make(map[string]*snapshot.Table)
	var tableNames []string
	for rows.Next() {
		var name, comment string
		if err := rows.Scan(&name, &comment); err != nil {
			return nil, fmt.Errorf("scan mysql TABLES: %w", err)
		}
		if exclude[name] {
			continue
		}
		tableNames = append(tableNames, name)
		tableMap[name] = &snapshot.Table{
			Name:    name,
			Comment: comment,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(tableNames) == 0 {
		return nil, nil
	}

	// Columns
	const colSQL = `
		SELECT TABLE_NAME, COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_DEFAULT, COALESCE(EXTRA, ''), COALESCE(COLUMN_COMMENT, '')
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME, ORDINAL_POSITION`
	colRows, err := db.QueryContext(ctx, colSQL, schema)
	if err != nil {
		return nil, fmt.Errorf("introspect mysql COLUMNS: %w", err)
	}
	defer colRows.Close()

	for colRows.Next() {
		var (
			tblName, colName, colType, isNull, extra, comment string
			colDef                                            sql.NullString
		)
		if err := colRows.Scan(&tblName, &colName, &colType, &isNull, &colDef, &extra, &comment); err != nil {
			return nil, fmt.Errorf("scan mysql COLUMNS: %w", err)
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		col := snapshot.Column{
			Name:          colName,
			Type:          colType,
			Nullable:      strings.EqualFold(isNull, "YES"),
			Default:       formatMySQLDefault(colDef, colType, extra),
			AutoIncrement: strings.Contains(strings.ToLower(extra), "auto_increment"),
			Comment:       comment,
		}
		tbl.Columns = append(tbl.Columns, col)
	}
	if err := colRows.Err(); err != nil {
		return nil, err
	}

	// PK, UNIQUE, FK constraints
	constraintNamesByTable := make(map[string]map[string]bool)
	const conSQL = `
		SELECT
			tc.TABLE_NAME,
			tc.CONSTRAINT_NAME,
			tc.CONSTRAINT_TYPE,
			kcu.COLUMN_NAME,
			COALESCE(kcu.REFERENCED_TABLE_SCHEMA, ''),
			COALESCE(kcu.REFERENCED_TABLE_NAME, ''),
			COALESCE(kcu.REFERENCED_COLUMN_NAME, ''),
			COALESCE(rc.DELETE_RULE, ''),
			COALESCE(rc.UPDATE_RULE, '')
		FROM information_schema.TABLE_CONSTRAINTS tc
		JOIN information_schema.KEY_COLUMN_USAGE kcu
			ON tc.CONSTRAINT_SCHEMA = kcu.CONSTRAINT_SCHEMA
			AND tc.TABLE_NAME = kcu.TABLE_NAME
			AND tc.CONSTRAINT_NAME = kcu.CONSTRAINT_NAME
		LEFT JOIN information_schema.REFERENTIAL_CONSTRAINTS rc
			ON tc.CONSTRAINT_SCHEMA = rc.CONSTRAINT_SCHEMA
			AND tc.TABLE_NAME = rc.TABLE_NAME
			AND tc.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
		WHERE tc.TABLE_SCHEMA = ?
		  AND tc.CONSTRAINT_TYPE IN ('PRIMARY KEY', 'UNIQUE', 'FOREIGN KEY')
		ORDER BY tc.TABLE_NAME, tc.CONSTRAINT_NAME, kcu.ORDINAL_POSITION`

	conRows, err := db.QueryContext(ctx, conSQL, schema)
	if err != nil {
		return nil, fmt.Errorf("introspect mysql constraints: %w", err)
	}
	defer conRows.Close()

	type conKey struct{ table, name string }
	conBuilders := make(map[conKey]*snapshot.Constraint)
	var conOrder []conKey

	for conRows.Next() {
		var tblName, conName, conType, colName, refSchema, refTable, refCol, delRule, updRule string
		if err := conRows.Scan(&tblName, &conName, &conType, &colName, &refSchema, &refTable, &refCol, &delRule, &updRule); err != nil {
			return nil, fmt.Errorf("scan mysql constraints: %w", err)
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		if constraintNamesByTable[tblName] == nil {
			constraintNamesByTable[tblName] = make(map[string]bool)
		}
		constraintNamesByTable[tblName][conName] = true

		k := conKey{table: tblName, name: conName}
		cb, exists := conBuilders[k]
		if !exists {
			c := &snapshot.Constraint{Name: conName}
			switch conType {
			case "PRIMARY KEY":
				c.Type = snapshot.ConstraintPrimaryKey
			case "UNIQUE":
				c.Type = snapshot.ConstraintUnique
			case "FOREIGN KEY":
				c.Type = snapshot.ConstraintForeignKey
				if refSchema != "" && refSchema != schema {
					c.RefSchema = refSchema
				}
				c.RefTable = refTable
				c.OnDelete = normalizeMySQLFKRule(delRule)
				c.OnUpdate = normalizeMySQLFKRule(updRule)
			}
			conBuilders[k] = c
			conOrder = append(conOrder, k)
			cb = c
		}
		cb.Columns = append(cb.Columns, colName)
		if cb.Type == snapshot.ConstraintForeignKey && refCol != "" {
			cb.RefColumns = append(cb.RefColumns, refCol)
		}
		if cb.Type == snapshot.ConstraintPrimaryKey {
			if col := tbl.FindColumn(colName); col != nil {
				col.PrimaryKey = true
			}
		}
	}
	if err := conRows.Err(); err != nil {
		return nil, err
	}
	for _, k := range conOrder {
		tableMap[k.table].Constraints = append(tableMap[k.table].Constraints, *conBuilders[k])
	}

	// CHECK constraints (MySQL 8.0.16+; gracefully ignore if unsupported)
	const chkSQL = `
		SELECT tc.TABLE_NAME, tc.CONSTRAINT_NAME, cc.CHECK_CLAUSE
		FROM information_schema.TABLE_CONSTRAINTS tc
		JOIN information_schema.CHECK_CONSTRAINTS cc
			ON tc.CONSTRAINT_SCHEMA = cc.CONSTRAINT_SCHEMA
			AND tc.CONSTRAINT_NAME = cc.CONSTRAINT_NAME
		WHERE tc.TABLE_SCHEMA = ? AND tc.CONSTRAINT_TYPE = 'CHECK'
		ORDER BY tc.TABLE_NAME, tc.CONSTRAINT_NAME`
	if chkRows, err := db.QueryContext(ctx, chkSQL, schema); err == nil {
		defer chkRows.Close()
		for chkRows.Next() {
			var tblName, conName, clause string
			if err := chkRows.Scan(&tblName, &conName, &clause); err != nil {
				return nil, fmt.Errorf("scan mysql CHECK_CONSTRAINTS: %w", err)
			}
			if tbl, ok := tableMap[tblName]; ok {
				tbl.Constraints = append(tbl.Constraints, snapshot.Constraint{
					Name:       conName,
					Type:       snapshot.ConstraintCheck,
					Expression: clause,
				})
			}
		}
	}

	// Non-constraint indexes
	const idxSQL = `
		SELECT TABLE_NAME, INDEX_NAME, NON_UNIQUE, COALESCE(INDEX_TYPE, 'BTREE'), COALESCE(COLUMN_NAME, ''), COALESCE(EXPRESSION, '')
		FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX`
	idxRows, err := db.QueryContext(ctx, idxSQL, schema)
	if err != nil {
		// Fallback for MySQL < 8.0 / MariaDB without EXPRESSION column
		const fallbackIdxSQL = `
			SELECT TABLE_NAME, INDEX_NAME, NON_UNIQUE, COALESCE(INDEX_TYPE, 'BTREE'), COALESCE(COLUMN_NAME, ''), ''
			FROM information_schema.STATISTICS
			WHERE TABLE_SCHEMA = ?
			ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX`
		idxRows, err = db.QueryContext(ctx, fallbackIdxSQL, schema)
		if err != nil {
			return nil, fmt.Errorf("introspect mysql STATISTICS: %w", err)
		}
	}
	defer idxRows.Close()

	type idxKey struct{ table, name string }
	idxBuilders := make(map[idxKey]*snapshot.Index)
	var idxOrder []idxKey

	for idxRows.Next() {
		var (
			tblName, idxName, idxType, colName, expr string
			nonUnique                                int
		)
		if err := idxRows.Scan(&tblName, &idxName, &nonUnique, &idxType, &colName, &expr); err != nil {
			return nil, fmt.Errorf("scan mysql STATISTICS: %w", err)
		}
		if _, ok := tableMap[tblName]; !ok {
			continue
		}
		if idxName == "PRIMARY" || constraintNamesByTable[tblName][idxName] {
			continue
		}
		col := colName
		if col == "" {
			col = expr
		}
		if col == "" {
			continue
		}
		k := idxKey{table: tblName, name: idxName}
		ib, exists := idxBuilders[k]
		if !exists {
			ib = &snapshot.Index{
				Name:   idxName,
				Method: strings.ToLower(idxType),
				Unique: nonUnique == 0,
			}
			idxBuilders[k] = ib
			idxOrder = append(idxOrder, k)
		}
		ib.Columns = append(ib.Columns, col)
	}
	if err := idxRows.Err(); err != nil {
		return nil, err
	}
	for _, k := range idxOrder {
		tableMap[k.table].Indexes = append(tableMap[k.table].Indexes, *idxBuilders[k])
	}

	// Triggers
	const trgSQL = `
		SELECT EVENT_OBJECT_TABLE, TRIGGER_NAME, ACTION_TIMING, EVENT_MANIPULATION, ACTION_STATEMENT
		FROM information_schema.TRIGGERS
		WHERE TRIGGER_SCHEMA = ?
		ORDER BY EVENT_OBJECT_TABLE, TRIGGER_NAME`
	if trgRows, err := db.QueryContext(ctx, trgSQL, schema); err == nil {
		defer trgRows.Close()
		for trgRows.Next() {
			var tblName, trgName, timing, event, stmt string
			if err := trgRows.Scan(&tblName, &trgName, &timing, &event, &stmt); err != nil {
				return nil, fmt.Errorf("scan mysql TRIGGERS: %w", err)
			}
			if tbl, ok := tableMap[tblName]; ok {
				tbl.Triggers = append(tbl.Triggers, snapshot.Trigger{
					Name:     trgName,
					Timing:   timing,
					Events:   []string{event},
					ForEach:  "ROW",
					Function: strings.TrimSpace(stmt),
				})
			}
		}
	}

	slices.Sort(tableNames)
	out := make([]snapshot.Table, 0, len(tableNames))
	for _, name := range tableNames {
		out = append(out, *tableMap[name])
	}
	return out, nil
}

func formatMySQLDefault(def sql.NullString, colType, extra string) string {
	if !def.Valid {
		return ""
	}
	val := strings.TrimSpace(def.String)
	if val == "" && isMySQLNumericType(colType) {
		return ""
	}
	if strings.Contains(strings.ToUpper(extra), "DEFAULT_GENERATED") {
		return val
	}
	if strings.EqualFold(val, "CURRENT_TIMESTAMP") || strings.EqualFold(val, "CURRENT_TIMESTAMP()") {
		return "CURRENT_TIMESTAMP"
	}
	if isMySQLNumericType(colType) || isMySQLBoolType(colType) {
		return val
	}
	if strings.HasPrefix(val, "'") && strings.HasSuffix(val, "'") {
		return val
	}
	return "'" + strings.ReplaceAll(val, "'", "''") + "'"
}

func isMySQLNumericType(t string) bool {
	low := strings.ToLower(strings.TrimSpace(t))
	for _, prefix := range []string{"int", "bigint", "smallint", "mediumint", "tinyint", "decimal", "numeric", "float", "double", "bit"} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func isMySQLBoolType(t string) bool {
	low := strings.ToLower(strings.TrimSpace(t))
	return low == "bool" || low == "boolean" || low == "tinyint(1)"
}

func normalizeMySQLFKRule(rule string) string {
	r := strings.ToUpper(strings.TrimSpace(rule))
	if r == "NO ACTION" || r == "RESTRICT" {
		if r == "RESTRICT" {
			return "RESTRICT"
		}
		return ""
	}
	return r
}

func queryMySQLAppliedBackfills(ctx context.Context, db *sql.DB, schema string) ([]string, error) {
	var count int
	err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = ? AND TABLE_NAME = 'schema_backfills'`,
		schema).Scan(&count)
	if err != nil || count == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT id FROM `"+strings.ReplaceAll(schema, "`", "``")+"`.`schema_backfills` ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("introspect mysql schema_backfills: %w", err)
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
