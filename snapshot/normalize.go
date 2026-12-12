package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// Normalize canonicalizes names, types, defaults, and ordering in-place,
// then recomputes the deterministic structural Digest.
func (s *Snapshot) Normalize() {
	if s.FormatVersion == 0 {
		s.FormatVersion = CurrentFormatVersion
	}
	if s.Dialect == "" {
		switch s.Source {
		case SourceMySQL:
			s.Dialect = DialectMySQL
		case SourceSQLite:
			s.Dialect = DialectSQLite
		case SourcePostgres:
			s.Dialect = DialectPostgres
		}
	}
	dialect := s.EffectiveDialect()
	defaultSchema := DefaultSchemaForDialect(dialect)

	for i := range s.Extensions {
		s.Extensions[i].Name = strings.TrimSpace(strings.ToLower(s.Extensions[i].Name))
		if s.Extensions[i].Schema == "" && defaultSchema != "" {
			s.Extensions[i].Schema = defaultSchema
		}
	}
	slices.SortFunc(s.Extensions, func(a, b Extension) int {
		return strings.Compare(a.Name, b.Name)
	})

	for i := range s.Functions {
		if s.Functions[i].Schema == "" && defaultSchema != "" {
			s.Functions[i].Schema = defaultSchema
		}
		if s.Functions[i].Language == "" && dialect == DialectPostgres {
			s.Functions[i].Language = "plpgsql"
		}
		s.Functions[i].Language = strings.ToLower(strings.TrimSpace(s.Functions[i].Language))
		s.Functions[i].Volatility = strings.ToUpper(strings.TrimSpace(s.Functions[i].Volatility))
		s.Functions[i].Body = strings.TrimSpace(s.Functions[i].Body)
		s.Functions[i].Definition = strings.TrimSpace(s.Functions[i].Definition)
	}
	slices.SortFunc(s.Functions, func(a, b Function) int {
		if c := strings.Compare(a.Schema, b.Schema); c != 0 {
			return c
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.Args, b.Args)
	})

	for i := range s.Tables {
		t := &s.Tables[i]
		if t.Schema == "" && defaultSchema != "" {
			t.Schema = defaultSchema
		}
		for j := range t.Columns {
			t.Columns[j].Type = CanonicalTypeForDialect(dialect, t.Columns[j].Type)
			t.Columns[j].Default = CanonicalDefaultForDialect(dialect, t.Columns[j].Default)
		}
		// Keep columns in deterministic alphabetical order by name for stable diffs/digests.
		slices.SortFunc(t.Columns, func(a, b Column) int {
			return strings.Compare(a.Name, b.Name)
		})

		for j := range t.Constraints {
			c := &t.Constraints[j]
			c.Type = strings.ToLower(strings.TrimSpace(c.Type))
			c.OnDelete = normalizeFKAction(c.OnDelete)
			c.OnUpdate = normalizeFKAction(c.OnUpdate)
			if c.RefSchema == defaultSchema {
				c.RefSchema = ""
			}
			c.Expression = CanonicalCheckExpr(c.Expression)
			if c.Type == ConstraintCheck {
				c.Columns = nil
			}
		}
		slices.SortFunc(t.Constraints, func(a, b Constraint) int {
			return strings.Compare(a.Name, b.Name)
		})

		for j := range t.Indexes {
			idx := &t.Indexes[j]
			if idx.Method == "" {
				idx.Method = "btree"
			}
			idx.Method = strings.ToLower(strings.TrimSpace(idx.Method))
			idx.Where = CanonicalWhereExpr(idx.Where)
		}
		slices.SortFunc(t.Indexes, func(a, b Index) int {
			return strings.Compare(a.Name, b.Name)
		})

		for j := range t.Triggers {
			tr := &t.Triggers[j]
			tr.Timing = strings.ToUpper(strings.TrimSpace(tr.Timing))
			if tr.ForEach == "" {
				tr.ForEach = "ROW"
			}
			tr.ForEach = strings.ToUpper(strings.TrimSpace(tr.ForEach))
			for k := range tr.Events {
				tr.Events[k] = strings.ToUpper(strings.TrimSpace(tr.Events[k]))
			}
			slices.Sort(tr.Events)
			tr.Function = CanonicalTriggerFunction(tr.Function)
			tr.When = CanonicalWhereExpr(tr.When)
		}
		slices.SortFunc(t.Triggers, func(a, b Trigger) int {
			return strings.Compare(a.Name, b.Name)
		})

		slices.SortFunc(t.Backfills, func(a, b Backfill) int {
			return strings.Compare(a.ID, b.ID)
		})
	}
	slices.SortFunc(s.Tables, func(a, b Table) int {
		if c := strings.Compare(a.Schema, b.Schema); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})

	s.Digest = s.computeDigest()
}

