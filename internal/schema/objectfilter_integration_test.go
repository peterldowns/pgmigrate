package schema_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/peterldowns/testy/assert"
	"github.com/peterldowns/testy/check"

	"github.com/peterldowns/pgmigrate/internal/schema"
)

func TestExcludeObjectsOnlyDropsOwnedObjects(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE FUNCTION public.noop_trig() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RETURN NEW;
END;
$$;

CREATE SEQUENCE public.standalone_seq;

CREATE TABLE public.keep_table (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name text NOT NULL
);

CREATE TABLE public.drop_table (
  id serial PRIMARY KEY,
  email text NOT NULL,
  CONSTRAINT drop_table_email_nonempty CHECK (email <> '')
);

CREATE INDEX drop_table_email_idx ON public.drop_table (email);
CREATE TRIGGER drop_table_trig AFTER INSERT ON public.drop_table
  FOR EACH ROW EXECUTE FUNCTION public.noop_trig();
	`)

	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE OR REPLACE FUNCTION public.noop_trig()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
  RETURN NEW;
END;
$function$
;

CREATE TABLE public.keep_table (
  id bigint PRIMARY KEY GENERATED ALWAYS AS IDENTITY,
  name text NOT NULL
);

CREATE SEQUENCE public.standalone_seq;
	`)

	config := schema.DumpConfig{
		SchemaNames:    []string{"public"},
		ExcludeObjects: []string{"public.drop_table"},
	}
	checkSchemaRoundtrip(t, config, original, expected)
}

func TestIncludeAndExcludeObjectsWithGlobs(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE SCHEMA aaa;
CREATE SCHEMA bbb;

CREATE SEQUENCE public.standalone_keep_seq;
CREATE SEQUENCE public.standalone_other_seq;

CREATE TABLE public.app_users (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  email text NOT NULL
);
CREATE INDEX app_users_email_idx ON public.app_users (email);
CREATE INDEX app_users_debug_idx ON public.app_users (id, email);

CREATE TABLE public.app_temp (
  id bigint PRIMARY KEY
);

CREATE TABLE aaa.metrics (
  id bigint PRIMARY KEY
);

CREATE TABLE bbb.ignored (
  id bigint PRIMARY KEY
);
	`)

	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SCHEMA IF NOT EXISTS aaa;

CREATE SCHEMA IF NOT EXISTS bbb;

CREATE TABLE aaa.metrics (
  id bigint PRIMARY KEY
);

CREATE TABLE public.app_users (
  id bigint PRIMARY KEY GENERATED ALWAYS AS IDENTITY,
  email text NOT NULL
);

CREATE INDEX app_users_email_idx ON public.app_users USING btree (email);

CREATE SEQUENCE public.standalone_keep_seq;
	`)

	config := schema.DumpConfig{
		SchemaNames:    []string{"public", "aaa", "bbb"},
		IncludeObjects: []string{"app_*", "aaa.*", "standalone_keep_*"},
		ExcludeObjects: []string{"*_temp", "public.app_users_debug_idx"},
	}
	checkSchemaRoundtrip(t, config, original, expected)
}

