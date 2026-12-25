package schemaguard

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

var queueReads = []struct{ query, want string }{
	{"SELECT id FROM turns WHERE conversation_id='c1' AND status='queued' ORDER BY CASE queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, created_at, id LIMIT 1", "SEARCH turns USING INDEX turns_queued_lane (conversation_id=?)"},
	{"SELECT id, awaits_start, COUNT(*) OVER () FROM turns WHERE conversation_id='c1' AND status='queued' AND queue_class='user' ORDER BY created_at, id LIMIT 1", "SEARCH turns USING INDEX turns_queued_lane (conversation_id=?)"},
}

func addQueued(db *sql.DB, id, class string) error {
	_, err := db.Exec("INSERT INTO turns(id, conversation_id, origin, status, queue_class, created_at) VALUES (?, 'c1', 'web', 'queued', ?, '2026-01-01T00:00:07Z')", id, class)
	return err
}

func TestThreeQueuedMigrationLetsSeveralUserTurnsQueueAndKeepsOneForTheOtherLanes(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:threeQueuedVersion-1-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	if err := addQueued(db, "early", "user"); err == nil {
		t.Fatal("the version before still allows one queued user turn only")
	}
	before, runs := snapshotRows(t, db, "turns"), snapshotRows(t, db, "runs")
	for i := range runs {
		runs[i] += "|<nil>:<nil>"
	}
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:threeQueuedVersion-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.From != threeQueuedVersion-1 || res.To != threeQueuedVersion || versionOf(t, db) != threeQueuedVersion || !strings.HasSuffix(res.Backup, fmt.Sprintf(".v%d.bak", threeQueuedVersion-1)) {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	if after := snapshotRows(t, db, "turns"); !slices.Equal(after, before) {
		t.Fatalf("no row may change\nbefore %q\nafter %q", before, after)
	}
	if after := snapshotRows(t, db, "runs"); !slices.Equal(after, runs) {
		t.Fatalf("a run from before has no up_at\nwant %q\ngot %q", runs, after)
	}
	for _, r := range queueReads {
		if got := queryPlan(t, db, r.query); !strings.Contains(got, r.want) {
			t.Fatalf("plan %q, want %q", got, r.want)
		}
	}
	for _, id := range []string{"u2", "u3"} {
		if err := addQueued(db, id, "user"); err != nil {
			t.Fatal(err)
		}
	}
	for _, class := range []string{"relay", "daemon"} {
		if err := addQueued(db, class+"1", class); err != nil {
			t.Fatal(err)
		}
		if err := addQueued(db, class+"2", class); err == nil {
			t.Fatalf("a second queued %s turn went in", class)
		}
	}
	full := snapshotRows(t, db, "turns")
	again, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:threeQueuedVersion-BaseVersion])
	if err != nil || again.Backup != "" || again.From != threeQueuedVersion || again.To != threeQueuedVersion || !slices.Equal(snapshotRows(t, db, "turns"), full) {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
	if _, err := Migrate(context.Background(), db, path); err != nil {
		t.Fatal(err)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}
