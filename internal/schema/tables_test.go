package schema_test

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/peterldowns/testy/assert"
	"github.com/peterldowns/testy/check"

	"github.com/peterldowns/pgmigrate/internal/schema"
	"github.com/peterldowns/pgmigrate/internal/withdb"
)

func checkSchemaRoundtrip(t *testing.T, config schema.DumpConfig, original, expected string) {
	t.Helper()
	dbtest(t, original, func(db *sql.DB) error {
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, expected, result.String())
		return nil
	})

	dbtest(t, expected, func(db *sql.DB) error {
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, expected, result.String())
		return nil
	})
}

func TestDumpRestoresZeroColumnTables(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{Data: []schema.Data{{Name: "removed_cols"}}}
	var dump string
	dbtest(t, `
		CREATE TABLE no_columns ();
		CREATE TABLE removed_cols (value integer);
		INSERT INTO removed_cols VALUES (1), (2);
		ALTER TABLE removed_cols DROP COLUMN value;
	`, func(db *sql.DB) error {
		parsed, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		dump = parsed.String()
		return nil
	})
	dbtest(t, dump, func(db *sql.DB) error {
		var empty, restored, liveColumns int
		err := db.QueryRow(`
			SELECT (SELECT count(*) FROM no_columns),
				(SELECT count(*) FROM removed_cols),
				(SELECT count(*) FROM pg_attribute
				 WHERE attrelid IN ('no_columns'::regclass, 'removed_cols'::regclass)
				 AND attnum > 0 AND NOT attisdropped)
		`).Scan(&empty, &restored, &liveColumns)
		if err != nil {
			return err
		}
		check.Equal(t, 0, empty)
		check.Equal(t, 2, restored)
		check.Equal(t, 0, liveColumns)
		reparsed, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, dump, reparsed.String())
		return nil
	})
}

func TestDumpingTablesWithPartitions(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	original := query(`--sql
create table events (
    created timestamp with time zone not null default now(),
    event text
) partition by range (created);

create table events_p20250101 partition of events for values from ('2025-01-01 00:00:00Z') to ('2025-02-01 00:00:00Z');
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.events (
  created timestamp with time zone NOT NULL DEFAULT now(),
  event text
) PARTITION BY RANGE (created);

CREATE TABLE public.events_p20250101 PARTITION OF public.events FOR VALUES FROM ('2025-01-01 00:00:00+00') TO ('2025-02-01 00:00:00+00');
	`)
	checkSchemaRoundtrip(t, config, original, expected)
}

func TestPartitionedTablesDependOnEachOther(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	ctx := context.Background()
	original := query(`--sql
create table events (
    created timestamp with time zone not null default now(),
    event text
) partition by range (created);

create table events_p20250101 partition of events for values from ('2025-01-01 00:00:00Z') to ('2025-02-01 00:00:00Z');
	`)
	var result *schema.Schema
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		var err error
		if _, err = db.ExecContext(ctx, original); err != nil {
			return err
		}
		result, err = schema.Parse(config, db)
		return err
	})
	assert.Nil(t, err)
	assert.NotEqual(t, nil, result)

	tables := asMap(result.Tables)
	parent, ok := tables["public.events"]
	assert.True(t, ok)
	child, ok := tables["public.events_p20250101"]
	assert.True(t, ok)
	assert.Equal(t, []string{"public.events"}, child.DependsOn())
	assert.Equal(t, nil, parent.DependsOn())
}

