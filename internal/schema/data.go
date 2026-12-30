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
	Schema         string   `yaml:"schema"`
	Name           string   `yaml:"name"`
	Columns        []string `yaml:"columns"`
	OrderBy        string   `yaml:"order_by"`
	isByteaCol     []bool
	rows           []any
	zeroColumnRows int
	dependencies   []string
}

func (d *Data) UnmarshalYAML(decode func(any) error) error {
	var fields struct {
		Schema        string   `yaml:"schema"`
		Name          string   `yaml:"name"`
		Columns       []string `yaml:"columns"`
		OrderBy       *string  `yaml:"order_by"`
		LegacyOrderBy string   `yaml:"orderBy"`
	}
	if err := decode(&fields); err != nil {
		return err
	}
	d.Schema, d.Name, d.Columns = fields.Schema, fields.Name, fields.Columns
	d.OrderBy = fields.LegacyOrderBy
	if fields.OrderBy != nil {
		d.OrderBy = *fields.OrderBy
	}
	return nil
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
	var out strings.Builder
	d.writeSQL(&out)
	return out.String()
}

func (d Data) writeSQL(out *strings.Builder) bool {
	if d.zeroColumnRows > 0 {
		insert := fmt.Sprintf("INSERT INTO %s DEFAULT VALUES;", pgtools.Identifier(d.Schema, d.Name))
		for i := range d.zeroColumnRows {
			if i > 0 {
				_ = out.WriteByte('\n')
			}
			out.WriteString(insert)
		}
		return true
	}
	if len(d.rows) == 0 || len(d.Columns) == 0 {
		return false
	}
	quotedCols := make([]string, len(d.Columns))
	for i, col := range d.Columns {
		quotedCols[i] = pgtools.Identifier(col)
	}
	fmt.Fprintf(out, "INSERT INTO %s (%s) VALUES\n", pgtools.Identifier(d.Schema, d.Name), strings.Join(quotedCols, ", "))
	rowLen := len(d.Columns)
	for i := 0; i < len(d.rows); i += rowLen {
		rowValues := d.rows[i : i+rowLen]
		if i > 0 {
			out.WriteString(",\n")
		}
		_ = out.WriteByte('(')
		for colIdx, val := range rowValues {
			if colIdx > 0 {
				out.WriteString(", ")
			}
			if val == nil {
				out.WriteString("null")
				continue
			}
			var literal string
			switch tval := val.(type) {
			case time.Time:
				literal = tsToString(tval)
			case *time.Time:
				literal = tsToString(*tval)
			case []byte:
				if d.isByteaCol[colIdx] {
					// PostgreSQL reads the hex digits after \x as the original bytes.
					out.WriteString(`'\x`)
					out.WriteString(hex.EncodeToString(tval))
					_ = out.WriteByte('\'')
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
			out.WriteString(pgtools.Literal(literal))
		}
		_ = out.WriteByte(')')
	}
	out.WriteString("\n;")
	return true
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

// resolveDataTargets resolves config.Data rules into concrete targets to
// actually whose rows will then be scanned/read. While doing so, it
// deduplicates, so that if multiple config.Data rules refer to a single table,
// only the first matching rule applies.
//
// For instance, a config may say to load all "*_enum" tables. resolveDataTargets is responsible
// for turning that into an actual concrete set of tables to then be loaded.
//
// See the tests for more details.
func resolveDataTargets(config DumpConfig, db *sql.DB, tables []*Table, views []*View) ([]*Data, error) {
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

// scanDataTargets is responsible for reading the actual values from the data
// targets.
func scanDataTargets(db *sql.DB, targets []*Data) error {
	for _, target := range targets {
		if err := scanDataTarget(db, target); err != nil {
			return err
		}
	}
	return nil
}

// scanDataTarget does the reads. It gracefully handles BYTEA values.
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
	// Record BYTEA positions in result order because the driver can also
	// return text-like values, such as JSON, as []byte.
	isByteaCol := make([]bool, len(columnTypes))
	for i, colType := range columnTypes {
		isByteaCol[i] = strings.EqualFold(colType.DatabaseTypeName(), "BYTEA")
	}
	// database/sql scans into *any using the driver's native value, including
	// nil for SQL NULL. Only the scan destinations are reused between rows.
	values := make([]any, len(columns))
	dest := make([]any, len(columns))
	for i := range values {
		dest[i] = &values[i]
	}
	target.Columns = columns
	target.isByteaCol = isByteaCol
	if len(columns) == 0 {
		for rows.Next() {
			target.zeroColumnRows++
		}
		return rows.Err()
	}
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return fmt.Errorf("scan failure: %w", err)
		}
		target.rows = append(target.rows, values...)
	}
	return rows.Err()
}

func matchDataGlob(schemaPattern, namePattern, schemaName, tableName string) bool {
	if schemaPattern != "" {
		return matchStarGlob(schemaPattern, schemaName) && matchStarGlob(namePattern, tableName)
	}
	return matchIdentifierGlob(namePattern, schemaName, tableName)
}
