package schema

import (
	"fmt"
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

// applyObjectFilters filters loaded schema objects according to
// DumpConfig.IncludeObjects and DumpConfig.ExcludeObjects using simple `*`
// globbing. When IncludeObjects is non-empty, only matching standalone objects
// are kept; ExcludeObjects always takes precedence.
//
// Owned objects (indexes, constraints, triggers, and table-owned sequences)
// follow their owning table or view rather than needing to be listed
// separately in IncludeObjects, and are always dropped when their owner is
// excluded. Individual owned objects on an included table/view can still be
// excluded by exact name in ExcludeObjects (wildcard globs are not applied to
// owned objects of included tables so a prefix glob like `items_*` does not
// strip `items_pkey` or `items_id_seq` from an included `items` table).
// Excluding a partitioned parent table via ExcludeObjects cascades to its
// descendant partitions, and any remaining dump.data rule targeting a
// partitioned parent whose child partitions were filtered out is rejected.
func (s *Schema) applyObjectFilters() error {
	selector := newObjectSelector(s.DumpConfig.IncludeObjects, s.DumpConfig.ExcludeObjects)
	if selector.empty() {
		return nil
	}

	extensions := make([]*Extension, 0, len(s.Extensions))
	for _, ext := range s.Extensions {
		if selector.keep(ext.Schema, ext.Name) {
			extensions = append(extensions, ext)
		}
	}
	s.Extensions = extensions

	domains := make([]*Domain, 0, len(s.Domains))
	for _, dom := range s.Domains {
		if selector.keep(dom.Schema, dom.Name) {
			domains = append(domains, dom)
		}
	}
	s.Domains = domains

	compoundTypes := make([]*CompoundType, 0, len(s.CompoundTypes))
	for _, ct := range s.CompoundTypes {
		if selector.keep(ct.Schema, ct.Name) {
			compoundTypes = append(compoundTypes, ct)
		}
	}
	s.CompoundTypes = compoundTypes

	enums := make([]*Enum, 0, len(s.Enums))
	for _, enum := range s.Enums {
		if selector.keep(enum.Schema, enum.Name) {
			enums = append(enums, enum)
		}
	}
	s.Enums = enums

	functions := make([]*Function, 0, len(s.Functions))
	for _, fn := range s.Functions {
		if selector.keep(fn.Schema, fn.Name) {
			functions = append(functions, fn)
		}
	}
	s.Functions = functions

	allTablesByKey := asMap(s.Tables)
	parentsWithExcludedPartitions := make(map[string]struct{})
	tables := make([]*Table, 0, len(s.Tables))
	for _, table := range s.Tables {
		keep := selector.keep(table.Schema, table.Name)
		var ancestors []tableRef
		if table.IsPartition() {
			ancestors = partitionAncestors(table, allTablesByKey)
			if keep {
				// Drop this partition if any ancestor was excluded via ExcludeObjects,
				// or if an in-schema ancestor was omitted by IncludeObjects, so we do
				// not emit `PARTITION OF` referencing a missing parent table.
				for _, ancestor := range ancestors {
					if selector.excluded(ancestor.schema, ancestor.name) {
						keep = false
						break
					}
					if _, inSchema := allTablesByKey[ancestor.key]; inSchema && !selector.keep(ancestor.schema, ancestor.name) {
						keep = false
						break
					}
				}
			}
		}
		if keep {
			tables = append(tables, table)
			continue
		}
		for _, ancestor := range ancestors {
			parentsWithExcludedPartitions[ancestor.key] = struct{}{}
		}
	}
	s.Tables = tables

	views := make([]*View, 0, len(s.Views))
	for _, view := range s.Views {
		if selector.keep(view.Schema, view.Name) {
			views = append(views, view)
		}
	}
	s.Views = views

	includedTables := make(map[string]struct{}, len(s.Tables))
	includedRelations := make(map[string]struct{}, len(s.Tables)+len(s.Views))
	for _, table := range s.Tables {
		key := table.SortKey()
		includedTables[key] = struct{}{}
		includedRelations[key] = struct{}{}
	}
	for _, view := range s.Views {
		includedRelations[view.SortKey()] = struct{}{}
	}

	dataEntries := make([]*Data, 0, len(s.Data))
	for _, data := range s.Data {
		key := data.SortKey()
		if _, ok := includedRelations[key]; !ok {
			continue
		}
		if _, ok := parentsWithExcludedPartitions[key]; ok {
			return fmt.Errorf("cannot dump data for partitioned table %s when its partitions are excluded", key)
		}
		dataEntries = append(dataEntries, data)
	}
	s.Data = dataEntries

	sequences := make([]*Sequence, 0, len(s.Sequences))
	for _, sequence := range s.Sequences {
		if sequence.TableName.Valid {
			tableKey := pgtools.Identifier(sequence.Schema, sequence.TableName.String)
			_, tableIncluded := includedTables[tableKey]
			if selector.keepOwned(sequence.Schema, sequence.Name, tableIncluded) {
				sequences = append(sequences, sequence)
			}
			continue
		}
		if selector.keep(sequence.Schema, sequence.Name) {
			sequences = append(sequences, sequence)
		}
	}
	s.Sequences = sequences

	indexes := make([]*Index, 0, len(s.Indexes))
	for _, index := range s.Indexes {
		ownerKey := pgtools.Identifier(index.Schema, index.TableName)
		_, ownerIncluded := includedRelations[ownerKey]
		if selector.keepOwned(index.Schema, index.Name, ownerIncluded) {
			indexes = append(indexes, index)
		}
	}
	s.Indexes = indexes

	constraints := make([]*Constraint, 0, len(s.Constraints))
	for _, constraint := range s.Constraints {
		tableKey := pgtools.Identifier(constraint.Schema, constraint.TableName)
		_, tableIncluded := includedTables[tableKey]
		if selector.keepOwned(constraint.Schema, constraint.Name, tableIncluded) {
			constraints = append(constraints, constraint)
		}
	}
	s.Constraints = constraints

	triggers := make([]*Trigger, 0, len(s.Triggers))
	for _, trigger := range s.Triggers {
		ownerKey := pgtools.Identifier(trigger.Schema, trigger.TableName)
		_, ownerIncluded := includedRelations[ownerKey]
		if selector.keepOwned(trigger.Schema, trigger.Name, ownerIncluded) {
			triggers = append(triggers, trigger)
		}
	}
	s.Triggers = triggers

	objectsByName := s.ObjectsByName()
	objectKeys := make(map[string]struct{}, len(objectsByName))
	for key := range objectsByName {
		objectKeys[key] = struct{}{}
	}
	s.Dependencies = filterDependencies(s.Dependencies, objectKeys)

	return nil
}

type objectSelector struct {
	includes      identifierGlobMatcher
	excludes      identifierGlobMatcher
	exactExcludes identifierGlobMatcher
}

func newObjectSelector(includes []string, excludes []string) objectSelector {
	exact := make([]string, 0, len(excludes))
	for _, raw := range excludes {
		if !strings.ContainsRune(raw, '*') {
			exact = append(exact, raw)
		}
	}
	return objectSelector{
		includes:      newIdentifierGlobMatcher(includes),
		excludes:      newIdentifierGlobMatcher(excludes),
		exactExcludes: newIdentifierGlobMatcher(exact),
	}
}

func (s objectSelector) empty() bool {
	return s.includes.empty() && s.excludes.empty()
}

func (s objectSelector) excluded(schemaName, objectName string) bool {
	return s.excludes.matches(schemaName, objectName)
}

func (s objectSelector) keep(schemaName, objectName string) bool {
	if s.excludes.matches(schemaName, objectName) {
		return false
	}
	if s.includes.empty() {
		return true
	}
	return s.includes.matches(schemaName, objectName)
}

func (s objectSelector) keepOwned(schemaName, objectName string, ownerIncluded bool) bool {
	if !ownerIncluded {
		return false
	}
	// Only exact (non-glob) exclusions drop owned objects of an included owner;
	// otherwise a prefix glob like `items_*` would silently drop `items_pkey`.
	return !s.exactExcludes.matches(schemaName, objectName)
}

func filterDependencies(dependencies []*Dependency, objectKeys map[string]struct{}) []*Dependency {
	out := make([]*Dependency, 0, len(dependencies))
	for _, dependency := range dependencies {
		objKey := pgtools.Identifier(dependency.Object.Schema, dependency.Object.Name)
		depKey := pgtools.Identifier(dependency.DependsOn.Schema, dependency.DependsOn.Name)
		if _, ok := objectKeys[objKey]; !ok {
			continue
		}
		if _, ok := objectKeys[depKey]; !ok {
			continue
		}
		out = append(out, dependency)
	}
	return out
}
