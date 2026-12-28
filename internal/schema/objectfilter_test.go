package schema

import (
	"testing"

	"github.com/peterldowns/pgmigrate/internal/testy/check"
)

func TestObjectSelectorPriority(t *testing.T) {
	t.Parallel()
	selector := newObjectSelector(
		[]string{"public.keep", "public.drop"},
		[]string{"public.drop"},
	)

	check.Equal(t, true, selector.keep("public", "keep"))
	check.Equal(t, false, selector.keep("public", "drop"))
	check.Equal(t, false, selector.keep("public", "other"))
}

func TestObjectSelectorExcludeOnly(t *testing.T) {
	t.Parallel()
	selector := newObjectSelector(nil, []string{"public.drop", "temp_*"})

	check.Equal(t, true, selector.keep("public", "keep"))
	check.Equal(t, false, selector.keep("public", "drop"))
	check.Equal(t, false, selector.keep("public", "temp_staging"))
	check.Equal(t, true, selector.keep("archive", "temp_staging"))
}

func TestObjectSelectorGlobAndOwnership(t *testing.T) {
	t.Parallel()
	selector := newObjectSelector(
		[]string{"public.app_*", "archive.*"},
		[]string{"public.app_secret*", "public.app_users_drop_idx"},
	)

	check.Equal(t, true, selector.keep("public", "app_users"))
	check.Equal(t, false, selector.keep("public", "app_secrets"))
	check.Equal(t, true, selector.keep("archive", "audit_logs"))
	check.Equal(t, false, selector.keep("public", "other"))

	// Owned objects follow owner inclusion, but can still be explicitly excluded.
	check.Equal(t, true, selector.keepOwned("public", "app_users_pkey", true))
	check.Equal(t, false, selector.keepOwned("public", "app_users_drop_idx", true))
	check.Equal(t, false, selector.keepOwned("public", "other_pkey", false))

	// Exclude-only selector MUST drop owned objects of excluded tables,
	// and prefix globs MUST NOT strip auto-named owned objects (e.g. *_pkey)
	// from included tables.
	excludeOnly := newObjectSelector(nil, []string{"public.secret", "items_*"})
	check.Equal(t, false, excludeOnly.keepOwned("public", "secret_pkey", false))
	check.Equal(t, true, excludeOnly.keepOwned("public", "other_pkey", true))
	check.Equal(t, true, excludeOnly.keepOwned("public", "items_pkey", true))
}