func TestDumpingPartitionStrategiesAndSubpartitions(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	original := query(`--sql
CREATE TABLE empty_partitioned (
    created timestamptz NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE by_hash (
    id bigint PRIMARY KEY NOT NULL
) PARTITION BY HASH (id);

CREATE TABLE by_hash_0 PARTITION OF by_hash FOR VALUES WITH (modulus 2, remainder 0);
CREATE TABLE by_hash_1 PARTITION OF by_hash FOR VALUES WITH (modulus 2, remainder 1);

CREATE TABLE regional_events (
    created timestamptz NOT NULL,
    region text NOT NULL,
    payload text
) PARTITION BY RANGE (created);

CREATE TABLE regional_events_2025 PARTITION OF regional_events
    FOR VALUES FROM ('2025-01-01 00:00:00Z') TO ('2026-01-01 00:00:00Z')
    PARTITION BY LIST (region);

CREATE TABLE regional_events_2025_us PARTITION OF regional_events_2025
    FOR VALUES IN ('us');

CREATE TABLE regional_events_default PARTITION OF regional_events DEFAULT;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.by_hash (
  id bigint PRIMARY KEY
) PARTITION BY HASH (id);

CREATE TABLE public.by_hash_0 PARTITION OF public.by_hash FOR VALUES WITH (modulus 2, remainder 0);

CREATE TABLE public.by_hash_1 PARTITION OF public.by_hash FOR VALUES WITH (modulus 2, remainder 1);

CREATE TABLE public.empty_partitioned (
  created timestamp with time zone NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE public.regional_events (
  created timestamp with time zone NOT NULL,
  region text NOT NULL,
  payload text
) PARTITION BY RANGE (created);

CREATE TABLE public.regional_events_2025 PARTITION OF public.regional_events FOR VALUES FROM ('2025-01-01 00:00:00+00') TO ('2026-01-01 00:00:00+00') PARTITION BY LIST (region);

CREATE TABLE public.regional_events_2025_us PARTITION OF public.regional_events_2025 FOR VALUES IN ('us');

CREATE TABLE public.regional_events_default PARTITION OF public.regional_events DEFAULT;
	`)
	checkSchemaRoundtrip(t, config, original, expected)
}

func TestDumpingPartitionedTableWithInheritedAndLocalObjects(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	// Child partition name `a_events_2025` intentionally sorts before parent `z_events`
	// to verify inherited CHECK constraints cannot collide in Sort and keep the child's copy.
	original := query(`--sql
CREATE FUNCTION public.noop_trigger() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RETURN NEW;
END;
$$;

CREATE TABLE public.users (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY
);

CREATE TABLE public.z_events (
  id bigint GENERATED ALWAYS AS IDENTITY NOT NULL,
  user_id bigint NOT NULL,
  created timestamptz NOT NULL DEFAULT now(),
  event text NOT NULL,
  code text,
  PRIMARY KEY (id, created),
  CONSTRAINT event_nonempty CHECK (event <> ''),
  FOREIGN KEY (user_id) REFERENCES public.users (id)
) PARTITION BY RANGE (created);

COMMENT ON TABLE public.z_events IS 'all events';
COMMENT ON COLUMN public.z_events.event IS 'event name';

CREATE INDEX z_events_event_idx ON public.z_events (event);
CREATE TRIGGER z_events_audit AFTER INSERT ON public.z_events
  FOR EACH ROW EXECUTE FUNCTION public.noop_trigger();

CREATE TABLE public.a_events_2025 PARTITION OF public.z_events
  FOR VALUES FROM ('2025-01-01 00:00:00Z') TO ('2026-01-01 00:00:00Z');

COMMENT ON TABLE public.a_events_2025 IS '2025 partition';
CREATE INDEX a_events_2025_local_idx ON public.a_events_2025 (user_id);
ALTER TABLE public.a_events_2025 ADD CONSTRAINT a_events_2025_code_key UNIQUE (code);
ALTER TABLE public.a_events_2025 ADD CONSTRAINT a_events_2025_local_check CHECK (code IS NULL OR code <> '');
CREATE TRIGGER a_events_2025_local_trig AFTER UPDATE ON public.a_events_2025
  FOR EACH ROW EXECUTE FUNCTION public.noop_trigger();

CREATE TABLE public.event_notes (
  id bigint PRIMARY KEY,
  event_id bigint NOT NULL,
  event_created timestamptz NOT NULL,
  FOREIGN KEY (event_id, event_created) REFERENCES public.z_events (id, created)
);
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE OR REPLACE FUNCTION public.noop_trigger()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
  RETURN NEW;
END;
$function$
;

CREATE TABLE public.z_events (
  id bigint GENERATED ALWAYS AS IDENTITY,
  user_id bigint NOT NULL,
  created timestamp with time zone NOT NULL DEFAULT now(),
  event text NOT NULL,
  code text
) PARTITION BY RANGE (created);

COMMENT ON TABLE public.z_events IS 'all events';

COMMENT ON COLUMN public.z_events.event IS 'event name';

CREATE INDEX z_events_event_idx ON ONLY public.z_events USING btree (event);

ALTER TABLE public.z_events
ADD CONSTRAINT event_nonempty
CHECK ((event <> ''::text));

ALTER TABLE public.z_events
ADD CONSTRAINT z_events_pkey
PRIMARY KEY (id, created);

CREATE TRIGGER z_events_audit AFTER INSERT ON public.z_events FOR EACH ROW EXECUTE FUNCTION noop_trigger();

CREATE TABLE public.a_events_2025 PARTITION OF public.z_events FOR VALUES FROM ('2025-01-01 00:00:00+00') TO ('2026-01-01 00:00:00+00');

COMMENT ON TABLE public.a_events_2025 IS '2025 partition';

CREATE INDEX a_events_2025_local_idx ON public.a_events_2025 USING btree (user_id);

ALTER TABLE public.a_events_2025
ADD CONSTRAINT a_events_2025_code_key
UNIQUE (code);

ALTER TABLE public.a_events_2025
ADD CONSTRAINT a_events_2025_local_check
CHECK (((code IS NULL) OR (code <> ''::text)));

CREATE TRIGGER a_events_2025_local_trig AFTER UPDATE ON public.a_events_2025 FOR EACH ROW EXECUTE FUNCTION noop_trigger();

CREATE TABLE public.event_notes (
  id bigint PRIMARY KEY,
  event_id bigint NOT NULL,
  event_created timestamp with time zone NOT NULL
);

ALTER TABLE public.event_notes
ADD CONSTRAINT event_notes_event_id_event_created_fkey
FOREIGN KEY (event_id, event_created) REFERENCES z_events(id, created);

CREATE TABLE public.users (
  id bigint PRIMARY KEY GENERATED ALWAYS AS IDENTITY
);

ALTER TABLE public.z_events
ADD CONSTRAINT z_events_user_id_fkey
FOREIGN KEY (user_id) REFERENCES users(id);
	`)
	checkSchemaRoundtrip(t, config, original, expected)
}

