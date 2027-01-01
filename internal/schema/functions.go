package schema

import (
	"database/sql"
	"fmt"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type Function struct {
	OID           int
	Schema        string
	Name          string
	Language      string
	Kind          string
	Volatility    string
	Parallel      string
	Security      string
	ResultType    string
	ArgumentTypes string
	Definition    string
	dependencies  []string
}

func (f Function) SortKey() string {
	return pgtools.Identifier(f.Schema, f.Name)
}

func (f Function) DependsOn() []string {
	return f.dependencies
}

func (f *Function) AddDependency(dep string) {
	f.dependencies = append(f.dependencies, dep)
}

func (f Function) String() string {
	return fmt.Sprintf("%s;", f.Definition)
}

func LoadFunctions(config DumpConfig, db *sql.DB) ([]*Function, error) {
	var functions []*Function

	rows, err := db.Query(functionsQuery, config.SchemaNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var function Function
		if err := rows.Scan(
			&function.OID,
			&function.Schema,
			&function.Name,
			&function.Language,
			&function.Kind,
			&function.Volatility,
			&function.Parallel,
			&function.Security,
			&function.ResultType,
			&function.ArgumentTypes,
			&function.Definition,
		); err != nil {
			return nil, err
		}
		functions = append(functions, &function)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return Sort(functions), nil
}

// This query is inspired heavily by:
// - djrobstep/schemainspect https://github.com/djrobstep/schemainspect/tree/066262d6fb4668f874925305a0b7dbb3ac866882/schemainspect/pg/sql
// - psql '\df+ <function>' with '\set ECHO_HIDDEN on'
//
// pg_get_functiondef rejects aggregates. Their signatures are available from
// pg_get_function_arguments, and their options come from pg_aggregate.
var functionsQuery = query(`--sql
with
extensions as (
	select
		objid as "oid"
	from pg_depend d
	where
		d.refclassid = 'pg_extension'::regclass
		and d.classid = 'pg_proc'::regclass
)
select
	p.oid as "oid",
	n.nspname as "schema",
	p.proname as "name",
	l.lanname as "language",
	case p.prokind
		when 'a' then 'agg'
		when 'w' then 'window'
		when 'p' then 'proc'
		else 'func'
	end as "kind",
	case p.provolatile
		when 'i' then 'immutable'
		when 's' then 'stable'
		when 'v' then 'volatile'
	end as "volatility",
	case p.proparallel
		when 'r' then 'restricted'
		when 's' then 'safe'
		when 'u' then 'unsafe'
	end as "parallel",
	case p.prosecdef
		when true then 'definer'
		else 'invoker'
	end as "security",
	coalesce(pg_catalog.pg_get_function_result(p.oid), '') as "result_type",
	coalesce(pg_catalog.pg_get_function_arguments(p.oid), '') as "argument_types",
	case when p.prokind = 'a' then
		format(E'CREATE AGGREGATE %I.%I(%s) (\n  %s\n)',
			n.nspname, p.proname,
			coalesce(nullif(pg_catalog.pg_get_function_arguments(p.oid), ''), '*'),
			concat_ws(E',\n  ',
				support.options,
				'STYPE = ' || pg_catalog.format_type(a.aggtranstype, null),
				'SSPACE = ' || nullif(a.aggtransspace, 0),
				'INITCOND = ' || pg_catalog.quote_literal(a.agginitval),
				case when a.aggfinalextra then 'FINALFUNC_EXTRA' end,
				case when a.aggfinalfn != 0 then 'FINALFUNC_MODIFY = ' ||
					case a.aggfinalmodify when 'r' then 'READ_ONLY' when 's' then 'SHAREABLE' when 'w' then 'READ_WRITE' end
				end,
				case when a.aggmtranstype != 0 then 'MSTYPE = ' || pg_catalog.format_type(a.aggmtranstype, null) end,
				'MSSPACE = ' || nullif(a.aggmtransspace, 0),
				'MINITCOND = ' || pg_catalog.quote_literal(a.aggminitval),
				case when a.aggmfinalextra then 'MFINALFUNC_EXTRA' end,
				case when a.aggmfinalfn != 0 then 'MFINALFUNC_MODIFY = ' ||
					case a.aggmfinalmodify when 'r' then 'READ_ONLY' when 's' then 'SHAREABLE' when 'w' then 'READ_WRITE' end
				end,
				case when op.oid is not null then format('SORTOP = OPERATOR(%I.%s)', op_ns.nspname, op.oprname) end,
				case p.proparallel when 'r' then 'PARALLEL = RESTRICTED' when 's' then 'PARALLEL = SAFE' end,
				case when a.aggkind = 'h' then 'HYPOTHETICAL' end))
	else pg_catalog.pg_get_functiondef(p.oid)
	end as "definition"
from pg_catalog.pg_proc p
	join pg_catalog.pg_namespace n
		on n.oid = p.pronamespace
	left join extensions e
		on p.oid = e.oid
	left join pg_catalog.pg_language l
		on l.oid = p.prolang
	left join pg_catalog.pg_aggregate a
		on a.aggfnoid = p.oid
	left join pg_catalog.pg_operator op
		on op.oid = a.aggsortop
	left join pg_catalog.pg_namespace op_ns
		on op_ns.oid = op.oprnamespace
	left join lateral (
		select string_agg(format('%s = %I.%I', f.option, fn_ns.nspname, fn.proname),
			E',\n  ' order by f.position) as options
		from (values
			(1, 'SFUNC', a.aggtransfn),
			(2, 'FINALFUNC', a.aggfinalfn),
			(3, 'COMBINEFUNC', a.aggcombinefn),
			(4, 'SERIALFUNC', a.aggserialfn),
			(5, 'DESERIALFUNC', a.aggdeserialfn),
			(6, 'MSFUNC', a.aggmtransfn),
			(7, 'MINVFUNC', a.aggminvtransfn),
			(8, 'MFINALFUNC', a.aggmfinalfn)
		) f(position, option, oid)
		join pg_catalog.pg_proc fn on fn.oid = f.oid
		join pg_catalog.pg_namespace fn_ns on fn_ns.oid = fn.pronamespace
	) support on p.prokind = 'a'
where
	e.oid is null
	and n.nspname = ANY($1)
order by
	"schema",
	"name",
	"argument_types",
	"oid"
;
`)
