package schema

import (
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type objectSelector struct {
	includes map[string]struct{}
	excludes map[string]struct{}
}

func newObjectSelector(includes []string, excludes []string) objectSelector {
	return objectSelector{
		includes: parseObjectSet(includes),
		excludes: parseObjectSet(excludes),
	}
}

func (s objectSelector) noop() bool {
	return len(s.includes) == 0 && len(s.excludes) == 0
}

func (s objectSelector) keep(key string) bool {
	if s.excluded(key) {
		return false
	}
	if len(s.includes) == 0 {
		return true
	}
	return s.included(key)
}

func (s objectSelector) excluded(key string) bool {
	_, ok := s.excludes[key]
	return ok
}

func (s objectSelector) included(key string) bool {
	_, ok := s.includes[key]
	return ok
}

func (s objectSelector) keepOwned(key string, ownerIncluded bool) bool {
	if s.excluded(key) {
		return false
	}
	if ownerIncluded {
		return true
	}
	return s.keep(key)
}

func filterObjects[T Sortable[string]](objects []T, selector objectSelector) []T {
	out := make([]T, 0, len(objects))
	for _, object := range objects {
		if selector.keep(object.SortKey()) {
			out = append(out, object)
		}
	}
	return out
}

func filterDependencies(dependencies []*Dependency, objectKeys map[string]struct{}) []*Dependency {
	out := make([]*Dependency, 0, len(dependencies))
	for _, dependency := range dependencies {
		key := pgtools.Identifier(dependency.Object.Schema, dependency.Object.Name)
		if _, ok := objectKeys[key]; ok {
			out = append(out, dependency)
		}
	}
	return out
}

func parseObjectSet(names []string) map[string]struct{} {
	set := make(map[string]struct{}, len(names)*2)
	for _, raw := range names {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		// Keep the exact value for explicit matching (useful for quoted names),
		// and also include a normalized identifier for unquoted values.
		set[raw] = struct{}{}
		schemaName, objectName := pgtools.ParseTableName(raw)
		if objectName == "" {
			continue
		}
		set[pgtools.Identifier(schemaName, objectName)] = struct{}{}
	}
	return set
}
