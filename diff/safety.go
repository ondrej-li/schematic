package diff

import (
	"slices"
	"strconv"
	"strings"

	"github.com/ondrej-li/schematic/snapshot"
)

// IsSafeTypeWidening reports whether altering a column from fromType to toType
// is a lossless widening conversion in PostgreSQL. Narrowings or incompatible
// conversions return false and are classified as destructive.
func IsSafeTypeWidening(fromType, toType string) bool {
	return IsSafeTypeWideningForDialect(snapshot.DialectPostgres, fromType, toType)
}

// IsSafeTypeWideningForDialect reports whether altering a column from fromType to toType
// is a lossless widening conversion for the given SQL dialect.
func IsSafeTypeWideningForDialect(dialect snapshot.Dialect, fromType, toType string) bool {
	f := snapshot.CanonicalTypeForDialect(dialect, fromType)
	t := snapshot.CanonicalTypeForDialect(dialect, toType)
	if f == t {
		return true
	}

	// Handle varchar(N) -> varchar(M) where M >= N, or varchar(N) -> text.
	if nFrom, ok := parseVarcharLen(f); ok {
		if t == "text" || t == "mediumtext" || t == "longtext" {
			return true
		}
		if nTo, ok := parseVarcharLen(t); ok {
			return nTo >= nFrom
		}
	}

	switch dialect {
	case snapshot.DialectMySQL:
		switch f {
		case "tinyint":
			return t == "smallint" || t == "mediumint" || t == "int" || t == "bigint" || t == "double" || t == "text"
		case "smallint":
			return t == "mediumint" || t == "int" || t == "bigint" || t == "double" || t == "text"
		case "mediumint":
			return t == "int" || t == "bigint" || t == "double" || t == "text"
		case "int":
			return t == "bigint" || t == "double" || t == "text"
		case "float":
			return t == "double"
		case "tinytext":
			return t == "text" || t == "mediumtext" || t == "longtext"
		case "text":
			return t == "mediumtext" || t == "longtext"
		case "mediumtext":
			return t == "longtext"
		}
		return false

	case snapshot.DialectSQLite:
		switch f {
		case "boolean":
			return t == "integer" || t == "real" || t == "text"
		case "integer":
			return t == "real" || t == "text"
		case "real":
			return t == "text"
		}
		return false

	default: // PostgreSQL
		switch f {
		case "smallint":
			return t == "integer" || t == "bigint" || t == "double precision" || t == "text"
		case "integer":
			return t == "bigint" || t == "double precision" || t == "text"
		case "real":
			return t == "double precision"
		}
		return false
	}
}

func parseVarcharLen(t string) (int, bool) {
	var inner string
	switch {
	case strings.HasPrefix(t, "varchar(") && strings.HasSuffix(t, ")"):
		inner = t[len("varchar(") : len(t)-1]
	case strings.HasPrefix(t, "character varying(") && strings.HasSuffix(t, ")"):
		inner = t[len("character varying(") : len(t)-1]
	default:
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(inner))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// OrderTablesByFK topologically sorts tables so referenced parent tables come
// before child tables. Cycles are broken deterministically by schema-qualified name.
func OrderTablesByFK(tables []snapshot.Table) []snapshot.Table {
	byKey := make(map[string]snapshot.Table, len(tables))
	keys := make([]string, 0, len(tables))
	for _, t := range tables {
		k := snapshot.TableKey(t.Schema, t.Name)
		byKey[k] = t
		keys = append(keys, k)
	}
	slices.Sort(keys)

	deps := make(map[string][]string, len(tables))
	for _, key := range keys {
		t := byKey[key]
		for _, c := range t.Constraints {
			if c.Type != snapshot.ConstraintForeignKey || c.RefTable == "" {
				continue
			}
			refSchema := c.RefSchema
			if refSchema == "" {
				refSchema = t.Schema
			}
			refKey := snapshot.TableKey(refSchema, c.RefTable)
			if refKey == key {
				continue
			}
			if _, exists := byKey[refKey]; exists {
				deps[key] = append(deps[key], refKey)
			} else if _, existsBare := byKey[c.RefTable]; existsBare && c.RefTable != key {
				deps[key] = append(deps[key], c.RefTable)
			}
		}
		slices.Sort(deps[key])
	}

	visited := make(map[string]int, len(tables)) // 0=unvisited, 1=visiting, 2=done
	ordered := make([]snapshot.Table, 0, len(tables))

	var visit func(string)
	visit = func(k string) {
		if visited[k] != 0 {
			return
		}
		visited[k] = 1
		for _, dep := range deps[k] {
			visit(dep)
		}
		visited[k] = 2
		ordered = append(ordered, byKey[k])
	}

	for _, k := range keys {
		visit(k)
	}
	return ordered
}

// OrderBackfills topologically sorts backfills honoring DependsOn references.
// Cycles are broken deterministically by backfill ID.
func OrderBackfills(backfills []snapshot.Backfill) []snapshot.Backfill {
	byID := make(map[string]snapshot.Backfill, len(backfills))
	ids := make([]string, 0, len(backfills))
	for _, bf := range backfills {
		byID[bf.ID] = bf
		ids = append(ids, bf.ID)
	}
	slices.Sort(ids)

	visited := make(map[string]int, len(backfills))
	ordered := make([]snapshot.Backfill, 0, len(backfills))

	var visit func(string)
	visit = func(id string) {
		if visited[id] != 0 {
			return
		}
		visited[id] = 1
		bf := byID[id]
		deps := slices.Clone(bf.DependsOn)
		slices.Sort(deps)
		for _, dep := range deps {
			if _, ok := byID[dep]; ok && dep != id {
				visit(dep)
			}
		}
		visited[id] = 2
		ordered = append(ordered, bf)
	}

	for _, id := range ids {
		visit(id)
	}
	return ordered
}
