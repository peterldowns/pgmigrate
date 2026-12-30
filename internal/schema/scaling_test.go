package schema

import (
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
