package schemaguard

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestMigrate130OnlyAddsTheQuotaSamples(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:129-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	runs, turns := snapshotRows(t, db, "runs"), snapshotRows(t, db, "turns")
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:130-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 129 || res.To != 130 || versionOf(t, db) != 130 || !strings.HasSuffix(res.Backup, ".v129.bak") {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	if !slices.Equal(snapshotRows(t, db, "runs"), runs) || !slices.Equal(snapshotRows(t, db, "turns"), turns) {
		t.Fatal("no existing row may change")
	}
	if got := queryPlan(t, db, "DELETE FROM quota_samples WHERE at < '2026'"); !strings.Contains(got, "idx_quota_samples_at") {
		t.Fatalf("plan %q", got)
	}
	again, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:130-BaseVersion])
	if err != nil || again.Backup != "" || again.From != 130 || again.To != 130 {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations); err != nil {
		t.Fatal(err)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}
