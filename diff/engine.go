package diff

import (
	"fmt"
	"slices"

	"github.com/ondrej-li/schematic/snapshot"
)

// Compare computes a deterministic, live-safe migration Plan transforming from -> to.
func Compare(from, to *snapshot.Snapshot) *Plan {
	if from == nil {
		from = snapshot.Empty()
	}
	if to == nil {
		to = snapshot.Empty()
	}
	from.Normalize()
	to.Normalize()

	plan := &Plan{
		FromRelease: from.Release,
		ToRelease:   to.Release,
		FromDigest:  from.Digest,
		ToDigest:    to.Digest,
	}

	diffExtensions(from, to, plan)
	diffFunctions(from, to, plan)
	diffTables(from, to, plan)

	return plan
}

func diffExtensions(from, to *snapshot.Snapshot, plan *Plan) {
	existing := make(map[string]bool, len(from.Extensions))
	for _, ext := range from.Extensions {
		existing[ext.Name] = true
	}
	for _, ext := range to.Extensions {
		if !existing[ext.Name] {
			extCopy := ext
			plan.Operations = append(plan.Operations, Operation{
				Kind:      OpCreateExtension,
				Phase:     PhaseA,
				Schema:    ext.Schema,
				Summary:   fmt.Sprintf("CREATE EXTENSION IF NOT EXISTS %s", ext.Name),
				Extension: &extCopy,
			})
		}
	}
}

func diffFunctions(from, to *snapshot.Snapshot, plan *Plan) {
	existing := make(map[string]snapshot.Function, len(from.Functions))
	for _, fn := range from.Functions {
		existing[fnKey(fn)] = fn
	}
	for _, fn := range to.Functions {
		oldFn, ok := existing[fnKey(fn)]
		if !ok || functionsDiffer(oldFn, fn) {
			fnCopy := fn
			plan.Operations = append(plan.Operations, Operation{
				Kind:     OpCreateOrReplaceFunction,
				Phase:    PhaseA,
				Schema:   fn.Schema,
				Summary:  fmt.Sprintf("CREATE OR REPLACE FUNCTION %s.%s(%s)", fn.Schema, fn.Name, fn.Args),
				Function: &fnCopy,
			})
		}
	}
}

func fnKey(fn snapshot.Function) string {
	return fn.Schema + "." + fn.Name + "(" + fn.Args + ")"
}

func functionsDiffer(a, b snapshot.Function) bool {
	if a.Definition != "" && b.Definition != "" {
		return snapshot.NormalizeWhitespace(a.Definition) != snapshot.NormalizeWhitespace(b.Definition)
	}
	return snapshot.NormalizeWhitespace(a.Body) != snapshot.NormalizeWhitespace(b.Body) ||
		a.Returns != b.Returns ||
		a.Language != b.Language ||
		a.Volatility != b.Volatility
}

