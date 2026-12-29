package schema

import (
	"database/sql"
	"fmt"
	"math"
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type Sequence struct {
	OID         int
	Schema      string
	Name        string
	DataType    string
	StartValue  int64
	MinValue    int64
	MaxValue    int64
	IncrementBy int64
	Cache       int64
	Cycle       bool
	// The column that owns this sequence; both are set, or neither is.
	TableName  sql.NullString
	ColumnName sql.NullString
	// Whether the owning column is an identity column, which creates this
	// sequence by itself.
	IsIdentity       bool
	IsIdentityAlways bool
	dependencies     []string
}

func (s Sequence) SortKey() string {
	return pgtools.Identifier(s.Schema, s.Name)
}

func (s Sequence) DependsOn() []string {
	return s.dependencies
}

func (s *Sequence) AddDependency(dep string) {
	s.dependencies = append(s.dependencies, dep)
}

// ownedBy returns the statement that hands an owned sequence to its column,
// which can only run once both the sequence and the table exist.
func (s Sequence) ownedBy() string {
	return fmt.Sprintf(
		"ALTER SEQUENCE %s OWNED BY %s;",
		pgtools.Identifier(s.Schema, s.Name),
		pgtools.Identifier(s.Schema, s.TableName.String, s.ColumnName.String),
	)
}

func sequenceTypeBounds(dataType string) (minVal, maxVal int64) {
	switch dataType {
	case "smallint":
		return math.MinInt16, math.MaxInt16
	case "integer":
		return math.MinInt32, math.MaxInt32
	default: // "bigint"
		return math.MinInt64, math.MaxInt64
	}
}

// hasDefaultOptions reports whether the sequence uses PostgreSQL's default
// parameters for an ascending sequence of its data type (the exact options
// created by smallserial, serial, and bigserial).
func (s Sequence) hasDefaultOptions() bool {
	return len(s.optionClauses()) == 0
}

// optionClauses returns the non-default sequence option clauses (INCREMENT BY,
// MINVALUE, MAXVALUE, START WITH, CACHE, CYCLE) for s relative to PostgreSQL's
// defaults for its data type and increment direction.
func (s Sequence) optionClauses() []string {
	var opts []string

	increment := s.IncrementBy
	if increment == 0 {
		increment = 1
	}
	if increment != 1 {
		opts = append(opts, fmt.Sprintf("INCREMENT BY %d", increment))
	}

	typeMin, typeMax := sequenceTypeBounds(s.DataType)
	var defaultMin, defaultMax, defaultStart int64
	if increment > 0 {
		defaultMin = 1
		defaultMax = typeMax
		defaultStart = s.MinValue
	} else {
		defaultMin = typeMin
		defaultMax = -1
		defaultStart = s.MaxValue
	}

	if s.MinValue != defaultMin {
		opts = append(opts, fmt.Sprintf("MINVALUE %d", s.MinValue))
	}
	if s.MaxValue != defaultMax {
		opts = append(opts, fmt.Sprintf("MAXVALUE %d", s.MaxValue))
	}
	if s.StartValue != defaultStart {
		opts = append(opts, fmt.Sprintf("START WITH %d", s.StartValue))
	}
	if s.Cache > 1 {
		opts = append(opts, fmt.Sprintf("CACHE %d", s.Cache))
	}
	if s.Cycle {
		opts = append(opts, "CYCLE")
	}
	return opts
}

func (s Sequence) String() string {
	var b strings.Builder
	b.WriteString("CREATE SEQUENCE ")
	b.WriteString(pgtools.Identifier(s.Schema, s.Name))

	if s.DataType != "" && s.DataType != "bigint" {
		b.WriteString(" AS ")
		b.WriteString(s.DataType)
	}
	for _, opt := range s.optionClauses() {
		b.WriteString(" ")
		b.WriteString(opt)
	}
	b.WriteString(";")
	return b.String()
}

func LoadSequences(config DumpConfig, db *sql.DB) ([]*Sequence, error) {
	var sequences []*Sequence

	rows, err := db.Query(sequencesQuery, config.SchemaNames)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sequence Sequence
		if err := rows.Scan(
			&sequence.OID,
			&sequence.Schema,
			&sequence.Name,
			&sequence.DataType,
			&sequence.StartValue,
			&sequence.MinValue,
			&sequence.MaxValue,
			&sequence.IncrementBy,
			&sequence.Cache,
			&sequence.Cycle,
			&sequence.TableName,
			&sequence.ColumnName,
			&sequence.IsIdentity,
			&sequence.IsIdentityAlways,
		); err != nil {
			return nil, err
		}
		sequences = append(sequences, &sequence)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return Sort(sequences), nil
}

var sequencesQuery = query(`--sql
with sequences as (
    select
		c.oid as "oid",
        n.nspname as "schema",
        c.relname as "name",
		s.seqtypid::regtype::text as "data_type",
		s.seqstart as "start_value",
		s.seqmin as "min_value",
		s.seqmax as "max_value",
		s.seqincrement as "increment_by",
		s.seqcache as "cache",
		s.seqcycle as "cycle",
        c_ref.relname as "table_name",
        a.attname as "column_name",
        d.deptype is not distinct from 'i' as "is_identity",
        a.attidentity is not distinct from 'a' as "is_identity_always"
    from
        pg_class c
		inner join pg_sequence S
			ON c.oid = s.seqrelid
        inner join pg_catalog.pg_namespace n
            ON n.oid = c.relnamespace
        -- The column that owns this sequence, if any: 'a' for a sequence that
        -- was given an owner (like a serial column's), 'i' for the sequence
        -- of an identity column. pg_depend holds objects of every kind, so
        -- the classes are checked as well as the oids.
        left join pg_depend d
            on d.classid = 'pg_class'::regclass
            and d.objid = c.oid
            and d.refclassid = 'pg_class'::regclass
            and d.refobjsubid > 0
            and d.deptype in ('i', 'a')
        left join pg_class c_ref
            on d.refobjid = c_ref.oid
        left join pg_attribute a
            ON ( a.attnum = d.refobjsubid
                AND a.attrelid = d.refobjid )
	where
		c.relkind = 'S'
		and n.nspname = ANY($1)
)
select
	"oid",
	"schema",
	"name",
	"data_type",
	"start_value",
	"min_value",
	"max_value",
	"increment_by",
	"cache",
	"cycle",
	"table_name",
	"column_name",
	"is_identity",
	"is_identity_always"
from sequences
order by "schema", "name"
`)
