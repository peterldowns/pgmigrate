package schema

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/lib/pq"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type Constraint struct {
	OID                int
	Schema             string
	Name               string
	TableName          string
	Definition         string
	Type               string
	Index              string
	IndexOptions       []string
	ForeignTableSchema string
	ForeignTableName   string
	ForeignColumns     []string
	LocalColumns       []string
	IsDeferrable       bool
	InitiallyDeferred  bool
	dependencies       []string
}

func (c Constraint) SortKey() string {
	return pgtools.Identifier(c.Schema, c.TableName, c.Name)
}

func (c *Constraint) DependsOn() []string {
	deps := slices.Clip(c.dependencies)
	if c.TableName != "" {
		deps = append(deps, pgtools.Identifier(c.Schema, c.TableName))
	}
	if c.ForeignTableName != "" {
		deps = append(deps, pgtools.Identifier(c.ForeignTableSchema, c.ForeignTableName))
	}
	return deps
}

func (c *Constraint) AddDependency(dep string) {
	c.dependencies = append(c.dependencies, dep)
}

func (c Constraint) String() string {
	return fmt.Sprintf(
		query(`--sql
ALTER TABLE %s
ADD CONSTRAINT %s
%s;
	`),
		pgtools.Identifier(c.Schema, c.TableName),
		pgtools.Identifier(c.Name),
		c.definition(),
	)
}

func (c Constraint) definition() string {
	if len(c.IndexOptions) == 0 || (c.Type != "primary_key" && c.Type != "unique") {
		return c.Definition
	}
	return insertIndexOptions(c.Definition, c.IndexOptions)
}

// insertIndexOptions inserts a WITH (...) storage-parameters clause into a
// PRIMARY KEY or UNIQUE constraint definition returned by pg_get_constraintdef.
//
// PostgreSQL's pg_get_constraintdef omits WITH (...) for PRIMARY KEY and UNIQUE
// constraints (whereas EXCLUDE already includes it). Per PostgreSQL's grammar,
// WITH (...) appears immediately after the column list (or after an optional
// INCLUDE (...) list) and before trailing clauses such as USING INDEX
// TABLESPACE, DEFERRABLE, INITIALLY DEFERRED, or NOT VALID.
func insertIndexOptions(def string, options []string) string {
	pos, ok := indexOptionsInsertPos(def)
	if !ok {
		return def
	}
	// Guard against double-inserting if a future PostgreSQL version starts
	// emitting WITH (...) in pg_get_constraintdef for PK/UNIQUE constraints.
	rest := strings.TrimLeft(def[pos:], " \t\n\r")
	if hasKeywordPrefix(rest, "WITH") {
		return def
	}
	formatted := make([]string, len(options))
	for i, opt := range options {
		formatted[i] = formatIndexOption(opt)
	}
	clause := " WITH (" + strings.Join(formatted, ", ") + ")"
	return def[:pos] + clause + def[pos:]
}

func indexOptionsInsertPos(def string) (int, bool) {
	pos, ok := scanParenGroup(def, 0)
	if !ok {
		return 0, false
	}
	trimmed := strings.TrimLeft(def[pos:], " \t\n\r")
	if hasKeywordPrefix(trimmed, "INCLUDE") {
		incStart := len(def) - len(trimmed) + len("INCLUDE")
		afterInc := strings.TrimLeft(def[incStart:], " \t\n\r")
		if strings.HasPrefix(afterInc, "(") {
			if incEnd, ok := scanParenGroup(def, incStart); ok {
				pos = incEnd
			}
		}
	}
	return pos, true
}

func hasKeywordPrefix(s, kw string) bool {
	if len(s) < len(kw) || !strings.EqualFold(s[:len(kw)], kw) {
		return false
	}
	if len(s) == len(kw) {
		return true
	}
	next := s[len(kw)]
	return next == ' ' || next == '\t' || next == '\n' || next == '\r' || next == '('
}

// scanParenGroup finds the first parenthesized group starting at or after start
// and returns the byte offset immediately after its matching closing ')',
// ignoring parentheses inside double-quoted PostgreSQL identifiers.
func scanParenGroup(s string, start int) (int, bool) {
	depth := 0
	inQuotes := false
	for i := start; i < len(s); i++ {
		ch := s[i]
		if inQuotes {
			if ch == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					i++
				} else {
					inQuotes = false
				}
			}
			continue
		}
		switch ch {
		case '"':
			inQuotes = true
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
				if depth == 0 {
					return i + 1, true
				}
			}
		}
	}
	return 0, false
}

