package openapi

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ondrej-li/schematic/snapshot"
	"gopkg.in/yaml.v3"
)

// ParseFile reads an OpenAPI 3.1 master specification from path and compiles it
// into a normalized canonical database Snapshot (defaulting to PostgreSQL unless
// x-db-dialect is set in the document).
func ParseFile(path string) (*snapshot.Snapshot, error) {
	return ParseFileForDialect(path, "")
}

// ParseFileForDialect reads an OpenAPI 3.1 specification and compiles it for dialect.
func ParseFileForDialect(path string, dialect snapshot.Dialect) (*snapshot.Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read openapi spec %s: %w", path, err)
	}
	return ParseBytesForDialect(b, dialect)
}

// ParseBytes compiles raw OpenAPI 3.1 YAML/JSON bytes into a normalized canonical Snapshot.
func ParseBytes(data []byte) (*snapshot.Snapshot, error) {
	return ParseBytesForDialect(data, "")
}

// ParseBytesForDialect compiles raw OpenAPI 3.1 YAML/JSON bytes for the target SQL dialect.
func ParseBytesForDialect(data []byte, dialect snapshot.Dialect) (*snapshot.Snapshot, error) {
	var doc Document
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse openapi yaml: %w", err)
	}

	if dialect == "" && strings.TrimSpace(doc.Dialect) != "" {
		parsed, err := snapshot.ParseDialect(doc.Dialect)
		if err != nil {
			return nil, fmt.Errorf("invalid x-db-dialect: %w", err)
		}
		dialect = parsed
	}
	if dialect == "" {
		dialect = snapshot.DialectPostgres
	}

	snap := &snapshot.Snapshot{
		FormatVersion: snapshot.CurrentFormatVersion,
		Dialect:       dialect,
		Source:        snapshot.SourceOpenAPI,
		CreatedAt:     time.Now().UTC(),
	}

	for _, ext := range doc.Extensions {
		if strings.TrimSpace(ext.Name) == "" {
			continue
		}
		snap.Extensions = append(snap.Extensions, snapshot.Extension{
			Name:   ext.Name,
			Schema: ext.Schema,
		})
	}

	for _, fn := range doc.Functions {
		snap.Functions = append(snap.Functions, snapshot.Function{
			Name:       fn.Name,
			Schema:     fn.Schema,
			Args:       fn.Args,
			Returns:    fn.Returns,
			Language:   fn.Language,
			Volatility: fn.Volatility,
			Body:       fn.Body,
			Definition: fn.Definition,
		})
	}

	// Sort schema keys for deterministic compilation & error reporting.
	schemaNames := make([]string, 0, len(doc.Components.Schemas))
	for k := range doc.Components.Schemas {
		schemaNames = append(schemaNames, k)
	}
	slices.Sort(schemaNames)

	seenTables := make(map[string]string)
	for _, name := range schemaNames {
		rawSchema := doc.Components.Schemas[name]
		if rawSchema == nil || rawSchema.DBTable == nil || strings.TrimSpace(rawSchema.DBTable.Name) == "" {
			continue
		}
		table, err := compileTable(&doc, name, rawSchema, dialect)
		if err != nil {
			return nil, fmt.Errorf("compile schema %q: %w", name, err)
		}
		key := snapshot.TableKey(table.Schema, table.Name)
		if prevSchema, dup := seenTables[key]; dup {
			return nil, fmt.Errorf("duplicate table %q declared by both %q and %q", key, prevSchema, name)
		}
		seenTables[key] = name
		snap.Tables = append(snap.Tables, table)
	}

	snap.Normalize()
	return snap, nil
}

