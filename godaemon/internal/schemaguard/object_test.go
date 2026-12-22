package schemaguard

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func perTableObjects(ctx context.Context, db *sql.DB) ([]Object, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT type, name, tbl_name, sql FROM sqlite_master
		  WHERE sql IS NOT NULL AND substr(name, 1, 7) != 'sqlite_'
		  ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	type raw struct{ kind, name, table, sql string }
	var found []raw
	for rows.Next() {
		var r raw
		if err := rows.Scan(&r.kind, &r.name, &r.table, &r.sql); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(found))
	for _, r := range found {
		var defs []ColDef
		if r.kind == "table" {
			defs, err = perTableColumns(ctx, db, r.name)
			if err != nil {
				return nil, err
			}
		}
		cols := make([]string, 0, len(defs))
		for _, c := range defs {
			cols = append(cols, c.Name)
		}
		out = append(out, Object{Kind: r.kind, Name: r.name, Table: r.table, SQL: NormalizeSQL(r.sql), Columns: cols, ColDefs: defs})
	}
	return out, nil
}

func perTableColumns(ctx context.Context, db *sql.DB, table string) ([]ColDef, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?) ORDER BY cid`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var defs []ColDef
	for rows.Next() {
		var c ColDef
		var typ sql.NullString
		if err := rows.Scan(&c.Name, &typ, &c.NotNull, &c.Default, &c.PK); err != nil {
			return nil, err
		}
		c.Type = typ.String
		defs = append(defs, c)
	}
	return defs, rows.Err()
}

func schemaDB(t *testing.T, statements ...string) *sql.DB {
	t.Helper()
	db := openFile(t, filepath.Join(t.TempDir(), "schema.sqlite3"))
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	return db
}

func sameAsPerTable(t *testing.T, db *sql.DB) []Object {
	t.Helper()
	ctx := context.Background()
	want, err := perTableObjects(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadObjects(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		for i := range max(len(got), len(want)) {
			if i >= len(got) || i >= len(want) || !reflect.DeepEqual(got[i], want[i]) {
				t.Fatalf("object %d differs (%d vs %d objects)\ngot  %#v\nwant %#v", i, len(got), len(want), got[min(i, len(got)-1)], want[min(i, len(want)-1)])
			}
		}
	}
	if Fingerprint(got) != Fingerprint(want) {
		t.Fatalf("fingerprint %s, per-table reader %s", Fingerprint(got), Fingerprint(want))
	}
	return got
}

func TestReadObjectsMatchesThePerTableReaderOnTheFreshSchema(t *testing.T) {
	sameAsPerTable(t, freshDB(t))
}

func TestReadObjectsMatchesThePerTableReaderOnAwkwardSchemas(t *testing.T) {
	db := schemaDB(t,
		`CREATE TABLE "odd name" ("col one" TEXT, "se""lect" INTEGER)`,
		`CREATE TABLE "it's" (a)`,
		`CREATE TABLE "x.y" (a INTEGER)`,
		`CREATE TABLE "semi;colon" (a)`,
		`CREATE TABLE "from" ("select" INT)`,
		`CREATE TABLE MixedCase (Aa INTEGER, bB TEXT)`,
		`CREATE TABLE mixedcase2 (aA INTEGER)`,
		`CREATE TABLE wr (k TEXT PRIMARY KEY, v BLOB) WITHOUT ROWID`,
		`CREATE TABLE gen (a INTEGER, b INTEGER GENERATED ALWAYS AS (a*2) VIRTUAL, c INTEGER GENERATED ALWAYS AS (a*3) STORED, d TEXT)`,
		`CREATE TABLE comp (x INTEGER, y TEXT, z, PRIMARY KEY (y, x))`,
		`CREATE TABLE defs (a TEXT DEFAULT NULL, b TEXT DEFAULT 'NULL', c TEXT DEFAULT 'a ''quoted'' value', d INTEGER DEFAULT (1+2), e TEXT DEFAULT "dq", f DEFAULT CURRENT_TIMESTAMP, g TEXT)`,
		`CREATE TABLE untyped (a, b)`,
		`CREATE TABLE seq (id INTEGER PRIMARY KEY AUTOINCREMENT)`,
		`CREATE VIRTUAL TABLE ft USING fts5(body)`,
		`CREATE VIEW seen AS SELECT * FROM MixedCase`,
		`CREATE TABLE gone (a)`,
		`CREATE VIEW broken AS SELECT a FROM gone`,
		`DROP TABLE gone`,
		`CREATE INDEX ix ON MixedCase (Aa) WHERE Aa > 0`,
		`CREATE UNIQUE INDEX "ix two" ON "odd name" ("col one")`,
		`CREATE TRIGGER tr AFTER INSERT ON MixedCase BEGIN SELECT 1; END`,
		`CREATE TEMP TABLE untyped (shadow INTEGER)`,
	)
	got := sameAsPerTable(t, db)
	for _, kind := range []string{"table", "view", "index", "trigger"} {
		if !slices.ContainsFunc(got, func(o Object) bool { return o.Kind == kind }) {
			t.Fatalf("fixture has no %s", kind)
		}
	}
}

func TestReadObjectsFailsLikeThePerTableReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "broken.sqlite3")
	setup := openFile(t, path)
	for _, s := range []string{
		`CREATE TABLE fine (a)`,
		`PRAGMA writable_schema = ON`,
		`INSERT INTO sqlite_master VALUES ('table', 'vt', 'vt', 0, 'CREATE VIRTUAL TABLE vt USING nosuchmodule(a)')`,
	} {
		if _, err := setup.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	setup.Close()
	garbage := filepath.Join(t.TempDir(), "garbage.sqlite3")
	if err := os.WriteFile(garbage, []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	closed := schemaDB(t, `CREATE TABLE fine (a)`)
	closed.Close()
	for name, db := range map[string]*sql.DB{"unknown module": openFile(t, path), "not a database": openFile(t, garbage), "closed": closed} {
		_, want := perTableObjects(context.Background(), db)
		got, err := ReadObjects(context.Background(), db)
		if want == nil || err == nil || err.Error() != want.Error() || got != nil {
			t.Errorf("%s: got %v (%d objects), per-table reader %v", name, err, len(got), want)
		}
	}
}

func TestDriftSeesEveryColumnAndTableChange(t *testing.T) {
	const base = `CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT NOT NULL DEFAULT 'x', b INTEGER)`
	const other = `CREATE TABLE u (a)`
	want := sameAsPerTable(t, schemaDB(t, base, other))
	cases := []struct {
		name     string
		schema   []string
		reported string
	}{
		{"missing column", []string{`CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT NOT NULL DEFAULT 'x')`, other}, "t.b"},
		{"extra column", []string{`CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT NOT NULL DEFAULT 'x', b INTEGER, c TEXT)`, other}, ""},
		{"changed type", []string{`CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT NOT NULL DEFAULT 'x', b TEXT)`, other}, "欄位 b"},
		{"changed default", []string{`CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT NOT NULL DEFAULT 'y', b INTEGER)`, other}, "欄位 a"},
		{"changed notnull", []string{`CREATE TABLE t (id INTEGER PRIMARY KEY, a TEXT DEFAULT 'x', b INTEGER)`, other}, "欄位 a"},
		{"changed pk", []string{`CREATE TABLE t (id INTEGER, a TEXT NOT NULL DEFAULT 'x', b INTEGER)`, other}, "欄位 id"},
		{"missing table", []string{base}, "table u"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			have := sameAsPerTable(t, schemaDB(t, c.schema...))
			if Fingerprint(have) == Fingerprint(want) {
				t.Fatal("fingerprint did not change")
			}
			problems := strings.Join(Drift(want, have), "\n")
			if c.reported == "" {
				if problems != "" {
					t.Fatalf("Drift tolerates extra columns: %s", problems)
				}
				return
			}
			if !strings.Contains(problems, c.reported) {
				t.Fatalf("drift must name %q: %q", c.reported, problems)
			}
		})
	}
}