func diffTables(from, to *snapshot.Snapshot, plan *Plan) {
	fromTables := make(map[string]snapshot.Table, len(from.Tables))
	for _, t := range from.Tables {
		fromTables[t.Name] = t
	}
	toTables := make(map[string]snapshot.Table, len(to.Tables))
	for _, t := range to.Tables {
		toTables[t.Name] = t
	}

	// 1. Collect newly created tables and order them by FK dependency.
	var newTables []snapshot.Table
	for _, t := range to.Tables {
		if _, ok := fromTables[t.Name]; !ok {
			newTables = append(newTables, t)
		}
	}
	for _, t := range OrderTablesByFK(newTables) {
		tCopy := t
		lockTimeout := tableLockTimeout(t)
		plan.Operations = append(plan.Operations, Operation{
			Kind:        OpCreateTable,
			Phase:       PhaseA,
			Schema:      t.Schema,
			Table:       t.Name,
			Summary:     fmt.Sprintf("CREATE TABLE %s.%s", t.Schema, t.Name),
			LockTimeout: lockTimeout,
			TableDef:    &tCopy,
		})
		// Emit indexes for newly created tables.
		for _, idx := range t.Indexes {
			idxCopy := idx
			phase := PhaseB
			if !idx.Concurrently {
				phase = PhaseA
			}
			plan.Operations = append(plan.Operations, Operation{
				Kind:    OpCreateIndex,
				Phase:   phase,
				Schema:  t.Schema,
				Table:   t.Name,
				Summary: fmt.Sprintf("CREATE INDEX %s ON %s.%s", idx.Name, t.Schema, t.Name),
				Index:   &idxCopy,
			})
		}
		// Emit triggers for newly created tables.
		for _, tr := range t.Triggers {
			trCopy := tr
			plan.Operations = append(plan.Operations, Operation{
				Kind:    OpCreateTrigger,
				Phase:   PhaseA,
				Schema:  t.Schema,
				Table:   t.Name,
				Summary: fmt.Sprintf("CREATE TRIGGER %s ON %s.%s", tr.Name, t.Schema, t.Name),
				Trigger: &trCopy,
			})
		}
		// Emit Phase C backfills if declared.
		for _, bf := range t.Backfills {
			bfCopy := bf
			plan.Operations = append(plan.Operations, Operation{
				Kind:     OpBackfill,
				Phase:    PhaseC,
				Schema:   t.Schema,
				Table:    t.Name,
				Summary:  fmt.Sprintf("BACKFILL %s on %s.%s", bf.ID, t.Schema, t.Name),
				Backfill: &bfCopy,
			})
		}
	}

	// 2. Diff existing tables present in both snapshots.
	for _, toTbl := range to.Tables {
		fromTbl, ok := fromTables[toTbl.Name]
		if !ok {
			continue
		}
		diffExistingTable(from, fromTbl, toTbl, plan)
	}

	// 3. Dropped tables (always marked Destructive).
	for _, fromTbl := range from.Tables {
		if _, ok := toTables[fromTbl.Name]; !ok {
			plan.Operations = append(plan.Operations, Operation{
				Kind:        OpDropTable,
				Phase:       PhaseA,
				Schema:      fromTbl.Schema,
				Table:       fromTbl.Name,
				Summary:     fmt.Sprintf("DROP TABLE %s.%s (destructive)", fromTbl.Schema, fromTbl.Name),
				Destructive: true,
			})
		}
	}
}