func compileTable(doc *Document, schemaName string, raw *Schema, dialect snapshot.Dialect) (snapshot.Table, error) {
	merged, err := resolveAndMerge(doc, raw, 0)
	if err != nil {
		return snapshot.Table{}, err
	}

	tableName := strings.TrimSpace(raw.DBTable.Name)
	tableSchema := strings.TrimSpace(raw.DBTable.Schema)
	if tableSchema == "" {
		tableSchema = snapshot.DefaultSchemaForDialect(dialect)
	}

	tbl := snapshot.Table{
		Name:    tableName,
		Schema:  tableSchema,
		Comment: strings.TrimSpace(merged.Description),
	}

	if merged.Migration != nil {
		tbl.Migration = &snapshot.MigrationHint{
			Strategy:    merged.Migration.Strategy,
			LockTimeout: merged.Migration.LockTimeout,
			Notes:       merged.Migration.Notes,
		}
	}

	requiredSet := make(map[string]bool, len(merged.Required))
	for _, r := range merged.Required {
		requiredSet[r] = true
	}

	propNames := make([]string, 0, len(merged.Properties))
	for k := range merged.Properties {
		propNames = append(propNames, k)
	}
	slices.Sort(propNames)

	var pkCols []string
	seenCols := make(map[string]bool, len(propNames))

	for _, propName := range propNames {
		prop := merged.Properties[propName]
		if prop == nil {
			continue
		}
		resolved, err := resolveAndMerge(doc, prop, 0)
		if err != nil {
			return snapshot.Table{}, fmt.Errorf("property %q: %w", propName, err)
		}

		// Skip computed API-only fields.
		if strings.EqualFold(strings.TrimSpace(resolved.Visibility), "api-only") {
			continue
		}

		colName := strings.TrimSpace(resolved.DBColumn)
		if colName == "" {
			colName = propName
		}
		if seenCols[colName] {
			return snapshot.Table{}, fmt.Errorf("duplicate column %q on table %q", colName, tableName)
		}
		seenCols[colName] = true

		colType, err := mapColumnType(resolved, dialect)
		if err != nil {
			return snapshot.Table{}, fmt.Errorf("property %q (%s): %w", propName, schemaName, err)
		}

		nullable := !requiredSet[propName]
		if resolved.Type.Nullable {
			nullable = true
		}
		if resolved.Nullable != nil {
			nullable = *resolved.Nullable
		}
		if resolved.DBPK {
			nullable = false
			pkCols = append(pkCols, colName)
		}

		colDefault := strings.TrimSpace(resolved.DBDefault)
		if colDefault == "" && resolved.Default != nil {
			colDefault = formatLiteralDefault(resolved.Default, colType, dialect)
		}

		tbl.Columns = append(tbl.Columns, snapshot.Column{
			Name:          colName,
			Type:          colType,
			Nullable:      nullable,
			Default:       colDefault,
			PrimaryKey:    resolved.DBPK,
			AutoIncrement: resolved.DBAutoIncrement,
			RenamedFrom:   strings.TrimSpace(resolved.DBRenamedFrom),
			Comment:       strings.TrimSpace(resolved.Description),
		})

		// Canonical enums -> column type + named CHECK constraint (never native ENUM lock hazard).
		if len(resolved.Enum) > 0 {
			checkExpr := buildEnumCheckExpr(colName, resolved.Enum)
			tbl.Constraints = append(tbl.Constraints, snapshot.Constraint{
				Name:       fmt.Sprintf("chk_%s_%s_enum", tableName, colName),
				Type:       snapshot.ConstraintCheck,
				Columns:    []string{colName},
				Expression: checkExpr,
			})
		}

		if resolved.DBUnique {
			tbl.Constraints = append(tbl.Constraints, snapshot.Constraint{
				Name:    fmt.Sprintf("uq_%s_%s", tableName, colName),
				Type:    snapshot.ConstraintUnique,
				Columns: []string{colName},
			})
		}

		if resolved.DBFK != nil {
			fkName := resolved.DBFK.Name
			if fkName == "" {
				fkName = fmt.Sprintf("fk_%s_%s", tableName, colName)
			}
			tbl.Constraints = append(tbl.Constraints, snapshot.Constraint{
				Name:       fkName,
				Type:       snapshot.ConstraintForeignKey,
				Columns:    []string{colName},
				RefSchema:  resolved.DBFK.Schema,
				RefTable:   resolved.DBFK.Table,
				RefColumns: []string{resolved.DBFK.Column},
				OnDelete:   resolved.DBFK.OnDelete,
				OnUpdate:   resolved.DBFK.OnUpdate,
				NotValid:   resolved.DBFK.NotValid,
			})
		}

		if resolved.DBIndex != nil && resolved.DBIndex.Enabled {
			idxName := resolved.DBIndex.Name
			if idxName == "" {
				idxName = fmt.Sprintf("idx_%s_%s", tableName, colName)
			}
			concurrently := dialect == snapshot.DialectPostgres
			if resolved.DBIndex.Concurrently != nil {
				concurrently = *resolved.DBIndex.Concurrently
			}
			tbl.Indexes = append(tbl.Indexes, snapshot.Index{
				Name:         idxName,
				Method:       resolved.DBIndex.Method,
				Columns:      []string{colName},
				Unique:       resolved.DBIndex.Unique,
				Where:        resolved.DBIndex.Where,
				Concurrently: concurrently,
			})
		}
	}

	// Add explicit schema-level constraints (including those inherited via allOf).
	hasExplicitPK := false
	explicitPKCols := make(map[string]bool)
	for _, c := range merged.DBConstraints {
		if strings.EqualFold(c.Type, snapshot.ConstraintPrimaryKey) {
			hasExplicitPK = true
			for _, col := range c.Columns {
				explicitPKCols[col] = true
			}
		}
		tbl.Constraints = append(tbl.Constraints, snapshot.Constraint{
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
		})
	}
	if hasExplicitPK {
		for i := range tbl.Columns {
			if explicitPKCols[tbl.Columns[i].Name] {
				tbl.Columns[i].PrimaryKey = true
				tbl.Columns[i].Nullable = false
			}
		}
	}
	if !hasExplicitPK && len(pkCols) > 0 {
		pkName := fmt.Sprintf("pk_%s", tableName)
		if dialect == snapshot.DialectMySQL {
			pkName = "PRIMARY"
		}
		tbl.Constraints = append(tbl.Constraints, snapshot.Constraint{
			Name:    pkName,
			Type:    snapshot.ConstraintPrimaryKey,
			Columns: pkCols,
		})
	}

	// Add explicit schema-level indexes (including those inherited via allOf).
	for _, idx := range merged.DBIndexes {
		concurrently := dialect == snapshot.DialectPostgres
		if idx.Migration != nil && idx.Migration.Concurrently != nil {
			concurrently = *idx.Migration.Concurrently
		}
		idxName := idx.Name
		if idxName == "" {
			idxName = fmt.Sprintf("idx_%s_%s", tableName, strings.Join(idx.Columns, "_"))
		}
		tbl.Indexes = append(tbl.Indexes, snapshot.Index{
			Name:         idxName,
			Method:       idx.Method,
			Columns:      idx.Columns,
			Unique:       idx.Unique,
			Where:        idx.Where,
			Concurrently: concurrently,
		})
	}

	for _, tr := range merged.DBTriggers {
		tbl.Triggers = append(tbl.Triggers, snapshot.Trigger{
			Name:     tr.Name,
			Timing:   tr.Timing,
			Events:   tr.Events,
			ForEach:  tr.ForEach,
			Function: tr.Function,
			When:     tr.When,
		})
	}

	for _, bf := range merged.DBBackfills {
		tbl.Backfills = append(tbl.Backfills, snapshot.Backfill{
			ID:          bf.ID,
			Description: bf.Description,
			SQL:         bf.SQL,
			BatchSize:   bf.BatchSize,
			DependsOn:   bf.DependsOn,
		})
	}

	return tbl, nil
}

