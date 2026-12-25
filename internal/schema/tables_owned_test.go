package schema_test

import (
	"database/sql"
	"testing"

	"github.com/peterldowns/testy/check"

	"github.com/peterldowns/pgmigrate/internal/schema"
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
  id bigint PRIMARY KEY NOT NULL,
  foo_id bigint
);

CREATE INDEX bar_foo ON public.bar USING btree (foo_id);

CREATE TABLE public.foo (
  id bigint PRIMARY KEY NOT NULL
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
  id bigint PRIMARY KEY NOT NULL,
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
  id bigint PRIMARY KEY NOT NULL,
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
  id bigint PRIMARY KEY NOT NULL GENERATED BY DEFAULT AS IDENTITY
);

CREATE SEQUENCE public.counters_id_seq AS integer;

CREATE SEQUENCE public.counters_n_custom_seq;

CREATE SEQUENCE public.counters_small_seq AS smallint;

CREATE TABLE public.counters (
  id integer PRIMARY KEY NOT NULL DEFAULT nextval('counters_id_seq'::regclass),
  small smallint NOT NULL DEFAULT nextval('counters_small_seq'::regclass),
  ident bigint NOT NULL GENERATED ALWAYS AS IDENTITY,
  n bigint
);

ALTER SEQUENCE public.counters_id_seq OWNED BY public.counters.id;

ALTER SEQUENCE public.counters_n_custom_seq OWNED BY public.counters.n;

ALTER SEQUENCE public.counters_small_seq OWNED BY public.counters.small;

CREATE SEQUENCE public.standalone_seq;
	`)
	checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}
