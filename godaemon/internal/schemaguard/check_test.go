package schemaguard

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCheckAcceptsFreshDB(t *testing.T) {
	if err := Check(context.Background(), freshDB(t)); err != nil {
		t.Fatalf("fresh DB must pass: %v", err)
	}
}

func TestCheckRefusesOtherVersion(t *testing.T) {
	db := freshDB(t)
	if _, err := db.Exec("PRAGMA user_version = " + strconv.FormatInt(PinnedVersion+1, 10)); err != nil {
		t.Fatal(err)
	}
	err := Check(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "版本") {
		t.Fatalf("newer DB must be refused, got %v", err)
	}
}

func TestCheckRefusesDriftAndPrintsIt(t *testing.T) {
	db := openFile(t, filepath.Join(t.TempDir(), "drift.sqlite3"))
	if _, err := db.Exec(freshSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = " + strconv.FormatInt(PinnedVersion, 10)); err != nil {
		t.Fatal(err)
	}
	var index string
	if err := db.QueryRow("SELECT name FROM sqlite_master WHERE type='index' AND sql IS NOT NULL LIMIT 1").Scan(&index); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP INDEX " + index); err != nil {
		t.Fatal(err)
	}
	err := Check(context.Background(), db)
	if err == nil || !strings.Contains(err.Error(), "schema drift") || !strings.Contains(err.Error(), index) {
		t.Fatalf("drift must be refused with a diff naming %s, got %v", index, err)
	}
}
