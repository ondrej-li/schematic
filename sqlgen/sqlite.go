package sqlgen

import (
	"fmt"
	"strings"

	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/snapshot"
)

func renderSQLiteOp(op diff.Operation) Statement {
	stmt := Statement{
		Phase:       op.Phase,
		Summary:     op.Summary,
		Destructive: op.Destructive,
	}

	switch op.Kind {
	case diff.OpCreateTable:
		stmt.SQL = renderSQLiteCreateTable(*op.TableDef)

	case diff.OpDropTable:
		stmt.SQL = fmt.Sprintf("DROP TABLE IF EXISTS %s;", quoteIdent(op.Table))

	case diff.OpRebuildTable:
		subs := renderSQLiteRebuildTable(*op.TableDef, op.ColumnMap)
		stmt.RequiresFKOff = true
		stmt.SubStatements = subs
		stmt.SQL = strings.Join(subs, "\n")

	case diff.OpRenameColumn:
		stmt.SQL = fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;",
			quoteIdent(op.Table), quoteIdent(op.OldName), quoteIdent(op.NewName))

	case diff.OpAlterTableBundle:
		// SQLite supports only one action per ALTER TABLE statement.
		var subs []string
		for _, act := range op.Actions {
			if act.Kind == "add_column" && act.Column != nil {
				subs = append(subs, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;",
					quoteIdent(op.Table), renderSQLiteColumnDef(*act.Column, false)))
			}
		}
		stmt.SubStatements = subs
		stmt.SQL = strings.Join(subs, "\n")

	case diff.OpDropColumn:
		stmt.SQL = fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", quoteIdent(op.Table), quoteIdent(op.ColumnName))

	case diff.OpCreateIndex:
		stmt.SQL = renderSQLiteCreateIndex(op.Table, *op.Index)

	case diff.OpDropIndex:
		stmt.SQL = fmt.Sprintf("DROP INDEX IF EXISTS %s;", quoteIdent(op.Index.Name))

	case diff.OpCreateTrigger:
		stmt.SQL = renderSQLiteCreateTrigger(op.Table, *op.Trigger)

	case diff.OpDropTrigger:
		stmt.SQL = fmt.Sprintf("DROP TRIGGER IF EXISTS %s;", quoteIdent(op.Trigger.Name))

	case diff.OpBackfill:
		stmt.BackfillID = op.Backfill.ID
		stmt.SQL = strings.TrimSpace(op.Backfill.SQL)
	}

	return stmt
}

func renderSQLiteCreateTable(t snapshot.Table) string {
	return renderSQLiteCreateTableNamed(t, t.Name)
}

func renderSQLiteCreateTableNamed(t snapshot.Table, tableName string) string {
	// SQLite requires AUTOINCREMENT to be declared inline on an INTEGER PRIMARY KEY column.
	inlineAutoIncPKCol := ""
	var pkConstraintCols []string
	for _, con := range t.Constraints {
		if con.Type == snapshot.ConstraintPrimaryKey {
			pkConstraintCols = con.Columns
			break
		}
	}
	if len(pkConstraintCols) == 1 {
		if c := t.FindColumn(pkConstraintCols[0]); c != nil && c.AutoIncrement && strings.EqualFold(c.Type, "integer") {
			inlineAutoIncPKCol = c.Name
		}
	}

	lines := make([]string, 0, len(t.Columns)+len(t.Constraints))
	for _, c := range t.Columns {
		lines = append(lines, "    "+renderSQLiteColumnDef(c, c.Name == inlineAutoIncPKCol))
	}
	for _, con := range t.Constraints {
		if con.Type == snapshot.ConstraintPrimaryKey && inlineAutoIncPKCol != "" {
			continue
		}
		lines = append(lines, "    "+renderSQLiteConstraint(con))
	}
	return fmt.Sprintf("CREATE TABLE %s (\n%s\n);", quoteIdent(tableName), strings.Join(lines, ",\n"))
}

func renderSQLiteColumnDef(c snapshot.Column, inlineAutoIncPK bool) string {
	var parts []string
	colType := c.Type
	if inlineAutoIncPK {
		colType = "INTEGER"
	}
	parts = append(parts, quoteIdent(c.Name), colType)
	if inlineAutoIncPK {
		parts = append(parts, "PRIMARY KEY AUTOINCREMENT")
	}
	if !c.Nullable && !inlineAutoIncPK {
		parts = append(parts, "NOT NULL")
	}
	if c.Default != "" {
		parts = append(parts, "DEFAULT "+c.Default)
	}
	return strings.Join(parts, " ")
}

