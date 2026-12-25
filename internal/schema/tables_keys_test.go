package schema_test

import (
	"testing"

	"github.com/peterldowns/testy/check"

	"github.com/peterldowns/pgmigrate/internal/schema"
)

// Inlining a custom-named PRIMARY KEY or UNIQUE constraint would replace its
// explicit name with Postgres's generated default, breaking migrations or
// callers that reference the constraint by name.
func TestDumpKeyWithCustomNameKeepsItsName(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE custom_names (
  id bigint CONSTRAINT my_pk PRIMARY KEY,
  email text CONSTRAINT my_uq UNIQUE
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.custom_names (
  id bigint NOT NULL,
  email text
);

ALTER TABLE public.custom_names
ADD CONSTRAINT my_pk
PRIMARY KEY (id);

ALTER TABLE public.custom_names
ADD CONSTRAINT my_uq
UNIQUE (email);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Inlining a PRIMARY KEY or UNIQUE constraint that carries an INCLUDE clause
// would silently drop its covering columns, and emitting its backing index
// separately would duplicate the index.
func TestDumpKeyWithIncludeKeepsIncludedColumns(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE included (
  id bigint,
  extra int,
  c text,
  d text,
  PRIMARY KEY (id) INCLUDE (extra),
  UNIQUE (c) INCLUDE (d)
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.included (
  id bigint NOT NULL,
  extra integer,
  c text,
  d text
);

ALTER TABLE public.included
ADD CONSTRAINT included_c_d_key
UNIQUE (c) INCLUDE (d);

ALTER TABLE public.included
ADD CONSTRAINT included_pkey
PRIMARY KEY (id) INCLUDE (extra);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Inlining a PRIMARY KEY or UNIQUE constraint that specifies DEFERRABLE,
// INITIALLY DEFERRED, or NULLS NOT DISTINCT would drop those enforcement
// semantics from the dumped schema.
func TestDumpKeyWithOptionsKeepsOptions(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE options (
  id bigint PRIMARY KEY DEFERRABLE INITIALLY DEFERRED,
  a text UNIQUE DEFERRABLE,
  b text UNIQUE NULLS NOT DISTINCT
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.options (
  id bigint NOT NULL,
  a text,
  b text
);

ALTER TABLE public.options
ADD CONSTRAINT options_a_key
UNIQUE (a) DEFERRABLE;

ALTER TABLE public.options
ADD CONSTRAINT options_b_key
UNIQUE NULLS NOT DISTINCT (b);

ALTER TABLE public.options
ADD CONSTRAINT options_pkey
PRIMARY KEY (id) DEFERRABLE INITIALLY DEFERRED;
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Inlining a UNIQUE constraint on a column that already has a PRIMARY KEY or
// another UNIQUE constraint would cause Postgres to drop or overwrite the
// extra constraint, reducing the number of constraints after a roundtrip.
func TestDumpKeyKeepsRedundantUniques(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE redundant (
  id bigint PRIMARY KEY,
  day text UNIQUE
);
ALTER TABLE redundant ADD UNIQUE (id);
ALTER TABLE redundant ADD UNIQUE (day);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.redundant (
  id bigint PRIMARY KEY NOT NULL,
  "day" text UNIQUE
);

ALTER TABLE public.redundant
ADD CONSTRAINT redundant_day_key1
UNIQUE (day);

ALTER TABLE public.redundant
ADD CONSTRAINT redundant_id_key
UNIQUE (id);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Failing to recognize both quoted and unquoted spellings of a column name in
// Postgres's constraint definition would prevent bare keys on quoted or
// keyword-named columns from being inlined cleanly.
func TestDumpKeyOnQuotedColumnIsInlined(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE quoted (
  "Id" bigint PRIMARY KEY,
  "Day" text UNIQUE,
  "offset" int UNIQUE,
  "a""b" int UNIQUE,
  year int UNIQUE
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.quoted (
  "Id" bigint PRIMARY KEY NOT NULL,
  "Day" text UNIQUE,
  "offset" integer UNIQUE,
  "a""b" integer UNIQUE,
  "year" integer UNIQUE
);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Inlining constraints whose names predate a table or column rename would
// silently rename them to match the new table or column name on reload.
func TestDumpKeyNamedBeforeRenameKeepsItsName(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE renamed_old (
  id bigint PRIMARY KEY,
  email text UNIQUE
);
ALTER TABLE renamed_old RENAME TO renamed_new;
CREATE TABLE kept (
  id bigint PRIMARY KEY,
  email text UNIQUE
);
ALTER TABLE kept RENAME COLUMN email TO mail;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.kept (
  id bigint PRIMARY KEY NOT NULL,
  mail text
);

ALTER TABLE public.kept
ADD CONSTRAINT kept_email_key
UNIQUE (mail);

CREATE TABLE public.renamed_new (
  id bigint NOT NULL,
  email text
);

ALTER TABLE public.renamed_new
ADD CONSTRAINT renamed_old_email_key
UNIQUE (email);

ALTER TABLE public.renamed_new
ADD CONSTRAINT renamed_old_pkey
PRIMARY KEY (id);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// When a table name is long enough that Postgres truncates the generated
// primary key name to 63 bytes, spelling the constraint out explicitly
// preserves the exact truncated name across roundtrips.
func TestDumpKeyWithTruncatedDefaultNameKeepsItsName(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij (
  id bigint PRIMARY KEY
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij (
  id bigint NOT NULL
);

ALTER TABLE public.abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefghij
ADD CONSTRAINT abcdefghijabcdefghijabcdefghijabcdefghijabcdefghijabcdefgh_pkey
PRIMARY KEY (id);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Inlining a PRIMARY KEY or UNIQUE constraint that carries index storage
// parameters (WITH (fillfactor = ...), etc.) would drop those reloptions.
// Emitting them via ALTER TABLE ... ADD CONSTRAINT ... WITH (...) preserves
// them across PG 17 roundtrips, including alongside INCLUDE, DEFERRABLE,
// NULLS NOT DISTINCT, quoted column names, and EXCLUDE constraints.
func TestTableConstraintWithReloptions(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE reloptions_single (
  id bigint PRIMARY KEY WITH (fillfactor = 70),
  email text UNIQUE WITH (fillfactor = 80),
  during int4range NOT NULL,
  CONSTRAINT reloptions_single_no_overlap EXCLUDE USING gist (during WITH &&) WITH (fillfactor = 80)
);

CREATE TABLE reloptions_composite (
  a int NOT NULL,
  b int NOT NULL,
  c text,
  d int,
  PRIMARY KEY (a, b) WITH (fillfactor = 70, deduplicate_items = off),
  UNIQUE (c, d) WITH (fillfactor = 80)
);

CREATE TABLE reloptions_clauses (
  id bigint,
  extra int,
  c text,
  d int,
  "a) DEFERRABLE" int,
  "DEFERRABLE" int,
  PRIMARY KEY (id) INCLUDE (extra) WITH (fillfactor = 70) DEFERRABLE INITIALLY DEFERRED,
  UNIQUE NULLS NOT DISTINCT (c) INCLUDE (d) WITH (fillfactor = 75) DEFERRABLE INITIALLY DEFERRED,
  UNIQUE ("a) DEFERRABLE") INCLUDE ("DEFERRABLE") WITH (fillfactor = 65) DEFERRABLE
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.reloptions_clauses (
  id bigint NOT NULL,
  extra integer,
  c text,
  d integer,
  "a) DEFERRABLE" integer,
  "DEFERRABLE" integer
);

ALTER TABLE public.reloptions_clauses
ADD CONSTRAINT "reloptions_clauses_a) DEFERRABLE_DEFERRABLE_key"
UNIQUE ("a) DEFERRABLE") INCLUDE ("DEFERRABLE") WITH (fillfactor=65) DEFERRABLE;

ALTER TABLE public.reloptions_clauses
ADD CONSTRAINT reloptions_clauses_c_d_key
UNIQUE NULLS NOT DISTINCT (c) INCLUDE (d) WITH (fillfactor=75) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE public.reloptions_clauses
ADD CONSTRAINT reloptions_clauses_pkey
PRIMARY KEY (id) INCLUDE (extra) WITH (fillfactor=70) DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE public.reloptions_composite (
  a integer NOT NULL,
  b integer NOT NULL,
  c text,
  d integer
);

ALTER TABLE public.reloptions_composite
ADD CONSTRAINT reloptions_composite_c_d_key
UNIQUE (c, d) WITH (fillfactor=80);

ALTER TABLE public.reloptions_composite
ADD CONSTRAINT reloptions_composite_pkey
PRIMARY KEY (a, b) WITH (fillfactor=70, deduplicate_items=off);

CREATE TABLE public.reloptions_single (
  id bigint NOT NULL,
  email text,
  during int4range NOT NULL
);

ALTER TABLE public.reloptions_single
ADD CONSTRAINT reloptions_single_email_key
UNIQUE (email) WITH (fillfactor=80);

ALTER TABLE public.reloptions_single
ADD CONSTRAINT reloptions_single_no_overlap
EXCLUDE USING gist (during WITH &&) WITH (fillfactor='80');

ALTER TABLE public.reloptions_single
ADD CONSTRAINT reloptions_single_pkey
PRIMARY KEY (id) WITH (fillfactor=70);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

func TestConstraintStringWithIndexOptions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		conType    string
		definition string
		options    []string
		wantDef    string
	}{
		{
			name:       "primary key",
			conType:    "primary_key",
			definition: "PRIMARY KEY (id)",
			options:    []string{"fillfactor=70"},
			wantDef:    "PRIMARY KEY (id) WITH (fillfactor=70)",
		},
		{
			name:       "unique multiple options",
			conType:    "unique",
			definition: "UNIQUE (a, b)",
			options:    []string{"fillfactor=80", "deduplicate_items=off"},
			wantDef:    "UNIQUE (a, b) WITH (fillfactor=80, deduplicate_items=off)",
		},
		{
			name:       "deferrable initially deferred",
			conType:    "primary_key",
			definition: "PRIMARY KEY (id) DEFERRABLE INITIALLY DEFERRED",
			options:    []string{"fillfactor=70"},
			wantDef:    "PRIMARY KEY (id) WITH (fillfactor=70) DEFERRABLE INITIALLY DEFERRED",
		},
		{
			name:       "include",
			conType:    "primary_key",
			definition: "PRIMARY KEY (id) INCLUDE (x)",
			options:    []string{"fillfactor=70"},
			wantDef:    "PRIMARY KEY (id) INCLUDE (x) WITH (fillfactor=70)",
		},
		{
			name:       "using index tablespace",
			conType:    "primary_key",
			definition: "PRIMARY KEY (id) USING INDEX TABLESPACE fast_ts",
			options:    []string{"fillfactor=70"},
			wantDef:    "PRIMARY KEY (id) WITH (fillfactor=70) USING INDEX TABLESPACE fast_ts",
		},
		{
			name:       "include and using index tablespace and deferrable",
			conType:    "primary_key",
			definition: "PRIMARY KEY (id) INCLUDE (x) USING INDEX TABLESPACE fast_ts DEFERRABLE",
			options:    []string{"fillfactor=70"},
			wantDef:    "PRIMARY KEY (id) INCLUDE (x) WITH (fillfactor=70) USING INDEX TABLESPACE fast_ts DEFERRABLE",
		},
		{
			name:       "not valid",
			conType:    "unique",
			definition: "UNIQUE (id) NOT VALID",
			options:    []string{"fillfactor=70"},
			wantDef:    "UNIQUE (id) WITH (fillfactor=70) NOT VALID",
		},
		{
			name:       "already has with clause",
			conType:    "primary_key",
			definition: "PRIMARY KEY (id) WITH (fillfactor=70)",
			options:    []string{"fillfactor=70"},
			wantDef:    "PRIMARY KEY (id) WITH (fillfactor=70)",
		},
		{
			name:       "exclude untouched",
			conType:    "exclude",
			definition: "EXCLUDE USING gist (r WITH &&) WITH (fillfactor='80')",
			options:    []string{"fillfactor=80"},
			wantDef:    "EXCLUDE USING gist (r WITH &&) WITH (fillfactor='80')",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			con := schema.Constraint{
				Schema:       "public",
				TableName:    "items",
				Name:         "items_con",
				Type:         tc.conType,
				Definition:   tc.definition,
				IndexOptions: tc.options,
			}
			want := "ALTER TABLE public.items\nADD CONSTRAINT items_con\n" + tc.wantDef + ";"
			check.Equal(t, want, con.String())
		})
	}
}
