package schema

import (
	"fmt"
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

// applyPartitionExclusions strips child partition tables matching
// DumpConfig.ExcludePartitions so runtime-managed partitions (such as monthly
// time-range partitions) can be omitted from the dumped schema while keeping
// their parent `PARTITION BY` definitions intact.
//
// Matching walks each partition's full ancestor chain so excluding a parent
// also excludes nested sub-partitions. It removes objects owned by excluded
// partitions (indexes, constraints, triggers, sequences, and dependency edges).
// Because `SELECT` on a partitioned parent reads rows from its descendants, any
// dump.data rule targeting an excluded partition or a parent with excluded
// partitions is rejected rather than emitting INSERT statements that would fail
// on restore.
func (s *Schema) applyPartitionExclusions() error {
	matcher := newIdentifierGlobMatcher(s.DumpConfig.ExcludePartitions)
	if matcher.empty() {
		return nil
	}

	tablesByKey := asMap(s.Tables)
	excludedTables := make(map[string]struct{})
	parentsWithExcludedPartitions := make(map[string]struct{})

	for _, table := range s.Tables {
		if table.PartitionKey.Valid && matcher.matches(table.Schema, table.Name) {
			parentsWithExcludedPartitions[table.SortKey()] = struct{}{}
		}
	}

	for _, table := range s.Tables {
		if !table.IsPartition() {
			continue
		}
		// Walk from this partition up to its root partitioned table so we can:
		//   1. Exclude the table if any ancestor matches ExcludePartitions
		//      (e.g. matching `events` excludes both `events_2025` and `events_2025_us`).
		//   2. Mark every ancestor in parentsWithExcludedPartitions so dump.data
		//      is rejected on the root table too (e.g. matching `events_2025` keeps
		//      `events_2025`, removes `events_2025_us`, and rejects data for `events`
		//      because `SELECT` on `events` reads rows from the omitted leaf).
		ancestors := partitionAncestors(table, tablesByKey)
		excluded := false
		for _, ancestor := range ancestors {
			if matcher.matches(ancestor.schema, ancestor.name) {
				excluded = true
				break
			}
		}
		if excluded {
			excludedTables[table.SortKey()] = struct{}{}
			for _, ancestor := range ancestors {
				parentsWithExcludedPartitions[ancestor.key] = struct{}{}
			}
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

type identifierGlobMatcher struct {
	patterns []string
}

func newIdentifierGlobMatcher(patterns []string) identifierGlobMatcher {
	cleaned := make([]string, 0, len(patterns))
	for _, raw := range patterns {
		trimmed := strings.TrimSpace(raw)
		if trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return identifierGlobMatcher{patterns: cleaned}
}

func (m identifierGlobMatcher) empty() bool {
	return len(m.patterns) == 0
}

func (m identifierGlobMatcher) matches(schemaName, objectName string) bool {
	for _, pattern := range m.patterns {
		if matchIdentifierGlob(pattern, schemaName, objectName) {
			return true
		}
	}
	return false
}

// matchIdentifierGlob matches a simple `*`-glob pattern against a database
// object identified by (schemaName, objectName).
//
//   - "*" matches every object in every schema.
//   - A pattern containing "." matches against "schema.name" (both unquoted and
//     quoted via pgtools.Identifier).
//   - A pattern without "." defaults to the "public" schema.
func matchIdentifierGlob(pattern, schemaName, objectName string) bool {
	if pattern == "*" {
		return true
	}
	rawKey := schemaName + "." + objectName
	identKey := pgtools.Identifier(schemaName, objectName)
	hasWildcard := strings.ContainsRune(pattern, '*')

	if strings.ContainsRune(pattern, '.') {
		if matchStarGlob(pattern, rawKey) || matchStarGlob(pattern, identKey) {
			return true
		}
		if !hasWildcard {
			pSchema, pName := pgtools.ParseTableName(pattern)
			if pName != "" && pgtools.Identifier(pSchema, pName) == identKey {
				return true
			}
		}
		return false
	}

	qualifiedPattern := DefaultSchema + "." + pattern
	if matchStarGlob(qualifiedPattern, rawKey) || matchStarGlob(qualifiedPattern, identKey) {
		return true
	}
	if !hasWildcard && pgtools.Identifier(DefaultSchema, pattern) == identKey {
		return true
	}
	return false
}

// matchStarGlob reports whether s matches pattern where '*' matches zero or
// more arbitrary characters.
func matchStarGlob(pattern, s string) bool {
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(pattern) && pattern[pi] == s[si] {
			pi++
			si++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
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