func renderSQLiteConstraint(c snapshot.Constraint) string {
	var b strings.Builder
	if c.Name != "" {
		fmt.Fprintf(&b, "CONSTRAINT %s ", quoteIdent(c.Name))
	}
	switch c.Type {
	case snapshot.ConstraintPrimaryKey:
		fmt.Fprintf(&b, "PRIMARY KEY (%s)", joinIdents(c.Columns))
	case snapshot.ConstraintUnique:
		fmt.Fprintf(&b, "UNIQUE (%s)", joinIdents(c.Columns))
	case snapshot.ConstraintForeignKey:
		fmt.Fprintf(&b, "FOREIGN KEY (%s) REFERENCES %s (%s)",
			joinIdents(c.Columns), quoteIdent(c.RefTable), joinIdents(c.RefColumns))
		if c.OnDelete != "" {
			fmt.Fprintf(&b, " ON DELETE %s", c.OnDelete)
		}
		if c.OnUpdate != "" {
			fmt.Fprintf(&b, " ON UPDATE %s", c.OnUpdate)
		}
	case snapshot.ConstraintCheck:
		fmt.Fprintf(&b, "CHECK (%s)", c.Expression)
	}
	return b.String()
}

func renderSQLiteRebuildTable(target snapshot.Table, colMap map[string]string) []string {
	tmpName := "_schematic_new_" + target.Name
	var stmts []string

	// 1. Create replacement table with new schema.
	stmts = append(stmts, renderSQLiteCreateTableNamed(target, tmpName))

	// 2. Copy data for surviving & renamed columns.
	var dstCols, srcCols []string
	for _, col := range target.Columns {
		if oldName, ok := colMap[col.Name]; ok && oldName != "" {
			dstCols = append(dstCols, quoteIdent(col.Name))
			srcCols = append(srcCols, quoteIdent(oldName))
		}
	}
	if len(dstCols) > 0 {
		stmts = append(stmts, fmt.Sprintf("INSERT INTO %s (%s) SELECT %s FROM %s;",
			quoteIdent(tmpName), strings.Join(dstCols, ", "), strings.Join(srcCols, ", "), quoteIdent(target.Name)))
	}

	// 3. Drop old table & rename replacement table into place.
	stmts = append(stmts, fmt.Sprintf("DROP TABLE %s;", quoteIdent(target.Name)))
	stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s RENAME TO %s;", quoteIdent(tmpName), quoteIdent(target.Name)))

	// 4. Recreate indexes & triggers on the rebuilt table.
	for _, idx := range target.Indexes {
		stmts = append(stmts, renderSQLiteCreateIndex(target.Name, idx))
	}
	for _, tr := range target.Triggers {
		stmts = append(stmts, renderSQLiteCreateTrigger(target.Name, tr))
	}

	return stmts
}

func renderSQLiteCreateIndex(table string, idx snapshot.Index) string {
	var b strings.Builder
	b.WriteString("CREATE ")
	if idx.Unique {
		b.WriteString("UNIQUE ")
	}
	fmt.Fprintf(&b, "INDEX IF NOT EXISTS %s ON %s", quoteIdent(idx.Name), quoteIdent(table))
	cols := make([]string, len(idx.Columns))
	for i, col := range idx.Columns {
		if isSimpleIdent(col) {
			cols[i] = quoteIdent(col)
		} else {
			cols[i] = col
		}
	}
	fmt.Fprintf(&b, " (%s)", strings.Join(cols, ", "))
	if idx.Where != "" {
		fmt.Fprintf(&b, " WHERE (%s)", idx.Where)
	}
	b.WriteString(";")
	return b.String()
}

func renderSQLiteCreateTrigger(table string, tr snapshot.Trigger) string {
	event := "UPDATE"
	if len(tr.Events) > 0 {
		event = tr.Events[0]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE TRIGGER %s\n    %s %s ON %s\n    FOR EACH ROW",
		quoteIdent(tr.Name), tr.Timing, event, quoteIdent(table))
	if tr.When != "" {
		fmt.Fprintf(&b, "\n    WHEN %s", tr.When)
	}
	body := strings.TrimSpace(tr.Function)
	if !strings.HasPrefix(strings.ToUpper(body), "BEGIN") {
		if !strings.HasSuffix(body, ";") {
			body += ";"
		}
		body = "BEGIN\n        " + body + "\n    END"
	}
	fmt.Fprintf(&b, "\n    %s;", body)
	return b.String()
}