func TestViewDependingOnPartitionedTable(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	// View name `active_events` sorts alphabetically before `events`.
	original := query(`--sql
CREATE TABLE public.events (
  created timestamptz NOT NULL,
  event text NOT NULL
) PARTITION BY RANGE (created);

CREATE VIEW public.active_events AS
  SELECT created, event FROM public.events;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.events (
  created timestamp with time zone NOT NULL,
  event text NOT NULL
) PARTITION BY RANGE (created);

CREATE VIEW public.active_events AS
   SELECT created,
    event
   FROM events;
	`)
	checkSchemaRoundtrip(t, config, original, expected)
}

func TestCrossSchemaAndQuotedPartitionedTables(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"MySchema", "archive"}}
	original := query(`--sql
CREATE SCHEMA "MySchema";
CREATE SCHEMA archive;

CREATE TABLE "MySchema"."Order" (
  created timestamptz NOT NULL,
  total int NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE archive.order_2025 PARTITION OF "MySchema"."Order"
  FOR VALUES FROM ('2025-01-01 00:00:00Z') TO ('2026-01-01 00:00:00Z');
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS "MySchema";

CREATE SCHEMA IF NOT EXISTS archive;

CREATE TABLE "MySchema"."Order" (
  created timestamp with time zone NOT NULL,
  total integer NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE archive.order_2025 PARTITION OF "MySchema"."Order" FOR VALUES FROM ('2025-01-01 00:00:00+00') TO ('2026-01-01 00:00:00+00');
	`)
	checkSchemaRoundtrip(t, config, original, expected)
}

func TestClassicInheritsTableDoesNotCrash(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	dbtest(t, query(`--sql
CREATE TABLE public.parent_a (a int);
CREATE TABLE public.parent_b (b int);
CREATE TABLE public.child_multi () INHERITS (public.parent_a, public.parent_b);
	`), func(db *sql.DB) error {
		tables, err := schema.LoadTables(config, db)
		if err != nil {
			return err
		}
		byKey := asMap(tables)
		child, ok := byKey["public.child_multi"]
		if check.True(t, ok) {
			check.Equal(t, false, child.IsPartition())
			check.Equal(t, "", child.ParentKey())
		}
		return nil
	})
}

