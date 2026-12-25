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

func TestLoadDataEmpty(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{SchemaNames: []string{"public"}}
	ctx := context.Background()
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		data, err := schema.LoadData(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, []*schema.Data{}, data)
		return nil
	})
	assert.Nil(t, err)
}

func TestLoadDataParsesAttrs(t *testing.T) {
	t.Parallel()
	config := schema.DumpConfig{
		SchemaNames: []string{"public"},
		Data: []schema.Data{
			{
				Schema:  "public",
				Name:    "cats",
				Columns: []string{"name", "created_at"},
				OrderBy: "name asc",
			},
		},
	}
	ctx := context.Background()
	def := query(`--sql
CREATE TABLE cats (
	id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	name TEXT NOT NULL
);

INSERT INTO cats (name)
VALUES ('daisy'), ('sunny'), ('kimbop'), ('charlie'), ('sesame');
;
	`)
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		if _, err := db.Exec(def); err != nil {
			return err
		}
		data, err := schema.LoadData(config, db)
		if err != nil {
			return err
		}
		if !check.Equal(t, 1, len(data)) {
			return nil
		}
		parsed := data[0]
		check.Equal(t, "public", parsed.Schema)
		check.Equal(t, "cats", parsed.Name)
		check.Equal(t, []string{"name", "created_at"}, parsed.Columns)
		return nil
	})
	assert.Nil(t, err)
}

func TestParseDataFilteredBeforeScanning(t *testing.T) {
	t.Parallel()

	t.Run("excluded target with invalid column is not scanned", func(t *testing.T) {
		t.Parallel()
		original := query(`--sql
CREATE TABLE public.keep_items (
  name text PRIMARY KEY NOT NULL
);
INSERT INTO public.keep_items (name) VALUES ('b'), ('a');

CREATE TABLE public.drop_items (
  name text PRIMARY KEY NOT NULL
);
INSERT INTO public.drop_items (name) VALUES ('x');
		`)
		dbtest(t, original, func(db *sql.DB) error {
			dropCols := []string{"does_not_exist"}
			keepCols := []string{"name"}
			config := schema.DumpConfig{
				SchemaNames:    []string{"public"},
				ExcludeObjects: []string{"public.drop_items"},
				Data: []schema.Data{
					{Schema: "public", Name: "drop_items", Columns: dropCols},
					{Schema: "public", Name: "keep_items", Columns: keepCols, OrderBy: "name asc"},
				},
			}
			result, err := schema.Parse(config, db)
			if err != nil {
				return err
			}
			if !check.Equal(t, 1, len(result.Data)) {
				return nil
			}
			check.Equal(t, "keep_items", result.Data[0].Name)
			check.Equal(t, []string{"name"}, result.Data[0].Columns)
			check.Equal(t, query(`--sql
INSERT INTO public.keep_items (name) VALUES
('a'),
('b')
;
			`), result.Data[0].String())
			check.Equal(t, []string{"does_not_exist"}, dropCols)
			check.Equal(t, []string{"name"}, keepCols)
			return nil
		})
	})

	t.Run("partition validation rejects before scanning earlier invalid data rule", func(t *testing.T) {
		t.Parallel()
		original := query(`--sql
CREATE TABLE public.keep_items (
  name text PRIMARY KEY NOT NULL
);
INSERT INTO public.keep_items (name) VALUES ('a');

CREATE TABLE public.events (
  region text NOT NULL,
  event text NOT NULL
) PARTITION BY LIST (region);

CREATE TABLE public.events_us PARTITION OF public.events FOR VALUES IN ('us');
INSERT INTO public.events (region, event) VALUES ('us', 'signup');
		`)
		dbtest(t, original, func(db *sql.DB) error {
			config := schema.DumpConfig{
				SchemaNames:       []string{"public"},
				ExcludePartitions: []string{"public.events"},
				Data: []schema.Data{
					{Schema: "public", Name: "keep_items", Columns: []string{"does_not_exist"}},
					{Schema: "public", Name: "events"},
				},
			}
			_, err := schema.Parse(config, db)
			assert.NotEqual(t, nil, err)
			check.True(t, strings.Contains(err.Error(), "cannot dump data for partitioned table public.events"))
			return nil
		})
	})
}

