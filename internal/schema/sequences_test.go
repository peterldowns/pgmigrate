package schema_test

import (
	"database/sql"
	"math"
	"testing"

	"github.com/peterldowns/testy/check"

	"github.com/peterldowns/pgmigrate/internal/schema"
)

func checkSequenceRoundtrip(t *testing.T, config schema.DumpConfig, original, expected string) {
	t.Helper()
	var origSeqs []*schema.Sequence
	var firstDump string
	dbtest(t, original, func(db *sql.DB) error {
		var err error
		origSeqs, err = schema.LoadSequences(config, db)
		if err != nil {
			return err
		}
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		firstDump = result.String()
		check.Equal(t, expected, firstDump)
		return nil
	})
	dbtest(t, firstDump, func(db *sql.DB) error {
		restoredSeqs, err := schema.LoadSequences(config, db)
		if err != nil {
			return err
		}
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, expected, result.String())
		if check.Equal(t, len(origSeqs), len(restoredSeqs)) {
			for i := range origSeqs {
				orig := origSeqs[i]
				restored := restoredSeqs[i]
				check.Equal(t, orig.Schema, restored.Schema)
				check.Equal(t, orig.Name, restored.Name)
				check.Equal(t, orig.DataType, restored.DataType)
				check.Equal(t, orig.StartValue, restored.StartValue)
				check.Equal(t, orig.MinValue, restored.MinValue)
				check.Equal(t, orig.MaxValue, restored.MaxValue)
				check.Equal(t, orig.IncrementBy, restored.IncrementBy)
				check.Equal(t, orig.Cache, restored.Cache)
				check.Equal(t, orig.Cycle, restored.Cycle)
				check.Equal(t, orig.TableName, restored.TableName)
				check.Equal(t, orig.ColumnName, restored.ColumnName)
				check.Equal(t, orig.IsIdentity, restored.IsIdentity)
				check.Equal(t, orig.IsIdentityAlways, restored.IsIdentityAlways)
			}
		}
		return nil
	})
}

func TestLoadSequencesEmpty(t *testing.T) {
	t.Parallel()
	dbtest(t, "", func(db *sql.DB) error {
		seqs, err := schema.LoadSequences(schema.DumpConfig{SchemaNames: []string{"public"}}, db)
		if err != nil {
			return err
		}
		check.Equal(t, 0, len(seqs))
		return nil
	})
}

func TestSequenceDefaultCompact(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SEQUENCE public.default_seq;
CREATE SEQUENCE public.explicit_defaults
  AS bigint
  INCREMENT BY 1
  NO MINVALUE
  NO MAXVALUE
  START WITH 1
  CACHE 1
  NO CYCLE;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SEQUENCE public.default_seq;

CREATE SEQUENCE public.explicit_defaults;
	`)
	checkSequenceRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

func TestSequenceDataTypesAndDirections(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SEQUENCE public.asc_big AS bigint;
CREATE SEQUENCE public.asc_int AS integer;
CREATE SEQUENCE public.asc_small AS smallint;
CREATE SEQUENCE public.desc_big AS bigint INCREMENT BY -1;
CREATE SEQUENCE public.desc_int AS integer INCREMENT BY -1;
CREATE SEQUENCE public.desc_small AS smallint INCREMENT BY -1;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SEQUENCE public.asc_big;

CREATE SEQUENCE public.asc_int AS integer;

CREATE SEQUENCE public.asc_small AS smallint;

CREATE SEQUENCE public.desc_big INCREMENT BY -1;

CREATE SEQUENCE public.desc_int AS integer INCREMENT BY -1;

CREATE SEQUENCE public.desc_small AS smallint INCREMENT BY -1;
	`)
	checkSequenceRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

