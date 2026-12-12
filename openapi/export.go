package openapi

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/ondrej-li/schematic/snapshot"
	"gopkg.in/yaml.v3"
)

// ExportOptions configures exporting a canonical Snapshot as an OpenAPI 3.1 document.
type ExportOptions struct {
	Title   string
	Version string
}

// ExportDocument converts a normalized Snapshot into an OpenAPI 3.1 Document
// populated with schematic x-db-* extensions suitable for lossless round-tripping.
func ExportDocument(snap *snapshot.Snapshot, opts ExportOptions) *Document {
	if snap == nil {
		snap = snapshot.Empty()
	}
	snap.Normalize()

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = "Extracted Database Schema"
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		if snap.Release != "" {
			version = snap.Release
		} else {
			version = "1.0.0"
		}
	}

	dialect := snap.EffectiveDialect()
	defaultSchema := snapshot.DefaultSchemaForDialect(dialect)

	doc := &Document{
		OpenAPI: "3.1.0",
		Info: Info{
			Title:   title,
			Version: version,
		},
		Components: Components{
			Schemas: make(map[string]*Schema, len(snap.Tables)),
		},
	}
	if dialect != "" {
		doc.Dialect = string(dialect)
	}

	for _, ext := range snap.Extensions {
		es := ExtensionSpec{Name: ext.Name}
		if ext.Schema != "" && ext.Schema != defaultSchema {
			es.Schema = ext.Schema
		}
		doc.Extensions = append(doc.Extensions, es)
	}

	for _, fn := range snap.Functions {
		fs := FunctionSpec{
			Name:       fn.Name,
			Args:       fn.Args,
			Returns:    fn.Returns,
			Language:   fn.Language,
			Volatility: fn.Volatility,
			Body:       fn.Body,
		}
		if fn.Body == "" {
			fs.Definition = fn.Definition
		}
		if fn.Schema != "" && fn.Schema != defaultSchema {
			fs.Schema = fn.Schema
		}
		doc.Functions = append(doc.Functions, fs)
	}

	usedNames := make(map[string]bool, len(snap.Tables))
	for _, tbl := range snap.Tables {
		schemaName := toPascalCase(tbl.Name)
		if schemaName == "" {
			schemaName = "Table"
		}
		if usedNames[schemaName] && tbl.Schema != "" {
			schemaName = toPascalCase(tbl.Schema) + schemaName
		}
		base := schemaName
		for n := 2; usedNames[schemaName]; n++ {
			schemaName = fmt.Sprintf("%s%d", base, n)
		}
		usedNames[schemaName] = true

		doc.Components.Schemas[schemaName] = exportTableSchema(tbl, dialect, defaultSchema)
	}

	return doc
}

