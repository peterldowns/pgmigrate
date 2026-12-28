package schema_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"

	"github.com/peterldowns/pgmigrate/internal/schema"
	"github.com/peterldowns/pgmigrate/internal/testy/assert"
	"github.com/peterldowns/pgmigrate/internal/testy/check"
	"github.com/peterldowns/pgmigrate/internal/withdb"
)

func TestLoadDomainsSucceedsWithoutAnyDomains(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		domains, err := schema.LoadDomains(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, 0, len(domains))
		return nil
	})
	assert.Nil(t, err)
}

func TestLoadDomainResultIsStable(t *testing.T) {
	t.Parallel()
	original := query(`--sql
create domain score double precision check (value >= 0 and value <= 100);
	`)
	result := query(`--sql
CREATE DOMAIN public.score AS double precision
CHECK (VALUE >= 0::double precision AND VALUE <= 100::double precision);
	`)
	// original should parse to result
	checkDomain(t, original, result)
	// result should parse to itself
	checkDomain(t, result, result)
}

func TestLoadDomainWithAllOptions(t *testing.T) {
	t.Parallel()
	definition := query(`--sql
CREATE DOMAIN public."US_Postal_Code" AS text
COLLATE "en_US"
DEFAULT 'missing'::text
CHECK (VALUE <> 'garbage'::text)
NOT NULL;
	`)
	checkDomain(t, definition, definition)
}

func TestLoadDomainCollations(t *testing.T) {
	t.Parallel()

	setup := query(`--sql
CREATE SCHEMA custom_schema;
CREATE SCHEMA "MySchema";
CREATE COLLATION public.ci_text (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE COLLATION custom_schema.case_insensitive (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE COLLATION "MySchema"."CaseInsensitive" (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE COLLATION custom_schema."dotted.ci" (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
	`)

	cases := []struct {
		name       string
		definition string
		expected   string
	}{
		{
			name:       "pg_catalog C collation",
			definition: `CREATE DOMAIN public.c_text AS text COLLATE "C";`,
			expected:   "CREATE DOMAIN public.c_text AS text\nCOLLATE \"C\"\n;",
		},
		{
			name:       "pg_catalog hyphenated ICU collation",
			definition: `CREATE DOMAIN public.icu_text AS text COLLATE "und-x-icu";`,
			expected:   "CREATE DOMAIN public.icu_text AS text\nCOLLATE \"und-x-icu\"\n;",
		},
		{
			name:       "pg_catalog POSIX collation",
			definition: `CREATE DOMAIN public.posix_text AS text COLLATE "POSIX";`,
			expected:   "CREATE DOMAIN public.posix_text AS text\nCOLLATE \"POSIX\"\n;",
		},
		{
			name:       "default collation is omitted",
			definition: `CREATE DOMAIN public.default_text AS text COLLATE "default";`,
			expected:   "CREATE DOMAIN public.default_text AS text\n;",
		},
		{
			name:       "custom collation in public schema",
			definition: `CREATE DOMAIN public.ci_pub AS text COLLATE public.ci_text;`,
			expected:   "CREATE DOMAIN public.ci_pub AS text\nCOLLATE public.ci_text\n;",
		},
		{
			name:       "custom collation outside search_path",
			definition: `CREATE DOMAIN public.ci_custom AS text COLLATE custom_schema.case_insensitive;`,
			expected:   "CREATE DOMAIN public.ci_custom AS text\nCOLLATE custom_schema.case_insensitive\n;",
		},
		{
			name:       "quoted custom collation outside search_path",
			definition: `CREATE DOMAIN public.ci_quoted AS text COLLATE "MySchema"."CaseInsensitive";`,
			expected:   "CREATE DOMAIN public.ci_quoted AS text\nCOLLATE \"MySchema\".\"CaseInsensitive\"\n;",
		},
		{
			name:       "dotted custom collation outside search_path",
			definition: `CREATE DOMAIN public.ci_dotted AS text COLLATE custom_schema."dotted.ci";`,
			expected:   "CREATE DOMAIN public.ci_dotted AS text\nCOLLATE custom_schema.\"dotted.ci\"\n;",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config := schema.DumpConfig{SchemaNames: []string{"public"}}
			ctx := context.Background()
			var dumped string
			err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
				if _, err := db.ExecContext(ctx, setup+"\n"+tc.definition); err != nil {
					return err
				}
				domains, err := schema.LoadDomains(config, db)
				if err != nil {
					return err
				}
				if check.Equal(t, 1, len(domains)) {
					dumped = domains[0].String()
					check.Equal(t, tc.expected, dumped)
				}
				return nil
			})
			assert.Nil(t, err)

			// Roundtrip the dumped DDL into a fresh database.
			err = withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
				if _, err := db.ExecContext(ctx, setup+"\n"+dumped); err != nil {
					return err
				}
				domains, err := schema.LoadDomains(config, db)
				if err != nil {
					return err
				}
				if check.Equal(t, 1, len(domains)) {
					check.Equal(t, tc.expected, domains[0].String())
				}
				return nil
			})
			assert.Nil(t, err)
		})
	}
}

func TestDependentDomains(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := schema.DumpConfig{
		SchemaNames: []string{"public"},
		Dependencies: map[string][]string{
			"public.ddd": {"public.zzz"},
			"public.ccc": {"public.zzz"},
			"public.aaa": {"public.ccc"},
			"public.qqq": {"public.vvv"},
		},
	}
	definition := query(`--sql
CREATE DOMAIN public.zzz AS text DEFAULT 'zzz'::text;
CREATE DOMAIN public.vvv AS text;
CREATE DOMAIN public.ttt AS text;
CREATE DOMAIN public.xxx AS text;
CREATE DOMAIN public.ddd AS zzz DEFAULT 'ddd'::text;
CREATE DOMAIN public.ccc AS zzz DEFAULT 'ccc'::text;
CREATE DOMAIN public.aaa AS ccc CHECK (value <> 'garbage'::text) NOT NULL;
CREATE DOMAIN public.qqq AS vvv DEFAULT 'qqq'::text;
	`)
	var result *schema.Schema
	assert.Nil(t, withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		_, err := db.ExecContext(ctx, definition)
		if err != nil {
			return fmt.Errorf("failed to create: %w", err)
		}
		result, err = schema.Parse(config, db)
		return err
	}))
	orderedNames := []string{}
	for _, domain := range result.Domains {
		orderedNames = append(orderedNames, domain.Name)
	}
	assert.Equal(t, []string{
		"zzz", // <- ccc <- aaa
		"ccc", // <- aaa
		"aaa", // -> ccc -> zzz
		"ddd", // -> zzz
		"vvv", // <- qqq
		"qqq", // -> vvv
		"ttt", //
		"xxx", //
	}, orderedNames)
}

func checkDomain(t *testing.T, definition, result string) {
	t.Helper()
	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		if _, err := db.ExecContext(ctx, definition); err != nil {
			return err
		}
		domains, err := schema.LoadDomains(config, db)
		if err != nil {
			return err
		}
		if check.Equal(t, 1, len(domains)) {
			parsed := domains[0].String()
			if !check.Equal(t, result, parsed) {
				t.Logf("expected\n%s", result)
				t.Logf(" received\n%s", parsed)
			}
		}
		return nil
	})
	assert.Nil(t, err)
}