func diffExistingTable(from *snapshot.Snapshot, fromTbl, toTbl snapshot.Table, plan *Plan) {
	lockTimeout := tableLockTimeout(toTbl)

	fromCols := make(map[string]snapshot.Column, len(fromTbl.Columns))
	for _, c := range fromTbl.Columns {
		fromCols[c.Name] = c
	}
	toCols := make(map[string]snapshot.Column, len(toTbl.Columns))
	for _, c := range toTbl.Columns {
		toCols[c.Name] = c
	}

	// Track explicit renames (x-db-renamed-from) first.
	renamedOldCols := make(map[string]bool)
	for _, toCol := range toTbl.Columns {
		if toCol.RenamedFrom == "" {
			continue
		}
		if _, existsNew := fromCols[toCol.Name]; existsNew {
			continue
		}
		if oldCol, existsOld := fromCols[toCol.RenamedFrom]; existsOld {
			renamedOldCols[toCol.RenamedFrom] = true
			plan.Operations = append(plan.Operations, Operation{
				Kind:        OpRenameColumn,
				Phase:       PhaseA,
				Schema:      toTbl.Schema,
				Table:       toTbl.Name,
				OldName:     toCol.RenamedFrom,
				NewName:     toCol.Name,
				LockTimeout: lockTimeout,
				Summary:     fmt.Sprintf("ALTER TABLE %s.%s RENAME COLUMN %s TO %s", toTbl.Schema, toTbl.Name, toCol.RenamedFrom, toCol.Name),
			})
			// Map the renamed column under its new name for any subsequent type/default diff.
			oldCol.Name = toCol.Name
			fromCols[toCol.Name] = oldCol
		}
	}

	// Bundle column additions and alterations into a single ALTER TABLE statement per table.
	var safeActions []AlterAction
	var destructiveActions []AlterAction

	for _, toCol := range toTbl.Columns {
		fromCol, exists := fromCols[toCol.Name]
		if !exists {
			colCopy := toCol
			safeActions = append(safeActions, AlterAction{
				Kind:   "add_column",
				Column: &colCopy,
			})
			continue
		}

		if fromCol.Type != toCol.Type {
			safe := IsSafeTypeWidening(fromCol.Type, toCol.Type)
			colCopy := toCol
			act := AlterAction{
				Kind:        "alter_type",
				Column:      &colCopy,
				OldType:     fromCol.Type,
				NewType:     toCol.Type,
				Destructive: !safe,
			}
			if safe {
				safeActions = append(safeActions, act)
			} else {
				destructiveActions = append(destructiveActions, act)
			}
		}

		if fromCol.Default != toCol.Default {
			colCopy := toCol
			if toCol.Default == "" {
				safeActions = append(safeActions, AlterAction{
					Kind:   "drop_default",
					Column: &colCopy,
				})
			} else {
				safeActions = append(safeActions, AlterAction{
					Kind:       "set_default",
					Column:     &colCopy,
					NewDefault: toCol.Default,
				})
			}
		}

		if fromCol.Nullable != toCol.Nullable {
			colCopy := toCol
			if toCol.Nullable {
				safeActions = append(safeActions, AlterAction{
					Kind:   "drop_not_null",
					Column: &colCopy,
				})
			} else {
				safeActions = append(safeActions, AlterAction{
					Kind:   "set_not_null",
					Column: &colCopy,
				})
			}
		}
	}

	if len(safeActions) > 0 {
		plan.Operations = append(plan.Operations, Operation{
			Kind:        OpAlterTableBundle,
			Phase:       PhaseA,
			Schema:      toTbl.Schema,
			Table:       toTbl.Name,
			LockTimeout: lockTimeout,
			Actions:     safeActions,
			Summary:     fmt.Sprintf("ALTER TABLE %s.%s (%d bundled action(s))", toTbl.Schema, toTbl.Name, len(safeActions)),
		})
	}
	if len(destructiveActions) > 0 {
		plan.Operations = append(plan.Operations, Operation{
			Kind:        OpAlterTableBundle,
			Phase:       PhaseA,
			Schema:      toTbl.Schema,
			Table:       toTbl.Name,
			LockTimeout: lockTimeout,
			Actions:     destructiveActions,
			Destructive: true,
			Summary:     fmt.Sprintf("ALTER TABLE %s.%s (%d destructive type alteration(s))", toTbl.Schema, toTbl.Name, len(destructiveActions)),
		})
	}

	// Dropped columns (always Destructive).
	for _, fromCol := range fromTbl.Columns {
		if renamedOldCols[fromCol.Name] {
			continue
		}
		if _, ok := toCols[fromCol.Name]; !ok {
			plan.Operations = append(plan.Operations, Operation{
				Kind:        OpDropColumn,
				Phase:       PhaseA,
				Schema:      toTbl.Schema,
				Table:       toTbl.Name,
				ColumnName:  fromCol.Name,
				LockTimeout: lockTimeout,
				Destructive: true,
				Summary:     fmt.Sprintf("ALTER TABLE %s.%s DROP COLUMN %s (destructive)", toTbl.Schema, toTbl.Name, fromCol.Name),
			})
		}
	}

	diffConstraints(fromTbl, toTbl, lockTimeout, plan)
	diffIndexes(fromTbl, toTbl, plan)
	diffTriggers(fromTbl, toTbl, lockTimeout, plan)
	diffBackfills(from.AppliedBackfills, fromTbl, toTbl, plan)
}

