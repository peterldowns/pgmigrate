package schema

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/lib/pq"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type CompoundTypeColumn struct {
	Name string
	Type string
}

func (tc *CompoundTypeColumn) Scan(value any) error {
	b, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("failed type assertion to []byte")
	}
	return json.Unmarshal(b, &tc)
}

type compoundTypeColumnRow struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	TypeSchema string `json:"type_schema"`
	TypeName   string `json:"type_name"`
}

func (r *compoundTypeColumnRow) Scan(value any) error {
	b, ok := value.([]byte)
	if !ok {
		return fmt.Errorf("failed type assertion to []byte")
	}
	return json.Unmarshal(b, &r)
}

type CompoundType struct {
	OID          int
	Schema       string
	Name         string
	Columns      []CompoundTypeColumn
	dependencies []string
}

func (t CompoundType) SortKey() string {
	return pgtools.Identifier(t.Schema, t.Name)
}

func (t CompoundType) DependsOn() []string {
	return slices.Clip(t.dependencies)
}

func (t *CompoundType) AddDependency(dep string) {
	t.dependencies = append(t.dependencies, dep)
}

func (t CompoundType) String() string {
	out := fmt.Sprintf("CREATE TYPE %s AS (\n", pgtools.Identifier(t.Schema, t.Name))
	colDefs := make([]string, 0, len(t.Columns))
	for _, col := range t.Columns {
		colDefs = append(colDefs, fmt.Sprintf("  %s %s", pgtools.Identifier(col.Name), col.Type))
	}
	out += strings.Join(colDefs, ",\n")
	out += "\n);"
	return out
}

func LoadCompoundTypes(config DumpConfig, db *sql.DB) ([]*CompoundType, error) {
	var types []*CompoundType
	rows, err := db.Query(compoundTypesQuery, config.SchemaNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ct CompoundType
		var cols []compoundTypeColumnRow
		if err := rows.Scan(
			&ct.OID,
			&ct.Schema,
			&ct.Name,
			pq.Array(&cols),
		); err != nil {
			return nil, err
		}
		ct.Columns = make([]CompoundTypeColumn, len(cols))
		seen := make(map[string]struct{}, len(cols))
		for i, col := range cols {
			ct.Columns[i] = CompoundTypeColumn{
				Name: col.Name,
				Type: col.Type,
			}
			if col.TypeSchema != "" && col.TypeSchema != "pg_catalog" {
				dep := pgtools.Identifier(col.TypeSchema, col.TypeName)
				if _, ok := seen[dep]; !ok {
					seen[dep] = struct{}{}
					ct.AddDependency(dep)
				}
			}
		}
		types = append(types, &ct)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return Sort(types), nil
}

// This query is inspired heavily by:
// - djrobstep/schemainspect https://github.com/djrobstep/schemainspect/tree/066262d6fb4668f874925305a0b7dbb3ac866882/schemainspect/pg/sql
var compoundTypesQuery = query(`--sql
with
extensions as (
	select
		objid as "oid"
	from pg_depend d
	where d.refclassid = 'pg_extension'::regclass
	union
	select
		t.typrelid as "oid"
	from pg_depend d
	join pg_type t on t.oid = d.objid
	where d.refclassid = 'pg_extension'::regclass
)
SELECT
  t.oid as "oid",
  n.nspname as "schema",
  t.typname AS "name",
  array(
    select
      jsonb_build_object(
        'name', a.attname,
        'type', pg_catalog.format_type(a.atttypid, a.atttypmod),
        'type_schema', tn.nspname,
        'type_name', coalesce(elem.typname, at.typname)
      )
    from pg_catalog.pg_class c
    join pg_catalog.pg_attribute a on (a.attrelid = c.oid)
    join pg_catalog.pg_type at on (a.atttypid = at.oid)
    left join pg_catalog.pg_type elem on (at.typelem <> 0 and elem.oid = at.typelem and elem.typarray = at.oid)
    join pg_catalog.pg_namespace tn on (tn.oid = coalesce(elem.typnamespace, at.typnamespace))
    where (c.reltype = t.oid)
      and a.attnum > 0
      and not a.attisdropped
    order by a.attnum
  ) as columns
FROM
  pg_catalog.pg_type t
  join pg_catalog.pg_namespace n on n.oid = t.typnamespace
  left outer join extensions e on t.oid = e.oid
WHERE
	e.oid is null
	and n.nspname = ANY($1)
	and t.typcategory = 'C'
	and (
		t.typrelid = 0
		OR (
			SELECT c.relkind = 'c'
			FROM pg_catalog.pg_class c
			WHERE c.oid = t.typrelid
		)
	)
ORDER BY
	"schema",
	"name",
	"oid";
`)
