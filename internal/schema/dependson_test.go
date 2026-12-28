package schema

import (
	"testing"

	"github.com/peterldowns/pgmigrate/internal/testy/check"
)

// DependsOn must not share spare capacity with the object's own dependency
// slice, otherwise a later AddDependency overwrites the returned slice.
func TestDependsOnIsNotOverwrittenByAddDependency(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		obj  DBObject
		want []string
	}{
		{
			name: "table",
			obj: &Table{
				Schema:       "public",
				Name:         "t",
				Dependencies: append(make([]string, 0, 4), "public.a"),
				Triggers:     []*Trigger{{ProcSchema: "public", ProcName: "fn"}},
			},
			want: []string{"public.a", "public.fn"},
		},
		{
			name: "index",
			obj: &Index{
				Schema:       "public",
				Name:         "i",
				TableName:    "t",
				dependencies: append(make([]string, 0, 4), "public.a"),
			},
			want: []string{"public.a", "public.t"},
		},
		{
			name: "constraint",
			obj: &Constraint{
				Schema:       "public",
				Name:         "c",
				TableName:    "t",
				dependencies: append(make([]string, 0, 4), "public.a"),
			},
			want: []string{"public.a", "public.t"},
		},
		{
			name: "trigger",
			obj: &Trigger{
				Schema:       "public",
				Name:         "tr",
				TableName:    "t",
				dependencies: append(make([]string, 0, 4), "public.a"),
			},
			want: []string{"public.a", "public.t"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tc.obj.DependsOn()
			tc.obj.AddDependency("public.later")
			check.Equal(t, tc.want, got)
		})
	}
}