func TestParseDataQuotedColumnsAndSelectExpressions(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE TABLE public.quoted_items (
  "order" integer PRIMARY KEY NOT NULL,
  "MixedCase" text,
  "select" text NOT NULL,
  created_at timestamp with time zone NOT NULL
);
INSERT INTO public.quoted_items ("order", "MixedCase", "select", created_at) VALUES
(1, 'hello''world', 'alpha', '2025-01-02 03:04:05.123456+00'),
(2, null, 'beta', '2025-01-02 03:04:06+00');
	`)

	t.Run("quotes reserved and mixed-case output columns and roundtrips", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		config := schema.DumpConfig{
			SchemaNames: []string{"public"},
			Data: []schema.Data{
				{Schema: "public", Name: "quoted_items", OrderBy: `"order" asc`},
			},
		}
		var dumped string
		err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
			if _, err := db.ExecContext(ctx, original); err != nil {
				return err
			}
			result, err := schema.Parse(config, db)
			if err != nil {
				return err
			}
			dumped = result.String()
			check.True(t, strings.Contains(dumped, `INSERT INTO public.quoted_items ("order", "MixedCase", "select", created_at) VALUES`))
			check.True(t, strings.Contains(dumped, `'hello''world'`))
			check.True(t, strings.Contains(dumped, `('2', null, 'beta',`))
			return nil
		})
		assert.Nil(t, err)

		err = withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
			if _, err := db.ExecContext(ctx, dumped); err != nil {
				return err
			}
			result, err := schema.Parse(config, db)
			if err != nil {
				return err
			}
			check.Equal(t, dumped, result.String())
			return nil
		})
		assert.Nil(t, err)
	})

	t.Run("preserves select expressions while quoting output columns", func(t *testing.T) {
		t.Parallel()
		dbtest(t, original, func(db *sql.DB) error {
			origCols := []string{`"order"`, `upper("select") as "select"`, `"MixedCase"`}
			config := schema.DumpConfig{
				SchemaNames: []string{"public"},
				Data: []schema.Data{
					{
						Schema:  "public",
						Name:    "quoted_items",
						Columns: origCols,
						OrderBy: `"order" asc`,
					},
				},
			}
			result, err := schema.Parse(config, db)
			if err != nil {
				return err
			}
			if !check.Equal(t, 1, len(result.Data)) {
				return nil
			}
			check.Equal(t, []string{"order", "select", "MixedCase"}, result.Data[0].Columns)
			check.Equal(t, query(`--sql
INSERT INTO public.quoted_items ("order", "select", "MixedCase") VALUES
('1', 'ALPHA', 'hello''world'),
('2', 'BETA', null)
;
			`), result.Data[0].String())
			check.Equal(t, []string{`"order"`, `upper("select") as "select"`, `"MixedCase"`}, origCols)
			return nil
		})
	})
}

func TestParseDataOverlappingRulesFirstRuleWins(t *testing.T) {
	t.Parallel()
	original := query(`--sql
CREATE TABLE public.item_a (
  id integer PRIMARY KEY NOT NULL,
  label text NOT NULL
);
INSERT INTO public.item_a (id, label) VALUES (2, 'two'), (1, 'one');

CREATE TABLE public.item_b (
  id integer PRIMARY KEY NOT NULL,
  label text NOT NULL
);
INSERT INTO public.item_b (id, label) VALUES (2, 'b2'), (1, 'b1');

CREATE TABLE public.itemxa (
  id integer PRIMARY KEY NOT NULL,
  label text NOT NULL
);
INSERT INTO public.itemxa (id, label) VALUES (1, 'x1');

CREATE TABLE public.other_table (
  id integer PRIMARY KEY NOT NULL,
  label text NOT NULL
);
INSERT INTO public.other_table (id, label) VALUES (1, 'other');
	`)
	dbtest(t, original, func(db *sql.DB) error {
		config := schema.DumpConfig{
			SchemaNames: []string{"public"},
			Data: []schema.Data{
				{Name: "item_a", Columns: []string{"label"}, OrderBy: "id desc"},
				{Name: "item_%", Columns: []string{"id", "label"}, OrderBy: "id asc"},
				{Name: "item*", Columns: []string{"does_not_exist"}},
			},
		}
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		if !check.Equal(t, 3, len(result.Data)) {
			return nil
		}
		check.Equal(t, "item_a", result.Data[0].Name)
		check.Equal(t, query(`--sql
INSERT INTO public.item_a (label) VALUES
('two'),
('one')
;
		`), result.Data[0].String())
		check.Equal(t, "item_b", result.Data[1].Name)
		check.Equal(t, query(`--sql
INSERT INTO public.item_b (id, label) VALUES
('1', 'b1'),
('2', 'b2')
;
		`), result.Data[1].String())
		check.Equal(t, "itemxa", result.Data[2].Name)
		check.Equal(t, query(`--sql
INSERT INTO public.itemxa (id, label) VALUES
('1', 'x1')
;
		`), result.Data[2].String())
		return nil
	})
}

func TestParseDataByteaHexEncoding(t *testing.T) {
	t.Parallel()

	original := query(`--sql
CREATE TABLE public.binary_items (
  id integer PRIMARY KEY NOT NULL,
  payload bytea,
  doc_json json,
  doc_jsonb jsonb,
  doc_xml xml,
  note text
);
INSERT INTO public.binary_items (id, payload, doc_json, doc_jsonb, doc_xml, note) VALUES
(1, '\x00ffdeadbeef', '{"msg":"it''s json"}', '{"msg":"it''s jsonb"}', '<doc>it''s xml</doc>', 'it''s text'),
(2, '\x00275c80feff', '[1,2,3]', '{"nested":{"a":1}}', '<empty/>', 'plain'),
(3, '\x', '{}', '{}', '<root/>', ''),
(4, null, null, null, null, null);
	`)

	ctx := context.Background()
	config := schema.DumpConfig{
		SchemaNames: []string{"public"},
		Data: []schema.Data{
			{Schema: "public", Name: "binary_items", OrderBy: "id asc"},
		},
	}

	var dumped string
	err := withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		if _, err := db.ExecContext(ctx, original); err != nil {
			return err
		}
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		if !check.Equal(t, 1, len(result.Data)) {
			return nil
		}
		check.Equal(t, query(`--sql
INSERT INTO public.binary_items (id, payload, doc_json, doc_jsonb, doc_xml, note) VALUES
('1', '\x00ffdeadbeef', '{"msg":"it''s json"}', '{"msg": "it''s jsonb"}', '<doc>it''s xml</doc>', 'it''s text'),
('2', '\x00275c80feff', '[1,2,3]', '{"nested": {"a": 1}}', '<empty/>', 'plain'),
('3', '\x', '{}', '{}', '<root/>', ''),
('4', null, null, null, null, null)
;
		`), result.Data[0].String())
		dumped = result.String()
		return nil
	})
	assert.Nil(t, err)

	err = withdb.WithDB(ctx, "pgx", func(db *sql.DB) error {
		if _, err := db.ExecContext(ctx, dumped); err != nil {
			return err
		}
		result, err := schema.Parse(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, dumped, result.String())

		rows, err := db.QueryContext(ctx, `SELECT id, payload, doc_json::text, doc_jsonb::text, doc_xml::text, note FROM public.binary_items ORDER BY id ASC`)
		if err != nil {
			return err
		}
		defer rows.Close()

		type rowData struct {
			id       int
			payload  any
			docJSON  sql.NullString
			docJSONB sql.NullString
			docXML   sql.NullString
			note     sql.NullString
		}
		var got []rowData
		for rows.Next() {
			var r rowData
			if err := rows.Scan(&r.id, &r.payload, &r.docJSON, &r.docJSONB, &r.docXML, &r.note); err != nil {
				return err
			}
			got = append(got, r)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !check.Equal(t, 4, len(got)) {
			return nil
		}

		check.Equal(t, any([]byte{0x00, 0xff, 0xde, 0xad, 0xbe, 0xef}), got[0].payload)
		check.Equal(t, sql.NullString{String: `{"msg":"it's json"}`, Valid: true}, got[0].docJSON)
		check.Equal(t, sql.NullString{String: `{"msg": "it's jsonb"}`, Valid: true}, got[0].docJSONB)
		check.Equal(t, sql.NullString{String: `<doc>it's xml</doc>`, Valid: true}, got[0].docXML)
		check.Equal(t, sql.NullString{String: `it's text`, Valid: true}, got[0].note)

		check.Equal(t, any([]byte{0x00, 0x27, 0x5c, 0x80, 0xfe, 0xff}), got[1].payload)
		check.Equal(t, sql.NullString{String: `[1,2,3]`, Valid: true}, got[1].docJSON)
		check.Equal(t, sql.NullString{String: `{"nested": {"a": 1}}`, Valid: true}, got[1].docJSONB)
		check.Equal(t, sql.NullString{String: `<empty/>`, Valid: true}, got[1].docXML)
		check.Equal(t, sql.NullString{String: `plain`, Valid: true}, got[1].note)

		check.Equal(t, any([]byte{}), got[2].payload)
		check.Equal(t, sql.NullString{String: `{}`, Valid: true}, got[2].docJSON)
		check.Equal(t, sql.NullString{String: `{}`, Valid: true}, got[2].docJSONB)
		check.Equal(t, sql.NullString{String: `<root/>`, Valid: true}, got[2].docXML)
		check.Equal(t, sql.NullString{String: ``, Valid: true}, got[2].note)

		check.Equal(t, any(nil), got[3].payload)
		check.Equal(t, sql.NullString{}, got[3].docJSON)
		check.Equal(t, sql.NullString{}, got[3].docJSONB)
		check.Equal(t, sql.NullString{}, got[3].docXML)
		check.Equal(t, sql.NullString{}, got[3].note)
		return nil
	})
	assert.Nil(t, err)
}
