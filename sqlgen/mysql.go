package sqlgen

import (
	"fmt"
	"strings"

	"github.com/ondrej-li/schematic/diff"
	"github.com/ondrej-li/schematic/snapshot"
)

func renderMySQLOp(op diff.Operation) Statement {
	stmt := Statement{
		Phase:       op.Phase,
		Summary:     op.Summary,
		Destructive: op.Destructive,
		LockTimeout: op.LockTimeout,
	}

	switch op.Kind {
	case diff.OpCreateTable:
		stmt.SQL = renderMySQLCreateTable(*op.TableDef)

	case diff.OpDropTable:
		stmt.SQL = fmt.Sprintf("DROP TABLE IF EXISTS %s;", mysqlQualName(op.Schema, op.Table))

	case diff.OpRenameColumn:
		stmt.SQL = fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s;",
			mysqlQualName(op.Schema, op.Table), quoteMySQLIdent(op.OldName), quoteMySQLIdent(op.NewName))

	case diff.OpAlterTableBundle:
		clauses := renderMySQLAlterBundle(op.Actions)
		if len(clauses) > 0 {
			stmt.SQL = fmt.Sprintf("ALTER TABLE %s\n    %s;", mysqlQualName(op.Schema, op.Table), strings.Join(clauses, ",\n    "))
		}

	case diff.OpDropColumn:
		stmt.SQL = fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", mysqlQualName(op.Schema, op.Table), quoteMySQLIdent(op.ColumnName))

	case diff.OpAddConstraint:
		stmt.SQL = fmt.Sprintf("ALTER TABLE %s ADD %s;", mysqlQualName(op.Schema, op.Table), renderMySQLConstraint(*op.Constraint))

	case diff.OpDropConstraint:
		stmt.SQL = renderMySQLDropConstraint(op.Schema, op.Table, *op.Constraint)

	case diff.OpCreateIndex:
		stmt.SQL = renderMySQLCreateIndex(op.Schema, op.Table, *op.Index)

	case diff.OpDropIndex:
		stmt.SQL = fmt.Sprintf("DROP INDEX %s ON %s;", quoteMySQLIdent(op.Index.Name), mysqlQualName(op.Schema, op.Table))

	case diff.OpCreateTrigger:
		stmt.SQL = renderMySQLCreateTrigger(op.Schema, op.Table, *op.Trigger)

	case diff.OpDropTrigger:
		stmt.SQL = fmt.Sprintf("DROP TRIGGER IF EXISTS %s;", mysqlQualName(op.Schema, op.Trigger.Name))

	case diff.OpBackfill:
		stmt.BackfillID = op.Backfill.ID
		stmt.SQL = strings.TrimSpace(op.Backfill.SQL)
	}

	return stmt
}

func renderMySQLCreateTable(t snapshot.Table) string {
	lines := make([]string, 0, len(t.Columns)+len(t.Constraints))
	for _, c := range t.Columns {
		lines = append(lines, "    "+renderMySQLColumnDef(c))
	}
	for _, con := range t.Constraints {
		lines = append(lines, "    "+renderMySQLConstraint(con))
	}
	ddl := fmt.Sprintf("CREATE TABLE %s (\n%s\n)", mysqlQualName(t.Schema, t.Name), strings.Join(lines, ",\n"))
	if t.Comment != "" {
		ddl += fmt.Sprintf(" COMMENT='%s'", strings.ReplaceAll(t.Comment, "'", "''"))
	}
	return ddl + ";"
}

func renderMySQLColumnDef(c snapshot.Column) string {
	var parts []string
	parts = append(parts, quoteMySQLIdent(c.Name), c.Type)
	if !c.Nullable {
		parts = append(parts, "NOT NULL")
	} else {
		parts = append(parts, "NULL")
	}
	if c.AutoIncrement {
		parts = append(parts, "AUTO_INCREMENT")
	}
	if c.Default != "" {
		parts = append(parts, "DEFAULT "+c.Default)
	}
	if c.Comment != "" {
		parts = append(parts, fmt.Sprintf("COMMENT '%s'", strings.ReplaceAll(c.Comment, "'", "''")))
	}
	return strings.Join(parts, " ")
}

