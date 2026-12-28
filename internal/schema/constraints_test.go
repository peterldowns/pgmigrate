package schema_test

import (
	"database/sql"
	"testing"

	"github.com/peterldowns/pgmigrate/internal/schema"
	"github.com/peterldowns/pgmigrate/internal/testy/check"
)

func TestLoadConstraintsSucceedsWithEmptyDB(t *testing.T) {
	t.Parallel()
	dbtest(t, "", func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		check.True(t, constraints != nil)
		check.Equal(t, 0, len(constraints))
		return nil
	})
}

func TestLoadConstraintsReadsImplicitConstraints(t *testing.T) {
	t.Parallel()
	dbtest(t, query(`--sql
CREATE TABLE cats (
	id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name TEXT NOT NULL CHECK (name != 'garbage')
);

INSERT INTO cats (name)
VALUES ('daisy'), ('sunny');
	`), func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		byName := asMap(constraints)
		if namecheck, ok := byName["public.cats.cats_name_check"]; check.True(t, ok) {
			check.Equal(t, "cats", namecheck.TableName)
			check.Equal(t, "", namecheck.Index)
			check.Equal(t, []string{"public.cats"}, namecheck.DependsOn())
			check.Equal(t, query(`--sql
ALTER TABLE public.cats
ADD CONSTRAINT cats_name_check
CHECK ((name <> 'garbage'::text));
				`),
				namecheck.String(),
			)
		}
		if pkey, ok := byName["public.cats.cats_pkey"]; check.True(t, ok) {
			check.Equal(t, "primary_key", pkey.Type)
			check.Equal(t, "cats", pkey.TableName)
			check.Equal(t, "cats_pkey", pkey.Index)
			check.Equal(t, []string{"public.cats"}, pkey.DependsOn())
			check.Equal(t, query(`--sql
ALTER TABLE public.cats
ADD CONSTRAINT cats_pkey
PRIMARY KEY (id);
				`),
				pkey.String(),
			)
		}
		return nil
	})
}

func TestLoadConstraintsIgnoresNotNull(t *testing.T) {
	t.Parallel()
	dbtest(t, query(`--sql
CREATE TABLE foo (
	name TEXT NOT NULL
);
	`), func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		check.Equal(t, 0, len(constraints))
		return nil
	})
}

func TestLoadConstraintsReadsExplicitConstraints(t *testing.T) {
	t.Parallel()
	dbtest(t, query(`--sql
CREATE TABLE foo (
	name TEXT NOT NULL
);

ALTER TABLE foo ADD CONSTRAINT no_bobs CHECK (name != 'bob');
	`), func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		byName := asMap(constraints)
		if nobobs, ok := byName["public.foo.no_bobs"]; check.True(t, ok) {
			check.Equal(t, "check", nobobs.Type)
			check.Equal(t, "", nobobs.Index)
			check.Equal(t, query(`--sql
ALTER TABLE public.foo
ADD CONSTRAINT no_bobs
CHECK ((name <> 'bob'::text));
			`), nobobs.String())
		}
		return nil
	})
}

