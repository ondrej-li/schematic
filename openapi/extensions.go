package openapi

import (
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Document models the relevant OpenAPI 3.1 structure + schematic x-db-* extensions.
type Document struct {
	OpenAPI    string          `yaml:"openapi" json:"openapi"`
	Info       Info            `yaml:"info" json:"info"`
	Dialect    string          `yaml:"x-db-dialect,omitempty" json:"x-db-dialect,omitempty"`
	Extensions []ExtensionSpec `yaml:"x-db-extensions,omitempty" json:"x-db-extensions,omitempty"`
	Functions  []FunctionSpec  `yaml:"x-db-functions,omitempty" json:"x-db-functions,omitempty"`
	Components Components      `yaml:"components" json:"components"`
}

type Info struct {
	Title   string `yaml:"title" json:"title"`
	Version string `yaml:"version" json:"version"`
}

type Components struct {
	Schemas map[string]*Schema `yaml:"schemas" json:"schemas"`
}

// ExtensionSpec supports either a bare string ("postgis") or an object ({name, schema}).
type ExtensionSpec struct {
	Name   string `yaml:"name" json:"name"`
	Schema string `yaml:"schema,omitempty" json:"schema,omitempty"`
}

func (e *ExtensionSpec) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		e.Name = value.Value
		return nil
	}
	type alias ExtensionSpec
	var a alias
	if err := value.Decode(&a); err != nil {
		return err
	}
	*e = ExtensionSpec(a)
	return nil
}

func (e ExtensionSpec) MarshalYAML() (any, error) {
	if e.Schema == "" || e.Schema == "public" {
		return e.Name, nil
	}
	type alias ExtensionSpec
	return alias(e), nil
}

func (e ExtensionSpec) MarshalJSON() ([]byte, error) {
	if e.Schema == "" || e.Schema == "public" {
		return json.Marshal(e.Name)
	}
	type alias ExtensionSpec
	return json.Marshal(alias(e))
}

type FunctionSpec struct {
	Name       string `yaml:"name" json:"name"`
	Schema     string `yaml:"schema,omitempty" json:"schema,omitempty"`
	Args       string `yaml:"args,omitempty" json:"args,omitempty"`
	Returns    string `yaml:"returns,omitempty" json:"returns,omitempty"`
	Language   string `yaml:"language,omitempty" json:"language,omitempty"`
	Volatility string `yaml:"volatility,omitempty" json:"volatility,omitempty"`
	Body       string `yaml:"body,omitempty" json:"body,omitempty"`
	Definition string `yaml:"definition,omitempty" json:"definition,omitempty"`
}

// TableSpec supports either a bare string ("timber_lots") or an object ({name, schema}).
type TableSpec struct {
	Name   string `yaml:"name" json:"name"`
	Schema string `yaml:"schema,omitempty" json:"schema,omitempty"`
}

func (t *TableSpec) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		t.Name = value.Value
		return nil
	}
	type alias TableSpec
	var a alias
	if err := value.Decode(&a); err != nil {
		return err
	}
	*t = TableSpec(a)
	return nil
}

func (t TableSpec) MarshalYAML() (any, error) {
	if t.Schema == "" {
		return t.Name, nil
	}
	type alias TableSpec
	return alias(t), nil
}

func (t TableSpec) MarshalJSON() ([]byte, error) {
	if t.Schema == "" {
		return json.Marshal(t.Name)
	}
	type alias TableSpec
	return json.Marshal(alias(t))
}

// SchemaType handles OpenAPI 3.0 ("string") and OpenAPI 3.1 (["string", "null"]).
type SchemaType struct {
	Primary  string
	Nullable bool
}

func (st SchemaType) IsZero() bool {
	return st.Primary == "" && !st.Nullable
}

func (st *SchemaType) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		st.Primary = value.Value
		return nil
	case yaml.SequenceNode:
		var types []string
		if err := value.Decode(&types); err != nil {
			return err
		}
		for _, t := range types {
			if t == "null" {
				st.Nullable = true
			} else if st.Primary == "" {
				st.Primary = t
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported schema type YAML node kind: %v", value.Kind)
	}
}

func (st SchemaType) MarshalYAML() (any, error) {
	if st.Nullable && st.Primary != "" {
		return []string{st.Primary, "null"}, nil
	}
	return st.Primary, nil
}

func (st SchemaType) MarshalJSON() ([]byte, error) {
	if st.Nullable && st.Primary != "" {
		return json.Marshal([]string{st.Primary, "null"})
	}
	return json.Marshal(st.Primary)
}