// ExportYAML renders snap as a formatted OpenAPI 3.1 YAML specification.
func ExportYAML(snap *snapshot.Snapshot, opts ExportOptions) ([]byte, error) {
	doc := ExportDocument(snap, opts)
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("encode openapi yaml: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

// ExportJSON renders snap as a formatted OpenAPI 3.1 JSON specification.
func ExportJSON(snap *snapshot.Snapshot, opts ExportOptions) ([]byte, error) {
	doc := ExportDocument(snap, opts)
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode openapi json: %w", err)
	}
	return append(b, '\n'), nil
}

func exportTableSchema(tbl snapshot.Table, dialect snapshot.Dialect, defaultSchema string) *Schema {
	ts := &TableSpec{Name: tbl.Name}
	if tbl.Schema != "" && tbl.Schema != defaultSchema {
		ts.Schema = tbl.Schema
	}

	s := &Schema{
		Type:        SchemaType{Primary: "object"},
		Description: tbl.Comment,
		DBTable:     ts,
		Properties:  make(map[string]*Schema, len(tbl.Columns)),
	}

	// Categorize constraints into property-level vs table-level so exported OpenAPI
	// is idiomatic while preserving exact constraint names for zero-drift round-trips.
	defaultPKName := fmt.Sprintf("pk_%s", tbl.Name)
	if dialect == snapshot.DialectMySQL {
		defaultPKName = "PRIMARY"
	}

	propEnum := make(map[string][]any)
	propUnique := make(map[string]bool)
	propFK := make(map[string]*ForeignKeySpec)
	inlinePK := false
	var tableConstraints []ConstraintSpec

	for _, c := range tbl.Constraints {
		switch c.Type {
		case snapshot.ConstraintPrimaryKey:
			if c.Name == defaultPKName && len(c.Columns) > 0 {
				inlinePK = true
				continue
			}
			// Custom PK name: preserve exact constraint name at table level.
			tableConstraints = append(tableConstraints, constraintToSpec(c))

		case snapshot.ConstraintUnique:
			if len(c.Columns) == 1 && c.Name == fmt.Sprintf("uq_%s_%s", tbl.Name, c.Columns[0]) {
				propUnique[c.Columns[0]] = true
				continue
			}
			tableConstraints = append(tableConstraints, constraintToSpec(c))

		case snapshot.ConstraintForeignKey:
			if len(c.Columns) == 1 && len(c.RefColumns) == 1 {
				col := c.Columns[0]
				if _, already := propFK[col]; !already {
					fkSpec := &ForeignKeySpec{
						Schema:   c.RefSchema,
						Table:    c.RefTable,
						Column:   c.RefColumns[0],
						OnDelete: c.OnDelete,
						OnUpdate: c.OnUpdate,
						NotValid: c.NotValid,
					}
					if c.Name != fmt.Sprintf("fk_%s_%s", tbl.Name, col) {
						fkSpec.Name = c.Name
					}
					propFK[col] = fkSpec
					continue
				}
			}
			tableConstraints = append(tableConstraints, constraintToSpec(c))

		case snapshot.ConstraintCheck:
			if col, vals, ok := parseEnumCheckExpr(c.Expression); ok && c.Name == fmt.Sprintf("chk_%s_%s_enum", tbl.Name, col) {
				propEnum[col] = vals
				continue
			}
			tableConstraints = append(tableConstraints, constraintToSpec(c))

		default:
			tableConstraints = append(tableConstraints, constraintToSpec(c))
		}
	}

	for _, col := range tbl.Columns {
		oaType, oaFormat, explicitDBType := reverseMapColumnType(col.Type, dialect)
		prop := &Schema{
			Type: SchemaType{
				Primary:  oaType,
				Nullable: col.Nullable,
			},
			Format:          oaFormat,
			Description:     col.Comment,
			DBAutoIncrement: col.AutoIncrement,
		}
		if explicitDBType {
			prop.DBType = col.Type
		}
		if inlinePK && col.PrimaryKey {
			prop.DBPK = true
		}
		if col.Default != "" {
			prop.DBDefault = col.Default
		}
		if vals, ok := propEnum[col.Name]; ok {
			prop.Enum = vals
		}
		if propUnique[col.Name] {
			prop.DBUnique = true
		}
		if fk, ok := propFK[col.Name]; ok {
			prop.DBFK = fk
		}

		s.Properties[col.Name] = prop
		if !col.Nullable {
			s.Required = append(s.Required, col.Name)
		}
	}

	s.DBConstraints = tableConstraints

	for _, idx := range tbl.Indexes {
		is := IndexSpec{
			Name:    idx.Name,
			Columns: idx.Columns,
			Unique:  idx.Unique,
			Where:   idx.Where,
		}
		if idx.Method != "" && idx.Method != "btree" {
			is.Method = idx.Method
		}
		if dialect == snapshot.DialectPostgres && !idx.Concurrently {
			f := false
			is.Migration = &IndexMigrationSpec{Concurrently: &f}
		}
		s.DBIndexes = append(s.DBIndexes, is)
	}

	for _, tr := range tbl.Triggers {
		s.DBTriggers = append(s.DBTriggers, TriggerSpec{
			Name:     tr.Name,
			Timing:   tr.Timing,
			Events:   tr.Events,
			ForEach:  tr.ForEach,
			Function: tr.Function,
			When:     tr.When,
		})
	}

	return s
}

func constraintToSpec(c snapshot.Constraint) ConstraintSpec {
	return ConstraintSpec{
		Name:       c.Name,
		Type:       c.Type,
		Columns:    c.Columns,
		RefSchema:  c.RefSchema,
		RefTable:   c.RefTable,
		RefColumns: c.RefColumns,
		OnDelete:   c.OnDelete,
		OnUpdate:   c.OnUpdate,
		Expression: c.Expression,
		NotValid:   c.NotValid,
	}
}

// reverseMapColumnType maps a canonical SQL column type back to OpenAPI type + format,
// returning explicitDBType=true whenever mapColumnType(type, format, dialect) would not
// reproduce the exact SQL type.
func reverseMapColumnType(sqlType string, dialect snapshot.Dialect) (oaType, oaFormat string, explicitDBType bool) {
	t := strings.ToLower(strings.TrimSpace(sqlType))
	switch dialect {
	case snapshot.DialectMySQL:
		switch t {
		case "text":
			return "string", "", false
		case "char(36)":
			return "string", "uuid", false
		case "datetime":
			return "string", "date-time", false
		case "date":
			return "string", "date", false
		case "blob":
			return "string", "byte", false
		case "int":
			return "integer", "int32", false
		case "bigint":
			return "integer", "int64", false
		case "float":
			return "number", "float", false
		case "double":
			return "number", "double", false
		case "boolean":
			return "boolean", "", false
		case "json":
			return "object", "", false
		}
		return guessOpenAPIType(t), guessOpenAPIFormat(t), true

	case snapshot.DialectSQLite:
		switch t {
		case "text":
			return "string", "", false
		case "blob":
			return "string", "byte", false
		case "integer":
			return "integer", "", false
		case "real":
			return "number", "", false
		case "boolean":
			return "boolean", "", false
		}
		return guessOpenAPIType(t), guessOpenAPIFormat(t), true

	default: // PostgreSQL
		switch t {
		case "text":
			return "string", "", false
		case "uuid":
			return "string", "uuid", false
		case "timestamptz":
			return "string", "date-time", false
		case "date":
			return "string", "date", false
		case "bytea":
			return "string", "byte", false
		case "integer":
			return "integer", "int32", false
		case "bigint":
			return "integer", "int64", false
		case "real":
			return "number", "float", false
		case "double precision":
			return "number", "double", false
		case "boolean":
			return "boolean", "", false
		case "jsonb":
			return "object", "", false
		}
		return guessOpenAPIType(t), guessOpenAPIFormat(t), true
	}
}

func guessOpenAPIType(sqlType string) string {
	switch {
	case strings.Contains(sqlType, "int"):
		return "integer"
	case strings.Contains(sqlType, "numeric"), strings.Contains(sqlType, "decimal"),
		strings.Contains(sqlType, "float"), strings.Contains(sqlType, "double"), strings.Contains(sqlType, "real"):
		return "number"
	case strings.Contains(sqlType, "bool"):
		return "boolean"
	case strings.Contains(sqlType, "json"), strings.HasPrefix(sqlType, "geography"), strings.HasPrefix(sqlType, "geometry"):
		return "object"
	default:
		return "string"
	}
}

func guessOpenAPIFormat(sqlType string) string {
	switch {
	case sqlType == "uuid":
		return "uuid"
	case strings.Contains(sqlType, "timestamp"), strings.Contains(sqlType, "datetime"):
		return "date-time"
	case sqlType == "date":
		return "date"
	case strings.Contains(sqlType, "blob"), strings.Contains(sqlType, "bytea"), strings.Contains(sqlType, "binary"):
		return "byte"
	default:
		return ""
	}
}

func parseEnumCheckExpr(expr string) (string, []any, bool) {
	col, rest, ok := strings.Cut(strings.TrimSpace(expr), " IN (")
	if !ok || !strings.HasSuffix(rest, ")") {
		return "", nil, false
	}
	col = strings.Trim(strings.TrimSpace(col), `"`+"`")
	if col == "" || strings.ContainsAny(col, " ()") {
		return "", nil, false
	}
	inner := strings.TrimSuffix(rest, ")")
	rawItems := splitSQLValues(inner)
	if len(rawItems) == 0 {
		return "", nil, false
	}
	vals := make([]any, 0, len(rawItems))
	for _, item := range rawItems {
		if strings.HasPrefix(item, "'") && strings.HasSuffix(item, "'") && len(item) >= 2 {
			unquoted := strings.ReplaceAll(item[1:len(item)-1], "''", "'")
			vals = append(vals, unquoted)
		} else if iv, err := strconv.ParseInt(item, 10, 64); err == nil {
			vals = append(vals, int(iv))
		} else if fv, err := strconv.ParseFloat(item, 64); err == nil {
			vals = append(vals, fv)
		} else {
			return "", nil, false
		}
	}
	return col, vals, true
}

func splitSQLValues(s string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote {
			cur.WriteByte(ch)
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					cur.WriteByte(s[i+1])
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
			cur.WriteByte(ch)
		case ',':
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(ch)
		}
	}
	if rem := strings.TrimSpace(cur.String()); rem != "" {
		parts = append(parts, rem)
	}
	return parts
}

func toPascalCase(s string) string {
	var b strings.Builder
	upperNext := true
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			upperNext = true
			continue
		}
		if upperNext {
			b.WriteRune(unicode.ToUpper(r))
			upperNext = false
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
