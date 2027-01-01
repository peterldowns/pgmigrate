package schema

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type Table struct {
	OID            int
	Schema         string
	Name           string
	Type           string
	ParentSchema   sql.NullString
	ParentName     sql.NullString
	PartitionKey   sql.NullString
	PartitionBound sql.NullString
	Comment        sql.NullString
	Columns        []*Column
	Dependencies   []string
	Indexes        []*Index
	Constraints    []*Constraint
	Sequences      []*Sequence
	Triggers       []*Trigger
}

func (t Table) IsPartition() bool {
	return t.PartitionBound.Valid && t.ParentSchema.Valid && t.ParentName.Valid
}

func (t Table) ParentKey() string {
	if !t.IsPartition() {
		return ""
	}
	return pgtools.Identifier(t.ParentSchema.String, t.ParentName.String)
}

func (t Table) SortKey() string {
	return pgtools.Identifier(t.Schema, t.Name)
}

func (t Table) DependsOn() []string {
	// Clip so that appending allocates instead of writing into the array
	// backing t.Dependencies, where a later AddDependency would overwrite it.
	out := slices.Clip(t.Dependencies)
	self := t.SortKey()
	appendOwned := func(deps []string) {
		for _, dep := range deps {
			if dep != "" && dep != self {
				out = append(out, dep)
			}
		}
	}
	for _, seq := range t.Sequences {
		appendOwned(seq.DependsOn())
	}
	for _, idx := range t.Indexes {
		appendOwned(idx.DependsOn())
	}
	for _, con := range t.Constraints {
		appendOwned(con.DependsOn())
	}
	for _, trig := range t.Triggers {
		appendOwned(trig.DependsOn())
	}
	if t.IsPartition() {
		out = append(out, t.ParentKey())
	}
	return out
}

func (t *Table) AddDependency(dep string) {
	t.Dependencies = append(t.Dependencies, dep)
}

// String returns the statements that create the table and the objects it
// owns.
func (t Table) String() string {
	return strings.Join(planTable(&t).statements(), "\n\n")
}

// tablePlan is an intermediary step that re-arranges the table information
// such that it can be easily printed out in a nice, human-readable format.
//
// Some Postgres objects that are owned by the table, such as sequences and
// indexes, may be auto-created without explicit reference. planTable accounts
// for this and makes it so that we do not explicitly create them. For instance,
// a UNIQUE or a NOT NULL constraint on a PRIMARY KEY column.
type tablePlan struct {
	table *Table
	// Column name -> the key ("PRIMARY KEY" or "UNIQUE") written inside that
	// column's definition instead of as a separate constraint.
	inlineKeys map[string]string
	// Column name -> serial shorthand ("smallserial", "serial", "bigserial")
	// replacing DataType, DEFAULT nextval(...), CREATE SEQUENCE, and OWNED BY.
	inlineSerials map[string]string
	// Column name -> identity sequence owned by that column, so columnDef can
	// emit non-default identity sequence options (SEQUENCE NAME, INCREMENT BY,
	// MINVALUE, MAXVALUE, START WITH, CACHE, CYCLE).
	identitySequences map[string]*Sequence
	// Owned sequences that need a CREATE SEQUENCE before the table and an
	// ALTER SEQUENCE ... OWNED BY after it.
	sequences []*Sequence
	// Indexes that need their own CREATE INDEX.
	indexes []*Index
	// Constraints that need their own ALTER TABLE ... ADD CONSTRAINT.
	constraints []*Constraint
}