func renderMySQLAlterBundle(actions []diff.AlterAction) []string {
	var clauses []string
	modifiedCols := make(map[string]bool)
	for _, act := range actions {
		switch act.Kind {
		case "add_column":
			clauses = append(clauses, "ADD COLUMN "+renderMySQLColumnDef(*act.Column))
		case "alter_type", "set_default", "drop_default", "set_not_null", "drop_not_null":
			// MySQL MODIFY COLUMN applies the full target column definition in one clause.
			if act.Column != nil && !modifiedCols[act.Column.Name] {
				modifiedCols[act.Column.Name] = true
				clauses = append(clauses, "MODIFY COLUMN "+renderMySQLColumnDef(*act.Column))
			}
		}
	}
	return clauses
}

func renderMySQLConstraint(c snapshot.Constraint) string {
	var b strings.Builder
	switch c.Type {
	case snapshot.ConstraintPrimaryKey:
		fmt.Fprintf(&b, "PRIMARY KEY (%s)", joinMySQLIdents(c.Columns))
	case snapshot.ConstraintUnique:
		fmt.Fprintf(&b, "CONSTRAINT %s UNIQUE (%s)", quoteMySQLIdent(c.Name), joinMySQLIdents(c.Columns))
	case snapshot.ConstraintForeignKey:
		ref := quoteMySQLIdent(c.RefTable)
		if c.RefSchema != "" {
			ref = quoteMySQLIdent(c.RefSchema) + "." + ref
		}
		fmt.Fprintf(&b, "CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
			quoteMySQLIdent(c.Name), joinMySQLIdents(c.Columns), ref, joinMySQLIdents(c.RefColumns))
		if c.OnDelete != "" {
			fmt.Fprintf(&b, " ON DELETE %s", c.OnDelete)
		}
		if c.OnUpdate != "" {
			fmt.Fprintf(&b, " ON UPDATE %s", c.OnUpdate)
		}
	case snapshot.ConstraintCheck:
		fmt.Fprintf(&b, "CONSTRAINT %s CHECK (%s)", quoteMySQLIdent(c.Name), c.Expression)
	}
	return b.String()
}

func renderMySQLDropConstraint(schema, table string, c snapshot.Constraint) string {
	tbl := mysqlQualName(schema, table)
	switch c.Type {
	case snapshot.ConstraintPrimaryKey:
		return fmt.Sprintf("ALTER TABLE %s DROP PRIMARY KEY;", tbl)
	case snapshot.ConstraintForeignKey:
		return fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s;", tbl, quoteMySQLIdent(c.Name))
	case snapshot.ConstraintCheck:
		return fmt.Sprintf("ALTER TABLE %s DROP CHECK %s;", tbl, quoteMySQLIdent(c.Name))
	case snapshot.ConstraintUnique:
		return fmt.Sprintf("ALTER TABLE %s DROP INDEX %s;", tbl, quoteMySQLIdent(c.Name))
	default:
		return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", tbl, quoteMySQLIdent(c.Name))
	}
}

func renderMySQLCreateIndex(schema, table string, idx snapshot.Index) string {
	var b strings.Builder
	b.WriteString("CREATE ")
	if idx.Unique {
		b.WriteString("UNIQUE ")
	}
	fmt.Fprintf(&b, "INDEX %s ON %s", quoteMySQLIdent(idx.Name), mysqlQualName(schema, table))
	cols := make([]string, len(idx.Columns))
	for i, col := range idx.Columns {
		if isSimpleIdent(col) {
			cols[i] = quoteMySQLIdent(col)
		} else {
			cols[i] = col
		}
	}
	fmt.Fprintf(&b, " (%s)", strings.Join(cols, ", "))
	if idx.Method != "" && idx.Method != "btree" {
		fmt.Fprintf(&b, " USING %s", strings.ToUpper(idx.Method))
	}
	b.WriteString(";")
	return b.String()
}

func renderMySQLCreateTrigger(schema, table string, tr snapshot.Trigger) string {
	event := "UPDATE"
	if len(tr.Events) > 0 {
		event = tr.Events[0]
	}
	body := strings.TrimSpace(tr.Function)
	if !strings.HasSuffix(body, ";") {
		body += ";"
	}
	return fmt.Sprintf("CREATE TRIGGER %s\n    %s %s ON %s\n    FOR EACH ROW\n    %s",
		quoteMySQLIdent(tr.Name), tr.Timing, event, mysqlQualName(schema, table), body)
}

func mysqlQualName(schema, name string) string {
	if schema == "" {
		return quoteMySQLIdent(name)
	}
	return quoteMySQLIdent(schema) + "." + quoteMySQLIdent(name)
}

func quoteMySQLIdent(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}

func joinMySQLIdents(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = quoteMySQLIdent(c)
	}
	return strings.Join(out, ", ")
}
