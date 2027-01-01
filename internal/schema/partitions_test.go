package schema_test

import (
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/peterldowns/pgmigrate/internal/schema"
)

func TestDumpFiltersNestedPartitionsWithExternalParent(t *testing.T) {
	t.Parallel()
	original := `
		CREATE SCHEMA archive;
		CREATE TABLE archive.external (id integer, region text, bucket integer) PARTITION BY LIST (id);
		CREATE TABLE public.root PARTITION OF archive.external
			FOR VALUES IN (1) PARTITION BY LIST (region);
		CREATE TABLE public.mid PARTITION OF public.root
			FOR VALUES IN ('mid') PARTITION BY LIST (bucket);
		CREATE TABLE public.leaf PARTITION OF public.mid FOR VALUES IN (1);
		CREATE TABLE public.sibling PARTITION OF public.root FOR VALUES IN ('sibling');
	`
	for _, tc := range []struct {
		name          string
		config        schema.DumpConfig
		want          []string
		checkRootData bool
	}{
		{name: "exclude children of external parent", config: schema.DumpConfig{ExcludePartitions: []string{"archive.external"}}},
		{name: "exclude external parent", config: schema.DumpConfig{ExcludeObjects: []string{"archive.external"}}},
		{
			name:   "include partitions with unloaded parent",
			config: schema.DumpConfig{IncludeObjects: []string{"public.*"}},
			want:   []string{"leaf", "mid", "root", "sibling"},
		},
		{
			name:          "exclude children of mid",
			config:        schema.DumpConfig{ExcludePartitions: []string{"public.mid"}},
			want:          []string{"mid", "root", "sibling"},
			checkRootData: true,
		},
		{
			name:          "exclude leaf",
			config:        schema.DumpConfig{ExcludeObjects: []string{"public.leaf"}},
			want:          []string{"mid", "root", "sibling"},
			checkRootData: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbtest(t, original, func(db *sql.DB) error {
				parsed, err := schema.Parse(tc.config, db)
				if err != nil {
					return err
				}
				var kept []string
				for _, table := range parsed.Tables {
					kept = append(kept, table.Name)
				}
				slices.Sort(kept)
				if !slices.Equal(kept, tc.want) {
					t.Errorf("kept %v, want %v", kept, tc.want)
				}
				if tc.checkRootData {
					config := tc.config
					config.Data = []schema.Data{{Name: "root"}}
					_, err := schema.Parse(config, db)
					if err == nil || !strings.Contains(err.Error(), "cannot dump data for partitioned table public.root") {
						t.Errorf("expected a data dump error for the retained root, got %v", err)
					}
				}
				return nil
			})
		})
	}
}