func planTable(t *Table) tablePlan {
	p := tablePlan{
		table:             t,
		inlineKeys:        map[string]string{},
		inlineSerials:     map[string]string{},
		identitySequences: map[string]*Sequence{},
	}
	constraintIndexes := make(map[string]bool, len(t.Constraints))
	primaryKeyColumns := make(map[string]bool)
	for _, con := range t.Constraints {
		constraintIndexes[con.Index] = true
		if con.Type == "primary_key" && len(con.LocalColumns) == 1 {
			primaryKeyColumns[con.LocalColumns[0]] = true
		}
	}
	for _, con := range t.Constraints {
		if column, key, ok := inlineKey(t, con, primaryKeyColumns); ok {
			p.inlineKeys[column] = key
		} else {
			p.constraints = append(p.constraints, con)
		}
	}
	for _, index := range t.Indexes {
		// The index behind a PRIMARY KEY, UNIQUE or EXCLUDE constraint is
		// created by that constraint, however the constraint is written.
		if !constraintIndexes[index.Name] {
			p.indexes = append(p.indexes, index)
		}
	}
	var columnsByName map[string]*Column
	for _, seq := range t.Sequences {
		// An identity column creates and owns its sequence by itself.
		if seq.IsIdentity {
			if seq.ColumnName.Valid {
				p.identitySequences[seq.ColumnName.String] = seq
			}
			continue
		}
		// A default-parameter serial sequence collapses into the column type.
		if columnsByName == nil {
			columnsByName = make(map[string]*Column, len(t.Columns))
			for _, col := range t.Columns {
				columnsByName[col.Name] = col
			}
		}
		if column, serialType, ok := inlineSerial(t, seq, columnsByName[seq.ColumnName.String]); ok {
			p.inlineSerials[column] = serialType
			continue
		}
		p.sequences = append(p.sequences, seq)
	}
	return p
}

// inlineKey decides whether a constraint can be written as a bare PRIMARY KEY
// or UNIQUE inside a column's definition, and if so returns that column and
// key.
//
// Inlining only makes the dump nicer to read, so it happens only when it
// loses nothing: creating the column with the bare key must give back exactly
// this constraint. Every other constraint is added with ALTER TABLE ... ADD
// CONSTRAINT, which spells out its name and its full definition.
func inlineKey(t *Table, con *Constraint, primaryKeyColumns map[string]bool) (column, key string, ok bool) {
	// A partition has no column definitions, and a bare key covers one column.
	if t.IsPartition() || len(con.LocalColumns) != 1 {
		return "", "", false
	}
	column = con.LocalColumns[0]
	var defaultName string
	switch con.Type {
	case "primary_key":
		key, defaultName = "PRIMARY KEY", t.Name+"_pkey"
	case "unique":
		key, defaultName = "UNIQUE", t.Name+"_"+column+"_key"
	default:
		return "", "", false
	}
	switch {
	case con.Name != defaultName:
		// A bare key gets the name Postgres generates. Any other name must be
		// spelled out: a custom one, one that predates renaming the table or
		// column, or a numbered one chosen because the default was taken.
		return "", "", false
	case len(con.IndexOptions) > 0:
		// A bare key has no room for index storage parameters like WITH (fillfactor = ...).
		return "", "", false
	case !isBareKey(con.Definition, key, column):
		// A bare key has no room for INCLUDE, DEFERRABLE, NULLS NOT DISTINCT,
		// or anything else Postgres prints beyond `<key> (<column>)`.
		return "", "", false
	case con.Type == "unique" && primaryKeyColumns[column]:
		// Postgres silently drops a UNIQUE written next to a PRIMARY KEY on
		// the same column of a CREATE TABLE, so this one is added afterwards.
		return "", "", false
	}
	return column, key, true
}

// isBareKey reports whether a constraint definition, as printed by Postgres,
// is exactly `<key> (<column>)`. Postgres decides for itself whether to quote
// the column, and its rules differ from [pgtools.Identifier], so either
// spelling is accepted.
func isBareKey(definition, key, column string) bool {
	quoted := `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
	return definition == key+" ("+column+")" || definition == key+" ("+quoted+")"
}

// inlineSerial decides whether an owned, non-identity sequence can be collapsed
// into a column's smallserial/serial/bigserial shorthand type.
//
// Just like inlineKey, inlining happens only when it loses nothing: creating
// the column with that shorthand type must recreate the exact same column type,
// NOT NULL constraint, default expression, sequence name, sequence options, and
// ownership.
func inlineSerial(t *Table, seq *Sequence, col *Column) (column, serialType string, ok bool) {
	if t.IsPartition() || seq.IsIdentity || !seq.ColumnName.Valid || seq.Schema != t.Schema {
		return "", "", false
	}
	column = seq.ColumnName.String
	if col == nil || !col.NotNull || col.IsIdentity || col.IsGenerated || col.Collation.Valid {
		return "", "", false
	}
	if col.DataType != seq.DataType {
		return "", "", false
	}
	switch col.DataType {
	case "smallint":
		serialType = "smallserial"
	case "integer":
		serialType = "serial"
	case "bigint":
		serialType = "bigserial"
	default:
		return "", "", false
	}
	if seq.Name != t.Name+"_"+column+"_seq" {
		// Custom names, names surviving a table/column rename, or 63-byte
		// truncated names must stay explicit.
		return "", "", false
	}
	if !seq.hasDefaultOptions() {
		// Non-default INCREMENT, MINVALUE, MAXVALUE, START, CACHE, or CYCLE
		// cannot be expressed by a serial shorthand type.
		return "", "", false
	}
	if !isBareNextval(col.DefaultDef.String, seq.Schema, seq.Name) {
		return "", "", false
	}
	return column, serialType, true
}

// isBareNextval reports whether a column default expression, as printed by
// pg_get_expr, is literally `nextval('<seq>'::regclass)` referring to
// (schema, seqName), accepting Postgres's qualified/unqualified and
// quoted/unquoted regclass spellings.
func isBareNextval(definition, schema, seqName string) bool {
	const prefix = "nextval('"
	const suffix = "'::regclass)"
	if !strings.HasPrefix(definition, prefix) || !strings.HasSuffix(definition, suffix) {
		return false
	}
	raw := definition[len(prefix) : len(definition)-len(suffix)]
	qSchema := `"` + strings.ReplaceAll(schema, `"`, `""`) + `"`
	qName := `"` + strings.ReplaceAll(seqName, `"`, `""`) + `"`
	candidates := [6]string{
		seqName,
		qName,
		schema + "." + seqName,
		schema + "." + qName,
		qSchema + "." + seqName,
		qSchema + "." + qName,
	}
	for _, c := range candidates {
		if raw == strings.ReplaceAll(c, "'", "''") {
			return true
		}
	}
	return false
}

