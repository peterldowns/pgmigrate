package schema_test

import (
	"database/sql"
	"testing"

	"github.com/peterldowns/pgmigrate/internal/schema"
	"github.com/peterldowns/pgmigrate/internal/testy/check"
)

// An index and a foreign key on the same table may share a name without either
// owning the other. Matching them by name would drop one of the two from the
// dump.
func TestDumpOwnedIndexNamedLikeForeignKey(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE foo (id bigint PRIMARY KEY);
CREATE TABLE bar (id bigint PRIMARY KEY, foo_id bigint);
CREATE INDEX bar_foo ON bar (foo_id);
ALTER TABLE bar ADD CONSTRAINT bar_foo FOREIGN KEY (foo_id) REFERENCES foo (id);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.bar (
  id bigint PRIMARY KEY,
  foo_id bigint
);

CREATE INDEX bar_foo ON public.bar USING btree (foo_id);

CREATE TABLE public.foo (
  id bigint PRIMARY KEY
);

ALTER TABLE public.bar
ADD CONSTRAINT bar_foo
FOREIGN KEY (foo_id) REFERENCES foo(id);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// A user-created index that happens to share a check constraint's name is not
// owned by that constraint. Matching constraints to indexes by name alone would
// silently drop the index from the dump.
func TestDumpOwnedIndexNamedLikeCheck(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE foo (id bigint PRIMARY KEY, n int);
CREATE INDEX foo_n ON foo (n);
ALTER TABLE foo ADD CONSTRAINT foo_n CHECK (n > 0);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.foo (
  id bigint PRIMARY KEY,
  n integer
);

CREATE INDEX foo_n ON public.foo USING btree (n);

ALTER TABLE public.foo
ADD CONSTRAINT foo_n
CHECK ((n > 0));
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// An exclusion constraint creates and owns its own backing index. Dumping a
// separate CREATE INDEX for that backing index would fail with a duplicate
// relation error when applying the schema.
func TestDumpOwnedExclusionConstraintIndexIsNotDumped(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE bookings (id bigint PRIMARY KEY, during int4range, EXCLUDE USING gist (during WITH &&));
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.bookings (
  id bigint PRIMARY KEY,
  during int4range
);

ALTER TABLE public.bookings
ADD CONSTRAINT bookings_during_excl
EXCLUDE USING gist (during WITH &&);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Constraint.Index must report only the backing index created by a primary key,
// unique or exclusion constraint. Reporting an index for a foreign key or check
// constraint would cause the dumper to suppress an unrelated user index.
func TestDumpOwnedConstraintIndexIsLoadedFromCatalog(t *testing.T) {
	t.Parallel()
	dbtest(t, query(`--sql
CREATE TABLE parent (
	id bigint PRIMARY KEY,
	code text UNIQUE,
	during int4range,
	EXCLUDE USING gist (during WITH &&)
);
CREATE TABLE child (
	parent_id bigint,
	n int
);
CREATE INDEX child_parent_fk ON child (parent_id);
ALTER TABLE child ADD CONSTRAINT child_parent_fk FOREIGN KEY (parent_id) REFERENCES parent (id);
CREATE INDEX child_n_check ON child (n);
ALTER TABLE child ADD CONSTRAINT child_n_check CHECK (n > 0);
	`), func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		byName := asMap(constraints)

		con, ok := byName["public.parent.parent_pkey"]
		if check.True(t, ok) {
			check.Equal(t, "primary_key", con.Type)
			check.Equal(t, "parent_pkey", con.Index)
		}

		con, ok = byName["public.parent.parent_code_key"]
		if check.True(t, ok) {
			check.Equal(t, "unique", con.Type)
			check.Equal(t, "parent_code_key", con.Index)
		}

		con, ok = byName["public.parent.parent_during_excl"]
		if check.True(t, ok) {
			check.Equal(t, "exclude", con.Type)
			check.Equal(t, "parent_during_excl", con.Index)
		}

		con, ok = byName["public.child.child_parent_fk"]
		if check.True(t, ok) {
			check.Equal(t, "foreign_key", con.Type)
			check.Equal(t, "", con.Index)
		}

		con, ok = byName["public.child.child_n_check"]
		if check.True(t, ok) {
			check.Equal(t, "check", con.Type)
			check.Equal(t, "", con.Index)
		}
		return nil
	})
}

// Serial and explicitly owned sequences must be created before their table and
// linked with ALTER SEQUENCE ... OWNED BY afterwards, while identity sequences
// are created implicitly by the column definition and standalone sequences stay
// unowned. Breaking this would lose sequence ownership or fail on apply.
func TestDumpOwnedSequences(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SEQUENCE standalone_seq;
CREATE TABLE counters (id serial PRIMARY KEY, small smallserial, ident bigint GENERATED ALWAYS AS IDENTITY, n bigint);
CREATE SEQUENCE counters_n_custom_seq OWNED BY counters.n;
CREATE TABLE by_default (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.by_default (
  id bigint PRIMARY KEY GENERATED BY DEFAULT AS IDENTITY
);

CREATE SEQUENCE public.counters_n_custom_seq;

CREATE TABLE public.counters (
  id serial PRIMARY KEY,
  small smallserial,
  ident bigint GENERATED ALWAYS AS IDENTITY,
  n bigint
);

ALTER SEQUENCE public.counters_n_custom_seq OWNED BY public.counters.n;

CREATE SEQUENCE public.standalone_seq;
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

// Serial shorthand inlining must only happen when recreating the column as
// smallserial/serial/bigserial produces the exact same catalog state. Any
// altered sequence option, non-default sequence name (including after a rename),
// nullable column, or non-nextval default must stay spelled out.
func TestDumpSerialInliningEdgeCases(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SCHEMA app;
CREATE SCHEMA "MixedSchema";

CREATE TABLE app.widgets (
  id serial PRIMARY KEY,
  big bigserial
);

CREATE TABLE "MixedSchema"."Order's" (
  "Row'sId" serial PRIMARY KEY
);

CREATE TABLE app.non_default_opts (
  id serial PRIMARY KEY
);
ALTER SEQUENCE app.non_default_opts_id_seq START WITH 100 INCREMENT BY 2 CACHE 5 CYCLE;

CREATE TABLE app.nullable_serial (
  id serial
);
ALTER TABLE app.nullable_serial ALTER COLUMN id DROP NOT NULL;

CREATE TABLE app.old_name (
  id serial PRIMARY KEY
);
ALTER TABLE app.old_name RENAME TO renamed_table;

CREATE TABLE app.custom_default (
  id integer NOT NULL DEFAULT 0
);
CREATE SEQUENCE app.custom_default_id_seq AS integer OWNED BY app.custom_default.id;

CREATE TABLE app.extra_owned (
  id serial PRIMARY KEY
);
CREATE SEQUENCE app.extra_owned_bonus_seq OWNED BY app.extra_owned.id;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS app;

CREATE SCHEMA IF NOT EXISTS "MixedSchema";

CREATE TABLE "MixedSchema"."Order's" (
  "Row'sId" serial PRIMARY KEY
);

CREATE SEQUENCE app.custom_default_id_seq AS integer;

CREATE TABLE app.custom_default (
  id integer NOT NULL DEFAULT 0
);

ALTER SEQUENCE app.custom_default_id_seq OWNED BY app.custom_default.id;

CREATE SEQUENCE app.extra_owned_bonus_seq;

CREATE TABLE app.extra_owned (
  id serial PRIMARY KEY
);

ALTER SEQUENCE app.extra_owned_bonus_seq OWNED BY app.extra_owned.id;

CREATE SEQUENCE app.non_default_opts_id_seq AS integer INCREMENT BY 2 START WITH 100 CACHE 5 CYCLE;

CREATE TABLE app.non_default_opts (
  id integer PRIMARY KEY DEFAULT nextval('app.non_default_opts_id_seq'::regclass)
);

ALTER SEQUENCE app.non_default_opts_id_seq OWNED BY app.non_default_opts.id;

CREATE SEQUENCE app.nullable_serial_id_seq AS integer;

CREATE TABLE app.nullable_serial (
  id integer DEFAULT nextval('app.nullable_serial_id_seq'::regclass)
);

ALTER SEQUENCE app.nullable_serial_id_seq OWNED BY app.nullable_serial.id;

CREATE SEQUENCE app.old_name_id_seq AS integer;

CREATE TABLE app.renamed_table (
  id integer NOT NULL DEFAULT nextval('app.old_name_id_seq'::regclass)
);

ALTER TABLE app.renamed_table
ADD CONSTRAINT old_name_pkey
PRIMARY KEY (id);

ALTER SEQUENCE app.old_name_id_seq OWNED BY app.renamed_table.id;

CREATE TABLE app.widgets (
  id serial PRIMARY KEY,
  big bigserial
);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"app", "MixedSchema"}}, original, expected)
}

// Non-default sequence options on identity columns (START WITH, INCREMENT BY,
// MINVALUE, MAXVALUE, CACHE, CYCLE, and custom SEQUENCE NAME) must be emitted
// inside GENERATED ... AS IDENTITY (...) so restoring reproduces the exact
// sequence configuration instead of resetting to defaults.
func TestDumpIdentitySequenceOptions(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE public.identity_cases (
  plain_small smallint GENERATED ALWAYS AS IDENTITY,
  plain_int integer GENERATED BY DEFAULT AS IDENTITY,
  plain_big bigint GENERATED ALWAYS AS IDENTITY,
  custom_opts bigint GENERATED ALWAYS AS IDENTITY (
    INCREMENT BY 5
    MINVALUE 100
    MAXVALUE 1000
    START WITH 150
    CACHE 4
    CYCLE
  ),
  descending_id integer GENERATED BY DEFAULT AS IDENTITY (
    INCREMENT BY -2
    MINVALUE -500
    MAXVALUE -10
    START WITH -20
  ),
  named_and_custom bigint GENERATED ALWAYS AS IDENTITY (
    SEQUENCE NAME public.custom_ident_seq
    START WITH 42
    CACHE 3
  ),
  altered_id bigint GENERATED ALWAYS AS IDENTITY
);
ALTER TABLE public.identity_cases ALTER COLUMN altered_id SET START WITH 500 SET INCREMENT BY 10;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.identity_cases (
  plain_small smallint GENERATED ALWAYS AS IDENTITY,
  plain_int integer GENERATED BY DEFAULT AS IDENTITY,
  plain_big bigint GENERATED ALWAYS AS IDENTITY,
  custom_opts bigint GENERATED ALWAYS AS IDENTITY (INCREMENT BY 5 MINVALUE 100 MAXVALUE 1000 START WITH 150 CACHE 4 CYCLE),
  descending_id integer GENERATED BY DEFAULT AS IDENTITY (INCREMENT BY -2 MINVALUE -500 MAXVALUE -10 START WITH -20),
  named_and_custom bigint GENERATED ALWAYS AS IDENTITY (SEQUENCE NAME public.custom_ident_seq START WITH 42 CACHE 3),
  altered_id bigint GENERATED ALWAYS AS IDENTITY (INCREMENT BY 10 START WITH 500)
);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)

	checkDumpRestore(t, original, func(db *sql.DB) error {
		var custom1, custom2, desc1, desc2, named1, altered1, altered2 int64
		err := db.QueryRow(`
			INSERT INTO public.identity_cases DEFAULT VALUES
			RETURNING custom_opts, descending_id, named_and_custom, altered_id
		`).Scan(&custom1, &desc1, &named1, &altered1)
		if err != nil {
			return err
		}
		err = db.QueryRow(`
			INSERT INTO public.identity_cases DEFAULT VALUES
			RETURNING custom_opts, descending_id, altered_id
		`).Scan(&custom2, &desc2, &altered2)
		if err != nil {
			return err
		}
		check.Equal(t, []int64{150, 155}, []int64{custom1, custom2})
		check.Equal(t, []int64{-20, -22}, []int64{desc1, desc2})
		check.Equal(t, int64(42), named1)
		check.Equal(t, []int64{500, 510}, []int64{altered1, altered2})
		return nil
	})
}