func resolveAndMerge(doc *Document, s *Schema, depth int) (*Schema, error) {
	if depth > 16 {
		return nil, fmt.Errorf("cyclic $ref/allOf detected")
	}
	out := &Schema{
		Properties: make(map[string]*Schema),
	}

	if s.Ref != "" {
		target, err := lookupRef(doc, s.Ref)
		if err != nil {
			return nil, err
		}
		resolvedRef, err := resolveAndMerge(doc, target, depth+1)
		if err != nil {
			return nil, err
		}
		mergeSchema(out, resolvedRef)
	}

	for _, sub := range s.AllOf {
		resolvedSub, err := resolveAndMerge(doc, sub, depth+1)
		if err != nil {
			return nil, err
		}
		mergeSchema(out, resolvedSub)
	}

	mergeSchema(out, s)
	return out, nil
}

func lookupRef(doc *Document, ref string) (*Schema, error) {
	const prefix = "#/components/schemas/"
	if !strings.HasPrefix(ref, prefix) {
		return nil, fmt.Errorf("unsupported $ref %q (only %s is supported)", ref, prefix)
	}
	name := strings.TrimPrefix(ref, prefix)
	target, ok := doc.Components.Schemas[name]
	if !ok || target == nil {
		return nil, fmt.Errorf("unresolved $ref %q", ref)
	}
	return target, nil
}

