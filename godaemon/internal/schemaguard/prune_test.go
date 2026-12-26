package schemaguard

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func touchAt(t *testing.T, path string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func remaining(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestPruneKeepsTheNewestMigrationBackupsAndNeverTouchesOtherFiles(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "agents-manager.sqlite3")
	t0 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for i, name := range []string{
		"agents-manager.sqlite3.v123.bak",
		"agents-manager.sqlite3.v124.bak",
		"agents-manager.sqlite3.v124.20261213T010203Z.bak",
		"agents-manager.sqlite3.v125.bak",
	} {
		touchAt(t, filepath.Join(dir, name), t0.Add(time.Duration(i)*24*time.Hour))
	}
	others := []string{
		"agents-manager.sqlite3",
		"agents-manager.sqlite3-wal",
		"agents-manager.sqlite3.bak-20261216-060457",
		"agents-manager.sqlite3.failed-20261216-060457",
		"agents-manager.sqlite3.v120.bak.keep",
		"agents-manager.sqlite3.vX.bak",
		"agents-manager.sqlite3.v121.notastamp.bak",
		"other.sqlite3.v100.bak",
	}
	for _, name := range others {
		touchAt(t, filepath.Join(dir, name), t0.Add(-time.Hour))
	}
	if err := os.Symlink(filepath.Join(dir, "agents-manager.sqlite3"), filepath.Join(dir, "agents-manager.sqlite3.v99.bak")); err != nil {
		t.Fatal(err)
	}
	removed, err := PruneMigrationBackups(db, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "agents-manager.sqlite3.v124.bak"), filepath.Join(dir, "agents-manager.sqlite3.v123.bak")}
	if !slices.Equal(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
	left := remaining(t, dir)
	for _, name := range append(others, "agents-manager.sqlite3.v124.20261213T010203Z.bak", "agents-manager.sqlite3.v125.bak", "agents-manager.sqlite3.v99.bak") {
		if !slices.Contains(left, name) {
			t.Errorf("%s was removed", name)
		}
	}
	if again, err := PruneMigrationBackups(db, 0); err != nil || len(again) != 1 {
		t.Fatalf("keep is at least 1: removed %v, %v", again, err)
	}
}

func TestASuccessfulMigrationPrunesOlderBackupsAfterWritingAVerifiedOne(t *testing.T) {
	db, path := baseDB(t)
	old := time.Now().Add(-48 * time.Hour)
	for i, v := range []string{"121", "122", "123"} {
		touchAt(t, path+".v"+v+".bak", old.Add(time.Duration(i)*time.Hour))
	}
	res, err := migrateWith(context.Background(), db, path, fixtureVersion, []Migration{execStep(fixtureVersion+1, "CREATE TABLE mig_a(id TEXT)")})
	if err != nil {
		t.Fatal(err)
	}
	left := remaining(t, filepath.Dir(path))
	for _, name := range []string{filepath.Base(res.Backup), filepath.Base(path) + ".v123.bak", filepath.Base(path)} {
		if !slices.Contains(left, name) {
			t.Errorf("%s missing after migration: %v", name, left)
		}
	}
	for _, gone := range []string{".v121.bak", ".v122.bak"} {
		if slices.Contains(left, filepath.Base(path)+gone) {
			t.Errorf("%s not pruned", gone)
		}
	}
}

func TestAFailedMigrationKeepsEveryBackup(t *testing.T) {
	db, path := baseDB(t)
	old := time.Now().Add(-48 * time.Hour)
	touchAt(t, path+".v122.bak", old)
	touchAt(t, path+".v123.bak", old.Add(time.Hour))
	if _, err := migrateWith(context.Background(), db, path, fixtureVersion, []Migration{execStep(fixtureVersion+1, "NOT SQL")}); err == nil {
		t.Fatal("broken step should fail")
	}
	left := remaining(t, filepath.Dir(path))
	for _, name := range []string{".v122.bak", ".v123.bak"} {
		if !slices.Contains(left, filepath.Base(path)+name) {
			t.Errorf("%s removed after a failed migration", name)
		}
	}
}

func TestABackupThatFailsVerificationStopsTheMigration(t *testing.T) {
	db, path := baseDB(t)
	conn, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := verifyBackup(context.Background(), conn, path, fixtureVersion+1); err == nil {
		t.Fatal("a backup at the wrong user_version must not verify")
	}
	if err := verifyBackup(context.Background(), conn, path, fixtureVersion); err != nil {
		t.Fatalf("a good copy must verify: %v", err)
	}
}
