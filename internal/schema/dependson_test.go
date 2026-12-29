package schema

import (
	"testing"

	"github.com/peterldowns/testy/check"
)

func TestDependsOnIsNotOverwrittenByAddDependency(t *testing.T) {
	t.Parallel()

	initialDependencies := func() []string {
		backing := [4]string{"public.a"}
		return backing[:1] // Length 1, capacity 4. An append can reuse the second slot.
	}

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
				Dependencies: initialDependencies(),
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
				dependencies: initialDependencies(),
			},
			want: []string{"public.a", "public.t"},
		},
		{
			name: "constraint",
			obj: &Constraint{
				Schema:       "public",
				Name:         "c",
				TableName:    "t",
				dependencies: initialDependencies(),
			},
			want: []string{"public.a", "public.t"},
		},
		{
			name: "trigger",
			obj: &Trigger{
				Schema:       "public",
				Name:         "tr",
				TableName:    "t",
				dependencies: initialDependencies(),
			},
			want: []string{"public.a", "public.t"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// For a trigger on public.t, DependsOn appends "public.t" to
			// ["public.a"]. AddDependency then appends "public.later" to the
			// original slice, overwriting "public.t" if both use the same slot.
			previous := tc.obj.DependsOn()
			check.Equal(t, tc.want, previous)

			tc.obj.AddDependency("public.later")
			check.Equal(t, tc.want, previous)
		})
	}
}
