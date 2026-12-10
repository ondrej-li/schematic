package openapi

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Document models the relevant OpenAPI 3.1 structure + schematic x-db-* extensions.
type Document struct {
	OpenAPI    string          `yaml:"openapi"`
	Info       Info            `yaml:"info"`
	Extensions []ExtensionSpec `yaml:"x-db-extensions"`
	Functions  []FunctionSpec  `yaml:"x-db-functions"`
	Components Components      `yaml:"components"`
}

type Info struct {
	Title   string `yaml:"title"`
	Version string `yaml:"version"`
}

type Components struct {
	Schemas map[string]*Schema `yaml:"schemas"`
}

// ExtensionSpec supports either a bare string ("postgis") or an object ({name, schema}).
type ExtensionSpec struct {
	Name   string `yaml:"name"`
	Schema string `yaml:"schema"`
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

type FunctionSpec struct {
	Name       string `yaml:"name"`
	Schema     string `yaml:"schema"`
	Args       string `yaml:"args"`
	Returns    string `yaml:"returns"`
	Language   string `yaml:"language"`
	Volatility string `yaml:"volatility"`
	Body       string `yaml:"body"`
	Definition string `yaml:"definition"`
}

// TableSpec supports either a bare string ("timber_lots") or an object ({name, schema}).
type TableSpec struct {
	Name   string `yaml:"name"`
	Schema string `yaml:"schema"`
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

// SchemaType handles OpenAPI 3.0 ("string") and OpenAPI 3.1 (["string", "null"]).
type SchemaType struct {
	Primary  string
	Nullable bool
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

// Schema represents an OpenAPI 3.1 schema object or property.
type Schema struct {
	Ref         string             `yaml:"$ref"`
	Type        SchemaType         `yaml:"type"`
	Format      string             `yaml:"format"`
	Description string             `yaml:"description"`
	Nullable    *bool              `yaml:"nullable"`
	Enum        []any              `yaml:"enum"`
	Default     any                `yaml:"default"`
	Required    []string           `yaml:"required"`
	Properties  map[string]*Schema `yaml:"properties"`
	AllOf       []*Schema          `yaml:"allOf"`

	// Schema-level DB extensions
	DBTable       *TableSpec       `yaml:"x-db-table"`
	DBIndexes     []IndexSpec      `yaml:"x-db-indexes"`
	DBConstraints []ConstraintSpec `yaml:"x-db-constraints"`
	DBTriggers    []TriggerSpec    `yaml:"x-db-triggers"`
	DBBackfills   []BackfillSpec   `yaml:"x-db-backfills"`
	Migration     *MigrationSpec   `yaml:"x-migration"`

	// Property-level DB extensions
	Visibility    string          `yaml:"x-visibility"`
	DBColumn      string          `yaml:"x-db-column"`
	DBType        string          `yaml:"x-db-type"`
	DBPK          bool            `yaml:"x-db-pk"`
	DBFK          *ForeignKeySpec `yaml:"x-db-fk"`
	DBDefault     string          `yaml:"x-db-default"`
	DBUnique      bool            `yaml:"x-db-unique"`
	DBIndex       *PropIndexSpec  `yaml:"x-db-index"`
	DBRenamedFrom string          `yaml:"x-db-renamed-from"`
}

type IndexMigrationSpec struct {
	Concurrently *bool `yaml:"concurrently"`
}

type IndexSpec struct {
	Name      string              `yaml:"name"`
	Columns   []string            `yaml:"columns"`
	Method    string              `yaml:"method"`
	Unique    bool                `yaml:"unique"`
	Where     string              `yaml:"where"`
	Migration *IndexMigrationSpec `yaml:"migration"`
}

// PropIndexSpec supports `x-db-index: true` or an object `{name, method, unique, where, concurrently}`.
type PropIndexSpec struct {
	Enabled      bool   `yaml:"-"`
	Name         string `yaml:"name"`
	Method       string `yaml:"method"`
	Unique       bool   `yaml:"unique"`
	Where        string `yaml:"where"`
	Concurrently *bool  `yaml:"concurrently"`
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

// ForeignKeySpec supports shorthand "users(id)" / "users(id) ON DELETE CASCADE" or an object.
type ForeignKeySpec struct {
	Name     string `yaml:"name"`
	Table    string `yaml:"table"`
	Column   string `yaml:"column"`
	OnDelete string `yaml:"on_delete"`
	OnUpdate string `yaml:"on_update"`
	NotValid bool   `yaml:"not_valid"`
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

func parseFKShorthand(raw string, fk *ForeignKeySpec) error {
	s := strings.TrimSpace(raw)
	openIdx := strings.IndexByte(s, '(')
	closeIdx := strings.IndexByte(s, ')')
	if openIdx <= 0 || closeIdx <= openIdx+1 {
		return fmt.Errorf("invalid x-db-fk shorthand %q: expected 'table(column)'", raw)
	}
	fk.Table = strings.TrimSpace(s[:openIdx])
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
	Name       string   `yaml:"name"`
	Type       string   `yaml:"type"`
	Columns    []string `yaml:"columns"`
	RefTable   string   `yaml:"ref_table"`
	RefColumns []string `yaml:"ref_columns"`
	OnDelete   string   `yaml:"on_delete"`
	OnUpdate   string   `yaml:"on_update"`
	Expression string   `yaml:"expression"`
	NotValid   bool     `yaml:"not_valid"`
}

type TriggerSpec struct {
	Name     string   `yaml:"name"`
	Timing   string   `yaml:"timing"`
	Events   []string `yaml:"events"`
	ForEach  string   `yaml:"for_each"`
	Function string   `yaml:"function"`
	When     string   `yaml:"when"`
}

type BackfillSpec struct {
	ID          string   `yaml:"id"`
	Description string   `yaml:"description"`
	SQL         string   `yaml:"sql"`
	BatchSize   int      `yaml:"batch_size"`
	DependsOn   []string `yaml:"depends_on"`
}

type MigrationSpec struct {
	Strategy    string `yaml:"strategy"`
	LockTimeout string `yaml:"lock_timeout"`
	Notes       string `yaml:"notes"`
}
