package schema

import (
	"database/sql"
	"strconv"
	"testing"
)

func BenchmarkConfigDependencies(b *testing.B) {
	for _, size := range []int{250, 1000, 4000} {
		for _, kind := range []string{"exact", "shared_glob", "distinct_prefix_globs"} {
			b.Run(kind+"/"+strconv.Itoa(size), func(b *testing.B) {
				s := Schema{DumpConfig: DumpConfig{Dependencies: make(map[string][]string, size)}}
				for i := range size {
					number := strconv.Itoa(i)
					target := &Table{Schema: "public", Name: "target_" + number}
					dep := &Table{Schema: "public", Name: "ref_" + number + "_table"}
					s.Tables = append(s.Tables, target, dep)
					switch kind {
					case "exact":
						s.DumpConfig.Dependencies[target.SortKey()] = []string{dep.SortKey()}
					case "shared_glob":
						s.DumpConfig.Dependencies[target.SortKey()] = []string{"public.ref_0_*"}
					case "distinct_prefix_globs":
						s.DumpConfig.Dependencies[target.SortKey()] = []string{"public.ref_" + number + "_*"}
					}
				}
				b.ReportAllocs()
				for b.Loop() {
					s.applyConfigDependencies()
					for _, table := range s.Tables {
						table.Dependencies = nil
					}
				}
			})
		}
	}
}

func BenchmarkPartitionFilters(b *testing.B) {
	for _, size := range []int{250, 1000, 4000} {
		tables := make([]*Table, size)
		for i := range tables {
			tables[i] = &Table{Schema: "public", Name: "part_" + strconv.Itoa(i)}
			if i < len(tables)-1 {
				tables[i].PartitionKey = sql.NullString{String: "LIST (id)", Valid: true}
			}
			if i > 0 {
				tables[i].ParentSchema = sql.NullString{String: "public", Valid: true}
				tables[i].ParentName = sql.NullString{String: tables[i-1].Name, Valid: true}
				tables[i].PartitionBound = sql.NullString{String: "FOR VALUES IN (1)", Valid: true}
			}
		}
		b.Run("exclude_partitions/"+strconv.Itoa(size), func(b *testing.B) {
			config := DumpConfig{ExcludePartitions: []string{"public.part_0"}}
			b.ReportAllocs()
			for b.Loop() {
				s := Schema{Tables: tables, DumpConfig: config}
				if err := s.applyPartitionExclusions(); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("exclude_objects/"+strconv.Itoa(size), func(b *testing.B) {
			config := DumpConfig{ExcludeObjects: []string{"public.part_0"}}
			b.ReportAllocs()
			for b.Loop() {
				s := Schema{Tables: tables, DumpConfig: config}
				if err := s.applyObjectFilters(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
