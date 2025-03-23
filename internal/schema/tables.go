package schema

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type Table struct {
	OID          int
	Schema       string
	Name         string
	Type         string
	Parent       sql.NullString
	PartitionDef sql.NullString
	Comment      sql.NullString
	Columns      []*Column
	Dependencies []string
	Indexes      []*Index
	Constraints  []*Constraint
	Sequences    []*Sequence
	Triggers     []*Trigger
}

func (t Table) SortKey() string {
	return pgtools.Identifier(t.Schema, t.Name)
}

func (t Table) DependsOn() []string {
	out := t.Dependencies
	for _, constraint := range t.Constraints {
		if constraint.ForeignTableName != "" {
			out = append(out, pgtools.Identifier(constraint.ForeignTableSchema, constraint.ForeignTableName))
		}
	}
	for _, trig := range t.Triggers {
		if trig.ProcName != "" {
			out = append(out, pgtools.Identifier(trig.ProcSchema, trig.ProcName))
		}
	}
	if t.Parent.Valid {
		out = append(out, t.Parent.String)
	}
	return out
}

func (t *Table) AddDependency(dep string) {
	t.Dependencies = append(t.Dependencies, dep)
}

func (t Table) String() string {
	var colDefs []string
	pkIndexes := map[string]bool{}
	uniqueIndexes := map[string]bool{}
	implicitSeq := map[string]bool{}
	for _, c := range t.Columns {
		isPrimaryKey := false
		isUnique := false
		for _, index := range t.Indexes {
			if len(index.IndexColumns) == 1 && index.IndexColumns[0] == c.Name && index.IsPrimaryKey {
				pkIndexes[index.SortKey()] = true
				uniqueIndexes[index.SortKey()] = true
				isPrimaryKey = true
			}
		}
		// Only mark a column as unique for an explicit UNIQUE constraint,
		// not merely for a unique index that may contain expressions.
		for _, constraint := range t.Constraints {
			if constraint.Type == "unique" && len(constraint.LocalColumns) == 1 && constraint.LocalColumns[0] == c.Name {
				uniqueIndexes[constraint.SortKey()] = true
				isUnique = true
			}
		}
		if c.Sequence != nil && (c.Sequence.IsIdentity || c.Sequence.IsIdentityAlways) && (c.IsIdentity || c.IsIdentityAlways) {
			implicitSeq[c.Sequence.Name] = true
		}
		colDefs = append(colDefs, t.columnDef(c, isPrimaryKey, isUnique))
	}
	sequenceDef := ""
	followUps := ""
	for _, sequence := range t.Sequences {
		if _, ok := implicitSeq[sequence.Name]; ok {
			continue
		}
		sequenceDef += sequence.String() + "\n\n"
		if f := sequence.Followup(); f != nil {
			followUps += f.String() + "\n\n"
		}
	}
	// This is the definition for a "regular" table.
	tableDef := fmt.Sprintf(query(`--sql
CREATE TABLE %s (
  %s
)
	`), pgtools.Identifier(t.Schema, t.Name), strings.Join(colDefs, ",\n  "))
	if !t.PartitionDef.Valid {
		tableDef += ";"
	} else {
		if t.Parent.Valid {
			// This is a "child" partitioned table: CREATE TABLE ... PARTITION OF ... FOR VALUE FROM ...;
			tableDef = fmt.Sprintf(
				"CREATE TABLE %s PARTITION OF %s %s;",
				pgtools.Identifier(t.Schema, t.Name),
				t.Parent.String,
				t.PartitionDef.String,
			)
		} else {
			// This is a "regular" partitioned table definition: CREATE TABLE ... PARTITION BY ...;
			tableDef += " PARTITION BY " + t.PartitionDef.String + ";"
		}
	}

	if t.Comment.Valid {
		tableDef += "\n\n" + fmt.Sprintf(
			"COMMENT ON TABLE %s IS %s;",
			pgtools.Identifier(t.Schema, t.Name),
			pgtools.Literal(t.Comment.String),
		)
	}

	for _, column := range t.Columns {
		if column.Comment.Valid {
			tableDef += "\n\n" + fmt.Sprintf(
				"COMMENT ON COLUMN %s IS %s;",
				pgtools.Identifier(t.Schema, t.Name, column.Name),
				pgtools.Literal(column.Comment.String),
			)
		}
	}

	constraintsByName := asMap[string](t.Constraints)
	for _, index := range t.Indexes {
		if pkIndexes[index.SortKey()] {
			continue
		}
		if uniqueIndexes[index.SortKey()] {
			continue
		}
		if _, ok := constraintsByName[index.SortKey()]; ok {
			continue
		}
		tableDef += "\n\n" + index.String()
	}
	for _, con := range t.Constraints {
		if uniqueIndexes[con.SortKey()] {
			continue
		}
		tableDef += "\n\n" + con.String()
	}
	for _, trig := range t.Triggers {
		tableDef += "\n\n" + trig.String()
	}
	out := sequenceDef + tableDef
	if followUps != "" {
		out += "\n\n" + followUps
	}
	return strings.TrimSpace(out) // TODO: this is garbage
}