func TestSequenceStartValueDefaults(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SEQUENCE public.asc_highmin MINVALUE 10;
CREATE SEQUENCE public.asc_highmin_start MINVALUE 10 START WITH 20;
CREATE SEQUENCE public.asc_negmin MINVALUE -10;
CREATE SEQUENCE public.asc_negmin_start_one MINVALUE -10 START WITH 1;
CREATE SEQUENCE public.desc_lowmax INCREMENT BY -1 MAXVALUE -10;
CREATE SEQUENCE public.desc_lowmax_start INCREMENT BY -1 MAXVALUE -10 START WITH -20;
CREATE SEQUENCE public.desc_posmax INCREMENT BY -1 MAXVALUE 10;
CREATE SEQUENCE public.desc_posmax_start_negone INCREMENT BY -1 MAXVALUE 10 START WITH -1;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SEQUENCE public.asc_highmin MINVALUE 10;

CREATE SEQUENCE public.asc_highmin_start MINVALUE 10 START WITH 20;

CREATE SEQUENCE public.asc_negmin MINVALUE -10;

CREATE SEQUENCE public.asc_negmin_start_one MINVALUE -10 START WITH 1;

CREATE SEQUENCE public.desc_lowmax INCREMENT BY -1 MAXVALUE -10;

CREATE SEQUENCE public.desc_lowmax_start INCREMENT BY -1 MAXVALUE -10 START WITH -20;

CREATE SEQUENCE public.desc_posmax INCREMENT BY -1 MAXVALUE 10;

CREATE SEQUENCE public.desc_posmax_start_negone INCREMENT BY -1 MAXVALUE 10 START WITH -1;
	`)
	checkSequenceRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

func TestSequenceCustomOptionsAndExtremeBounds(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SEQUENCE public.all_options
  AS integer
  INCREMENT BY -5
  MINVALUE -1000
  MAXVALUE 500
  START WITH 250
  CACHE 20
  CYCLE;
CREATE SEQUENCE public.asc_min64 MINVALUE -9223372036854775808;
CREATE SEQUENCE public.desc_max64 INCREMENT BY -1 MAXVALUE 9223372036854775807;
CREATE SEQUENCE public.small_custom AS smallint MINVALUE -32768 MAXVALUE 100 START WITH 0 CACHE 3 CYCLE;
CREATE SEQUENCE public.cache_and_cycle CACHE 50 CYCLE;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SEQUENCE public.all_options AS integer INCREMENT BY -5 MINVALUE -1000 MAXVALUE 500 START WITH 250 CACHE 20 CYCLE;

CREATE SEQUENCE public.asc_min64 MINVALUE -9223372036854775808;

CREATE SEQUENCE public.cache_and_cycle CACHE 50 CYCLE;

CREATE SEQUENCE public.desc_max64 INCREMENT BY -1 MAXVALUE 9223372036854775807;

CREATE SEQUENCE public.small_custom AS smallint MINVALUE -32768 MAXVALUE 100 START WITH 0 CACHE 3 CYCLE;
	`)
	checkSequenceRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

