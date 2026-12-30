package schema

import (
	"fmt"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

// applyPartitionExclusions strips child partition tables matching
// DumpConfig.ExcludePartitions so runtime-managed partitions (such as monthly
// time-range partitions) can be omitted from the dumped schema while keeping
// their parent `PARTITION BY` definitions intact.
//
// Excluding a parent also excludes nested sub-partitions and removes their
// indexes, constraints, triggers, sequences, and dependency edges.
// Because `SELECT` on a partitioned parent reads rows from its descendants, any
// dump.data rule targeting an excluded partition or a parent with excluded
// partitions is rejected rather than emitting INSERT statements that would fail
// on restore.
func (s *Schema) applyPartitionExclusions() error {
	matcher := newIdentifierGlobMatcher(s.DumpConfig.ExcludePartitions)
	if matcher.empty() {
		return nil
	}

	tree := newPartitionTree(s.Tables)
	var roots []string
	for _, parent := range tree.parents {
		if matcher.matches(parent.schema, parent.name) {
			roots = append(roots, parent.children...)
		}
	}
	excludedTables := tree.descendants(roots)

	if len(s.Data) > 0 {
		parentsWithExcludedPartitions := tree.ancestors(excludedTables)
		// A matching partitioned table can receive rows from partitions
		// outside the selected schemas, even if no child table was loaded.
		for _, table := range s.Tables {
			if table.PartitionKey.Valid && matcher.matches(table.Schema, table.Name) {
				parentsWithExcludedPartitions[table.SortKey()] = struct{}{}
			}
		}
		for _, data := range s.Data {
			key := data.SortKey()
			if _, ok := excludedTables[key]; ok {
				return fmt.Errorf("cannot dump data for excluded partition %s", key)
			}
			if _, ok := parentsWithExcludedPartitions[key]; ok {
				return fmt.Errorf("cannot dump data for partitioned table %s when its partitions are excluded", key)
			}
		}
	}

	if len(excludedTables) == 0 {
		return nil
	}

	tables := make([]*Table, 0, len(s.Tables))
	for _, table := range s.Tables {
		if _, ok := excludedTables[table.SortKey()]; !ok {
			tables = append(tables, table)
		}
	}
	s.Tables = tables

	indexes := make([]*Index, 0, len(s.Indexes))
	for _, index := range s.Indexes {
		tableKey := pgtools.Identifier(index.Schema, index.TableName)
		if _, ok := excludedTables[tableKey]; !ok {
			indexes = append(indexes, index)
		}
	}
	s.Indexes = indexes

	constraints := make([]*Constraint, 0, len(s.Constraints))
	for _, constraint := range s.Constraints {
		tableKey := pgtools.Identifier(constraint.Schema, constraint.TableName)
		if _, ok := excludedTables[tableKey]; !ok {
			constraints = append(constraints, constraint)
		}
	}
	s.Constraints = constraints

	triggers := make([]*Trigger, 0, len(s.Triggers))
	for _, trigger := range s.Triggers {
		tableKey := pgtools.Identifier(trigger.Schema, trigger.TableName)
		if _, ok := excludedTables[tableKey]; !ok {
			triggers = append(triggers, trigger)
		}
	}
	s.Triggers = triggers

	sequences := make([]*Sequence, 0, len(s.Sequences))
	for _, sequence := range s.Sequences {
		if sequence.TableName.Valid {
			tableKey := pgtools.Identifier(sequence.Schema, sequence.TableName.String)
			if _, ok := excludedTables[tableKey]; ok {
				continue
			}
		}
		sequences = append(sequences, sequence)
	}
	s.Sequences = sequences

	dependencies := make([]*Dependency, 0, len(s.Dependencies))
	for _, dep := range s.Dependencies {
		objKey := pgtools.Identifier(dep.Object.Schema, dep.Object.Name)
		depKey := pgtools.Identifier(dep.DependsOn.Schema, dep.DependsOn.Name)
		if _, ok := excludedTables[objKey]; ok {
			continue
		}
		if _, ok := excludedTables[depKey]; ok {
			continue
		}
		dependencies = append(dependencies, dep)
	}
	s.Dependencies = dependencies

	return nil
}

type partitionParent struct {
	schema   string
	name     string
	children []string
}

// Partition links include parents outside the selected schemas so rules can
// still match those parents.
type partitionTree struct {
	parents    map[string]partitionParent
	parentKeys map[string]string
}

func newPartitionTree(tables []*Table) partitionTree {
	tree := partitionTree{
		parents:    make(map[string]partitionParent),
		parentKeys: make(map[string]string),
	}
	for _, table := range tables {
		if !table.IsPartition() {
			continue
		}
		childKey, parentKey := table.SortKey(), table.ParentKey()
		parent := tree.parents[parentKey]
		parent.schema, parent.name = table.ParentSchema.String, table.ParentName.String
		parent.children = append(parent.children, childKey)
		tree.parents[parentKey] = parent
		tree.parentKeys[childKey] = parentKey
	}
	return tree
}

// descendants returns the supplied roots and their descendants. Each node
// expands its children only once, even when exclusions overlap.
func (tree partitionTree) descendants(roots []string) map[string]struct{} {
	excluded := make(map[string]struct{}, len(roots))
	for len(roots) > 0 {
		last := len(roots) - 1
		key := roots[last]
		roots = roots[:last]
		if _, visited := excluded[key]; visited {
			continue
		}
		excluded[key] = struct{}{}
		roots = append(roots, tree.parents[key].children...)
	}
	return excluded
}

// ancestors marks every parent that could read rows from an omitted partition.
// A marked parent already has its own ancestors accounted for by the walk.
func (tree partitionTree) ancestors(omitted map[string]struct{}) map[string]struct{} {
	ancestors := make(map[string]struct{})
	for key := range omitted {
		for parent, ok := tree.parentKeys[key]; ok; parent, ok = tree.parentKeys[parent] {
			if _, visited := ancestors[parent]; visited {
				break
			}
			ancestors[parent] = struct{}{}
		}
	}
	return ancestors
}

type tableRef struct {
	schema string
	name   string
	key    string
}

// partitionAncestors walks a partition's parent links upward (direct parent,
// grandparent, ..., root) and returns every ancestor it reaches.
//
// The top-most parent may live in a schema outside DumpConfig.SchemaNames and
// therefore be absent from tablesByKey; it is still included as the last entry
// so rules targeting that parent still match. The visited set guards against
// cycles if Table values are constructed manually.
func partitionAncestors(table *Table, tablesByKey map[string]*Table) []tableRef {
	var ancestors []tableRef
	seen := map[string]struct{}{table.SortKey(): {}}
	cur := table
	for cur.IsPartition() {
		parentKey := cur.ParentKey()
		ancestors = append(ancestors, tableRef{
			schema: cur.ParentSchema.String,
			name:   cur.ParentName.String,
			key:    parentKey,
		})
		if _, ok := seen[parentKey]; ok {
			break
		}
		seen[parentKey] = struct{}{}
		parent, ok := tablesByKey[parentKey]
		if !ok {
			break
		}
		cur = parent
	}
	return ancestors
}