func formatIndexOption(opt string) string {
	name, val, ok := strings.Cut(opt, "=")
	if !ok || isSimpleReloptionValue(val) {
		return opt
	}
	return name + "=" + pgtools.Literal(val)
}

func isSimpleReloptionValue(val string) bool {
	if val == "" {
		return false
	}
	for i := range len(val) {
		c := val[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '_' && c != '-' && c != '+' {
			return false
		}
	}
	return true
}

func LoadConstraints(config DumpConfig, db *sql.DB) ([]*Constraint, error) {
	var constraints []*Constraint
	rows, err := db.Query(constraintsQuery, config.SchemaNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var constraint Constraint
		if err := rows.Scan(
			&constraint.OID,
			&constraint.Schema,
			&constraint.Name,
			&constraint.TableName,
			&constraint.Definition,
			&constraint.Type,
			&constraint.Index,
			pq.Array(&constraint.IndexOptions),
			&constraint.ForeignTableSchema,
			&constraint.ForeignTableName,
			pq.Array(&constraint.ForeignColumns),
			pq.Array(&constraint.LocalColumns),
			&constraint.IsDeferrable,
			&constraint.InitiallyDeferred,
		); err != nil {
			return nil, err
		}
		constraints = append(constraints, &constraint)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return Sort(constraints), nil
}

// This query is inspired heavily by:
// - djrobstep/schemainspect https://github.com/djrobstep/schemainspect/tree/066262d6fb4668f874925305a0b7dbb3ac866882/schemainspect/pg/sql
var constraintsQuery = query(`--sql
with
-- Constraints that belong to extensions (or to tables owned by extensions)
-- are filtered out of the final result.
extensions as (
  select
      d.classid,
      d.objid as "oid"
  from
      pg_depend d
  WHERE
      d.refclassid = 'pg_extension'::regclass
      and d.classid in ('pg_constraint'::regclass, 'pg_class'::regclass)
)
select
	pg_constraint.oid as "oid",
    nspname as "schema",
    conname as "name",
    pg_class.relname as "table_name",
    pg_get_constraintdef(pg_constraint.oid) as "definition",
    case contype
        when 'c' then 'check'
        when 'f' then 'foreign_key'
        when 'p' then 'primary_key'
        when 'u' then 'unique'
        when 'x' then 'exclude'
    end as "type",
    -- The index that a PRIMARY KEY, UNIQUE or EXCLUDE constraint creates and
    -- owns. A foreign key's conindid is the referenced table's index instead,
    -- which it does not own, so foreign keys never report an index.
    coalesce(backing_index.relname, '') as "index",
    backing_index.reloptions as "index_options",
    case when contype = 'f' then
        (
            SELECT nspname
            FROM pg_catalog.pg_class AS c
            JOIN pg_catalog.pg_namespace AS ns
            ON c.relnamespace = ns.oid
            WHERE c.oid = confrelid::regclass
        )
	else ''
    end as "foreign_table_schema",
    case when contype = 'f' then
        (
            select relname
            from pg_catalog.pg_class c
            where c.oid = confrelid::regclass
        )
	else ''
    end as "foreign_table_name",
	(
		select
			array_agg(ta.attname order by c.rn)
		from
		pg_attribute ta
		join unnest(confkey) with ordinality c(cn, rn)

		on
			ta.attrelid = confrelid and ta.attnum = c.cn
	) as "foreign_columns",
	(
		select
			array_agg(ta.attname order by c.rn)
		from
		pg_attribute ta
		join unnest(conkey) with ordinality c(cn, rn)

		on
			ta.attrelid = conrelid and ta.attnum = c.cn
	) as "local_columns",
    condeferrable as is_deferrable,
    condeferred as initially_deferred
from
    pg_constraint 
    INNER JOIN pg_class
        ON conrelid=pg_class.oid
    INNER JOIN pg_namespace
        ON pg_namespace.oid=pg_class.relnamespace
    left outer join pg_class backing_index
        on backing_index.oid = pg_constraint.conindid
        and pg_constraint.contype in ('p', 'u', 'x')
    left outer join extensions ec
      on ec.classid = 'pg_constraint'::regclass
      and ec.oid = pg_constraint.oid
    left outer join extensions er
      on er.classid = 'pg_class'::regclass
      and er.oid = pg_class.oid
    where contype in ('c', 'f', 'p', 'u', 'x')
		and pg_constraint.conparentid = 0
		and (not pg_class.relispartition or pg_constraint.conislocal)
		and nspname = ANY($1)
		and ec.oid is null
		and er.oid is null
order by 1, 3, 2;
`)
