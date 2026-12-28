package schema_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/peterldowns/pgmigrate/internal/schema"
	"github.com/peterldowns/pgmigrate/internal/testy/assert"
	"github.com/peterldowns/pgmigrate/internal/testy/check"
	"github.com/peterldowns/pgmigrate/internal/withdb"
)

func TestLoadCompoundTypesSucceedsWithEmptyDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		types, err := schema.LoadCompoundTypes(config, db)
		if err != nil {
			return err
		}
		assert.Equal(t, 0, len(types))
		return nil
	})
	assert.Nil(t, err)
}

func TestLoadCompoundTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		_, err := db.ExecContext(ctx, `CREATE TYPE public.foo AS (age int4, name text);`)
		if err != nil {
			return err
		}

		types, err := schema.LoadCompoundTypes(config, db)
		if err != nil {
			return err
		}
		assert.Equal(t, 1, len(types))
		compfoo := types[0]
		check.Equal(t, "public", compfoo.Schema)
		check.Equal(t, "foo", compfoo.Name)
		check.Equal(t, []schema.CompoundTypeColumn{
			{Name: "age", Type: "integer"},
			{Name: "name", Type: "text"},
		}, compfoo.Columns)
		check.Equal(t, 0, len(compfoo.DependsOn()))
		return nil
	})
	assert.Nil(t, err)
}

func TestCompoundTypesArraysTypmodsAndCrossSchema(t *testing.T) {
	t.Parallel()

	config := schema.DumpConfig{SchemaNames: []string{"public", "other", "MySchema"}}
	original := query(`--sql
CREATE SCHEMA other;
CREATE SCHEMA "MySchema";

CREATE DOMAIN other.email AS text;
CREATE TYPE public.mood AS ENUM ('sad', 'ok', 'happy');
CREATE TYPE other.status AS ENUM ('pending', 'done');

CREATE TYPE public.z_base AS (
  code varchar(50),
  amount numeric(10, 2),
  tags text[]
);

CREATE TYPE other.z_inner AS (
  labels varchar(32)[],
  contact other.email,
  statuses other.status[]
);

CREATE TYPE "MySchema"."ZInner" AS (
  moods public.mood[]
);

CREATE TYPE public.a_outer AS (
  first_inner other.z_inner,
  all_inners other.z_inner[],
  quoted_inners "MySchema"."ZInner"[],
  contacts other.email[]
);

CREATE TYPE other.a_wrapper AS (
  bases public.z_base[]
);
	`)

	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SCHEMA IF NOT EXISTS other;

CREATE SCHEMA IF NOT EXISTS "MySchema";

CREATE DOMAIN other.email AS text
;

CREATE TYPE other.status AS ENUM (
	'pending',
	'done'
);

CREATE TYPE public.mood AS ENUM (
	'sad',
	'ok',
	'happy'
);

CREATE TYPE "MySchema"."ZInner" AS (
  moods mood[]
);

CREATE TYPE public.z_base AS (
  code character varying(50),
  amount numeric(10,2),
  tags text[]
);

CREATE TYPE other.a_wrapper AS (
  bases z_base[]
);

CREATE TYPE other.z_inner AS (
  labels character varying(32)[],
  contact other.email,
  statuses other.status[]
);

CREATE TYPE public.a_outer AS (
  first_inner other.z_inner,
  all_inners other.z_inner[],
  quoted_inners "MySchema"."ZInner"[],
  contacts other.email[]
);
	`)

	checkSchemaRoundtrip(t, config, original, expected)

	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		if _, err := db.ExecContext(ctx, original); err != nil {
			return err
		}
		types, err := schema.LoadCompoundTypes(config, db)
		if err != nil {
			return err
		}
		byKey := asMap(types)
		check.Equal(t, []string(nil), byKey["public.z_base"].DependsOn())
		check.Equal(t, []string{"other.email", "other.status"}, byKey["other.z_inner"].DependsOn())
		check.Equal(t, []string{"public.mood"}, byKey[`"MySchema"."ZInner"`].DependsOn())
		check.Equal(t, []string{"other.z_inner", `"MySchema"."ZInner"`, "other.email"}, byKey["public.a_outer"].DependsOn())
		check.Equal(t, []string{"public.z_base"}, byKey["other.a_wrapper"].DependsOn())
		return nil
	})
	assert.Nil(t, err)
}