// Schema represents an OpenAPI 3.1 schema object or property.
type Schema struct {
	Ref         string             `yaml:"$ref,omitempty" json:"$ref,omitempty"`
	Type        SchemaType         `yaml:"type,omitempty" json:"type,omitzero"`
	Format      string             `yaml:"format,omitempty" json:"format,omitempty"`
	Description string             `yaml:"description,omitempty" json:"description,omitempty"`
	Nullable    *bool              `yaml:"nullable,omitempty" json:"nullable,omitempty"`
	Enum        []any              `yaml:"enum,omitempty" json:"enum,omitempty"`
	Default     any                `yaml:"default,omitempty" json:"default,omitempty"`
	Required    []string           `yaml:"required,omitempty" json:"required,omitempty"`
	Properties  map[string]*Schema `yaml:"properties,omitempty" json:"properties,omitempty"`
	AllOf       []*Schema          `yaml:"allOf,omitempty" json:"allOf,omitempty"`

	// Schema-level DB extensions
	DBTable       *TableSpec       `yaml:"x-db-table,omitempty" json:"x-db-table,omitempty"`
	DBIndexes     []IndexSpec      `yaml:"x-db-indexes,omitempty" json:"x-db-indexes,omitempty"`
	DBConstraints []ConstraintSpec `yaml:"x-db-constraints,omitempty" json:"x-db-constraints,omitempty"`
	DBTriggers    []TriggerSpec    `yaml:"x-db-triggers,omitempty" json:"x-db-triggers,omitempty"`
	DBBackfills   []BackfillSpec   `yaml:"x-db-backfills,omitempty" json:"x-db-backfills,omitempty"`
	Migration     *MigrationSpec   `yaml:"x-migration,omitempty" json:"x-migration,omitempty"`

	// Property-level DB extensions
	Visibility      string          `yaml:"x-visibility,omitempty" json:"x-visibility,omitempty"`
	DBColumn        string          `yaml:"x-db-column,omitempty" json:"x-db-column,omitempty"`
	DBType          string          `yaml:"x-db-type,omitempty" json:"x-db-type,omitempty"`
	DBPK            bool            `yaml:"x-db-pk,omitempty" json:"x-db-pk,omitempty"`
	DBAutoIncrement bool            `yaml:"x-db-auto-increment,omitempty" json:"x-db-auto-increment,omitempty"`
	DBFK            *ForeignKeySpec `yaml:"x-db-fk,omitempty" json:"x-db-fk,omitempty"`
	DBDefault       string          `yaml:"x-db-default,omitempty" json:"x-db-default,omitempty"`
	DBUnique        bool            `yaml:"x-db-unique,omitempty" json:"x-db-unique,omitempty"`
	DBIndex         *PropIndexSpec  `yaml:"x-db-index,omitempty" json:"x-db-index,omitempty"`
	DBRenamedFrom   string          `yaml:"x-db-renamed-from,omitempty" json:"x-db-renamed-from,omitempty"`
}

type IndexMigrationSpec struct {
	Concurrently *bool `yaml:"concurrently,omitempty" json:"concurrently,omitempty"`
}

type IndexSpec struct {
	Name      string              `yaml:"name,omitempty" json:"name,omitempty"`
	Columns   []string            `yaml:"columns" json:"columns"`
	Method    string              `yaml:"method,omitempty" json:"method,omitempty"`
	Unique    bool                `yaml:"unique,omitempty" json:"unique,omitempty"`
	Where     string              `yaml:"where,omitempty" json:"where,omitempty"`
	Migration *IndexMigrationSpec `yaml:"migration,omitempty" json:"migration,omitempty"`
}

// PropIndexSpec supports `x-db-index: true` or an object `{name, method, unique, where, concurrently}`.
type PropIndexSpec struct {
	Enabled      bool   `yaml:"-" json:"-"`
	Name         string `yaml:"name,omitempty" json:"name,omitempty"`
	Method       string `yaml:"method,omitempty" json:"method,omitempty"`
	Unique       bool   `yaml:"unique,omitempty" json:"unique,omitempty"`
	Where        string `yaml:"where,omitempty" json:"where,omitempty"`
	Concurrently *bool  `yaml:"concurrently,omitempty" json:"concurrently,omitempty"`
}

func (p *PropIndexSpec) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		var b bool
		if err := value.Decode(&b); err != nil {
			return err
		}
		p.Enabled = b
		return nil
	}
	type alias PropIndexSpec
	var a alias
	if err := value.Decode(&a); err != nil {
		return err
	}
	*p = PropIndexSpec(a)
	p.Enabled = true
	return nil
}

func (p PropIndexSpec) MarshalYAML() (any, error) {
	if p.Name == "" && p.Method == "" && !p.Unique && p.Where == "" && p.Concurrently == nil {
		return p.Enabled, nil
	}
	type alias PropIndexSpec
	return alias(p), nil
}

func (p PropIndexSpec) MarshalJSON() ([]byte, error) {
	if p.Name == "" && p.Method == "" && !p.Unique && p.Where == "" && p.Concurrently == nil {
		return json.Marshal(p.Enabled)
	}
	type alias PropIndexSpec
	return json.Marshal(alias(p))
}

