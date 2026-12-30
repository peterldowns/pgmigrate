package schema_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/peterldowns/testy/assert"
	"github.com/peterldowns/testy/check"

	"github.com/peterldowns/pgmigrate/internal/schema"
	"github.com/peterldowns/pgmigrate/internal/withdb"
)

func TestLoadFunctionsWithoutAny(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		functions, err := schema.LoadFunctions(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, []*schema.Function{}, functions)
		return nil
	})
	assert.Nil(t, err)
}

func TestDumpRestoresAggregates(t *testing.T) {
	t.Parallel()
	checkDumpRestore(t, `
		CREATE FUNCTION public.z_step(state integer, value integer)
		RETURNS integer LANGUAGE sql IMMUTABLE AS 'SELECT state + value';
		CREATE AGGREGATE public.b_total(integer) (
			SFUNC = public.z_step, STYPE = integer, INITCOND = '0',
			COMBINEFUNC = pg_catalog.int4pl, PARALLEL = SAFE, SORTOP = OPERATOR(pg_catalog.<)
		);
		CREATE AGGREGATE public.b_count(*) (
			SFUNC = pg_catalog.int8inc, STYPE = bigint, INITCOND = '0'
		);
		CREATE AGGREGATE public.b_median(double precision ORDER BY double precision) (
			SFUNC = pg_catalog.ordered_set_transition, STYPE = internal,
			FINALFUNC = pg_catalog.percentile_cont_float8_final
		);
		CREATE VIEW public.a_summary AS
			SELECT public.b_total(value) AS total, public.b_count(*) AS count,
				public.b_median(0.5) WITHIN GROUP (ORDER BY value::double precision) AS median
			FROM (VALUES (3), (7)) AS inputs(value);
	`, func(db *sql.DB) error {
		var total, count int
		var median float64
		if err := db.QueryRow("SELECT total, count, median FROM public.a_summary").Scan(&total, &count, &median); err != nil {
			return err
		}
		check.Equal(t, 10, total)
		check.Equal(t, 2, count)
		check.Equal(t, 5.0, median)
		return nil
	})
}

func TestLoadFunctionResultIsStable(t *testing.T) {
	t.Parallel()
	original := query(`--sql
create function public."MixedCaseExample"(i int)
returns integer as $$
select i + 1
$$ language SQL;
	`)
	result := query(`--sql
CREATE OR REPLACE FUNCTION public."MixedCaseExample"(i integer)
 RETURNS integer
 LANGUAGE sql
AS $function$
select i + 1
$function$
;
	`)
	checkFunction(t, original, result)
	checkFunction(t, result, result)
}

func TestLoadFunctionLowerCaseNotQuoted(t *testing.T) {
	t.Parallel()
	def := query(`--sql
CREATE OR REPLACE FUNCTION public.dummy_len_plus_one(t text)
 RETURNS integer
 LANGUAGE sql
AS $function$
select bit_length(t) + 1
$function$
;
	`)
	checkFunction(t, def, def)
}

func TestLoadFunctionParsesAllAttributes(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	ctx := context.Background()
	def := query(`--sql

CREATE OR REPLACE FUNCTION public.b58_encode(input bigint, suffix text)
 RETURNS text
 LANGUAGE plpgsql
 IMMUTABLE STRICT
 PARALLEL SAFE
AS $function$
DECLARE
    base constant INT := 58;
    alphabet constant TEXT[] := string_to_array('123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz', null);

    result TEXT := '';
    remainder INT;
    temp BIGINT;
begin
    IF input < 0 THEN
      RAISE EXCEPTION 'negative bigints are not supported';
    END IF;

    temp := input;

    LOOP
      remainder := temp % base;
      temp := temp / base;
      result := alphabet[remainder + 1] || result;

      exit when temp <= 0;
    END LOOP;

    RETURN result || suffix;
end;
$function$
;

	`)
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		if _, err := db.Exec(def); err != nil {
			return err
		}
		functions, err := schema.LoadFunctions(config, db)
		if err != nil {
			return err
		}
		if !check.Equal(t, 1, len(functions)) {
			return nil
		}
		parsed := functions[0]
		check.Equal(t, "public", parsed.Schema)
		check.Equal(t, "b58_encode", parsed.Name)
		check.Equal(t, "plpgsql", parsed.Language)
		check.Equal(t, "func", parsed.Kind)
		check.Equal(t, "immutable", parsed.Volatility)
		check.Equal(t, "safe", parsed.Parallel)
		check.Equal(t, "invoker", parsed.Security)
		check.Equal(t, "text", parsed.ResultType)
		check.Equal(t, "input bigint, suffix text", parsed.ArgumentTypes)
		return nil
	})
	assert.Nil(t, err)
}

