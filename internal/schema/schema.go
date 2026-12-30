package schema

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/peterldowns/pgmigrate/internal/pgtools"
)

const DefaultSchema = "public"

type DumpConfig struct {
	// The names of the postgres schemas to include in the dump, defaults to
	// "public" if none are specified.
	SchemaNames []string `yaml:"schema_names"`
	// Partitioned parent tables whose child partitions (including nested
	// sub-partitions) should be excluded from the dump. Entries support simple
	// `*` globbing (e.g. "*", "public.*", "public.events", "events_*").
	// Unqualified entries default to the "public" schema.
	ExcludePartitions []string `yaml:"exclude_partitions"`
	// Objects to include in the dump. Entries support simple `*` globbing
	// (e.g. "*", "public.*", "public.some_view", "users_*"). Unqualified
	// entries default to the "public" schema. When set, only matching objects
	// (and objects owned by matching tables/views) are included.
	IncludeObjects []string `yaml:"include_objects"`
	// Objects to exclude from the dump. Entries support simple `*` globbing
	// and unqualified entries default to the "public" schema. Exclusions
	// always take precedence over include_objects.
	ExcludeObjects []string `yaml:"exclude_objects"`
	// The name of the file to which the dump should be written. if `-`, then
	// the result will be printed to STDOUT.
	Out string `yaml:"out"`
	// Any explicit dependencies between database objects, described by their
	// names (e.g., `schema.tablename`). Supports simple `*` globbing;
	// unqualified names default to the "public" schema.
	Dependencies map[string][]string `yaml:"dependencies"`
	// Rules for dumping table data in the form of INSERT statements.
	Data []Data `yaml:"data"`
	// Lines to be written, in order, at the beginning of the generated schema
	// dump --- before all the dumped DDL.
	Header []string `yaml:"header"`
	// Lines to be written, in order, at the end of the generated schema dump
	// --- after all the dumped DDL.
	Footer []string `yaml:"footer"`
}

type Schema struct {
	// Database objects that can be dumped.
	Extensions    []*Extension
	Domains       []*Domain
	CompoundTypes []*CompoundType
	Enums         []*Enum
	Functions     []*Function
	Tables        []*Table
	Views         []*View
	Sequences     []*Sequence
	Indexes       []*Index
	Constraints   []*Constraint
	Triggers      []*Trigger
	Data          []*Data
	// Metadata that isn't explicitly dumped.
	DumpConfig   DumpConfig
	Dependencies []*Dependency
}

func Parse(config DumpConfig, db *sql.DB) (*Schema, error) {
	if len(config.SchemaNames) == 0 {
		config.SchemaNames = []string{DefaultSchema}
	}
	schema := Schema{DumpConfig: config}
	// Load and parse each of the different types of object from the database for each schema.
	if err := schema.loadObjects(db); err != nil {
		return nil, fmt.Errorf("load: %w", err)
	}
	if err := schema.applyObjectFilters(); err != nil {
		return nil, err
	}
	if err := schema.applyPartitionExclusions(); err != nil {
		return nil, err
	}
	if err := scanDataTargets(db, schema.Data); err != nil {
		return nil, fmt.Errorf("load: data: %w", err)
	}
	// Dependencies are attached before linking owned objects onto their tables so
	// that config dependencies can name indexes, constraints, sequences, and triggers.
	schema.applyCatalogDependencies()
	schema.applyConfigDependencies()
	schema.linkOwnedObjects()
	schema.linkDataDependencies()
	schema.Sort()
	return &schema, nil
}

// applyCatalogDependencies assigns the dependencies between objects that were
// loaded from the database.
func (s *Schema) applyCatalogDependencies() {
	byName := s.ObjectsByName()
	for _, dep := range s.Dependencies {
		objName := pgtools.Identifier(dep.Object.Schema, dep.Object.Name)
		if obj, ok := byName[objName]; ok {
			obj.AddDependency(pgtools.Identifier(dep.DependsOn.Schema, dep.DependsOn.Name))
		}
	}
}