func TestLoadConstraintsReadsForeignKeys(t *testing.T) {
	t.Parallel()
	dbtest(t, query(`--sql
CREATE TABLE foo (
	id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY
);
CREATE TABLE bar (
	id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	foo_id BIGINT REFERENCES foo (id),
	another_foo_id BIGINT UNIQUE
);

ALTER TABLE bar
ADD CONSTRAINT bar_fkey_another_foo_id
FOREIGN KEY (another_foo_id) REFERENCES foo (id) NOT VALID;
	`), func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		byName := asMap(constraints)

		con, ok := byName["public.bar.bar_foo_id_fkey"]
		if check.True(t, ok) {
			check.Equal(t, "foreign_key", con.Type)
			check.Equal(t, "public", con.Schema)
			check.Equal(t, "bar", con.TableName)
			check.Equal(t, []string{"foo_id"}, con.LocalColumns)
			check.Equal(t, "public", con.ForeignTableSchema)
			check.Equal(t, "foo", con.ForeignTableName)
			check.Equal(t, []string{"id"}, con.ForeignColumns)
			check.Equal(t, "", con.Index)
			check.Equal(t, []string{"public.bar", "public.foo"}, con.DependsOn())
		}

		con, ok = byName["public.bar.bar_fkey_another_foo_id"]
		if check.True(t, ok) {
			check.Equal(t, "foreign_key", con.Type)
			check.Equal(t, "public", con.Schema)
			check.Equal(t, "bar", con.TableName)
			check.Equal(t, []string{"another_foo_id"}, con.LocalColumns)
			check.Equal(t, "public", con.ForeignTableSchema)
			check.Equal(t, "foo", con.ForeignTableName)
			check.Equal(t, []string{"id"}, con.ForeignColumns)
			check.Equal(t, "", con.Index)
			check.Equal(t, []string{"public.bar", "public.foo"}, con.DependsOn())
		}

		con, ok = byName["public.bar.bar_another_foo_id_key"]
		if check.True(t, ok) {
			check.Equal(t, "unique", con.Type)
			check.Equal(t, "public", con.Schema)
			check.Equal(t, "bar", con.TableName)
			check.Equal(t, []string{"another_foo_id"}, con.LocalColumns)
			check.Equal(t, "bar_another_foo_id_key", con.Index)
			check.Equal(t, "", con.ForeignTableSchema)
			check.Equal(t, "", con.ForeignTableName)
			check.Equal(t, nil, con.ForeignColumns)
			check.Equal(t, []string{"public.bar"}, con.DependsOn())
		}
		return nil
	})
}

func TestLoadConstraintsSharedNamesAcrossOwners(t *testing.T) {
	t.Parallel()
	definition := query(`--sql
CREATE TABLE parents (
	id BIGINT PRIMARY KEY
);

CREATE TABLE orders_a (
	id BIGINT PRIMARY KEY,
	parent_id BIGINT NOT NULL,
	amount INTEGER NOT NULL,
	CONSTRAINT positive_amount CHECK (amount > 0),
	CONSTRAINT parent_fk FOREIGN KEY (parent_id) REFERENCES parents (id)
);

CREATE TABLE orders_b (
	id BIGINT PRIMARY KEY,
	parent_id BIGINT NOT NULL,
	amount INTEGER NOT NULL,
	CONSTRAINT positive_amount CHECK (amount > 10),
	CONSTRAINT parent_fk FOREIGN KEY (parent_id) REFERENCES parents (id)
);
	`)

	verify := func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		byKey := asMap(constraints)
		for _, tc := range []struct {
			key        string
			table      string
			conType    string
			foreignTbl string
		}{
			{"public.orders_a.positive_amount", "orders_a", "check", ""},
			{"public.orders_b.positive_amount", "orders_b", "check", ""},
			{"public.orders_a.parent_fk", "orders_a", "foreign_key", "parents"},
			{"public.orders_b.parent_fk", "orders_b", "foreign_key", "parents"},
		} {
			con, ok := byKey[tc.key]
			if check.True(t, ok) {
				check.Equal(t, tc.table, con.TableName)
				check.Equal(t, tc.conType, con.Type)
				check.Equal(t, "", con.Index)
				check.Equal(t, tc.foreignTbl, con.ForeignTableName)
			}
		}
		return nil
	}

	dbtest(t, definition, verify)
	checkDumpRestore(t, definition, func(db *sql.DB) error {
		if err := verify(db); err != nil {
			return err
		}
		if _, err := db.Exec(`INSERT INTO parents (id) VALUES (1)`); err != nil {
			return err
		}
		// Verify each owner kept its own CHECK definition and FK constraint.
		_, err := db.Exec(`INSERT INTO orders_a (id, parent_id, amount) VALUES (1, 1, 5)`)
		check.Nil(t, err)
		_, err = db.Exec(`INSERT INTO orders_b (id, parent_id, amount) VALUES (1, 1, 5)`)
		check.NotEqual(t, nil, err)
		_, err = db.Exec(`INSERT INTO orders_a (id, parent_id, amount) VALUES (2, 999, 20)`)
		check.NotEqual(t, nil, err)
		_, err = db.Exec(`INSERT INTO orders_b (id, parent_id, amount) VALUES (2, 999, 20)`)
		check.NotEqual(t, nil, err)
		return nil
	})
}

