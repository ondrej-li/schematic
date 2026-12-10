package diff

import (
	"slices"
	"strings"

	"github.com/ondrej-li/schematic/snapshot"
)

// IsSafeTypeWidening reports whether altering a column from fromType to toType
// is a lossless widening conversion in PostgreSQL. Narrowings or incompatible
// conversions return false and are classified as destructive.
func IsSafeTypeWidening(fromType, toType string) bool {
	f := snapshot.CanonicalType(fromType)
	t := snapshot.CanonicalType(toType)
	if f == t {
		return true
	}
	switch f {
	case "smallint":
		return t == "integer" || t == "bigint" || t == "double precision" || t == "text"
	case "integer":
		return t == "bigint" || t == "double precision" || t == "text"
	case "real":
		return t == "double precision"
	}
	if strings.HasPrefix(f, "varchar(") || strings.HasPrefix(f, "character varying(") {
		return t == "text"
	}
	return false
}

// OrderTablesByFK topologically sorts tables so referenced parent tables come
// before child tables. Cycles are broken deterministically by table name.
func OrderTablesByFK(tables []snapshot.Table) []snapshot.Table {
	byName := make(map[string]snapshot.Table, len(tables))
	names := make([]string, 0, len(tables))
	for _, t := range tables {
		byName[t.Name] = t
		names = append(names, t.Name)
	}
	slices.Sort(names)

	deps := make(map[string][]string, len(tables))
	for _, name := range names {
		t := byName[name]
		for _, c := range t.Constraints {
			if c.Type == snapshot.ConstraintForeignKey && c.RefTable != "" && c.RefTable != t.Name {
				if _, exists := byName[c.RefTable]; exists {
					deps[name] = append(deps[name], c.RefTable)
				}
			}
		}
		slices.Sort(deps[name])
	}

	visited := make(map[string]int, len(tables)) // 0=unvisited, 1=visiting, 2=done
	ordered := make([]snapshot.Table, 0, len(tables))

	var visit func(string)
	visit = func(name string) {
		if visited[name] != 0 {
			return
		}
		visited[name] = 1
		for _, dep := range deps[name] {
			visit(dep)
		}
		visited[name] = 2
		ordered = append(ordered, byName[name])
	}

	for _, name := range names {
		visit(name)
	}
	return ordered
}