func mergeSchema(dst, src *Schema) {
	if src.Type.Primary != "" {
		dst.Type.Primary = src.Type.Primary
	}
	if src.Type.Nullable {
		dst.Type.Nullable = true
	}
	if src.Format != "" {
		dst.Format = src.Format
	}
	if src.Description != "" {
		dst.Description = src.Description
	}
	if src.Nullable != nil {
		dst.Nullable = src.Nullable
	}
	if len(src.Enum) > 0 {
		dst.Enum = src.Enum
	}
	if src.Default != nil {
		dst.Default = src.Default
	}
	if len(src.Required) > 0 {
		for _, req := range src.Required {
			if !slices.Contains(dst.Required, req) {
				dst.Required = append(dst.Required, req)
			}
		}
	}
	maps.Copy(dst.Properties, src.Properties)
	if len(src.DBIndexes) > 0 {
		dst.DBIndexes = append(dst.DBIndexes, src.DBIndexes...)
	}
	if len(src.DBConstraints) > 0 {
		dst.DBConstraints = append(dst.DBConstraints, src.DBConstraints...)
	}
	if len(src.DBTriggers) > 0 {
		dst.DBTriggers = append(dst.DBTriggers, src.DBTriggers...)
	}
	if len(src.DBBackfills) > 0 {
		dst.DBBackfills = append(dst.DBBackfills, src.DBBackfills...)
	}
	if src.Migration != nil {
		dst.Migration = src.Migration
	}
	if src.Visibility != "" {
		dst.Visibility = src.Visibility
	}
	if src.DBColumn != "" {
		dst.DBColumn = src.DBColumn
	}
	if src.DBType != "" {
		dst.DBType = src.DBType
	}
	if src.DBPK {
		dst.DBPK = true
	}
	if src.DBAutoIncrement {
		dst.DBAutoIncrement = true
	}
	if src.DBFK != nil {
		dst.DBFK = src.DBFK
	}
	if src.DBDefault != "" {
		dst.DBDefault = src.DBDefault
	}
	if src.DBUnique {
		dst.DBUnique = true
	}
	if src.DBIndex != nil {
		dst.DBIndex = src.DBIndex
	}
	if src.DBRenamedFrom != "" {
		dst.DBRenamedFrom = src.DBRenamedFrom
	}
}

func mapColumnType(s *Schema, dialect snapshot.Dialect) (string, error) {
	if strings.TrimSpace(s.DBType) != "" {
		return snapshot.CanonicalTypeForDialect(dialect, s.DBType), nil
	}

	primary := strings.ToLower(s.Type.Primary)
	if primary == "" && len(s.Enum) > 0 {
		primary = inferEnumPrimaryType(s.Enum)
	}

	switch dialect {
	case snapshot.DialectMySQL:
		return mapMySQLType(primary, s.Format)
	case snapshot.DialectSQLite:
		return mapSQLiteType(primary, s.Format)
	default:
		return mapPostgresType(primary, s.Format)
	}
}