func (t *Table) columnDef(c *Column, primaryKey bool, unique bool) string { //nolint:revive // ignore control coupling
	def := fmt.Sprintf("%s %s", pgtools.Identifier(c.Name), c.DataType)
	if primaryKey {
		def = fmt.Sprintf("%s PRIMARY KEY", def)
	} else if unique {
		def = fmt.Sprintf("%s UNIQUE", def)
	}
	if c.NotNull {
		def = fmt.Sprintf("%s NOT NULL", def)
	}
	defaultDef := ""
	if c.DefaultDef.Valid {
		defaultDef = c.DefaultDef.String
	}
	if c.IsIdentity {
		var identityType string
		if c.IsIdentityAlways {
			identityType = "ALWAYS"
		} else {
			identityType = "BY DEFAULT"
		}
		def = fmt.Sprintf("%s GENERATED %s AS IDENTITY", def, identityType)
	}
	if c.IsGenerated { // IsIdentity and IsGenerated are never both true
		def = fmt.Sprintf("%s GENERATED ALWAYS AS (%s) STORED", def, defaultDef)
	} else if defaultDef != "" {
		def = fmt.Sprintf("%s DEFAULT %s", def, defaultDef)
	}
	return def
}

func LoadTables(config DumpConfig, db *sql.DB) ([]*Table, error) {
	var tables []*Table
	rows, err := db.Query(tablesQuery, config.SchemaNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var current *Table
	for rows.Next() {
		var table Table
		var column Column
		if err := rows.Scan(
			&table.OID,
			&table.Schema,
			&table.Name,
			&table.Type,
			&table.Parent,
			&table.PartitionDef,
			&table.Comment,
			&column.Number,
			&column.Name,
			&column.NotNull,
			&column.DataType,
			&column.IsIdentity,
			&column.IsIdentityAlways,
			&column.IsGenerated,
			&column.Collation,
			&column.DefaultDef,
			&column.Comment,
		); err != nil {
			return nil, err
		}
		if current == nil || current.OID != table.OID {
			current = &table
			tables = append(tables, current)
		}
		column.BelongsTo = current.OID
		current.Columns = append(current.Columns, &column)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return Sort(tables), nil
}

// This query is inspired heavily by:
// - djrobstep/schemainspect https://github.com/djrobstep/schemainspect/tree/066262d6fb4668f874925305a0b7dbb3ac866882/schemainspect/pg/sql
// - psql '\d+ <table>' with '\set ECHO_HIDDEN on'
var tablesQuery = query(`--sql
with r as (
	select
		c.oid as oid,
		c.relname as name,
		n.nspname as schema,
		c.relkind as relationtype,
		(SELECT
              nmsp_parent.nspname || '.' || parent.relname as parent
          FROM pg_inherits
              JOIN pg_class parent            ON pg_inherits.inhparent = parent.oid
              JOIN pg_class child             ON pg_inherits.inhrelid   = child.oid
              JOIN pg_namespace nmsp_parent   ON nmsp_parent.oid  = parent.relnamespace
              JOIN pg_namespace nmsp_child    ON nmsp_child.oid   = child.relnamespace
          where child.oid = c.oid)
        as parent_table,
		case when c.relpartbound is not null then
          pg_get_expr(c.relpartbound, c.oid, true)
        when c.relhassubclass is not null then
          pg_catalog.pg_get_partkeydef(c.oid)
        end
        as partition_def
	from
		pg_catalog.pg_class c
		inner join pg_catalog.pg_namespace n
		  ON n.oid = c.relnamespace
	where c.relkind in ('r', 't', 'p')
	and n.nspname = ANY($1)
)
select
	r.oid as "table_oid",
	r.schema as "table_schema",
	r.name as "table_name",
	r.relationtype as "table_type",
	r.parent_table as "table_parent",
	r.partition_def as "table_partition_def",
	obj_description(r.oid) as "table_comment",
	a.attnum as "column_number",
	a.attname as "name",
	a.attnotnull as "not_null",
	format_type(atttypid, atttypmod) AS "data_type",
	a.attidentity != '' as "is_identity",
	a.attidentity = 'a' as "is_identity_always",
	a.attgenerated != '' as "is_generated",
	( SELECT c.collname FROM pg_catalog.pg_collation c, pg_catalog.pg_type t
	  WHERE c.oid = a.attcollation AND t.oid = a.atttypid AND a.attcollation <> t.typcollation
	) AS "collation",
	pg_get_expr(ad.adbin, ad.adrelid) as "default_def",
	col_description(r.oid, a.attnum) as "column_comment"
FROM
	r
	left join pg_catalog.pg_attribute a
		on r.oid = a.attrelid and a.attnum > 0
	left join pg_catalog.pg_attrdef ad
		on a.attrelid = ad.adrelid
		and a.attnum = ad.adnum
where
	a.attisdropped is not true
	  and r.schema = ANY($1)
order by
	"table_schema",
	"table_name",
	"column_number"
`)