// NOT NULL is implied by inline PRIMARY KEY, IDENTITY, and serial shorthand
// columns and is omitted there, while UNIQUE NOT NULL, composite PRIMARY KEY
// columns, and non-inlined custom PRIMARY KEY columns must keep NOT NULL so
// every column line remains self-contained and lossless.
func TestDumpImpliedNotNullOmittedAndKept(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE public.not_null_cases (
  id bigint PRIMARY KEY NOT NULL,
  ident bigint GENERATED ALWAYS AS IDENTITY,
  ser serial,
  email text UNIQUE NOT NULL,
  nullable_unique text UNIQUE,
  plain text NOT NULL
);
CREATE TABLE public.composite_pk (
  a integer,
  b integer,
  PRIMARY KEY (a, b)
);
CREATE TABLE public.custom_pk (
  id bigint CONSTRAINT custom_pk_name PRIMARY KEY
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.composite_pk (
  a integer NOT NULL,
  b integer NOT NULL
);

ALTER TABLE public.composite_pk
ADD CONSTRAINT composite_pk_pkey
PRIMARY KEY (a, b);

CREATE TABLE public.custom_pk (
  id bigint NOT NULL
);

ALTER TABLE public.custom_pk
ADD CONSTRAINT custom_pk_name
PRIMARY KEY (id);

CREATE TABLE public.not_null_cases (
  id bigint PRIMARY KEY,
  ident bigint GENERATED ALWAYS AS IDENTITY,
  ser serial,
  email text UNIQUE NOT NULL,
  nullable_unique text UNIQUE,
  plain text NOT NULL
);
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}