func diffConstraints(fromTbl, toTbl snapshot.Table, lockTimeout string, plan *Plan) {
	fromMap := make(map[string]snapshot.Constraint, len(fromTbl.Constraints))
	for _, c := range fromTbl.Constraints {
		fromMap[c.Name] = c
	}
	toMap := make(map[string]snapshot.Constraint, len(toTbl.Constraints))
	for _, c := range toTbl.Constraints {
		toMap[c.Name] = c
	}

	for _, toC := range toTbl.Constraints {
		fromC, exists := fromMap[toC.Name]
		if exists && constraintsEqual(fromC, toC) {
			// If live DB has an unvalidated constraint, schedule Phase B validation.
			if fromC.NotValid {
				cCopy := toC
				plan.Operations = append(plan.Operations, Operation{
					Kind:       OpValidateConstraint,
					Phase:      PhaseB,
					Schema:     toTbl.Schema,
					Table:      toTbl.Name,
					Constraint: &cCopy,
					Summary:    fmt.Sprintf("ALTER TABLE %s.%s VALIDATE CONSTRAINT %s", toTbl.Schema, toTbl.Name, toC.Name),
				})
			}
			continue
		}

		if exists {
			// Modified constraint: drop old then add new.
			oldCopy := fromC
			plan.Operations = append(plan.Operations, Operation{
				Kind:        OpDropConstraint,
				Phase:       PhaseA,
				Schema:      toTbl.Schema,
				Table:       toTbl.Name,
				LockTimeout: lockTimeout,
				Constraint:  &oldCopy,
				Destructive: fromC.Type == snapshot.ConstraintPrimaryKey,
				Summary:     fmt.Sprintf("ALTER TABLE %s.%s DROP CONSTRAINT %s (replace)", toTbl.Schema, toTbl.Name, fromC.Name),
			})
		}

		cCopy := toC
		needsValidation := toC.Type == snapshot.ConstraintCheck || toC.Type == snapshot.ConstraintForeignKey
		if needsValidation {
			cCopy.NotValid = true
		}
		plan.Operations = append(plan.Operations, Operation{
			Kind:        OpAddConstraint,
			Phase:       PhaseA,
			Schema:      toTbl.Schema,
			Table:       toTbl.Name,
			LockTimeout: lockTimeout,
			Constraint:  &cCopy,
			Summary:     fmt.Sprintf("ALTER TABLE %s.%s ADD CONSTRAINT %s", toTbl.Schema, toTbl.Name, toC.Name),
		})
		if needsValidation {
			valCopy := toC
			plan.Operations = append(plan.Operations, Operation{
				Kind:       OpValidateConstraint,
				Phase:      PhaseB,
				Schema:     toTbl.Schema,
				Table:      toTbl.Name,
				Constraint: &valCopy,
				Summary:    fmt.Sprintf("ALTER TABLE %s.%s VALIDATE CONSTRAINT %s", toTbl.Schema, toTbl.Name, toC.Name),
			})
		}
	}

	for _, fromC := range fromTbl.Constraints {
		if _, exists := toMap[fromC.Name]; !exists {
			oldCopy := fromC
			plan.Operations = append(plan.Operations, Operation{
				Kind:        OpDropConstraint,
				Phase:       PhaseA,
				Schema:      toTbl.Schema,
				Table:       toTbl.Name,
				LockTimeout: lockTimeout,
				Constraint:  &oldCopy,
				Destructive: fromC.Type == snapshot.ConstraintPrimaryKey || fromC.Type == snapshot.ConstraintUnique,
				Summary:     fmt.Sprintf("ALTER TABLE %s.%s DROP CONSTRAINT %s", toTbl.Schema, toTbl.Name, fromC.Name),
			})
		}
	}
}

func constraintsEqual(a, b snapshot.Constraint) bool {
	return a.Name == b.Name &&
		a.Type == b.Type &&
		slices.Equal(a.Columns, b.Columns) &&
		a.RefTable == b.RefTable &&
		slices.Equal(a.RefColumns, b.RefColumns) &&
		a.OnDelete == b.OnDelete &&
		a.OnUpdate == b.OnUpdate &&
		a.Expression == b.Expression
}

func diffIndexes(fromTbl, toTbl snapshot.Table, plan *Plan) {
	fromMap := make(map[string]snapshot.Index, len(fromTbl.Indexes))
	for _, idx := range fromTbl.Indexes {
		fromMap[idx.Name] = idx
	}
	toMap := make(map[string]snapshot.Index, len(toTbl.Indexes))
	for _, idx := range toTbl.Indexes {
		toMap[idx.Name] = idx
	}

	for _, toIdx := range toTbl.Indexes {
		fromIdx, exists := fromMap[toIdx.Name]
		if exists && !fromIdx.Invalid && indexesEqual(fromIdx, toIdx) {
			continue
		}
		if exists {
			// Either definition changed OR live DB index is invalid (!indisvalid): drop then rebuild.
			oldCopy := fromIdx
			reason := "rebuild"
			if fromIdx.Invalid {
				reason = "cleanup invalid index"
			}
			plan.Operations = append(plan.Operations, Operation{
				Kind:    OpDropIndex,
				Phase:   PhaseB,
				Schema:  toTbl.Schema,
				Table:   toTbl.Name,
				Index:   &oldCopy,
				Summary: fmt.Sprintf("DROP INDEX CONCURRENTLY %s.%s (%s)", toTbl.Schema, fromIdx.Name, reason),
			})
		}
		newCopy := toIdx
		phase := PhaseB
		if !toIdx.Concurrently {
			phase = PhaseA
		}
		plan.Operations = append(plan.Operations, Operation{
			Kind:    OpCreateIndex,
			Phase:   phase,
			Schema:  toTbl.Schema,
			Table:   toTbl.Name,
			Index:   &newCopy,
			Summary: fmt.Sprintf("CREATE INDEX %s ON %s.%s", toIdx.Name, toTbl.Schema, toTbl.Name),
		})
	}

	for _, fromIdx := range fromTbl.Indexes {
		if _, exists := toMap[fromIdx.Name]; !exists {
			oldCopy := fromIdx
			plan.Operations = append(plan.Operations, Operation{
				Kind:    OpDropIndex,
				Phase:   PhaseB,
				Schema:  toTbl.Schema,
				Table:   toTbl.Name,
				Index:   &oldCopy,
				Summary: fmt.Sprintf("DROP INDEX CONCURRENTLY %s.%s", toTbl.Schema, fromIdx.Name),
			})
		}
	}
}

