package pgtools

import "testing"

func TestHasCopyFromStdin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sql  string
		want bool
	}{
		{`COPY x FROM STDIN`, true},
		{`SELECT 1; COPY "FROM" ("to") FROM /* source */ STDIN WITH (FORMAT csv)`, true},
		{`COPY x FROM '/tmp/stdin'; COPY x FROM STDIN;`, true},
		{`COPY x FROM 'stdin'`, false},
		{`COPY x FROM PROGRAM 'echo stdin'`, false},
		{`COPY (SELECT value FROM stdin) TO STDOUT`, false},
		{`SELECT '; COPY x FROM STDIN;'`, false},
		{`SELECT "a; COPY x FROM STDIN;" FROM t`, false},
		{`SELECT E'\'; COPY x FROM STDIN;'`, false},
		{`SELECT E'abc'
			'\'; COPY x FROM STDIN;'`, false},
		{`DO $body$ BEGIN RAISE NOTICE '; COPY x FROM STDIN;'; END $body$`, false},
		{"/* COPY x FROM STDIN; */ -- COPY x FROM STDIN;\rCOPY x FROM STDIN", true},
	} {
		t.Run(tc.sql, func(t *testing.T) {
			t.Parallel()
			if got := HasCopyFromStdin(tc.sql, true); got != tc.want {
				t.Errorf("HasCopyFromStdin = %t, want %t", got, tc.want)
			}
		})
	}
}
