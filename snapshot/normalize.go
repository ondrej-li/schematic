package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// Normalize canonicalizes names, types, defaults, and ordering in-place,
// then recomputes the deterministic structural Digest.
func (s *Snapshot) Normalize() {
	if s.FormatVersion == 0 {
		s.FormatVersion = CurrentFormatVersion
	}

	for i := range s.Extensions {
		s.Extensions[i].Name = strings.TrimSpace(strings.ToLower(s.Extensions[i].Name))
		if s.Extensions[i].Schema == "" {
			s.Extensions[i].Schema = "public"
		}
	}
	slices.SortFunc(s.Extensions, func(a, b Extension) int {
		return strings.Compare(a.Name, b.Name)
	})

	for i := range s.Functions {
		if s.Functions[i].Schema == "" {
			s.Functions[i].Schema = "public"
		}
		if s.Functions[i].Language == "" {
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
		if t.Schema == "" {
			t.Schema = "public"
		}
		for j := range t.Columns {
			t.Columns[j].Type = CanonicalType(t.Columns[j].Type)
			t.Columns[j].Default = CanonicalDefault(t.Columns[j].Default)
		}
		// Keep columns in deterministic alphabetical order by name for stable diffs/digests.
		slices.SortFunc(t.Columns, func(a, b Column) int {
			return strings.Compare(a.Name, b.Name)
		})

		for j := range t.Constraints {
			c := &t.Constraints[j]
			c.Type = strings.ToLower(strings.TrimSpace(c.Type))
			c.OnDelete = strings.ToUpper(strings.TrimSpace(c.OnDelete))
			c.OnUpdate = strings.ToUpper(strings.TrimSpace(c.OnUpdate))
			c.Expression = CanonicalCheckExpr(c.Expression)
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
// so that an OpenAPI-derived snapshot and an identical Postgres-introspected snapshot
// produce the exact same Digest.
func (s *Snapshot) computeDigest() string {
	type canonicalColumn struct {
		Name       string `json:"name"`
		Type       string `json:"type"`
		Nullable   bool   `json:"nullable"`
		Default    string `json:"default,omitempty"`
		PrimaryKey bool   `json:"primary_key,omitempty"`
	}
	type canonicalConstraint struct {
		Name       string   `json:"name"`
		Type       string   `json:"type"`
		Columns    []string `json:"columns,omitempty"`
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
		Extensions []Extension      `json:"extensions,omitempty"`
		Functions  []Function       `json:"functions,omitempty"`
		Tables     []canonicalTable `json:"tables,omitempty"`
	}

	p := payload{
		Extensions: s.Extensions,
		Functions:  s.Functions,
		Tables:     make([]canonicalTable, 0, len(s.Tables)),
	}
	for _, t := range s.Tables {
		ct := canonicalTable{
			Name:     t.Name,
			Schema:   t.Schema,
			Triggers: t.Triggers,
		}
		for _, c := range t.Columns {
			ct.Columns = append(ct.Columns, canonicalColumn{
				Name:       c.Name,
				Type:       c.Type,
				Nullable:   c.Nullable,
				Default:    c.Default,
				PrimaryKey: c.PrimaryKey,
			})
		}
		for _, c := range t.Constraints {
			ct.Constraints = append(ct.Constraints, canonicalConstraint{
				Name:       c.Name,
				Type:       c.Type,
				Columns:    c.Columns,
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
	t := NormalizeWhitespace(raw)
	low := strings.ToLower(t)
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

	// Canonicalize PostGIS geography/geometry spacing, e.g. geography(Point,4326) -> geography(Point, 4326)
	if strings.HasPrefix(low, "geography(") || strings.HasPrefix(low, "geometry(") {
		idx := strings.IndexByte(t, '(')
		prefix := strings.ToLower(t[:idx])
		inner := strings.TrimSuffix(t[idx+1:], ")")
		parts := strings.Split(inner, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return prefix + "(" + strings.Join(parts, ", ") + ")"
	}

	return low
}

// CanonicalDefault trims whitespace and normalizes trivial Postgres type casts on defaults.
func CanonicalDefault(raw string) string {
	d := NormalizeWhitespace(raw)
	// Strip outer redundant parentheses often returned by pg_get_expr, e.g. ('draft'::text) -> 'draft'
	for strings.HasPrefix(d, "(") && strings.HasSuffix(d, ")") {
		inner := d[1 : len(d)-1]
		if balancedParens(inner) {
			d = strings.TrimSpace(inner)
		} else {
			break
		}
	}
	d = strings.TrimSuffix(d, "::text")
	d = strings.TrimSuffix(d, "::character varying")
	return d
}

// NormalizeWhitespace collapses runs of whitespace into single spaces.
func NormalizeWhitespace(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// CanonicalWhereExpr normalizes SQL predicate expressions returned by pg_get_expr
// (stripping redundant outer parens and trivial ::text casts) so OpenAPI and live
// PostgreSQL snapshots compare cleanly.
func CanonicalWhereExpr(raw string) string {
	s := stripOuterParens(NormalizeWhitespace(raw))
	s = strings.ReplaceAll(s, "::text", "")
	s = strings.ReplaceAll(s, "::character varying", "")
	return stripOuterParens(s)
}

// CanonicalCheckExpr normalizes CHECK constraint expressions, including PostgreSQL's
// internal rewrite of `col IN ('a', 'b')` into `col = ANY (ARRAY['a'::text, 'b'::text])`.
func CanonicalCheckExpr(raw string) string {
	s := CanonicalWhereExpr(raw)
	if col, rest, ok := strings.Cut(s, " = ANY (ARRAY["); ok && strings.HasSuffix(rest, "])") {
		inner := strings.TrimSuffix(rest, "])")
		parts := strings.Split(inner, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return strings.TrimSpace(col) + " IN (" + strings.Join(parts, ", ") + ")"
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
	for _, r := range s {
		switch r {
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
