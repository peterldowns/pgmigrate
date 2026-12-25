package schema

import (
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

type Data struct {
	Schema       string   `yaml:"schema"`
	Name         string   `yaml:"name"`
	Columns      []string `yaml:"columns"`
	OrderBy      string   `yaml:"orderBy"`
	byteaCols    []bool
	rows         []any
	dependencies []string
}

func (d Data) SortKey() string {
	return pgtools.Identifier(d.Schema, d.Name)
}

func (d *Data) AddDependency(dep string) {
	d.dependencies = append(d.dependencies, dep)
}

func (d Data) DependsOn() []string {
	return d.dependencies
}

// from pgx: https://github.com/jackc/pgtype/blob/6830cc09847cfe17ae59177e7f81b67312496108/timestamptz.go#L152
const pgTimestamptzSecondFormat = "2006-01-02 15:04:05.999999999Z07:00:00"

func tsToString(t time.Time) string {
	return t.Truncate(time.Microsecond).Format(pgTimestamptzSecondFormat)
}

func (d Data) String() string {
	if len(d.rows) == 0 || len(d.Columns) == 0 {
		return ""
	}
	quotedCols := make([]string, len(d.Columns))
	for i, col := range d.Columns {
		quotedCols[i] = pgtools.Identifier(col)
	}
	prelude := fmt.Sprintf("INSERT INTO %s (%s) VALUES\n", pgtools.Identifier(d.Schema, d.Name), strings.Join(quotedCols, ", "))
	rowLen := len(d.Columns)
	out := prelude
	for i := 0; i < len(d.rows); i += rowLen {
		rowValues := d.rows[i : i+rowLen]
		values := make([]string, 0, len(rowValues))
		for colIdx, val := range rowValues {
			if val == nil {
				values = append(values, "null")
				continue
			}
			var literal string
			switch tval := val.(type) {
			case time.Time:
				literal = tsToString(tval)
			case *time.Time:
				literal = tsToString(*tval)
			case []byte:
				if colIdx < len(d.byteaCols) && d.byteaCols[colIdx] {
					values = append(values, `'\x`+hex.EncodeToString(tval)+`'`)
					continue
				}
				literal = string(tval)
			case string:
				literal = tval
			case *string:
				literal = *tval
			default:
				literal = fmt.Sprintf("%v", tval)
			}
			values = append(values, pgtools.Literal(literal))
		}
		out += fmt.Sprintf("(%s)", strings.Join(values, ", "))
		if i != len(d.rows)-rowLen {
			out += ",\n"
		} else {
			out += "\n;"
		}
	}
	return out
}

var dataRelationsQuery = query(`--sql
select
	n.nspname as schema_name,
	c.relname as name
from pg_catalog.pg_class c
inner join pg_catalog.pg_namespace n
	on n.oid = c.relnamespace
where n.nspname = ANY($1)
and c.relkind in ('r', 't', 'p', 'm', 'v')
and not c.relispartition
and c.relname like $2
order by n.nspname, c.relname;
`)

// Keep PostgreSQL's LIKE semantics for legacy % patterns (including _ and
// escapes). Star globs can be expanded directly from loaded tables and views.
func likeTargets(db *sql.DB, schemas []string, rule Data) ([]*Data, error) {
	rows, err := db.Query(dataRelationsQuery, schemas, rule.Name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var targets []*Data
	for rows.Next() {
		target := rule
		target.rows = []any{}
		if err := rows.Scan(&target.Schema, &target.Name); err != nil {
			return nil, err
		}
		targets = append(targets, &target)
	}
	return targets, rows.Err()
}

// expandDataTargets resolves config.Data rules into concrete relation targets
// without querying table rows yet, deduplicating overlapping rules in config
// order so the first matching rule wins.
func expandDataTargets(config DumpConfig, db *sql.DB, tables []*Table, views []*View) ([]*Data, error) {
	var targets []*Data
	seen := make(map[string]struct{})
	add := func(d *Data) {
		key := d.SortKey()
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		targets = append(targets, d)
	}
	for _, d := range config.Data {
		switch {
		case strings.Contains(d.Name, "*") || strings.Contains(d.Schema, "*"):
			for _, t := range tables {
				if !t.IsPartition() && matchDataGlob(d.Schema, d.Name, t.Schema, t.Name) {
					target := d
					target.Schema, target.Name = t.Schema, t.Name
					target.rows = []any{}
					add(&target)
				}
			}
			for _, v := range views {
				if matchDataGlob(d.Schema, d.Name, v.Schema, v.Name) {
					target := d
					target.Schema, target.Name = v.Schema, v.Name
					target.rows = []any{}
					add(&target)
				}
			}
		case strings.Contains(d.Name, "%"):
			schemas := config.SchemaNames
			if d.Schema != "" {
				schemas = []string{d.Schema}
			}
			matched, err := likeTargets(db, schemas, d)
			if err != nil {
				return nil, err
			}
			for _, target := range matched {
				add(target)
			}
		default:
			target := d
			if target.Schema == "" {
				target.Schema, target.Name = pgtools.ParseTableName(d.Name)
			}
			target.rows = []any{}
			add(&target)
		}
	}
	return targets, nil
}

func scanDataTargets(db *sql.DB, targets []*Data) error {
	for _, target := range targets {
		if err := scanDataTarget(db, target); err != nil {
			return err
		}
	}
	return nil
}

func scanDataTarget(db *sql.DB, target *Data) error {
	cols := strings.Join(target.Columns, ", ")
	if cols == "" {
		cols = "*"
	}
	q := fmt.Sprintf(query(`--sql
select %s
from %s
	`), cols, pgtools.Identifier(target.Schema, target.Name))
	if target.OrderBy != "" {
		q += "\norder by " + target.OrderBy
	}
	rows, err := db.Query(q)
	if err != nil {
		return err
	}
	defer rows.Close()

	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	columnTypes, err := rows.ColumnTypes()
	if err != nil {
		return err
	}
	byteaCols := make([]bool, len(columnTypes))
	for i, colType := range columnTypes {
		byteaCols[i] = strings.EqualFold(colType.DatabaseTypeName(), "BYTEA")
	}
	// database/sql scans into *any using the driver's native value, including
	// nil for SQL NULL. Only the scan destinations are reused between rows.
	values := make([]any, len(columns))
	dest := make([]any, len(columns))
	for i := range values {
		dest[i] = &values[i]
	}
	target.Columns = columns
	target.byteaCols = byteaCols
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return fmt.Errorf("scan failure: %w", err)
		}
		target.rows = append(target.rows, values...)
	}
	return rows.Err()
}

func LoadData(config DumpConfig, db *sql.DB) ([]*Data, error) {
	if len(config.Data) == 0 {
		return []*Data{}, nil
	}
	if len(config.SchemaNames) == 0 {
		config.SchemaNames = []string{DefaultSchema}
	}
	var tables []*Table
	var views []*View
	for _, d := range config.Data {
		if strings.Contains(d.Name, "*") || strings.Contains(d.Schema, "*") {
			var err error
			if tables, err = LoadTables(config, db); err != nil {
				return nil, err
			}
			if views, err = LoadViews(config, db); err != nil {
				return nil, err
			}
			break
		}
	}
	targets, err := expandDataTargets(config, db, tables, views)
	if err != nil {
		return nil, err
	}
	if err := scanDataTargets(db, targets); err != nil {
		return nil, err
	}
	return Sort(targets), nil
}

func matchDataGlob(schemaPattern, namePattern, schemaName, tableName string) bool {
	if schemaPattern != "" {
		return matchStarGlob(schemaPattern, schemaName) && matchStarGlob(namePattern, tableName)
	}
	return matchIdentifierGlob(namePattern, schemaName, tableName)
}
