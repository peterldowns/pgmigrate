package schema

import (
	"slices"
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

func (s *Schema) applyConfigDependencies() {
	if len(s.DumpConfig.Dependencies) == 0 {
		return
	}
	objects := s.namedObjects()
	index := newDependencyIndex(objects)
	for targetPattern, depPatterns := range s.DumpConfig.Dependencies {
		targetPattern = strings.TrimSpace(targetPattern)
		if targetPattern == "" {
			continue
		}
		targets := index.match(targetPattern)
		if len(targets) == 0 {
			continue
		}
		for _, pattern := range depPatterns {
			pattern = strings.TrimSpace(pattern)
			if pattern == "" {
				continue
			}
			dependencies := index.match(pattern)
			exact := !strings.ContainsRune(pattern, '*')
			if len(dependencies) == 0 && !exact {
				continue
			}
			for _, targetID := range targets {
				target := objects[targetID]
				matched := false
				for _, dependencyID := range dependencies {
					key := objects[dependencyID].key
					if key != target.key {
						target.obj.AddDependency(key)
						matched = true
					}
				}
				if !matched && exact {
					target.obj.AddDependency(pattern)
				}
			}
		}
	}
}

// Dependency patterns match schema-qualified names in raw or SQL-quoted form.
// An exact match on an object's sort key is also accepted, particularly for
// constraints and triggers, whose keys include their owning table.
type dependencyIndex struct {
	names       map[string][]int
	identifiers map[string][]int
	sortKeys    map[string][]int
	sortedNames []string
	globMatches map[string][]int
	objectCount int
	globBudget  int
}

func newDependencyIndex(objects []namedDBObject) *dependencyIndex {
	index := &dependencyIndex{
		names:       make(map[string][]int, len(objects)),
		identifiers: make(map[string][]int, len(objects)),
		sortKeys:    make(map[string][]int),
		globMatches: make(map[string][]int),
		objectCount: len(objects),
		globBudget:  len(objects),
	}
	for id, object := range objects {
		raw := object.schema + "." + object.name
		identifier := pgtools.Identifier(object.schema, object.name)
		index.names[raw] = append(index.names[raw], id)
		if identifier != raw {
			index.names[identifier] = append(index.names[identifier], id)
		}
		index.identifiers[identifier] = append(index.identifiers[identifier], id)
		if object.key != identifier {
			index.sortKeys[object.key] = append(index.sortKeys[object.key], id)
		}
	}
	return index
}

func (index *dependencyIndex) match(pattern string) []int {
	if matches, found := index.globMatches[pattern]; found {
		return matches
	}
	if pattern == "*" {
		matches := make([]int, index.objectCount)
		for id := range matches {
			matches[id] = id
		}
		index.globMatches[pattern] = matches
		return matches
	}
	schemaName, name := pgtools.ParseTableName(pattern)
	qualified := schemaName + "." + name
	prefix, _, wildcard := strings.Cut(qualified, "*")
	if !wildcard {
		direct := index.names[qualified]
		bySortKey := index.sortKeys[pattern]
		var normalized []int
		if identifier := pgtools.Identifier(schemaName, name); name != "" && identifier != qualified {
			normalized = index.identifiers[identifier]
		}
		if len(bySortKey) == 0 && len(normalized) == 0 {
			return direct
		}
		matches := slices.Concat(direct, bySortKey, normalized)
		slices.Sort(matches)
		return slices.Compact(matches)
	}
	if index.sortedNames == nil {
		index.sortedNames = make([]string, 0, len(index.names))
		for name := range index.names {
			index.sortedNames = append(index.sortedNames, name)
		}
		slices.Sort(index.sortedNames)
	}
	start, _ := slices.BinarySearch(index.sortedNames, prefix)
	matches := slices.Clone(index.sortKeys[pattern])
	for _, name := range index.sortedNames[start:] {
		if !strings.HasPrefix(name, prefix) {
			break
		}
		if matchStarGlob(qualified, name) {
			matches = append(matches, index.names[name]...)
		}
	}
	slices.Sort(matches)
	matches = slices.Compact(matches)
	// Keep cached results linear in the number of objects even when the
	// config contains many distinct patterns matching large sets of names.
	if cost := max(cap(matches), 1); cost <= index.globBudget {
		index.globMatches[pattern] = matches
		index.globBudget -= cost
	}
	return matches
}