// computeDigest hashes only the structural schema elements (excluding operational
// metadata such as CreatedAt, Source, Release, RenamedFrom, Concurrently, Invalid)
// so that an OpenAPI-derived snapshot and an identical DB-introspected snapshot
// produce the exact same Digest.
func (s *Snapshot) computeDigest() string {
	type canonicalFunction struct {
		Name       string `json:"name"`
		Schema     string `json:"schema,omitempty"`
		Args       string `json:"args,omitempty"`
		Returns    string `json:"returns,omitempty"`
		Language   string `json:"language,omitempty"`
		Volatility string `json:"volatility,omitempty"`
		Body       string `json:"body,omitempty"`
	}
	type canonicalColumn struct {
		Name          string `json:"name"`
		Type          string `json:"type"`
		Nullable      bool   `json:"nullable"`
		Default       string `json:"default,omitempty"`
		PrimaryKey    bool   `json:"primary_key,omitempty"`
		AutoIncrement bool   `json:"auto_increment,omitempty"`
	}
	type canonicalConstraint struct {
		Name       string   `json:"name"`
		Type       string   `json:"type"`
		Columns    []string `json:"columns,omitempty"`
		RefSchema  string   `json:"ref_schema,omitempty"`
		RefTable   string   `json:"ref_table,omitempty"`
		RefColumns []string `json:"ref_columns,omitempty"`
		OnDelete   string   `json:"on_delete,omitempty"`
		OnUpdate   string   `json:"on_update,omitempty"`
		Expression string   `json:"expression,omitempty"`
	}
	type canonicalIndex struct {
		Name    string   `json:"name"`
		Method  string   `json:"method"`
		Columns []string `json:"columns"`
		Unique  bool     `json:"unique,omitempty"`
		Where   string   `json:"where,omitempty"`
	}
	type canonicalTable struct {
		Name        string                `json:"name"`
		Schema      string                `json:"schema"`
		Columns     []canonicalColumn     `json:"columns"`
		Constraints []canonicalConstraint `json:"constraints,omitempty"`
		Indexes     []canonicalIndex      `json:"indexes,omitempty"`
		Triggers    []Trigger             `json:"triggers,omitempty"`
	}
	type payload struct {
		Extensions []Extension         `json:"extensions,omitempty"`
		Functions  []canonicalFunction `json:"functions,omitempty"`
		Tables     []canonicalTable    `json:"tables,omitempty"`
	}

	p := payload{
		Extensions: s.Extensions,
		Tables:     make([]canonicalTable, 0, len(s.Tables)),
	}
	if len(s.Functions) > 0 {
		p.Functions = make([]canonicalFunction, 0, len(s.Functions))
		for _, fn := range s.Functions {
			body := NormalizeWhitespace(fn.Body)
			if body == "" {
				body = NormalizeWhitespace(fn.Definition)
			}
			p.Functions = append(p.Functions, canonicalFunction{
				Name:       fn.Name,
				Schema:     fn.Schema,
				Args:       NormalizeWhitespace(fn.Args),
				Returns:    NormalizeWhitespace(fn.Returns),
				Language:   fn.Language,
				Volatility: fn.Volatility,
				Body:       body,
			})
		}
	}
	for _, t := range s.Tables {
		ct := canonicalTable{
			Name:     t.Name,
			Schema:   t.Schema,
			Triggers: t.Triggers,
		}
		for _, c := range t.Columns {
			ct.Columns = append(ct.Columns, canonicalColumn{
				Name:          c.Name,
				Type:          c.Type,
				Nullable:      c.Nullable,
				Default:       c.Default,
				PrimaryKey:    c.PrimaryKey,
				AutoIncrement: c.AutoIncrement,
			})
		}
		for _, c := range t.Constraints {
			ct.Constraints = append(ct.Constraints, canonicalConstraint{
				Name:       c.Name,
				Type:       c.Type,
				Columns:    c.Columns,
				RefSchema:  c.RefSchema,
				RefTable:   c.RefTable,
				RefColumns: c.RefColumns,
				OnDelete:   c.OnDelete,
				OnUpdate:   c.OnUpdate,
				Expression: c.Expression,
			})
		}
		for _, idx := range t.Indexes {
			ct.Indexes = append(ct.Indexes, canonicalIndex{
				Name:    idx.Name,
				Method:  idx.Method,
				Columns: idx.Columns,
				Unique:  idx.Unique,
				Where:   idx.Where,
			})
		}
		p.Tables = append(p.Tables, ct)
	}

	b, _ := json.Marshal(p)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CanonicalType normalizes common PostgreSQL/PostGIS type aliases into a single canonical form.
func CanonicalType(raw string) string {
	return CanonicalTypeForDialect(DialectPostgres, raw)
}

var mysqlIntDisplayWidthRe = regexp.MustCompile(`^(bigint|int|integer|mediumint|smallint|tinyint)\(\d+\)(\s+unsigned)?$`)

// CanonicalTypeForDialect normalizes SQL type aliases for the given database dialect.
func CanonicalTypeForDialect(dialect Dialect, raw string) string {
	t := NormalizeWhitespace(raw)
	low := strings.ToLower(t)
	if low == "" {
		return ""
	}

	switch dialect {
	case DialectMySQL:
		return canonicalMySQLType(low)
	case DialectSQLite:
		return canonicalSQLiteType(low)
	default:
		return canonicalPostgresType(t, low)
	}
}

func canonicalPostgresType(t, low string) string {
	switch low {
	case "int", "int4", "integer":
		return "integer"
	case "int8", "bigint":
		return "bigint"
	case "int2", "smallint":
		return "smallint"
	case "bool", "boolean":
		return "boolean"
	case "float8", "double precision":
		return "double precision"
	case "float4", "real":
		return "real"
	case "timestamp with time zone", "timestamptz":
		return "timestamptz"
	case "timestamp without time zone", "timestamp":
		return "timestamp"
	case "character varying":
		return "text"
	case "text", "uuid", "jsonb", "json", "bytea", "date":
		return low
	}

	if strings.HasPrefix(low, "character varying(") && strings.HasSuffix(low, ")") {
		return "varchar(" + strings.TrimSpace(low[len("character varying("):len(low)-1]) + ")"
	}
	if strings.HasPrefix(low, "decimal(") && strings.HasSuffix(low, ")") {
		return "numeric(" + normalizeTypeArgs(low[len("decimal("):len(low)-1]) + ")"
	}
	if strings.HasPrefix(low, "numeric(") && strings.HasSuffix(low, ")") {
		return "numeric(" + normalizeTypeArgs(low[len("numeric("):len(low)-1]) + ")"
	}

	// Canonicalize PostGIS geography/geometry spacing, e.g. geography(Point,4326) -> geography(Point, 4326)
	if strings.HasPrefix(low, "geography(") || strings.HasPrefix(low, "geometry(") {
		before, after, _ := strings.Cut(t, "(")
		prefix := strings.ToLower(before)
		inner := strings.TrimSuffix(after, ")")
		parts := strings.Split(inner, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return prefix + "(" + strings.Join(parts, ", ") + ")"
	}

	return low
}

func canonicalMySQLType(low string) string {
	switch low {
	case "tinyint(1)", "bool", "boolean":
		return "boolean"
	case "int", "int4", "integer":
		return "int"
	case "int8", "bigint":
		return "bigint"
	case "int2", "smallint":
		return "smallint"
	case "float4", "float":
		return "float"
	case "float8", "double", "double precision":
		return "double"
	case "text", "mediumtext", "longtext", "tinytext", "json", "blob", "mediumblob", "longblob", "date", "datetime", "timestamp":
		return low
	}

	if m := mysqlIntDisplayWidthRe.FindStringSubmatch(low); len(m) == 3 {
		base := m[1]
		if base == "integer" {
			base = "int"
		}
		if m[2] != "" {
			return base + " unsigned"
		}
		return base
	}
	if strings.HasPrefix(low, "character varying(") && strings.HasSuffix(low, ")") {
		return "varchar(" + strings.TrimSpace(low[len("character varying("):len(low)-1]) + ")"
	}
	if strings.HasPrefix(low, "numeric(") && strings.HasSuffix(low, ")") {
		return "decimal(" + normalizeTypeArgs(low[len("numeric("):len(low)-1]) + ")"
	}
	if strings.HasPrefix(low, "decimal(") && strings.HasSuffix(low, ")") {
		return "decimal(" + normalizeTypeArgs(low[len("decimal("):len(low)-1]) + ")"
	}
	return low
}

func canonicalSQLiteType(low string) string {
	switch low {
	case "int", "int2", "int4", "int8", "integer", "bigint", "smallint", "tinyint", "mediumint":
		return "integer"
	case "real", "float", "float4", "float8", "double", "double precision":
		return "real"
	case "text", "character varying", "clob", "varchar":
		return "text"
	case "blob", "bytea":
		return "blob"
	case "bool", "boolean":
		return "boolean"
	case "numeric", "decimal":
		return "numeric"
	}
	return low
}

func normalizeTypeArgs(inner string) string {
	parts := strings.Split(inner, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return strings.Join(parts, ",")
}

// CanonicalDefault trims whitespace and normalizes trivial Postgres type casts on defaults.
func CanonicalDefault(raw string) string {
	return CanonicalDefaultForDialect(DialectPostgres, raw)
}

// CanonicalDefaultForDialect normalizes default expressions for the given dialect.
func CanonicalDefaultForDialect(dialect Dialect, raw string) string {
	d := NormalizeWhitespace(raw)
	if d == "" {
		return ""
	}
	// Strip outer redundant parentheses often returned by pg_get_expr / MySQL / SQLite
	d = stripOuterParens(d)
	switch dialect {
	case DialectPostgres:
		d = strings.TrimSuffix(d, "::text")
		d = strings.TrimSuffix(d, "::character varying")
		d = stripOuterParens(d)
	case DialectMySQL:
		if strings.EqualFold(d, "current_timestamp()") || strings.EqualFold(d, "current_timestamp") {
			return "CURRENT_TIMESTAMP"
		}
	case DialectSQLite:
		if strings.EqualFold(d, "current_timestamp") {
			return "CURRENT_TIMESTAMP"
		}
		if strings.EqualFold(d, "current_date") {
			return "CURRENT_DATE"
		}
		if strings.EqualFold(d, "current_time") {
			return "CURRENT_TIME"
		}
	}
	return d
}

// NormalizeWhitespace collapses runs of whitespace into single spaces.
func NormalizeWhitespace(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// CanonicalWhereExpr normalizes SQL predicate expressions returned by catalog
// introspection (stripping redundant outer parens and trivial ::text casts) so
// OpenAPI and live database snapshots compare cleanly.
func CanonicalWhereExpr(raw string) string {
	s := stripOuterParens(NormalizeWhitespace(raw))
	s = strings.ReplaceAll(s, "::text", "")
	s = strings.ReplaceAll(s, "::character varying", "")
	s = strings.ReplaceAll(s, "`", "")
	return stripOuterParens(s)
}

// CanonicalCheckExpr normalizes CHECK constraint expressions, including PostgreSQL's
// internal rewrite of `col IN ('a', 'b')` into `col = ANY (ARRAY['a'::text, 'b'::text])`,
// and MySQL's backtick/charset-prefixed rewrites.
func CanonicalCheckExpr(raw string) string {
	s := CanonicalWhereExpr(raw)
	// Strip MySQL charset prefixes like _utf8mb4'draft' -> 'draft' without altering quoted literals.
	s = stripMySQLCharsetPrefixes(s)
	if col, rest, ok := strings.Cut(s, " = ANY (ARRAY["); ok && strings.HasSuffix(rest, "])") {
		inner := strings.TrimSuffix(rest, "])")
		parts := splitSQLList(inner)
		return strings.TrimSpace(col) + " IN (" + strings.Join(parts, ", ") + ")"
	}
	// Normalize spacing inside `col in (...)` -> `col IN (...)`
	if idx := findCaseInsensitiveKeyword(s, " in ("); idx > 0 && strings.HasSuffix(s, ")") {
		col := strings.TrimSpace(s[:idx])
		inner := s[idx+len(" in (") : len(s)-1]
		parts := splitSQLList(inner)
		return col + " IN (" + strings.Join(parts, ", ") + ")"
	}
	return s
}

// stripMySQLCharsetPrefixes removes MySQL character set introducers such as
// _utf8mb4'value' -> 'value' while leaving underscores inside single-quoted literals untouched.
func stripMySQLCharsetPrefixes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inQuote := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inQuote {
			b.WriteByte(ch)
			if ch == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte(s[i+1])
					i++
				} else {
					inQuote = false
				}
			}
			continue
		}
		if ch == '\'' {
			inQuote = true
			b.WriteByte(ch)
			continue
		}
		if ch == '_' && (i == 0 || !isIdentByte(s[i-1])) {
			j := i + 1
			for j < len(s) && isAlnumByte(s[j]) {
				j++
			}
			if j > i+1 && j < len(s) && s[j] == '\'' {
				inQuote = true
				b.WriteByte('\'')
				i = j
				continue
			}
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func isAlnumByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func isIdentByte(c byte) bool {
	return isAlnumByte(c) || c == '_'
}

func findCaseInsensitiveKeyword(s, kw string) int {
	return strings.Index(strings.ToLower(s), strings.ToLower(kw))
}

// splitSQLList splits a comma-separated SQL literal list respecting single-quoted strings
// (including escaped ” quotes) and nested parentheses.
func splitSQLList(s string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := false
	depth := 0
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

func normalizeFKAction(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "NO ACTION" {
		return ""
	}
	return s
}

// CanonicalTriggerFunction strips default public schema qualification added by pg_get_triggerdef.
func CanonicalTriggerFunction(raw string) string {
	s := NormalizeWhitespace(raw)
	s = strings.TrimPrefix(s, "public.")
	return s
}

func stripOuterParens(s string) string {
	for strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		inner := s[1 : len(s)-1]
		if balancedParens(inner) {
			s = strings.TrimSpace(inner)
		} else {
			break
		}
	}
	return s
}

func balancedParens(s string) bool {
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
			if depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}