func TestLoadOverloadedFunctions(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	def := query(`--sql
CREATE FUNCTION public.add_values(a integer, b integer)
RETURNS integer AS $$
select a + b
$$ LANGUAGE sql;

CREATE FUNCTION public.add_values(a integer)
RETURNS integer AS $$
select a + 1
$$ LANGUAGE sql;
	`)
	expectedFirst := query(`--sql
CREATE OR REPLACE FUNCTION public.add_values(a integer)
 RETURNS integer
 LANGUAGE sql
AS $function$
select a + 1
$function$
;
	`)
	expectedSecond := query(`--sql
CREATE OR REPLACE FUNCTION public.add_values(a integer, b integer)
 RETURNS integer
 LANGUAGE sql
AS $function$
select a + b
$function$
;
	`)
	dbtest(t, def, func(db *sql.DB) error {
		functions, err := schema.LoadFunctions(config, db)
		if err != nil {
			return err
		}
		if !check.Equal(t, 2, len(functions)) {
			return nil
		}
		check.Equal(t, "a integer", functions[0].ArgumentTypes)
		check.Equal(t, expectedFirst, functions[0].String())
		check.Equal(t, "a integer, b integer", functions[1].ArgumentTypes)
		check.Equal(t, expectedSecond, functions[1].String())
		return nil
	})
}

func TestLoadFunctionQuotedSchemaAndName(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{SchemaNames: []string{"MixedSchema", "schema-with-hyphens"}}
	def := query(`--sql
CREATE SCHEMA "MixedSchema";
CREATE SCHEMA "schema-with-hyphens";

CREATE FUNCTION "MixedSchema"."MixedFn"(i integer)
RETURNS integer AS $$
select i + 1
$$ LANGUAGE sql;

CREATE FUNCTION "schema-with-hyphens"."hyphen-fn"(i integer)
RETURNS integer AS $$
select i + 2
$$ LANGUAGE sql;
	`)
	dbtest(t, def, func(db *sql.DB) error {
		functions, err := schema.LoadFunctions(config, db)
		if err != nil {
			return err
		}
		if !check.Equal(t, 2, len(functions)) {
			return nil
		}
		check.Equal(t, "MixedSchema", functions[0].Schema)
		check.Equal(t, "MixedFn", functions[0].Name)
		check.Equal(t, `"MixedSchema"."MixedFn"`, functions[0].SortKey())
		check.Equal(t, "schema-with-hyphens", functions[1].Schema)
		check.Equal(t, "hyphen-fn", functions[1].Name)
		check.Equal(t, `"schema-with-hyphens"."hyphen-fn"`, functions[1].SortKey())
		return nil
	})
}

func checkFunction(t *testing.T, definition, result string) {
	t.Helper()
	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		if _, err := db.ExecContext(ctx, definition); err != nil {
			return err
		}
		functions, err := schema.LoadFunctions(config, db)
		if err != nil {
			return err
		}
		if check.Equal(t, 1, len(functions)) {
			parsed := functions[0].String()
			if !check.Equal(t, result, parsed) {
				t.Logf("expected\n%s", result)
				t.Logf(" received\n%s", parsed)
			}
		}
		return nil
	})
	assert.Nil(t, err)
}
