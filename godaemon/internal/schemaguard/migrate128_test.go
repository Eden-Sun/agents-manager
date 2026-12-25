package schemaguard

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
)

var queueReads128 = []struct{ query, want string }{
	{"SELECT id FROM turns WHERE conversation_id='c1' AND status='queued' ORDER BY CASE queue_class WHEN 'user' THEN 0 WHEN 'relay' THEN 1 ELSE 2 END, created_at, id LIMIT 1", "SEARCH turns USING INDEX turns_queued_lane (conversation_id=?)"},
	{"SELECT id, awaits_start, COUNT(*) OVER () FROM turns WHERE conversation_id='c1' AND status='queued' AND queue_class='user' ORDER BY created_at, id LIMIT 1", "SEARCH turns USING INDEX turns_queued_lane (conversation_id=?)"},
}

func addQueued(db *sql.DB, id, class string) error {
	_, err := db.Exec("INSERT INTO turns(id, conversation_id, origin, status, queue_class, created_at) VALUES (?, 'c1', 'web', 'queued', ?, '2026-01-01T00:00:07Z')", id, class)
	return err
}

func TestMigrate128LetsSeveralUserTurnsQueueAndKeepsOneForTheOtherLanes(t *testing.T) {
	db, path := baseDB(t)
	seedV124Rows(t, db)
	if _, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:127-BaseVersion]); err != nil {
		t.Fatal(err)
	}
	if err := addQueued(db, "early", "user"); err == nil {
		t.Fatal("127 still allows one queued user turn only")
	}
	before := snapshotRows(t, db, "turns")
	res, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:128-BaseVersion])
	if err != nil {
		t.Fatal(err)
	}
	if res.From != 127 || res.To != 128 || versionOf(t, db) != 128 || !strings.HasSuffix(res.Backup, ".v127.bak") {
		t.Fatalf("res %+v version %d", res, versionOf(t, db))
	}
	if after := snapshotRows(t, db, "turns"); !slices.Equal(after, before) {
		t.Fatalf("no row may change\nbefore %q\nafter %q", before, after)
	}
	for _, r := range queueReads128 {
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
	again, err := migrateWith(context.Background(), db, path, BaseVersion, Migrations[:128-BaseVersion])
	if err != nil || again.Backup != "" || again.From != 128 || again.To != 128 || !slices.Equal(snapshotRows(t, db, "turns"), full) {
		t.Fatalf("second run must be a no-op: %+v %v", again, err)
	}
	if err := Check(context.Background(), db); err != nil {
		t.Fatal(err)
	}
}