func indexesEqual(a, b snapshot.Index) bool {
	return a.Name == b.Name &&
		a.Method == b.Method &&
		a.Unique == b.Unique &&
		a.Where == b.Where &&
		slices.Equal(a.Columns, b.Columns)
}

func diffTriggers(fromTbl, toTbl snapshot.Table, lockTimeout string, plan *Plan) {
	fromMap := make(map[string]snapshot.Trigger, len(fromTbl.Triggers))
	for _, tr := range fromTbl.Triggers {
		fromMap[tr.Name] = tr
	}
	toMap := make(map[string]snapshot.Trigger, len(toTbl.Triggers))
	for _, tr := range toTbl.Triggers {
		toMap[tr.Name] = tr
	}

	for _, toTr := range toTbl.Triggers {
		fromTr, exists := fromMap[toTr.Name]
		if exists && triggersEqual(fromTr, toTr) {
			continue
		}
		if exists {
			oldCopy := fromTr
			plan.Operations = append(plan.Operations, Operation{
				Kind:        OpDropTrigger,
				Phase:       PhaseA,
				Schema:      toTbl.Schema,
				Table:       toTbl.Name,
				LockTimeout: lockTimeout,
				Trigger:     &oldCopy,
				Summary:     fmt.Sprintf("DROP TRIGGER %s ON %s.%s", fromTr.Name, toTbl.Schema, toTbl.Name),
			})
		}
		newCopy := toTr
		plan.Operations = append(plan.Operations, Operation{
			Kind:        OpCreateTrigger,
			Phase:       PhaseA,
			Schema:      toTbl.Schema,
			Table:       toTbl.Name,
			LockTimeout: lockTimeout,
			Trigger:     &newCopy,
			Summary:     fmt.Sprintf("CREATE TRIGGER %s ON %s.%s", toTr.Name, toTbl.Schema, toTbl.Name),
		})
	}

	for _, fromTr := range fromTbl.Triggers {
		if _, exists := toMap[fromTr.Name]; !exists {
			oldCopy := fromTr
			plan.Operations = append(plan.Operations, Operation{
				Kind:        OpDropTrigger,
				Phase:       PhaseA,
				Schema:      toTbl.Schema,
				Table:       toTbl.Name,
				LockTimeout: lockTimeout,
				Trigger:     &oldCopy,
				Summary:     fmt.Sprintf("DROP TRIGGER %s ON %s.%s", fromTr.Name, toTbl.Schema, toTbl.Name),
			})
		}
	}
}

func triggersEqual(a, b snapshot.Trigger) bool {
	return a.Name == b.Name &&
		a.Timing == b.Timing &&
		a.ForEach == b.ForEach &&
		a.Function == b.Function &&
		a.When == b.When &&
		slices.Equal(a.Events, b.Events)
}

func diffBackfills(appliedIDs []string, fromTbl, toTbl snapshot.Table, plan *Plan) {
	seen := make(map[string]bool, len(fromTbl.Backfills)+len(appliedIDs))
	for _, id := range appliedIDs {
		seen[id] = true
	}
	for _, bf := range fromTbl.Backfills {
		seen[bf.ID] = true
	}
	for _, bf := range toTbl.Backfills {
		if !seen[bf.ID] {
			bfCopy := bf
			plan.Operations = append(plan.Operations, Operation{
				Kind:     OpBackfill,
				Phase:    PhaseC,
				Schema:   toTbl.Schema,
				Table:    toTbl.Name,
				Backfill: &bfCopy,
				Summary:  fmt.Sprintf("BACKFILL %s on %s.%s", bf.ID, toTbl.Schema, toTbl.Name),
			})
		}
	}
}

func tableLockTimeout(t snapshot.Table) string {
	if t.Migration != nil && t.Migration.LockTimeout != "" {
		return t.Migration.LockTimeout
	}
	return "2s"
}
