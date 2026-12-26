package schemaguard

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func openFile(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func freshDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openFile(t, filepath.Join(t.TempDir(), "fresh.sqlite3"))
	if _, err := db.Exec(freshSQL); err != nil {
		t.Fatalf("load fresh.sql: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = " + strconv.FormatInt(PinnedVersion, 10)); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestNormalizeSQLStripsCommentsAndSpacing(t *testing.T) {
	in := "CREATE  TABLE t (\n  a INTEGER, -- note\n  b TEXT\n)"
	if got, want := NormalizeSQL(in), "CREATE TABLE t(a INTEGER,b TEXT)"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestNormalizeSQLKeepsQuotedSpaces(t *testing.T) {
	if got, want := NormalizeSQL("SELECT 'a  ''b''  c'"), "SELECT 'a  ''b''  c'"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestConstraintDefsPicksConstraintClausesOnly(t *testing.T) {
	sql := NormalizeSQL("CREATE TABLE t(a INTEGER CHECK (a>0), b TEXT, UNIQUE (a, b), FOREIGN KEY (b) REFERENCES u(id), c TEXT DEFAULT 'x,y')")
	want := []string{"FOREIGN KEY(b)REFERENCES u(id)", "UNIQUE(a,b)", "a INTEGER CHECK(a>0)"}
	if got := ConstraintDefs(sql); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFingerprintIsStableFNV1a(t *testing.T) {
	if got := Fingerprint(nil); got != "cbf29ce484222325" {
		t.Fatalf("empty fingerprint = %s, want FNV-1a offset basis", got)
	}
}

func TestExpectedFingerprintMatchesPinned(t *testing.T) {
	objects, err := Expected()
	if err != nil {
		t.Fatal(err)
	}
	if got := Fingerprint(objects); got != PinnedFingerprint {
		t.Fatalf("fresh schema fingerprint = %s, pinned = %s (SCHEMA_VERSION %d)\n%s", got, PinnedFingerprint, PinnedVersion, Dump(objects))
	}
}

func TestFreshDBFingerprintMatchesPinned(t *testing.T) {
	db := freshDB(t)
	objects, err := ReadObjects(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if got := Fingerprint(objects); got != PinnedFingerprint {
		t.Fatalf("fingerprint = %s, pinned = %s", got, PinnedFingerprint)
	}
}

func TestDeliberateColumnChangeIsCaught(t *testing.T) {
	db := freshDB(t)
	ctx := context.Background()
	objects, err := ReadObjects(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	var target Object
	for _, o := range objects {
		if o.Kind == "table" && strings.Contains(o.SQL, " NOT NULL") {
			target = o
			break
		}
	}
	if target.Name == "" {
		t.Fatal("no table with NOT NULL column in fixture")
	}
	changed := strings.Replace(target.SQL, " NOT NULL", "", 1)
	if _, err := db.Exec("PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE " + target.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(changed); err != nil {
		t.Fatalf("recreate %s with altered column: %v", target.Name, err)
	}
	have, err := ReadObjects(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Expected()
	if err != nil {
		t.Fatal(err)
	}
	problems := Drift(want, have)
	if len(problems) == 0 {
		t.Fatal("altered column definition was not reported as drift")
	}
	if !strings.Contains(strings.Join(problems, "\n"), target.Name) {
		t.Fatalf("drift does not mention %s: %q", target.Name, problems)
	}
	if Fingerprint(have) == PinnedFingerprint {
		t.Fatal("altered schema still matches the pinned fingerprint")
	}
}

func TestMigrationPinsThroughVersion124AreFrozen(t *testing.T) {
	frozen := []Pin{{Version: 118, Fingerprint: "adbb72ff777a278e"}, {Version: 119, Fingerprint: "d99c2438b9dfe767"}, {Version: 120, Fingerprint: "f805ae37211356f8"},
		{Version: 121, Fingerprint: "d548c9808d7531ed"}, {Version: 122, Fingerprint: "36796fca992a8709"}, {Version: 123, Fingerprint: "f99c843d890fa4fa"}, {Version: 124, Fingerprint: "9521558589b200d2"}}
	if got := History(); len(got) < len(frozen) || !reflect.DeepEqual(got[:len(frozen)], frozen) {
		t.Fatalf("migration pins %v must start with %v", got, frozen)
	}
}

func TestPinnedMatchesHistory(t *testing.T) {
	pins := History()
	for i := 1; i < len(pins); i++ {
		if pins[i].Version != pins[i-1].Version+1 {
			t.Fatalf("History 的版本號要逐一往上加：%d 後面接了 %d", pins[i-1].Version, pins[i].Version)
		}
	}
	last := pins[len(pins)-1]
	if last.Version != PinnedVersion || last.Fingerprint != PinnedFingerprint {
		t.Fatalf("pinned_gen.go 過期：History 最後 = (%d, %s)，產生的 = (%d, %s)；請跑 go generate", last.Version, last.Fingerprint, PinnedVersion, PinnedFingerprint)
	}
}