func TestExcludeObjectsMaterializedViewAndViewTriggers(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE FUNCTION public.view_noop() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RETURN NEW;
END;
$$;

CREATE TABLE public.items (
  id bigint PRIMARY KEY,
  name text NOT NULL
);

CREATE VIEW public.items_view AS SELECT id, name FROM public.items;
CREATE TRIGGER items_view_trig INSTEAD OF INSERT ON public.items_view
  FOR EACH ROW EXECUTE FUNCTION public.view_noop();

CREATE MATERIALIZED VIEW public.items_mv AS SELECT id, name FROM public.items;
CREATE INDEX items_mv_name_idx ON public.items_mv (name);
	`)

	t.Run("excluding views drops their indexes and triggers", func(t *testing.T) {
		t.Parallel()
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE OR REPLACE FUNCTION public.view_noop()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
  RETURN NEW;
END;
$function$
;

CREATE TABLE public.items (
  id bigint PRIMARY KEY,
  name text NOT NULL
);
		`)
		config := schema.DumpConfig{
			SchemaNames:    []string{"public"},
			ExcludeObjects: []string{"items_*"},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("including views keeps their indexes and triggers", func(t *testing.T) {
		t.Parallel()
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE OR REPLACE FUNCTION public.view_noop()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
  RETURN NEW;
END;
$function$
;

CREATE TABLE public.items (
  id bigint PRIMARY KEY,
  name text NOT NULL
);

CREATE VIEW public.items_view AS
   SELECT id,
    name
   FROM items;

CREATE TRIGGER items_view_trig INSTEAD OF INSERT ON public.items_view FOR EACH ROW EXECUTE FUNCTION view_noop();

CREATE MATERIALIZED VIEW public.items_mv AS
   SELECT id,
    name
   FROM items;

CREATE INDEX items_mv_name_idx ON public.items_mv USING btree (name);
		`)
		config := schema.DumpConfig{
			SchemaNames:    []string{"public"},
			IncludeObjects: []string{"items*", "view_noop"},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})
}

func TestObjectFiltersWithPartitionedTablesAndData(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);
INSERT INTO public.status_enum (name) VALUES ('active'), ('inactive');

CREATE TABLE public.events (
  region text NOT NULL,
  event text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.events_us PARTITION OF public.events FOR VALUES IN ('us');
CREATE INDEX events_us_local_idx ON public.events_us (event);

INSERT INTO public.events (region, event) VALUES ('us', 'signup');
	`)

	t.Run("exclude_objects on partitioned parent cascades to child partitions and data", func(t *testing.T) {
		t.Parallel()
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);

INSERT INTO public.status_enum (name) VALUES
('active'),
('inactive')
;
		`)
		config := schema.DumpConfig{
			SchemaNames:       []string{"public"},
			ExcludeObjects:    []string{"public.events"},
			ExcludePartitions: []string{"*"},
			Data: []schema.Data{
				{Name: "*", OrderBy: "1 asc"},
			},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("exclude_objects on partitioned parent drops explicit data rule for cascade-removed leaf", func(t *testing.T) {
		t.Parallel()
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);
		`)
		config := schema.DumpConfig{
			SchemaNames:    []string{"public"},
			ExcludeObjects: []string{"public.events"},
			Data: []schema.Data{
				{Name: "events_us"},
			},
		}
		dbtest(t, original, func(db *sql.DB) error {
			result, err := schema.Parse(config, db)
			if err != nil {
				return err
			}
			check.Equal(t, expected, result.String())
			return nil
		})

		checkSchemaRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, expected, expected)
	})

	t.Run("include_objects targeting only a child partition does not emit orphan PARTITION OF", func(t *testing.T) {
		t.Parallel()
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);
		`)
		config := schema.DumpConfig{
			SchemaNames:    []string{"public"},
			IncludeObjects: []string{"public.status_enum", "public.events_us"},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("rejects data dump when exclude_objects drops a child partition of an included parent", func(t *testing.T) {
		t.Parallel()
		dbtest(t, original, func(db *sql.DB) error {
			config := schema.DumpConfig{
				SchemaNames:    []string{"public"},
				ExcludeObjects: []string{"public.events_us"},
				Data: []schema.Data{
					{Name: "events"},
				},
			}
			_, err := schema.Parse(config, db)
			assert.NotEqual(t, nil, err)
			check.True(t, strings.Contains(err.Error(), "cannot dump data for partitioned table public.events"))
			return nil
		})
	})
}

func TestDumpReplaysConfiguredDependencyOnQuotedTable(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{Dependencies: map[string][]string{
		`public."A-Source".a_check`: {"Z-Target"},
	}}
	var dump string
	dbtest(t, `
		CREATE TABLE public."Z-Target" (id integer);
		CREATE TABLE public."A-Source" (
			id oid,
			CONSTRAINT a_check CHECK (id <> 'public."Z-Target"'::regclass::oid)
		);
	`, func(db *sql.DB) error {
		parsed, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		dump = parsed.String()
		return nil
	})
	dbtest(t, dump, func(db *sql.DB) error {
		_, err := db.Exec(`INSERT INTO public."A-Source" VALUES ('public."Z-Target"'::regclass::oid)`)
		assert.NotEqual(t, nil, err)
		check.True(t, strings.Contains(err.Error(), "a_check"))
		return nil
	})
}

func TestConfigDependenciesAndDataSupportStarGlobs(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE SCHEMA aaa;

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);
INSERT INTO public.status_enum (name) VALUES ('open'), ('closed');

CREATE TABLE aaa.role_enum (
  name text PRIMARY KEY
);
INSERT INTO aaa.role_enum (name) VALUES ('admin'), ('member');

CREATE TABLE public.a_table (
  id int PRIMARY KEY
);
CREATE TABLE public.z_table (
  id int PRIMARY KEY
);
	`)

	t.Run("unqualified *_enum defaults to public schema", func(t *testing.T) {
		t.Parallel()
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SCHEMA IF NOT EXISTS aaa;

CREATE TABLE aaa.role_enum (
  name text PRIMARY KEY
);

CREATE TABLE public.z_table (
  id integer PRIMARY KEY
);

CREATE TABLE public.a_table (
  id integer PRIMARY KEY
);

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);

INSERT INTO public.status_enum (name) VALUES
('closed'),
('open')
;
		`)
		config := schema.DumpConfig{
			SchemaNames: []string{"public", "aaa"},
			Dependencies: map[string][]string{
				"a_*": {"z_*"},
			},
			Data: []schema.Data{
				{Name: "*_enum", OrderBy: "name asc"},
			},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("schema-qualified *.*_enum matches across all schemas", func(t *testing.T) {
		t.Parallel()
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SCHEMA IF NOT EXISTS aaa;

CREATE TABLE aaa.role_enum (
  name text PRIMARY KEY
);

CREATE TABLE public.z_table (
  id integer PRIMARY KEY
);

CREATE TABLE public.a_table (
  id integer PRIMARY KEY
);

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);

INSERT INTO aaa.role_enum (name) VALUES
('admin'),
('member')
;

INSERT INTO public.status_enum (name) VALUES
('closed'),
('open')
;
		`)
		config := schema.DumpConfig{
			SchemaNames: []string{"public", "aaa"},
			Dependencies: map[string][]string{
				"a_*": {"z_*"},
			},
			Data: []schema.Data{
				{Name: "*.*_enum", OrderBy: "name asc"},
			},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})
}
