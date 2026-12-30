package shared

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDumpDataOrderBy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields, want string
		wantErr            bool
	}{
		{name: "documented", fields: "orderBy: value desc", want: "value desc"},
		{name: "snake case", fields: "order_by: value asc", wantErr: true},
		{name: "both", fields: "orderBy: value desc\n      order_by: ''", wantErr: true},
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
				if err == nil || !strings.Contains(err.Error(), "field order_by not found") {
					t.Fatalf("expected an unknown field error for order_by, got %v", err)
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