// ForeignKeySpec supports shorthand "users(id)" / "users(id) ON DELETE CASCADE" or an object.
type ForeignKeySpec struct {
	Name     string `yaml:"name,omitempty" json:"name,omitempty"`
	Schema   string `yaml:"schema,omitempty" json:"schema,omitempty"`
	Table    string `yaml:"table" json:"table"`
	Column   string `yaml:"column" json:"column"`
	OnDelete string `yaml:"on_delete,omitempty" json:"on_delete,omitempty"`
	OnUpdate string `yaml:"on_update,omitempty" json:"on_update,omitempty"`
	NotValid bool   `yaml:"not_valid,omitempty" json:"not_valid,omitempty"`
}

func (fk *ForeignKeySpec) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		return parseFKShorthand(value.Value, fk)
	}
	type alias ForeignKeySpec
	var a alias
	if err := value.Decode(&a); err != nil {
		return err
	}
	*fk = ForeignKeySpec(a)
	return nil
}

func (fk ForeignKeySpec) shorthand() string {
	tbl := fk.Table
	if fk.Schema != "" {
		tbl = fk.Schema + "." + tbl
	}
	s := fmt.Sprintf("%s(%s)", tbl, fk.Column)
	if fk.OnDelete != "" {
		s += " ON DELETE " + fk.OnDelete
	}
	if fk.OnUpdate != "" {
		s += " ON UPDATE " + fk.OnUpdate
	}
	return s
}

func (fk ForeignKeySpec) MarshalYAML() (any, error) {
	if fk.Name == "" && !fk.NotValid {
		return fk.shorthand(), nil
	}
	type alias ForeignKeySpec
	return alias(fk), nil
}

func (fk ForeignKeySpec) MarshalJSON() ([]byte, error) {
	if fk.Name == "" && !fk.NotValid {
		return json.Marshal(fk.shorthand())
	}
	type alias ForeignKeySpec
	return json.Marshal(alias(fk))
}

func parseFKShorthand(raw string, fk *ForeignKeySpec) error {
	s := strings.TrimSpace(raw)
	openIdx := strings.IndexByte(s, '(')
	closeIdx := strings.IndexByte(s, ')')
	if openIdx <= 0 || closeIdx <= openIdx+1 {
		return fmt.Errorf("invalid x-db-fk shorthand %q: expected 'table(column)'", raw)
	}
	tblPart := strings.TrimSpace(s[:openIdx])
	if sc, tbl, ok := strings.Cut(tblPart, "."); ok {
		fk.Schema = strings.TrimSpace(sc)
		fk.Table = strings.TrimSpace(tbl)
	} else {
		fk.Table = tblPart
	}
	fk.Column = strings.TrimSpace(s[openIdx+1 : closeIdx])

	rest := strings.ToUpper(strings.TrimSpace(s[closeIdx+1:]))
	if _, after, ok := strings.Cut(rest, "ON DELETE "); ok {
		fk.OnDelete = extractFKAction(after)
	}
	if _, after, ok := strings.Cut(rest, "ON UPDATE "); ok {
		fk.OnUpdate = extractFKAction(after)
	}
	return nil
}

func extractFKAction(s string) string {
	for _, action := range []string{"SET NULL", "SET DEFAULT", "NO ACTION", "CASCADE", "RESTRICT"} {
		if strings.HasPrefix(s, action) {
			return action
		}
	}
	return ""
}

type ConstraintSpec struct {
	Name       string   `yaml:"name" json:"name"`
	Type       string   `yaml:"type" json:"type"`
	Columns    []string `yaml:"columns,omitempty" json:"columns,omitempty"`
	RefSchema  string   `yaml:"ref_schema,omitempty" json:"ref_schema,omitempty"`
	RefTable   string   `yaml:"ref_table,omitempty" json:"ref_table,omitempty"`
	RefColumns []string `yaml:"ref_columns,omitempty" json:"ref_columns,omitempty"`
	OnDelete   string   `yaml:"on_delete,omitempty" json:"on_delete,omitempty"`
	OnUpdate   string   `yaml:"on_update,omitempty" json:"on_update,omitempty"`
	Expression string   `yaml:"expression,omitempty" json:"expression,omitempty"`
	NotValid   bool     `yaml:"not_valid,omitempty" json:"not_valid,omitempty"`
}

type TriggerSpec struct {
	Name     string   `yaml:"name" json:"name"`
	Timing   string   `yaml:"timing" json:"timing"`
	Events   []string `yaml:"events" json:"events"`
	ForEach  string   `yaml:"for_each,omitempty" json:"for_each,omitempty"`
	Function string   `yaml:"function" json:"function"`
	When     string   `yaml:"when,omitempty" json:"when,omitempty"`
}

type BackfillSpec struct {
	ID          string   `yaml:"id" json:"id"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	SQL         string   `yaml:"sql" json:"sql"`
	BatchSize   int      `yaml:"batch_size,omitempty" json:"batch_size,omitempty"`
	DependsOn   []string `yaml:"depends_on,omitempty" json:"depends_on,omitempty"`
}

type MigrationSpec struct {
	Strategy    string `yaml:"strategy,omitempty" json:"strategy,omitempty"`
	LockTimeout string `yaml:"lock_timeout,omitempty" json:"lock_timeout,omitempty"`
	Notes       string `yaml:"notes,omitempty" json:"notes,omitempty"`
}
