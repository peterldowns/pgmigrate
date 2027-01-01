package schema

import "database/sql"

type Object struct {
	OID    int
	Schema string
	Name   string
	Kind   string
}

type Dependency struct { // TODO: explain not sortable!
	Object    Object
	DependsOn Object
}

func LoadDependencies(config DumpConfig, db *sql.DB) ([]*Dependency, error) {
	var deps []*Dependency

	rows, err := db.Query(dependenciesQuery, config.SchemaNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var dep Dependency
		if err := rows.Scan(
			&dep.Object.OID,
			&dep.Object.Schema,
			&dep.Object.Name,
			&dep.Object.Kind,
			&dep.DependsOn.OID,
			&dep.DependsOn.Schema,
			&dep.DependsOn.Name,
			&dep.DependsOn.Kind,
		); err != nil {
			return nil, err
		}
		deps = append(deps, &dep)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return deps, nil
}

// This query is inspired heavily by:
// - djrobstep/schemainspect https://github.com/djrobstep/schemainspect/tree/066262d6fb4668f874925305a0b7dbb3ac866882/schemainspect/pg/sql
var dependenciesQuery = query(`--sql
with
-- Objects (tables, functions, types, views, etc.) that belong to extensions
-- will be filtered out of the final query result.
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
),
functions_tables_and_views as (
	select
		'pg_proc'::regclass as "classid",
		p.oid as "oid",
		n.nspname as "schema",
		p.proname as "name",
		p.prokind as "kind"
	from pg_catalog.pg_proc p
	inner join pg_catalog.pg_namespace n
		on n.oid = p.pronamespace
	-- included:
	--   'f' == normal function
	--   'p' == procedure
	--   'a' == aggregate function
	-- excluded:
	--   'w' == window function
	-- https://www.postgresql.org/docs/15/catalog-pg-proc.html
	where p.prokind in ('f', 'p', 'a')
	union
	select
		'pg_class'::regclass as "classid",
		c.oid as "oid",
		n.nspname as "schema",
		c.relname as "name",
		c.relkind as "kind"
	from pg_catalog.pg_class c
	inner join pg_catalog.pg_namespace n
		on n.oid = c.relnamespace
	-- included:
	--   'r' == normal tables
	--   'p' == partitioned table
	--   'v' == normal view
	--   'm' == materialized view
	--   'S' == sequence
	-- excluded:
	--   'i' == index
	--   't' == TOAST table
	--   'c' == composite type
	--   'f' == foreign table
	--   'I' == partitioned index
	-- https://www.postgresql.org/docs/15/catalog-pg-class.html
	where c.relkind in ('r', 'p', 'v', 'm', 'S')
),
filtered as (
	select
		o.classid,
		o.oid,
		o.schema,
		o.name,
		o.kind
	from functions_tables_and_views o
	left outer join extensions e
		on o.oid = e.oid
	-- exclude any objects defined/created by extensions
	-- exclude any objects outside of the desired schema
	where o.schema = ANY($1) and e.oid is null
),
edges as (
	-- View dependencies belong to rewrite rules.
	-- https://www.postgresql.org/docs/current/rules-views.html
	select
		rw.ev_class as "owner_oid",
		d.refclassid as "target_classid",
		d.refobjid as "target_oid"
	from pg_catalog.pg_depend d
	inner join pg_catalog.pg_rewrite rw
		on d.classid = 'pg_rewrite'::regclass
		and d.objid = rw.oid
	-- 'n' == DEPENDENCY_NORMAL
	-- dropping x requires dropping y first, or using cascade.
	-- https://www.postgresql.org/docs/current/catalog-pg-depend.html
	where d.deptype = 'n'
	union all
	-- Column default expressions (e.g. nextval('...')) belong to pg_attrdef.
	select
		ad.adrelid as "owner_oid",
		d.refclassid as "target_classid",
		d.refobjid as "target_oid"
	from pg_catalog.pg_depend d
	inner join pg_catalog.pg_attrdef ad
		on d.classid = 'pg_attrdef'::regclass
		and d.objid = ad.oid
	where d.deptype = 'n'
),
dependencies as (
	select distinct
		x.oid as "oid",
		x.schema as "schema",
		x.name as "name",
		x.kind as "kind",
		y.oid as "on_oid",
		y.schema as "on_schema",
		y.name as "on_name",
		y.kind as "on_kind"
	from edges e
	inner join filtered x
		on x.classid = 'pg_class'::regclass
		and x.kind in ('r', 'p', 'v', 'm')
		and e.owner_oid = x.oid
	inner join filtered y
		on y.classid = e.target_classid
		and e.target_oid = y.oid
		and not (y.classid = x.classid and y.oid = x.oid)
)
select
	"oid",
	"schema",
	"name",
	"kind",
	"on_oid",
	"on_schema",
	"on_name",
	"on_kind"
from dependencies
order by
	"schema",
	"name",
	"on_schema",
	"on_name"
`)