func TestSequenceAlteredParameters(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SEQUENCE public.flipped START WITH 10;
ALTER SEQUENCE public.flipped INCREMENT BY -1;

CREATE SEQUENCE public.reset_bounds INCREMENT BY -1 MINVALUE -100 MAXVALUE -10;
ALTER SEQUENCE public.reset_bounds NO MINVALUE NO MAXVALUE;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SEQUENCE public.flipped INCREMENT BY -1 MINVALUE 1 MAXVALUE 9223372036854775807 START WITH 10;

CREATE SEQUENCE public.reset_bounds INCREMENT BY -1 START WITH -10;
	`)
	checkSequenceRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)
}

func TestSequenceOwnedAndSerialRoundtrip(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE public.items (
  small_id smallserial NOT NULL,
  int_id serial PRIMARY KEY,
  big_id bigserial NOT NULL,
  code integer NOT NULL
);
CREATE SEQUENCE public.items_code_seq
  AS integer
  INCREMENT BY 5
  MINVALUE 100
  MAXVALUE 1000
  START WITH 150
  CACHE 4
  CYCLE
  OWNED BY public.items.code;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS public;

CREATE SEQUENCE public.items_big_id_seq;

CREATE SEQUENCE public.items_code_seq AS integer INCREMENT BY 5 MINVALUE 100 MAXVALUE 1000 START WITH 150 CACHE 4 CYCLE;

CREATE SEQUENCE public.items_int_id_seq AS integer;

CREATE SEQUENCE public.items_small_id_seq AS smallint;

CREATE TABLE public.items (
  small_id smallint NOT NULL DEFAULT nextval('items_small_id_seq'::regclass),
  int_id integer PRIMARY KEY NOT NULL DEFAULT nextval('items_int_id_seq'::regclass),
  big_id bigint NOT NULL DEFAULT nextval('items_big_id_seq'::regclass),
  code integer NOT NULL
);

ALTER SEQUENCE public.items_big_id_seq OWNED BY public.items.big_id;

ALTER SEQUENCE public.items_code_seq OWNED BY public.items.code;

ALTER SEQUENCE public.items_int_id_seq OWNED BY public.items.int_id;

ALTER SEQUENCE public.items_small_id_seq OWNED BY public.items.small_id;
	`)
	checkSequenceRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"public"}}, original, expected)

	checkDumpRestore(t, original, func(db *sql.DB) error {
		seqs, err := schema.LoadSequences(schema.DumpConfig{SchemaNames: []string{"public"}}, db)
		if err != nil {
			return err
		}
		byName := asMap(seqs)

		smallSeq := byName["public.items_small_id_seq"]
		if check.NotEqual(t, nil, smallSeq) {
			check.Equal(t, "smallint", smallSeq.DataType)
			check.Equal(t, int64(math.MaxInt16), smallSeq.MaxValue)
		}
		intSeq := byName["public.items_int_id_seq"]
		if check.NotEqual(t, nil, intSeq) {
			check.Equal(t, "integer", intSeq.DataType)
			check.Equal(t, int64(math.MaxInt32), intSeq.MaxValue)
		}
		bigSeq := byName["public.items_big_id_seq"]
		if check.NotEqual(t, nil, bigSeq) {
			check.Equal(t, "bigint", bigSeq.DataType)
			check.Equal(t, int64(math.MaxInt64), bigSeq.MaxValue)
		}

		var first, second int64
		if err := db.QueryRow(`SELECT nextval('public.items_code_seq'), nextval('public.items_code_seq')`).Scan(&first, &second); err != nil {
			return err
		}
		check.Equal(t, int64(150), first)
		check.Equal(t, int64(155), second)

		var smallOwner, intOwner, bigOwner, codeOwner string
		err = db.QueryRow(`
			SELECT
				pg_get_serial_sequence('public.items', 'small_id'),
				pg_get_serial_sequence('public.items', 'int_id'),
				pg_get_serial_sequence('public.items', 'big_id'),
				pg_get_serial_sequence('public.items', 'code')
		`).Scan(&smallOwner, &intOwner, &bigOwner, &codeOwner)
		if err != nil {
			return err
		}
		check.Equal(t, "public.items_small_id_seq", smallOwner)
		check.Equal(t, "public.items_int_id_seq", intOwner)
		check.Equal(t, "public.items_big_id_seq", bigOwner)
		check.Equal(t, "public.items_code_seq", codeOwner)
		return nil
	})
}

func TestSequenceQuotedNamesAndNonPublicSchema(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE SCHEMA app;
CREATE SEQUENCE app."Order-Seq" AS integer INCREMENT BY 2 MINVALUE 10 CACHE 5;
	`)
	expected := query(`--sql
CREATE SCHEMA IF NOT EXISTS app;

CREATE SEQUENCE app."Order-Seq" AS integer INCREMENT BY 2 MINVALUE 10 CACHE 5;
	`)
	checkSequenceRoundtrip(t, schema.DumpConfig{SchemaNames: []string{"app"}}, original, expected)
}