// linkOwnedObjects moves indexes, constraints, sequences and triggers from
// the schema onto the table that owns them, so that [Table.String] writes each
// table together with everything it owns. What stays on the schema is written
// and ordered as a statement of its own:
//
//   - foreign keys, which can only be added once both tables exist
//   - sequences that are not owned by a table
//   - indexes and triggers on views
func (s *Schema) linkOwnedObjects() {
	tables := asMap(s.Tables)
	// Record which table the sorter should visit for each object moved onto it.
	ownedBy := make(map[string]string)

	var indexes []*Index
	for _, index := range s.Indexes {
		if table, ok := tables[pgtools.Identifier(index.Schema, index.TableName)]; ok {
			table.Indexes = append(table.Indexes, index)
			ownedBy[index.SortKey()] = table.SortKey()
		} else {
			indexes = append(indexes, index)
		}
	}
	s.Indexes = indexes

	var constraints []*Constraint
	for _, con := range s.Constraints {
		table, ok := tables[pgtools.Identifier(con.Schema, con.TableName)]
		if ok && con.Type != "foreign_key" {
			table.Constraints = append(table.Constraints, con)
			ownedBy[con.SortKey()] = table.SortKey()
		} else {
			constraints = append(constraints, con)
		}
	}
	s.Constraints = constraints

	var sequences []*Sequence
	for _, seq := range s.Sequences {
		// Postgres requires a sequence to be in the same schema as its owner.
		table, ok := tables[pgtools.Identifier(seq.Schema, seq.TableName.String)]
		if ok && seq.TableName.Valid {
			table.Sequences = append(table.Sequences, seq)
			ownedBy[seq.SortKey()] = table.SortKey()
		} else {
			sequences = append(sequences, seq)
		}
	}
	s.Sequences = sequences

	var triggers []*Trigger
	for _, trig := range s.Triggers {
		if table, ok := tables[pgtools.Identifier(trig.Schema, trig.TableName)]; ok {
			table.Triggers = append(table.Triggers, trig)
			ownedBy[trig.SortKey()] = table.SortKey()
		} else {
			triggers = append(triggers, trig)
		}
	}
	s.Triggers = triggers

	if len(ownedBy) > 0 {
		s.rewriteOwnedDependencies(ownedBy)
	}
}