// statements prints the plan as one SQL statement per element, in the order
// the statements must run.
func (p tablePlan) statements() []string {
	t := p.table
	var out []string
	for _, seq := range p.sequences {
		out = append(out, seq.String())
	}
	out = append(out, p.createTable())
	if t.Comment.Valid {
		out = append(out, fmt.Sprintf(
			"COMMENT ON TABLE %s IS %s;",
			pgtools.Identifier(t.Schema, t.Name),
			pgtools.Literal(t.Comment.String),
		))
	}
	for _, column := range t.Columns {
		if column.Comment.Valid {
			out = append(out, fmt.Sprintf(
				"COMMENT ON COLUMN %s IS %s;",
				pgtools.Identifier(t.Schema, t.Name, column.Name),
				pgtools.Literal(column.Comment.String),
			))
		}
	}
	for _, index := range p.indexes {
		out = append(out, index.String())
	}
	for _, con := range p.constraints {
		out = append(out, con.String())
	}
	for _, trig := range t.Triggers {
		out = append(out, trig.String())
	}
	for _, seq := range p.sequences {
		out = append(out, seq.ownedBy())
	}
	return out
}

func (p tablePlan) createTable() string {
	t := p.table
	def := "CREATE TABLE " + pgtools.Identifier(t.Schema, t.Name)
	if t.IsPartition() {
		// A partition takes its columns from its parent.
		def += fmt.Sprintf(" PARTITION OF %s %s", t.ParentKey(), t.PartitionBound.String)
	} else if len(t.Columns) == 0 {
		def += " ()"
	} else {
		columns := make([]string, 0, len(t.Columns))
		for _, c := range t.Columns {
			columns = append(columns, p.columnDef(c))
		}
		def += " (\n  " + strings.Join(columns, ",\n  ") + "\n)"
	}
	if t.PartitionKey.Valid {
		def += " PARTITION BY " + t.PartitionKey.String
	}
	return def + ";"
}

