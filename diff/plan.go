package diff

import "github.com/ondrej-li/schematic/snapshot"

type Phase string

const (
	PhaseA Phase = "phase_a_transactional"
	PhaseB Phase = "phase_b_non_transactional"
	PhaseC Phase = "phase_c_backfills"
)

type OpKind string

const (
	OpCreateExtension         OpKind = "create_extension"
	OpCreateOrReplaceFunction OpKind = "create_or_replace_function"
	OpDropFunction            OpKind = "drop_function"
	OpCreateTable             OpKind = "create_table"
	OpDropTable               OpKind = "drop_table"
	OpRebuildTable            OpKind = "rebuild_table"
	OpRenameColumn            OpKind = "rename_column"
	OpAlterTableBundle        OpKind = "alter_table_bundle"
	OpDropColumn              OpKind = "drop_column"
	OpAddConstraint           OpKind = "add_constraint"
	OpDropConstraint          OpKind = "drop_constraint"
	OpValidateConstraint      OpKind = "validate_constraint"
	OpCreateIndex             OpKind = "create_index"
	OpDropIndex               OpKind = "drop_index"
	OpCreateTrigger           OpKind = "create_trigger"
	OpDropTrigger             OpKind = "drop_trigger"
	OpBackfill                OpKind = "backfill"
)

// AlterAction represents a single sub-clause inside a bundled ALTER TABLE statement.
type AlterAction struct {
	Kind        string           `json:"kind"` // add_column, alter_type, set_default, drop_default, set_not_null, drop_not_null
	Column      *snapshot.Column `json:"column,omitempty"`
	OldType     string           `json:"old_type,omitempty"`
	NewType     string           `json:"new_type,omitempty"`
	NewDefault  string           `json:"new_default,omitempty"`
	Destructive bool             `json:"destructive,omitempty"`
}

// Operation is a single atomic DDL or backfill step in a migration Plan.
type Operation struct {
	Kind         OpKind               `json:"kind"`
	Phase        Phase                `json:"phase"`
	Schema       string               `json:"schema,omitempty"`
	Table        string               `json:"table,omitempty"`
	Summary      string               `json:"summary"`
	Destructive  bool                 `json:"destructive,omitempty"`
	LockTimeout  string               `json:"lock_timeout,omitempty"`
	Extension    *snapshot.Extension  `json:"extension,omitempty"`
	Function     *snapshot.Function   `json:"function,omitempty"`
	TableDef     *snapshot.Table      `json:"table_def,omitempty"`
	FromTableDef *snapshot.Table      `json:"from_table_def,omitempty"`
	ColumnMap    map[string]string    `json:"column_map,omitempty"` // newCol -> oldCol for table rebuilds
	OldName      string               `json:"old_name,omitempty"`
	NewName      string               `json:"new_name,omitempty"`
	ColumnName   string               `json:"column_name,omitempty"`
	Actions      []AlterAction        `json:"actions,omitempty"`
	Constraint   *snapshot.Constraint `json:"constraint,omitempty"`
	Index        *snapshot.Index      `json:"index,omitempty"`
	Trigger      *snapshot.Trigger    `json:"trigger,omitempty"`
	Backfill     *snapshot.Backfill   `json:"backfill,omitempty"`
}

// Plan is the deterministic output of comparing two Snapshots.
type Plan struct {
	Dialect     snapshot.Dialect `json:"dialect,omitempty"`
	FromRelease string           `json:"from_release,omitempty"`
	ToRelease   string           `json:"to_release,omitempty"`
	FromDigest  string           `json:"from_digest"`
	ToDigest    string           `json:"to_digest"`
	Operations  []Operation      `json:"operations"`
}

func (p *Plan) IsEmpty() bool {
	return len(p.Operations) == 0
}

func (p *Plan) HasDestructive() bool {
	for _, op := range p.Operations {
		if op.Destructive {
			return true
		}
	}
	return false
}

func (p *Plan) DestructiveOps() []Operation {
	var out []Operation
	for _, op := range p.Operations {
		if op.Destructive {
			out = append(out, op)
		}
	}
	return out
}

func (p *Plan) OpsByPhase(phase Phase) []Operation {
	var out []Operation
	for _, op := range p.Operations {
		if op.Phase == phase {
			out = append(out, op)
		}
	}
	return out
}
