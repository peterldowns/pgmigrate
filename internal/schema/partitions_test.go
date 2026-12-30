package schema

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
)

func TestPartitionFiltersWithNestedAndExternalParents(t *testing.T) {
	t.Parallel()
	text := func(value string) sql.NullString { return sql.NullString{String: value, Valid: true} }
	partition := func(name, parentSchema, parentName string) *Table {
		return &Table{
			Schema:         "public",
			Name:           name,
			ParentSchema:   text(parentSchema),
			ParentName:     text(parentName),
			PartitionBound: text("FOR VALUES IN (1)"),
		}
	}
	root := partition("root", "archive", "external")
	root.PartitionKey = text("LIST (id)")
	mid := partition("mid", "public", "root")
	mid.PartitionKey = text("LIST (id)")
	leaf := partition("leaf", "public", "mid")
	sibling := partition("sibling", "public", "root")
	tables := []*Table{leaf, sibling, root, mid}

	for _, tc := range []struct {
		name   string
		rules  DumpConfig
		filter func(*Schema) error
		want   []*Table
	}{
		{"exclude children of external parent", DumpConfig{ExcludePartitions: []string{"archive.external"}}, (*Schema).applyPartitionExclusions, nil},
		{"exclude external parent", DumpConfig{ExcludeObjects: []string{"archive.external"}}, (*Schema).applyObjectFilters, nil},
		{"include partition with unloaded parent", DumpConfig{IncludeObjects: []string{"public.*"}}, (*Schema).applyObjectFilters, tables},
		{"exclude children of mid", DumpConfig{ExcludePartitions: []string{"public.mid"}}, (*Schema).applyPartitionExclusions, []*Table{sibling, root, mid}},
		{"exclude leaf", DumpConfig{ExcludeObjects: []string{"public.leaf"}}, (*Schema).applyObjectFilters, []*Table{sibling, root, mid}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := Schema{Tables: tables, DumpConfig: tc.rules}
			if err := tc.filter(&s); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(s.Tables, tc.want) {
				t.Errorf("kept %v, want %v", tableNames(s.Tables), tableNames(tc.want))
			}
			if len(tc.want) == 3 {
				s.Tables = tables
				s.Data = []*Data{{Schema: root.Schema, Name: root.Name}}
				if err := tc.filter(&s); err == nil || !strings.Contains(err.Error(), "cannot dump data for partitioned table public.root") {
					t.Errorf("expected a data dump error for the retained root, got %v", err)
				}
			}
		})
	}
}

func tableNames(tables []*Table) []string {
	names := make([]string, 0, len(tables))
	for _, table := range tables {
		names = append(names, table.Name)
	}
	return names
}