func TestLoadConstraintsStandaloneIndexOverlapsCheckAndFK(t *testing.T) {
	t.Parallel()
	definition := query(`--sql
CREATE TABLE parents (
	id BIGINT PRIMARY KEY
);

CREATE TABLE items (
	id BIGINT PRIMARY KEY,
	parent_id BIGINT NOT NULL,
	amount INTEGER NOT NULL,
	CONSTRAINT shared_check_name CHECK (amount > 0),
	CONSTRAINT shared_fk_name FOREIGN KEY (parent_id) REFERENCES parents (id)
);

CREATE INDEX shared_check_name ON items (amount);
CREATE INDEX shared_fk_name ON items (parent_id);
	`)

	verify := func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		indexes, err := schema.LoadIndexes(config, db)
		if err != nil {
			return err
		}

		consByKey := asMap(constraints)
		idxByKey := asMap(indexes)

		if con, ok := consByKey["public.items.shared_check_name"]; check.True(t, ok) {
			check.Equal(t, "check", con.Type)
			check.Equal(t, "", con.Index)
		}
		if con, ok := consByKey["public.items.shared_fk_name"]; check.True(t, ok) {
			check.Equal(t, "foreign_key", con.Type)
			check.Equal(t, "", con.Index)
		}
		if idx, ok := idxByKey["public.shared_check_name"]; check.True(t, ok) {
			check.Equal(t, "items", idx.TableName)
			check.True(t, idx.OID > 0)
		}
		if idx, ok := idxByKey["public.shared_fk_name"]; check.True(t, ok) {
			check.Equal(t, "items", idx.TableName)
			check.True(t, idx.OID > 0)
		}
		return nil
	}

	dbtest(t, definition, verify)
	checkDumpRestore(t, definition, func(db *sql.DB) error {
		if err := verify(db); err != nil {
			return err
		}
		if _, err := db.Exec(`INSERT INTO parents (id) VALUES (1)`); err != nil {
			return err
		}
		// Verify the restored CHECK and FK constraints are actually enforced.
		_, err := db.Exec(`INSERT INTO items (id, parent_id, amount) VALUES (1, 1, 0)`)
		check.NotEqual(t, nil, err)
		_, err = db.Exec(`INSERT INTO items (id, parent_id, amount) VALUES (2, 999, 10)`)
		check.NotEqual(t, nil, err)
		_, err = db.Exec(`INSERT INTO items (id, parent_id, amount) VALUES (3, 1, 10)`)
		check.Nil(t, err)
		return nil
	})
}

func TestDumpAndRestoreExclusionConstraint(t *testing.T) {
	t.Parallel()
	definition := query(`--sql
CREATE TABLE reservations (
	id BIGINT PRIMARY KEY,
	active BOOLEAN NOT NULL DEFAULT true,
	during INT4RANGE NOT NULL,
	CONSTRAINT reservations_no_overlap EXCLUDE USING gist (during WITH &&) WHERE (active)
);
	`)

	checkDumpRestore(t, definition, func(db *sql.DB) error {
		config := schema.DumpConfig{SchemaNames: []string{"public"}}
		constraints, err := schema.LoadConstraints(config, db)
		if err != nil {
			return err
		}
		indexes, err := schema.LoadIndexes(config, db)
		if err != nil {
			return err
		}

		consByKey := asMap(constraints)
		con, ok := consByKey["public.reservations.reservations_no_overlap"]
		if check.True(t, ok) {
			check.Equal(t, "exclude", con.Type)
			check.Equal(t, "reservations_no_overlap", con.Index)
			foundIdx := false
			for _, idx := range indexes {
				if idx.Name == con.Index {
					foundIdx = true
					check.True(t, idx.IsExclusion)
				}
			}
			check.True(t, foundIdx)
		}

		// Verify the restored exclusion constraint is enforced with its WHERE predicate.
		if _, err := db.Exec(`INSERT INTO reservations (id, active, during) VALUES (1, true, '[1, 5)')`); err != nil {
			return err
		}
		_, err = db.Exec(`INSERT INTO reservations (id, active, during) VALUES (2, true, '[3, 7)')`)
		check.NotEqual(t, nil, err)
		_, err = db.Exec(`INSERT INTO reservations (id, active, during) VALUES (3, false, '[3, 7)')`)
		check.Nil(t, err)
		return nil
	})
}
