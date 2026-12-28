package schemaguard

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
)

func assertFreshSchemaPin(t *testing.T, db *sql.DB, want Pin) {
	t.Helper()
	have, err := ReadObjects(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("schema %d raw DDL fingerprint %s", versionOf(t, db), Fingerprint(have))
	for i, obj := range have {
		if obj.Name == "messages" && want.Version >= 120 {
			have[i].SQL = strings.Replace(obj.SQL, ",relay_auth TEXT,reply_quote_json TEXT)", ",reply_quote_json TEXT,relay_auth TEXT)", 1)
		}
		if obj.Name == "bots" && want.Version >= 125 {
			have[i].SQL = strings.Replace(obj.SQL, `CREATE TABLE "bots"(`, "CREATE TABLE bots(", 1)
		}
		if obj.Name == "runs" && want.Version >= 123 {
			const appended = ",runtime_role_policy TEXT,daemon_url_injected INTEGER NOT NULL DEFAULT 0,policy_rev TEXT,cli_version TEXT,agy_send_now INTEGER"
			const fresh = ",agy_send_now INTEGER,runtime_role_policy TEXT,daemon_url_injected INTEGER NOT NULL DEFAULT 0,policy_rev TEXT,cli_version TEXT"
			have[i].SQL = strings.Replace(obj.SQL, appended, fresh, 1)
		}
	}
	if got := Fingerprint(have); got != want.Fingerprint || versionOf(t, db) != want.Version {
		t.Errorf("schema %d fingerprint %s, want %+v", versionOf(t, db), got, want)
	}
}

func TestMigrateFromV033(t *testing.T) {
	db, path := baseDB(t)
	ctx := context.Background()
	_, err := db.Exec(`
INSERT INTO projects(id,path,label,created_at) VALUES ('p','/p','project','t');
INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES
 ('a','p','A','agy','ta','t'), ('b','p','B','codex','tb','t');
INSERT INTO runs(id,bot_id,state,started_at,cli_version,runtime_role_policy,daemon_url_injected,policy_rev) VALUES
 ('r1','a','running','t1','1.5.25','one',1,'rev1'),('r2','b','stopped','t2','0.1','two',0,'rev2');`)
	if err != nil {
		t.Fatal(err)
	}
	bots := snapshotRows(t, db, "bots")
	runs := snapshotRows(t, db, "runs")
	res, err := Migrate(ctx, db, path)
	if err != nil || res.From != 122 || res.To != PinnedVersion || res.Backup != path+".v122.bak" {
		t.Fatalf("upgrade from v0.3.3: %+v %v", res, err)
	}
	backup := openFile(t, "file:"+res.Backup+"?mode=ro")
	assertFreshSchemaPin(t, backup, Pin{122, "36796fca992a8709"})
	if !slices.Equal(snapshotRows(t, backup, "bots"), bots) || !slices.Equal(snapshotRows(t, backup, "runs"), runs) {
		t.Fatal("backup does not contain the original rows")
	}
	if err := Check(ctx, db); err != nil {
		t.Fatal(err)
	}
	assertFreshSchemaPin(t, db, Pin{PinnedVersion, PinnedFingerprint})
	for i := range runs {
		runs[i] += "|<nil>:<nil>|<nil>:<nil>|<nil>:<nil>"
	}
	if !slices.Equal(snapshotRows(t, db, "bots"), bots) || !slices.Equal(snapshotRows(t, db, "runs"), runs) {
		t.Fatal("bot or run changed across upgrade")
	}
	if _, err := db.Exec("INSERT INTO bots(id,project_id,name,kind,hook_token,created_at) VALUES ('m','p','M','muse','tm','t')"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationsMatchFreshSchemaPins(t *testing.T) {
	db, _ := baseDB(t)
	for _, pin := range History()[fixtureVersion-BaseVersion:] {
		if _, err := migrateWith(context.Background(), db, "", BaseVersion, Migrations[:pin.Version-BaseVersion]); err != nil {
			t.Fatal(err)
		}
		assertFreshSchemaPin(t, db, pin)
	}
}

func TestMigrateRefuses117(t *testing.T) {
	db, path := baseDB(t)
	if _, err := db.Exec("PRAGMA user_version = 117"); err != nil {
		t.Fatal(err)
	}
	res, err := Migrate(context.Background(), db, path)
	if !errors.Is(err, ErrTooOld) || versionOf(t, db) != 117 || res.Backup != "" || !strings.Contains(err.Error(), "從 118 往上升") || !strings.Contains(err.Error(), "v0.3.3 升到 122") {
		t.Fatalf("expected refusal without migration: %+v %v", res, err)
	}
}

func TestMigrate123PreservesExistingColumn(t *testing.T) {
	db, path := baseDB(t)
	if _, err := db.Exec("ALTER TABLE runs ADD COLUMN agy_send_now INTEGER"); err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(context.Background(), db, path); err != nil {
		t.Fatal(err)
	}
}

func TestMigrate124RustChecks(t *testing.T) {
	const wider = "CHECK (kind IN ('claude','codex','grok','agy','muse','claude-api','openai-api'))"
	for _, check := range []string{
		"CHECK (kind IN ('claude','codex','grok'))",
		"CHECK (kind IN ('claude','codex','grok','agy'))",
		"CHECK (kind IN ('claude','codex','grok','agy','claude-api'))",
		"CHECK (kind IN ('claude','codex','grok','agy','claude-api','openai-api'))",
		wider, "",
	} {
		t.Run(check, func(t *testing.T) {
			db := openFile(t, ":memory:")
			if _, err := db.Exec("CREATE TABLE bots(kind TEXT " + check + "); PRAGMA user_version = 123"); err != nil {
				t.Fatal(err)
			}
			if _, err := migrateWith(context.Background(), db, "", BaseVersion, Migrations[:124-BaseVersion]); err != nil {
				t.Fatal(err)
			}
			var version, writable int
			if err := db.QueryRow("SELECT schema_version,writable_schema FROM pragma_schema_version,pragma_writable_schema").Scan(&version, &writable); err != nil {
				t.Fatal(err)
			}
			want := 2
			if check == wider || check == "" {
				want = 1
			}
			if writable != 0 || version != want {
				t.Fatalf("writable_schema=%d schema_version=%d want 0, %d", writable, version, want)
			}
			if _, err := db.Exec("INSERT INTO bots VALUES ('muse'), ('openai-api')"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO bots VALUES ('bogus')"); check != "" && err == nil {
				t.Fatal("lost the kind constraint")
			}
		})
	}
}

func TestMigrate124RefusesUnknownCheckAfter123(t *testing.T) {
	db, path := baseDB(t)
	if _, err := db.Exec("DROP TABLE bots; CREATE TABLE bots(id TEXT PRIMARY KEY,kind TEXT CHECK(kind IN ('custom')))"); err != nil {
		t.Fatal(err)
	}
	res, err := Migrate(context.Background(), db, path)
	if err == nil || !strings.Contains(err.Error(), "kind CHECK") || res.To != 123 || versionOf(t, db) != 123 {
		t.Fatalf("expected refusal at 124: %+v %v", res, err)
	}
	if _, err := db.Exec("SELECT agy_send_now FROM runs"); err != nil {
		t.Fatal(err)
	}
	if versionOf(t, openFile(t, "file:"+res.Backup+"?mode=ro")) != 122 {
		t.Fatal("lost backup at 122")
	}
}

func TestMigrate124RollbackRestoresKindCheck(t *testing.T) {
	db, path := baseDB(t)
	boom := errors.New("after widening")
	steps := slices.Clone(Migrations[:124-BaseVersion])
	steps[len(steps)-1].Up = func(ctx context.Context, tx *sql.Tx) error {
		if err := migrate124BotsKind(ctx, tx); err != nil {
			return err
		}
		return boom
	}
	res, err := migrateWith(context.Background(), db, path, BaseVersion, steps)
	if !errors.Is(err, boom) || res.To != 123 {
		t.Fatalf("expected rollback to 123: %+v %v", res, err)
	}
	assertFreshSchemaPin(t, db, Pin{123, "f99c843d890fa4fa"})
	assertFreshSchemaPin(t, openFile(t, "file:"+res.Backup+"?mode=ro"), Pin{122, "36796fca992a8709"})
	if _, err := Migrate(context.Background(), db, path); err != nil {
		t.Fatal(err)
	}
	assertFreshSchemaPin(t, db, Pin{PinnedVersion, PinnedFingerprint})
}