func (p tablePlan) columnDef(c *Column) string {
	dataType := c.DataType
	isSerial := false
	if serialType, ok := p.inlineSerials[c.Name]; ok {
		dataType = serialType
		isSerial = true
	}
	def := pgtools.Identifier(c.Name) + " " + dataType
	if c.Collation.Valid {
		def += " COLLATE " + c.Collation.String
	}
	key, hasInlineKey := p.inlineKeys[c.Name]
	if hasInlineKey {
		def += " " + key
	}
	impliedNotNull := key == "PRIMARY KEY" || c.IsIdentity || isSerial
	if c.NotNull && !impliedNotNull {
		def += " NOT NULL"
	}
	switch {
	case c.IsIdentityAlways:
		def += " GENERATED ALWAYS AS IDENTITY"
	case c.IsIdentity:
		def += " GENERATED BY DEFAULT AS IDENTITY"
	}
	if c.IsIdentity {
		if seq, ok := p.identitySequences[c.Name]; ok {
			var opts []string
			if seq.Name != p.table.Name+"_"+c.Name+"_seq" {
				opts = append(opts, "SEQUENCE NAME "+pgtools.Identifier(seq.Schema, seq.Name))
			}
			opts = append(opts, seq.optionClauses()...)
			if len(opts) > 0 {
				def += " (" + strings.Join(opts, " ") + ")"
			}
		}
	}
	switch {
	case c.IsGenerated: // IsIdentity and IsGenerated are never both true
		def += fmt.Sprintf(" GENERATED ALWAYS AS (%s) STORED", c.DefaultDef.String)
	case !isSerial && c.DefaultDef.String != "":
		def += " DEFAULT " + c.DefaultDef.String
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
		var columnNumber sql.NullInt32
		var collationSchema sql.NullString
		var collationName sql.NullString
		if err := rows.Scan(
			&table.OID,
			&table.Schema,
			&table.Name,
			&table.Type,
			&table.ParentSchema,
			&table.ParentName,
			&table.PartitionKey,
			&table.PartitionBound,
			&table.Comment,
			&columnNumber,
			&column.Name,
			&column.NotNull,
			&column.DataType,
			&column.IsIdentity,
			&column.IsIdentityAlways,
			&column.IsGenerated,
			&collationSchema,
			&collationName,
			&column.DefaultDef,
			&column.Comment,
		); err != nil {
			return nil, err
		}
		if collationName.Valid {
			column.Collation = sql.NullString{
				String: formatCollation(collationSchema.String, collationName.String),
				Valid:  true,
			}
		}
		if current == nil || current.OID != table.OID {
			current = &table
			tables = append(tables, current)
		}
		if !columnNumber.Valid {
			continue
		}
		column.Number = int(columnNumber.Int32)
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
		case when c.relispartition then nmsp_parent.nspname end as parent_schema,
		case when c.relispartition then parent.relname end as parent_name,
		case when c.relkind = 'p' then pg_catalog.pg_get_partkeydef(c.oid) end as partition_key,
		case when c.relispartition then pg_catalog.pg_get_expr(c.relpartbound, c.oid, true) end as partition_bound
	from
		pg_catalog.pg_class c
		inner join pg_catalog.pg_namespace n
		  ON n.oid = c.relnamespace
		left join pg_catalog.pg_inherits inh
		  ON c.relispartition and inh.inhrelid = c.oid
		left join pg_catalog.pg_class parent
		  ON inh.inhparent = parent.oid
		left join pg_catalog.pg_namespace nmsp_parent
		  ON nmsp_parent.oid = parent.relnamespace
	where c.relkind in ('r', 't', 'p')
	and n.nspname = ANY($1)
)
select
	r.oid as "table_oid",
	r.schema as "table_schema",
	r.name as "table_name",
	r.relationtype as "table_type",
	r.parent_schema as "table_parent_schema",
	r.parent_name as "table_parent_name",
	r.partition_key as "table_partition_key",
	r.partition_bound as "table_partition_bound",
	obj_description(r.oid) as "table_comment",
	a.attnum as "column_number",
	coalesce(a.attname, '') as "name",
	coalesce(a.attnotnull, false) as "not_null",
	coalesce(format_type(atttypid, atttypmod), '') as "data_type",
	coalesce(a.attidentity != '', false) as "is_identity",
	coalesce(a.attidentity = 'a', false) as "is_identity_always",
	coalesce(a.attgenerated != '', false) as "is_generated",
	col_ns.nspname AS "collation_schema",
	col.collname AS "collation",
	pg_get_expr(ad.adbin, ad.adrelid) as "default_def",
	col_description(r.oid, a.attnum) as "column_comment"
FROM
	r
	left join pg_catalog.pg_attribute a
	on r.oid = a.attrelid and a.attnum > 0 and not a.attisdropped
	left join pg_catalog.pg_type at
		on at.oid = a.atttypid
	left join pg_catalog.pg_collation col
		on col.oid = a.attcollation
		and a.attcollation <> at.typcollation
	left join pg_catalog.pg_namespace col_ns
		on col_ns.oid = col.collnamespace
	left join pg_catalog.pg_attrdef ad
		on a.attrelid = ad.adrelid
		and a.attnum = ad.adnum
order by
	"table_schema",
	"table_name",
	"column_number"
`)