func inferEnumPrimaryType(values []any) string {
	allInt := true
	allNum := true
	for _, v := range values {
		switch v.(type) {
		case int, int64, uint64:
		case float64:
			allInt = false
		default:
			allInt = false
			allNum = false
		}
	}
	if allInt {
		return "integer"
	}
	if allNum {
		return "number"
	}
	return "string"
}

func mapPostgresType(primary, format string) (string, error) {
	switch primary {
	case "string":
		switch strings.ToLower(format) {
		case "uuid":
			return "uuid", nil
		case "date-time":
			return "timestamptz", nil
		case "date":
			return "date", nil
		case "byte", "binary":
			return "bytea", nil
		default:
			return "text", nil
		}
	case "integer":
		if strings.EqualFold(format, "int64") {
			return "bigint", nil
		}
		return "integer", nil
	case "number":
		if strings.EqualFold(format, "float") {
			return "real", nil
		}
		return "double precision", nil
	case "boolean":
		return "boolean", nil
	case "object", "array":
		return "jsonb", nil
	default:
		return "", fmt.Errorf("cannot infer PostgreSQL type from OpenAPI type=%q format=%q (set x-db-type)", primary, format)
	}
}

func mapMySQLType(primary, format string) (string, error) {
	switch primary {
	case "string":
		switch strings.ToLower(format) {
		case "uuid":
			return "char(36)", nil
		case "date-time":
			return "datetime", nil
		case "date":
			return "date", nil
		case "byte", "binary":
			return "blob", nil
		default:
			return "text", nil
		}
	case "integer":
		if strings.EqualFold(format, "int64") {
			return "bigint", nil
		}
		return "int", nil
	case "number":
		if strings.EqualFold(format, "float") {
			return "float", nil
		}
		return "double", nil
	case "boolean":
		return "boolean", nil
	case "object", "array":
		return "json", nil
	default:
		return "", fmt.Errorf("cannot infer MySQL type from OpenAPI type=%q format=%q (set x-db-type)", primary, format)
	}
}

func mapSQLiteType(primary, format string) (string, error) {
	switch primary {
	case "string":
		switch strings.ToLower(format) {
		case "byte", "binary":
			return "blob", nil
		default:
			return "text", nil
		}
	case "integer":
		return "integer", nil
	case "number":
		return "real", nil
	case "boolean":
		return "boolean", nil
	case "object", "array":
		return "text", nil
	default:
		return "", fmt.Errorf("cannot infer SQLite type from OpenAPI type=%q format=%q (set x-db-type)", primary, format)
	}
}

func buildEnumCheckExpr(col string, values []any) string {
	formatted := make([]string, 0, len(values))
	for _, v := range values {
		switch val := v.(type) {
		case int, int64, uint64, float64:
			formatted = append(formatted, fmt.Sprint(val))
		default:
			s := strings.ReplaceAll(fmt.Sprint(val), "'", "''")
			formatted = append(formatted, "'"+s+"'")
		}
	}
	return fmt.Sprintf("%s IN (%s)", col, strings.Join(formatted, ", "))
}

func formatLiteralDefault(v any, colType string, dialect snapshot.Dialect) string {
	switch val := v.(type) {
	case string:
		escaped := strings.ReplaceAll(val, "'", "''")
		return "'" + escaped + "'"
	case bool:
		if val {
			return "true"
		}
		return "false"
	case int, int64, float64:
		return fmt.Sprint(val)
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprint(val)
		}
		escaped := strings.ReplaceAll(string(b), "'", "''")
		if dialect == snapshot.DialectPostgres && colType == "jsonb" {
			return "'" + escaped + "'::jsonb"
		}
		return "'" + escaped + "'"
	}
}
