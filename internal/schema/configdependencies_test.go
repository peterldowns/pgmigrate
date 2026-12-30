package schema

import (
	"slices"
	"testing"
)

func TestDependencyIndexMatchesExistingRules(t *testing.T) {
	t.Parallel()
	s := Schema{
		Tables: []*Table{
			{Schema: "public", Name: "table_1"},
			{Schema: "public", Name: "Mixed-Case"},
			{Schema: "archive", Name: "Mixed-Case"},
			{Schema: "*", Name: "table_1"},
		},
		Functions: []*Function{
			{Schema: "public", Name: "overload", ArgumentTypes: "integer"},
			{Schema: "public", Name: "overload", ArgumentTypes: "text"},
		},
		Constraints: []*Constraint{
			{Schema: "public", TableName: "table_1", Name: "table_1_key"},
			{Schema: "public", TableName: "table_1", Name: "literal*name"},
		},
		Triggers: []*Trigger{{Schema: "public", TableName: "table_1", Name: "table_trigger"}},
	}
	objects := s.namedObjects()
	index := newDependencyIndex(objects)
	for _, pattern := range []string{
		"*", "*.table_1", "table*", "table_1", "public.table_1",
		"Mixed-Case", `"Mixed-Case"`, `public."Mixed-Case"`, "archive.Mixed-Case", "public.Mixed-*",
		"overload", "over*", "table_1_key", "public.table_1.table_1_key", "public.table_1.literal*name",
		"table_1.table_trigger.public", "public.table_trigger", "absent", "public.missing*",
	} {
		var want []int
		for id, object := range objects {
			if pattern == object.key || matchIdentifierGlob(pattern, object.schema, object.name) {
				want = append(want, id)
			}
		}
		if got := index.match(pattern); !slices.Equal(got, want) {
			t.Errorf("matches for %q = %v, want %v", pattern, got, want)
		}
	}
}

func TestConfigDependenciesExpandInPatternOrder(t *testing.T) {
	t.Parallel()
	target := &Table{Schema: "public", Name: "target"}
	s := Schema{
		Tables: []*Table{
			target,
			{Schema: "public", Name: "b_dep"},
			{Schema: "public", Name: "a_dep"},
		},
		DumpConfig: DumpConfig{Dependencies: map[string][]string{
			" target ": {" missing ", "*_dep", "b_dep", "no_matches*", "target*"},
		}},
	}
	s.applyConfigDependencies()
	want := []string{"missing", "public.b_dep", "public.a_dep", "public.b_dep"}
	if !slices.Equal(target.Dependencies, want) {
		t.Errorf("dependencies = %v, want %v", target.Dependencies, want)
	}
}
