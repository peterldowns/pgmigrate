package schema

import (
	"testing"

	"github.com/peterldowns/testy/check"
)

type testObject struct {
	key string
}

func (t testObject) SortKey() string     { return t.key }
func (t testObject) DependsOn() []string { return nil }

func TestObjectSelectorPriority(t *testing.T) {
	t.Parallel()
	selector := newObjectSelector(
		[]string{"public.keep", "public.drop"},
		[]string{"public.drop"},
	)

	objects := []testObject{
		{key: "public.keep"},
		{key: "public.drop"},
		{key: "public.other"},
	}
	filtered := filterObjects(objects, selector)
	keys := make([]string, 0, len(filtered))
	for _, object := range filtered {
		keys = append(keys, object.SortKey())
	}
	check.Equal(t, []string{"public.keep"}, keys)
}

func TestObjectSelectorExcludeOnly(t *testing.T) {
	t.Parallel()
	selector := newObjectSelector(nil, []string{"public.drop"})

	objects := []testObject{
		{key: "public.keep"},
		{key: "public.drop"},
	}
	filtered := filterObjects(objects, selector)
	keys := make([]string, 0, len(filtered))
	for _, object := range filtered {
		keys = append(keys, object.SortKey())
	}
	check.Equal(t, []string{"public.keep"}, keys)
}

func TestParseObjectSetNormalizesUnqualifiedNames(t *testing.T) {
	t.Parallel()
	set := parseObjectSet([]string{"users"})
	_, hasRaw := set["users"]
	_, hasQualified := set["public.users"]
	check.Equal(t, true, hasRaw)
	check.Equal(t, true, hasQualified)
}