// rewriteOwnedDependencies redirects a prerequisite emitted with a table to that table's
// sort key. For example, if there's a serial sequence that is actually owned by
// a table, and something else currently depends on the serial sequence,
// rewriteOwnedDependencies make it so that the dependency is on the table instead.
//
// This is how we make sure that the overall sort order of the written/dumped
// schema is still correct while moving "owned" objects to be written as part of
// their owning tables/views/etc.
func (s *Schema) rewriteOwnedDependencies(ownedBy map[string]string) {
	for _, obj := range s.Extensions {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.Domains {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.CompoundTypes {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.Enums {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.Functions {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.Tables {
		tableKey := obj.SortKey()
		obj.Dependencies = rewriteDeps(tableKey, obj.Dependencies, ownedBy)
		// Table.DependsOn includes its owned objects' prerequisites, so use
		// the table key as self when rewriting those dependencies too.
		for _, seq := range obj.Sequences {
			seq.dependencies = rewriteDeps(tableKey, seq.dependencies, ownedBy)
		}
		for _, idx := range obj.Indexes {
			idx.dependencies = rewriteDeps(tableKey, idx.dependencies, ownedBy)
		}
		for _, con := range obj.Constraints {
			con.dependencies = rewriteDeps(tableKey, con.dependencies, ownedBy)
		}
		for _, trig := range obj.Triggers {
			trig.dependencies = rewriteDeps(tableKey, trig.dependencies, ownedBy)
		}
	}
	for _, obj := range s.Views {
		obj.Dependencies = rewriteDeps(obj.SortKey(), obj.Dependencies, ownedBy)
	}
	for _, obj := range s.Sequences {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.Indexes {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.Constraints {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
	for _, obj := range s.Triggers {
		obj.dependencies = rewriteDeps(obj.SortKey(), obj.dependencies, ownedBy)
	}
}

func rewriteDeps(selfKey string, deps []string, ownedBy map[string]string) []string {
	if len(deps) == 0 {
		return deps
	}
	out := make([]string, 0, len(deps))
	for _, dep := range deps {
		if ownerKey, ok := ownedBy[dep]; ok {
			dep = ownerKey
		}
		// Table.String handles ordering among statements emitted together.
		if dep == selfKey {
			continue
		}
		out = append(out, dep)
	}
	return out
}

// linkDataDependencies orders each table's rows after the rows they refer to.
// Inserted rows must satisfy the table's foreign keys, so a Data depends on
// everything its table depends on, and on every table its foreign keys
// reference. A Data has the same SortKey as its table.
func (s *Schema) linkDataDependencies() {
	if len(s.Data) == 0 {
		return
	}
	tables := asMap(s.Tables)
	type relationName struct{ schema, table string }
	foreignTables := make(map[relationName][]string)
	for _, con := range s.Constraints {
		if con.Type == "foreign_key" {
			owner := relationName{con.Schema, con.TableName}
			foreignTables[owner] = append(foreignTables[owner], pgtools.Identifier(con.ForeignTableSchema, con.ForeignTableName))
		}
	}
	for _, data := range s.Data {
		table, ok := tables[data.SortKey()]
		if !ok {
			continue
		}
		data.dependencies = append(table.DependsOn(), foreignTables[relationName{table.Schema, table.Name}]...)
	}
}

// Sort orders each type of database objects into creation order. Does not
// perform a global ordering on the different types.
func (s *Schema) Sort() {
	s.Extensions = Sort(s.Extensions)
	s.Domains = Sort(s.Domains)
	s.CompoundTypes = Sort(s.CompoundTypes)
	s.Enums = Sort(s.Enums)
	s.Functions = Sort(s.Functions)
	s.Tables = Sort(s.Tables)
	s.Views = Sort(s.Views)
	s.Sequences = Sort(s.Sequences)
	s.Indexes = Sort(s.Indexes)
	s.Constraints = Sort(s.Constraints)
	s.Triggers = Sort(s.Triggers)
	s.Data = Sort(s.Data)
}

func (s *Schema) loadObjects(db *sql.DB) error {
	var err error
	if s.Extensions, err = LoadExtensions(s.DumpConfig, db); err != nil {
		return fmt.Errorf("extensions: %w", err)
	}
	if s.Domains, err = LoadDomains(s.DumpConfig, db); err != nil {
		return fmt.Errorf("domains: %w", err)
	}
	if s.CompoundTypes, err = LoadCompoundTypes(s.DumpConfig, db); err != nil {
		return fmt.Errorf("types: %w", err)
	}
	if s.Enums, err = LoadEnums(s.DumpConfig, db); err != nil {
		return fmt.Errorf("enums: %w", err)
	}
	if s.Functions, err = LoadFunctions(s.DumpConfig, db); err != nil {
		return fmt.Errorf("functions: %w", err)
	}
	if s.Tables, err = LoadTables(s.DumpConfig, db); err != nil {
		return fmt.Errorf("tables: %w", err)
	}
	if s.Views, err = LoadViews(s.DumpConfig, db); err != nil {
		return fmt.Errorf("views: %w", err)
	}
	if s.Sequences, err = LoadSequences(s.DumpConfig, db); err != nil {
		return fmt.Errorf("sequences: %w", err)
	}
	if s.Indexes, err = LoadIndexes(s.DumpConfig, db); err != nil {
		return fmt.Errorf("indexes: %w", err)
	}
	if s.Constraints, err = LoadConstraints(s.DumpConfig, db); err != nil {
		return fmt.Errorf("constraints: %w", err)
	}
	if s.Triggers, err = LoadTriggers(s.DumpConfig, db); err != nil {
		return fmt.Errorf("triggers: %w", err)
	}
	// Meta
	if s.Dependencies, err = LoadDependencies(s.DumpConfig, db); err != nil {
		return fmt.Errorf("dependencies: %w", err)
	}
	if s.Data, err = resolveDataTargets(s.DumpConfig, db, s.Tables, s.Views); err != nil {
		return fmt.Errorf("data: %w", err)
	}
	return nil
}

// ObjectsByName returns a map of all the database objects represented as the
// DBObject interface. This representation allows assigning dependencies between
// them, printing them, and sorting them.
func (s *Schema) ObjectsByName() map[string]DBObject {
	count := 0
	count += len(s.Extensions)
	count += len(s.Domains)
	count += len(s.CompoundTypes)
	count += len(s.Enums)
	count += len(s.Functions)
	count += len(s.Tables)
	count += len(s.Views)
	count += len(s.Sequences)
	count += len(s.Indexes)
	count += len(s.Constraints)
	count += len(s.Triggers)
	objects := make([]DBObject, 0, count)

	for _, obj := range s.Extensions {
		objects = append(objects, obj)
	}
	for _, obj := range s.Domains {
		objects = append(objects, obj)
	}
	for _, obj := range s.CompoundTypes {
		objects = append(objects, obj)
	}
	for _, obj := range s.Enums {
		objects = append(objects, obj)
	}
	for _, obj := range s.Functions {
		objects = append(objects, obj)
	}
	for _, obj := range s.Tables {
		objects = append(objects, obj)
	}
	for _, obj := range s.Views {
		objects = append(objects, obj)
	}
	for _, obj := range s.Sequences {
		objects = append(objects, obj)
	}
	for _, obj := range s.Indexes {
		objects = append(objects, obj)
	}
	for _, obj := range s.Constraints {
		objects = append(objects, obj)
	}
	for _, obj := range s.Triggers {
		objects = append(objects, obj)
	}

	return asMap(objects)
}

// String returns the contents of schema file that can be applied with `psql` to
// create a database with the same schema as the one that is parsed. Objects are
// grouped when possible, and ordered such that when an object is created all of
// its dependencies are guaranteed to exist.
//
// This schema file is
//
//   - usable: can `psql $NEW -f schema.sql` to create a new database with the
//     same schema.
//   - diffable: if there are migrations in different PRs/branches that will
//     conflict with each other, diffing the generated schema.sql files from each
//     branch should result in a merge conflict that cannot be automatically
//     resolved.
//   - roundtrippable: dumping `pgmigrate dump --database $NEW > schema.sql`
//     will result in 0 changes.
//   - customizable: you can include tables to dump values from (for enum
//     tables) and you can explicitly add dependencies between objects that will
//     be respected during the dump, to work around faulty dependency detection.
func (s *Schema) String() string {
	out := strings.Builder{}
	for _, header := range s.DumpConfig.Header {
		out.WriteString(header)
		out.WriteString("\n\n")
	}

	// These objects are always emitted first, and are not re-ordered to allow
	// dependencies. This means that, for instance, a Domain cannot depend on a
	// custom Function.
	//
	// - Extensions
	// - Schemas
	// - Domains
	// - Enums
	// - CompoundTypes
	// - Functions
	//
	// The upside is that all the other types of objects don't need to
	// explicitly say they depend on these.
	for _, obj := range s.Extensions {
		out.WriteString(obj.String())
		out.WriteString("\n\n")
	}
	for _, schemaName := range s.DumpConfig.SchemaNames {
		out.WriteString(schemaDefinition(schemaName))
		out.WriteString("\n\n")
	}
	for _, obj := range s.Domains {
		out.WriteString(obj.String())
		out.WriteString("\n\n")
	}
	for _, obj := range s.Enums {
		out.WriteString(obj.String())
		out.WriteString("\n\n")
	}
	for _, obj := range s.CompoundTypes {
		out.WriteString(obj.String())
		out.WriteString("\n\n")
	}
	for _, obj := range s.Functions {
		if obj.Kind == "agg" {
			continue
		}
		out.WriteString(obj.String())
		out.WriteString("\n\n")
	}

	// These objects are allowed to depend on each other, and are re-ordered
	// to allow those dependencies.
	//
	// - Sequences
	// - Tables
	// - Views
	// - Indexes
	// - Constraints
	// - Triggers
	// - Aggregates (after the functions that implement them)
	//
	var sortable []DBObject
	for _, obj := range s.Functions {
		if obj.Kind == "agg" {
			sortable = append(sortable, obj)
		}
	}
	for _, obj := range s.Sequences {
		obj := obj
		sortable = append(sortable, obj)
	}
	for _, obj := range s.Tables {
		obj := obj
		sortable = append(sortable, obj)
	}
	for _, obj := range s.Views {
		obj := obj
		sortable = append(sortable, obj)
	}
	for _, obj := range s.Indexes {
		obj := obj
		sortable = append(sortable, obj)
	}
	for _, obj := range s.Constraints {
		obj := obj
		sortable = append(sortable, obj)
	}
	for _, obj := range s.Triggers {
		obj := obj
		sortable = append(sortable, obj)
	}
	sortable = Sort(sortable)
	for _, obj := range sortable {
		out.WriteString(obj.String())
		out.WriteString("\n\n")
	}

	// Add any data-inserting statements after all other database objects have
	// been created.
	for _, obj := range s.Data {
		if obj.writeSQL(&out) {
			out.WriteString("\n\n")
		}
	}

	for _, footer := range s.DumpConfig.Footer {
		out.WriteString(footer)
		out.WriteString("\n\n")
	}

	return strings.TrimSpace(out.String())
}

func schemaDefinition(schemaName string) string {
	return fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s;", pgtools.Identifier(schemaName))
}

type namedDBObject struct {
	schema string
	name   string
	key    string
	obj    DBObject
}

func (s *Schema) namedObjects() []namedDBObject {
	objects := make(
		[]namedDBObject, 0,
		len(s.Extensions)+len(s.Domains)+len(s.CompoundTypes)+len(s.Enums)+
			len(s.Functions)+len(s.Tables)+len(s.Views)+len(s.Sequences)+
			len(s.Indexes)+len(s.Constraints)+len(s.Triggers),
	)
	for _, obj := range s.Extensions {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Domains {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.CompoundTypes {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Enums {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Functions {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Tables {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Views {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Sequences {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Indexes {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Constraints {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	for _, obj := range s.Triggers {
		objects = append(objects, namedDBObject{schema: obj.Schema, name: obj.Name, key: obj.SortKey(), obj: obj})
	}
	return objects
}

func (s *Schema) applyConfigDependencies() {
	if len(s.DumpConfig.Dependencies) == 0 {
		return
	}
	objects := s.namedObjects()
	for targetPattern, depPatterns := range s.DumpConfig.Dependencies {
		targetPattern = strings.TrimSpace(targetPattern)
		if targetPattern == "" {
			continue
		}
		for _, target := range objects {
			if targetPattern != target.key && !matchIdentifierGlob(targetPattern, target.schema, target.name) {
				continue
			}
			for _, depPattern := range depPatterns {
				depPattern = strings.TrimSpace(depPattern)
				if depPattern == "" {
					continue
				}
				matched := false
				for _, depObj := range objects {
					if depObj.key == target.key {
						continue
					}
					if depPattern == depObj.key || matchIdentifierGlob(depPattern, depObj.schema, depObj.name) {
						target.obj.AddDependency(depObj.key)
						matched = true
					}
				}
				if !matched && !strings.ContainsRune(depPattern, '*') {
					target.obj.AddDependency(depPattern)
				}
			}
		}
	}
}