func TestExcludePartitionsPerTableAndSubpartitions(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE FUNCTION public.noop() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RETURN NEW;
END;
$$;

CREATE TABLE public.events (
  created timestamptz NOT NULL,
  region text NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE public.events_2025 PARTITION OF public.events
  FOR VALUES FROM ('2025-01-01 00:00:00Z') TO ('2026-01-01 00:00:00Z')
  PARTITION BY LIST (region);

CREATE TABLE public.events_2025_us PARTITION OF public.events_2025
  FOR VALUES IN ('us');

CREATE INDEX events_2025_us_local_idx ON public.events_2025_us (created);
ALTER TABLE public.events_2025_us ADD CONSTRAINT events_2025_us_check CHECK (region <> '');
CREATE TRIGGER events_2025_us_trig AFTER INSERT ON public.events_2025_us
  FOR EACH ROW EXECUTE FUNCTION public.noop();

CREATE TABLE public.tenants (
  region text NOT NULL,
  name text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.tenants_us PARTITION OF public.tenants FOR VALUES IN ('us');
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE OR REPLACE FUNCTION public.noop()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
BEGIN
  RETURN NEW;
END;
$function$
;

CREATE TABLE public.events (
  created timestamp with time zone NOT NULL,
  region text NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE public.tenants (
  region text NOT NULL,
  name text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.tenants_us PARTITION OF public.tenants FOR VALUES IN ('us');
	`)

	t.Run("qualified parent name", func(t *testing.T) {
		t.Parallel()
		config := schema.DumpConfig{
			SchemaNames:       []string{"public"},
			ExcludePartitions: []string{"public.events"},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("unqualified parent name defaults to public", func(t *testing.T) {
		t.Parallel()
		config := schema.DumpConfig{
			SchemaNames:       []string{"public"},
			ExcludePartitions: []string{"events"},
		}
		checkSchemaRoundtrip(t, config, original, expected)
	})
}

func TestExcludePartitionsGlobPatterns(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE SCHEMA archive;

CREATE TABLE public.logs_app (
  created timestamptz NOT NULL
) PARTITION BY RANGE (created);
CREATE TABLE public.logs_app_2025 PARTITION OF public.logs_app DEFAULT;

CREATE TABLE public.tenants (
  region text NOT NULL
) PARTITION BY LIST (region);
CREATE TABLE public.tenants_us PARTITION OF public.tenants FOR VALUES IN ('us');

CREATE TABLE archive.metrics (
  created timestamptz NOT NULL
) PARTITION BY RANGE (created);
CREATE TABLE archive.metrics_2025 PARTITION OF archive.metrics DEFAULT;
	`)

	t.Run("star excludes all partitions across schemas", func(t *testing.T) {
		t.Parallel()
		config := schema.DumpConfig{
			SchemaNames:       []string{"public", "archive"},
			ExcludePartitions: []string{"*"},
		}
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SCHEMA IF NOT EXISTS archive;

CREATE TABLE archive.metrics (
  created timestamp with time zone NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE public.logs_app (
  created timestamp with time zone NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE public.tenants (
  region text NOT NULL
) PARTITION BY LIST (region);
		`)
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("schema and prefix globs", func(t *testing.T) {
		t.Parallel()
		config := schema.DumpConfig{
			SchemaNames:       []string{"public", "archive"},
			ExcludePartitions: []string{"public.logs_*", "archive.*"},
		}
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SCHEMA IF NOT EXISTS archive;

CREATE TABLE archive.metrics (
  created timestamp with time zone NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE public.logs_app (
  created timestamp with time zone NOT NULL
) PARTITION BY RANGE (created);

CREATE TABLE public.tenants (
  region text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.tenants_us PARTITION OF public.tenants FOR VALUES IN ('us');
		`)
		checkSchemaRoundtrip(t, config, original, expected)
	})
}

func TestPartitionedTableDataDumpAndExclusions(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);
INSERT INTO public.status_enum (name) VALUES ('active'), ('archived');

CREATE TABLE public.events (
  region text NOT NULL,
  event text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.events_us PARTITION OF public.events
  FOR VALUES IN ('us');

INSERT INTO public.events (region, event) VALUES ('us', 'hello');
	`)

	t.Run("wildcard data on partitioned table does not duplicate child partition rows", func(t *testing.T) {
		t.Parallel()
		config := schema.DumpConfig{
			SchemaNames: []string{"public"},
			Data: []schema.Data{
				{Name: "events%"},
			},
		}
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.events (
  region text NOT NULL,
  event text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.events_us PARTITION OF public.events FOR VALUES IN ('us');

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);

INSERT INTO public.events (region, event) VALUES
('us', 'hello')
;
		`)
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("wildcard data on regular table works when all partitions excluded", func(t *testing.T) {
		t.Parallel()
		config := schema.DumpConfig{
			SchemaNames:       []string{"public"},
			ExcludePartitions: []string{"*"},
			Data: []schema.Data{
				{Name: "%_enum", OrderBy: "name asc"},
			},
		}
		expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.events (
  region text NOT NULL,
  event text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.status_enum (
  name text PRIMARY KEY
);

INSERT INTO public.status_enum (name) VALUES
('active'),
('archived')
;
		`)
		checkSchemaRoundtrip(t, config, original, expected)
	})

	t.Run("rejects explicit data dump for partitioned parent whose partitions are excluded", func(t *testing.T) {
		t.Parallel()
		dbtest(t, original, func(db *sql.DB) error {
			config := schema.DumpConfig{
				SchemaNames:       []string{"public"},
				ExcludePartitions: []string{"public.events"},
				Data: []schema.Data{
					{Schema: "public", Name: "events"},
				},
			}
			_, err := schema.Parse(config, db)
			assert.NotEqual(t, nil, err)
			check.True(t, strings.Contains(err.Error(), "cannot dump data for partitioned table public.events"))
			return nil
		})
	})

	t.Run("rejects wildcard data dump matching partitioned parent whose partitions are excluded", func(t *testing.T) {
		t.Parallel()
		dbtest(t, original, func(db *sql.DB) error {
			config := schema.DumpConfig{
				SchemaNames:       []string{"public"},
				ExcludePartitions: []string{"*"},
				Data: []schema.Data{
					{Name: "events%"},
				},
			}
			_, err := schema.Parse(config, db)
			assert.NotEqual(t, nil, err)
			check.True(t, strings.Contains(err.Error(), "cannot dump data for partitioned table public.events"))
			return nil
		})
	})

	t.Run("rejects explicit data dump for excluded child partition", func(t *testing.T) {
		t.Parallel()
		dbtest(t, original, func(db *sql.DB) error {
			config := schema.DumpConfig{
				SchemaNames:       []string{"public"},
				ExcludePartitions: []string{"public.events"},
				Data: []schema.Data{
					{Name: "events_us"},
				},
			}
			_, err := schema.Parse(config, db)
			assert.NotEqual(t, nil, err)
			check.True(t, strings.Contains(err.Error(), "cannot dump data for excluded partition public.events_us"))
			return nil
		})
	})
}

func TestDumpingTableColumnCollations(t *testing.T) {
	t.Parallel()

	setup := query(`--sql
CREATE SCHEMA custom_schema;
CREATE SCHEMA "MySchema";
CREATE COLLATION public.ci_text (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE COLLATION custom_schema.case_insensitive (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE COLLATION "MySchema"."CaseInsensitive" (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
CREATE COLLATION custom_schema."dotted.ci" (provider = icu, locale = 'und-u-ks-level2', deterministic = false);
	`)

	original := query(`--sql
CREATE TABLE public.accounts (
  plain_name text,
  default_name text COLLATE "default",
  c_code text COLLATE "C" NOT NULL,
  icu_code text COLLATE "und-x-icu",
  posix_code text COLLATE "POSIX",
  us_name text COLLATE "en_US",
  pub_ci text COLLATE public.ci_text,
  email text COLLATE custom_schema.case_insensitive NOT NULL,
  quoted_ci text COLLATE "MySchema"."CaseInsensitive",
  dotted_ci text COLLATE custom_schema."dotted.ci"
);
	`)

	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE TABLE public.accounts (
  plain_name text,
  default_name text,
  c_code text COLLATE "C" NOT NULL,
  icu_code text COLLATE "und-x-icu",
  posix_code text COLLATE "POSIX",
  us_name text COLLATE "en_US",
  pub_ci text COLLATE public.ci_text,
  email text COLLATE custom_schema.case_insensitive NOT NULL,
  quoted_ci text COLLATE "MySchema"."CaseInsensitive",
  dotted_ci text COLLATE custom_schema."dotted.ci"
);
	`)

	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	var dumped string
	dbtest(t, setup+"\n"+original, func(db *sql.DB) error {
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		dumped = result.String()
		check.Equal(t, expected, dumped)
		return nil
	})

	// Roundtrip the dumped DDL into a fresh database (where custom_schema is not in search_path).
	dbtest(t, setup+"\n"+dumped, func(db *sql.DB) error {
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, expected, result.String())
		return nil
	})
}
