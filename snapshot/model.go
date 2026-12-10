package snapshot

import "time"

const (
	CurrentFormatVersion = 1

	SourceOpenAPI  = "openapi"
	SourcePostgres = "postgres"
	SourceEmpty    = "empty"

	ConstraintPrimaryKey = "primary_key"
	ConstraintUnique     = "unique"
	ConstraintForeignKey = "foreign_key"
	ConstraintCheck      = "check"
)

// Snapshot is the canonical, deterministic intermediate representation of a
// PostgreSQL/PostGIS database schema. Both OpenAPI 3.1 compilation and live
// pg_catalog introspection produce this exact structure.
type Snapshot struct {
	FormatVersion    int         `json:"format_version"`
	Release          string      `json:"release,omitempty"`
	Source           string      `json:"source"`
	CreatedAt        time.Time   `json:"created_at"`
	Digest           string      `json:"digest"`
	Extensions       []Extension `json:"extensions,omitempty"`
	Functions        []Function  `json:"functions,omitempty"`
	Tables           []Table     `json:"tables,omitempty"`
	AppliedBackfills []string    `json:"applied_backfills,omitempty"`
}

// Extension represents a PostgreSQL extension (e.g., postgis, pgcrypto).
type Extension struct {
	Name   string `json:"name"`
	Schema string `json:"schema,omitempty"`
}

// Function represents a PostgreSQL function or trigger function.
type Function struct {
	Name       string `json:"name"`
	Schema     string `json:"schema,omitempty"`
	Args       string `json:"args,omitempty"`
	Returns    string `json:"returns,omitempty"`
	Language   string `json:"language,omitempty"`
	Volatility string `json:"volatility,omitempty"`
	Body       string `json:"body,omitempty"`
	Definition string `json:"definition,omitempty"`
}

// Table represents a persistent PostgreSQL/PostGIS table.
type Table struct {
	Name        string         `json:"name"`
	Schema      string         `json:"schema,omitempty"`
	Comment     string         `json:"comment,omitempty"`
	Columns     []Column       `json:"columns"`
	Constraints []Constraint   `json:"constraints,omitempty"`
	Indexes     []Index        `json:"indexes,omitempty"`
	Triggers    []Trigger      `json:"triggers,omitempty"`
	Backfills   []Backfill     `json:"backfills,omitempty"`
	Migration   *MigrationHint `json:"migration,omitempty"`
}

// Column represents a column on a table.
type Column struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Nullable    bool   `json:"nullable"`
	Default     string `json:"default,omitempty"`
	PrimaryKey  bool   `json:"primary_key,omitempty"`
	RenamedFrom string `json:"renamed_from,omitempty"`
	Comment     string `json:"comment,omitempty"`
}

// Constraint represents a table-level constraint (PK, UNIQUE, FK, CHECK).
type Constraint struct {
	Name       string   `json:"name"`
	Type       string   `json:"type"`
	Columns    []string `json:"columns,omitempty"`
	RefTable   string   `json:"ref_table,omitempty"`
	RefColumns []string `json:"ref_columns,omitempty"`
	OnDelete   string   `json:"on_delete,omitempty"`
	OnUpdate   string   `json:"on_update,omitempty"`
	Expression string   `json:"expression,omitempty"`
	NotValid   bool     `json:"not_valid,omitempty"`
}

// Index represents a PostgreSQL/PostGIS index.
type Index struct {
	Name         string   `json:"name"`
	Method       string   `json:"method,omitempty"`
	Columns      []string `json:"columns"`
	Unique       bool     `json:"unique,omitempty"`
	Where        string   `json:"where,omitempty"`
	Concurrently bool     `json:"concurrently,omitempty"`
	Invalid      bool     `json:"invalid,omitempty"`
}

// Trigger represents a PostgreSQL trigger attached to a table.
type Trigger struct {
	Name     string   `json:"name"`
	Timing   string   `json:"timing"`
	Events   []string `json:"events"`
	ForEach  string   `json:"for_each,omitempty"`
	Function string   `json:"function"`
	When     string   `json:"when,omitempty"`
}

// Backfill represents an optional Phase C expand-and-contract backfill step.
type Backfill struct {
	ID          string   `json:"id"`
	Description string   `json:"description,omitempty"`
	SQL         string   `json:"sql"`
	BatchSize   int      `json:"batch_size,omitempty"`
	DependsOn   []string `json:"depends_on,omitempty"`
}

// MigrationHint carries optional live-transition override indicators from x-migration.
type MigrationHint struct {
	Strategy    string `json:"strategy,omitempty"`
	LockTimeout string `json:"lock_timeout,omitempty"`
	Notes       string `json:"notes,omitempty"`
}

// Empty returns a normalized empty snapshot useful as the baseline for an initial release.
func Empty() *Snapshot {
	s := &Snapshot{
		FormatVersion: CurrentFormatVersion,
		Source:        SourceEmpty,
		CreatedAt:     time.Now().UTC(),
	}
	s.Normalize()
	return s
}

// FindTable returns a pointer to the named table, or nil if not present.
func (s *Snapshot) FindTable(name string) *Table {
	for i := range s.Tables {
		if s.Tables[i].Name == name {
			return &s.Tables[i]
		}
	}
	return nil
}

// FindColumn returns a pointer to the named column on a table, or nil if not present.
func (t *Table) FindColumn(name string) *Column {
	for i := range t.Columns {
		if t.Columns[i].Name == name {
			return &t.Columns[i]
		}
	}
	return nil
}
