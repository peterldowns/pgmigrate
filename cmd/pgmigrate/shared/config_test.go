package shared

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseDumpDataOrderBy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields, want string
		wantErr            bool
	}{
		{name: "documented", fields: "order_by: value asc", want: "value asc"},
		{name: "legacy", fields: "orderBy: value desc", want: "value desc"},
		{name: "both", fields: "orderBy: value desc\n      order_by: ''"},
		{name: "unknown field", fields: "orderby: value asc", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			configFile := filepath.Join(t.TempDir(), ".pgmigrate.yaml")
			err := os.WriteFile(configFile, []byte("dump:\n  data:\n    - name: sample\n      "+tc.fields+"\n"), 0o600)
			if err != nil {
				t.Fatal(err)
			}
			state := StateT{Flags: Flags{ConfigFile: &configFile}}
			err = state.Parse()
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an unknown field error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := state.Config.Dump.Data[0].OrderBy; got != tc.want {
				t.Errorf("OrderBy = %q, want %q", got, tc.want)
			}
		})
	}
}
