package agyimages

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/testdb"
)

const seed = `
INSERT INTO projects (id, path, label, created_at) VALUES ('p1', '/p', 'p', '2026-11-26T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b1', 'p1', 'b1', 'agy', 't', '2026-11-26T00:00:00.000Z');
INSERT INTO bots (id, project_id, name, kind, hook_token, created_at) VALUES ('b2', 'p1', 'b2', 'agy', 't', '2026-11-26T00:00:00.000Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c-b1', 'b1', '2026-11-26T00:00:00.000Z');
INSERT INTO conversations (id, bot_id, created_at) VALUES ('c-b2', 'b2', '2026-11-26T00:00:00.000Z');
`

func store(t *testing.T, extra string) *sql.DB {
	t.Helper()
	dir, _ := testdb.Fresh(t, seed+extra)
	rw, err := db.OpenRW(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rw.Close() })
	return rw
}

func turnSQL(id, status string) string {
	return fmt.Sprintf("INSERT INTO turns (id, conversation_id, origin, status, delivery, created_at) VALUES ('%s', 'c-b1', 'web', '%s', 'ok', '2026-11-26T01:00:00.000Z');\n", id, status)
}

func addImage(t *testing.T, d *sql.DB, bot, sha string, size int64, created, local string) {
	t.Helper()
	att := "att-" + sha
	if local == "" {
		local = "/nonexistent/" + sha + ".png"
	}
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `INSERT INTO attachments (id, bot_id, name, mime, size, local_path, agent_path, host, state, created_at) VALUES (?, ?, 'x.png', 'image/png', ?, ?, '/a', 'local', 'ready', ?)`, att, bot, size, local, created); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO agy_images (bot_id, sha256, attachment_id, turn_id, size, created_at) VALUES (?, ?, ?, NULL, ?, ?)`, bot, sha, att, size, created); err != nil {
		t.Fatal(err)
	}
}

func turnIDs(ms []Mark) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.TurnID)
	}
	return out
}

func shas(ss []Stored) []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.SHA256)
	}
	return out
}

func markRow(t *testing.T, d *sql.DB, turn string) (state string, attempts int64, next, before sql.NullString) {
	t.Helper()
	if err := d.QueryRow("SELECT state, attempts, next_at, before_json FROM agy_image_marks WHERE turn_id = ?", turn).Scan(&state, &attempts, &next, &before); err != nil {
		t.Fatal(err)
	}
	return
}

func TestMarksWaitForAFinishedTurnAndBackOffWhenDeferred(t *testing.T) {
	d := store(t, turnSQL("t-run", "in_flight")+turnSQL("t-queued", "queued")+turnSQL("t-done", "completed")+turnSQL("t-done-2", "completed"))
	ctx := context.Background()
	sid := "s1"
	before := Snapshot{"old.png": {}}
	at := "2026-11-26T01:00:00.000Z"
	for _, tid := range []string{"t-run", "t-queued"} {
		if err := MarkOpen(ctx, d, tid, "b1", "local", "c1", &sid, before, true, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := MarkOpen(ctx, d, "t-done", "b1", "local", "c1", &sid, nil, false, at); err != nil {
		t.Fatal(err)
	}
	due, err := DueMarks(ctx, d, "2026-11-26T02:00:00.000Z", 10)
	if err != nil || !reflect.DeepEqual(turnIDs(due), []string{"t-done"}) {
		t.Fatalf("due = %v %v", turnIDs(due), err)
	}
	if due[0].HasBefore || due[0].Before != nil || due[0].SessionID == nil || *due[0].SessionID != "s1" {
		t.Fatalf("mark = %+v", due[0])
	}
	if err := DeferMark(ctx, d, "t-done", "2026-11-26T03:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if due, _ := DueMarks(ctx, d, "2026-11-26T02:30:00.000Z", 10); len(due) != 0 {
		t.Fatalf("deferred mark due early: %v", turnIDs(due))
	}
	if due, _ := DueMarks(ctx, d, "2026-11-26T03:00:00.000Z", 10); len(due) != 1 || due[0].Attempts != 1 {
		t.Fatalf("deferred mark at next_at: %+v", due)
	}
	if err := MarkOpen(ctx, d, "t-done-2", "b1", "local", "c1", &sid, before, true, at); err != nil {
		t.Fatal(err)
	}
	due, _ = DueMarks(ctx, d, "2026-11-26T04:00:00.000Z", 10)
	var found *Mark
	for i := range due {
		if due[i].TurnID == "t-done-2" {
			found = &due[i]
		}
	}
	if found == nil || !found.HasBefore || !reflect.DeepEqual(found.Before, before) {
		t.Fatalf("t-done-2 = %+v", found)
	}
	if n, err := GiveUpStaleMarks(ctx, d, "2026-11-26T00:00:00.000Z"); err != nil || n != 0 {
		t.Fatalf("give up early = %d %v", n, err)
	}
	if n, err := GiveUpStaleMarks(ctx, d, "2026-11-27T00:00:00.000Z"); err != nil || n != 4 {
		t.Fatalf("give up = %d %v", n, err)
	}
}

func TestDueMarksHonourTheLimitAndAgeOrder(t *testing.T) {
	d := store(t, turnSQL("t1", "completed")+turnSQL("t2", "completed")+turnSQL("t3", "completed"))
	ctx := context.Background()
	for i, tid := range []string{"t3", "t1", "t2"} {
		if err := MarkOpen(ctx, d, tid, "b1", "local", "c1", nil, nil, false, fmt.Sprintf("2026-11-26T01:00:0%d.000Z", i)); err != nil {
			t.Fatal(err)
		}
	}
	due, err := DueMarks(ctx, d, "2026-11-27T00:00:00.000Z", 2)
	if err != nil || !reflect.DeepEqual(turnIDs(due), []string{"t3", "t1"}) {
		t.Fatalf("due = %v %v", turnIDs(due), err)
	}
	if err := FinishMark(ctx, d, "t3", "done"); err != nil {
		t.Fatal(err)
	}
	if due, _ := DueMarks(ctx, d, "2026-11-27T00:00:00.000Z", 10); !reflect.DeepEqual(turnIDs(due), []string{"t1", "t2"}) {
		t.Fatalf("closed mark still due: %v", turnIDs(due))
	}
}

func TestMarkOpenStoresTheSnapshotAsSortedJSONAndNeverOverwrites(t *testing.T) {
	d := store(t, turnSQL("t1", "completed")+turnSQL("t2", "completed")+turnSQL("t3", "completed"))
	ctx := context.Background()
	at := "2026-11-26T01:00:00.000Z"
	if err := MarkOpen(ctx, d, "t1", "b1", "local", "c1", nil, Snapshot{"z/<a>.png": {}, "b.png": {}}, true, at); err != nil {
		t.Fatal(err)
	}
	if err := MarkOpen(ctx, d, "t1", "b1", "local", "c1", nil, nil, false, at); err != nil {
		t.Fatal(err)
	}
	if _, _, _, before := markRow(t, d, "t1"); before.String != `["b.png","z/<a>.png"]` {
		t.Fatalf("before_json = %q", before.String)
	}
	if err := MarkOpen(ctx, d, "t2", "b1", "local", "c1", nil, Snapshot{}, true, at); err != nil {
		t.Fatal(err)
	}
	if _, _, _, before := markRow(t, d, "t2"); before.String != "[]" {
		t.Fatalf("empty snapshot = %q", before.String)
	}
	if err := MarkOpen(ctx, d, "t3", "b1", "local", "c1", nil, nil, false, at); err != nil {
		t.Fatal(err)
	}
	if _, _, _, before := markRow(t, d, "t3"); before.Valid {
		t.Fatal("missing snapshot stored as non-NULL")
	}
}

func TestCapEvictsTheOldestImagesUntilTheBotFits(t *testing.T) {
	d := store(t, "")
	ctx := context.Background()
	addImage(t, d, "b1", "aa", 60, "2026-11-20T00:00:00.000Z", "")
	addImage(t, d, "b1", "bb", 60, "2026-11-21T00:00:00.000Z", "")
	addImage(t, d, "b1", "cc", 60, "2026-11-22T00:00:00.000Z", "")
	addImage(t, d, "b2", "dd", 500, "2026-11-19T00:00:00.000Z", "")
	gone, err := OverCap(ctx, d, "b1", 120)
	if err != nil || !reflect.DeepEqual(shas(gone), []string{"aa"}) {
		t.Fatalf("over cap = %v %v", shas(gone), err)
	}
	if gone, _ := OverCap(ctx, d, "b1", 180); len(gone) != 0 {
		t.Fatalf("at the cap evicted %v", shas(gone))
	}
	gone, err = Expired(ctx, d, "2026-11-21T12:00:00.000Z")
	if err != nil || !reflect.DeepEqual(shas(gone), []string{"dd", "aa", "bb"}) {
		t.Fatalf("expired = %v %v", shas(gone), err)
	}
	if err := DropRows(ctx, d, gone); err != nil {
		t.Fatal(err)
	}
	known, _ := KnownHashes(ctx, d, "b1")
	if _, ok := known["cc"]; !ok {
		t.Fatal("cc dropped")
	}
	if _, ok := known["aa"]; ok {
		t.Fatal("aa kept")
	}
	if bots, _ := BotsWithImages(ctx, d); !reflect.DeepEqual(bots, []string{"b1"}) {
		t.Fatalf("bots = %v", bots)
	}
}

func TestDropRowsKeepsRowsWhoseAttachmentHasNoLocalCopy(t *testing.T) {
	d := store(t, "")
	ctx := context.Background()
	addImage(t, d, "b1", "aa", 10, "2026-11-20T00:00:00.000Z", "")
	if _, err := d.ExecContext(ctx, "UPDATE attachments SET local_path = '' WHERE id = 'att-aa'"); err != nil {
		t.Fatal(err)
	}
	if err := DropRows(ctx, d, []Stored{{BotID: "b1", SHA256: "aa", AttachmentID: "att-aa"}}); err != nil {
		t.Fatal(err)
	}
	if known, _ := KnownHashes(ctx, d, "b1"); len(known) != 1 {
		t.Fatal("row without a local copy was dropped")
	}
	if gone, _ := Expired(ctx, d, "2027-01-01T00:00:00.000Z"); len(gone) != 0 {
		t.Fatalf("expired listed a row without a local copy: %v", shas(gone))
	}
}

func TestTheQuotaNoteNamesImagesAndSaysItDoesNotTouchText(t *testing.T) {
	notes := NotesFor(Collected{}, ptr("reset after 4h44m"))
	if len(notes) != 1 || !strings.Contains(notes[0], "產圖額度已用盡（reset after 4h44m）") || !strings.Contains(notes[0], "文字額度分開計算") {
		t.Fatalf("notes = %v", notes)
	}
	if notes := NotesFor(Collected{}, ptr("")); len(notes) != 1 || strings.Contains(notes[0], "（") {
		t.Fatalf("empty hint = %v", notes)
	}
	if len(NotesFor(Collected{}, nil)) != 0 {
		t.Fatal("notes without anything to say")
	}
	all := NotesFor(Collected{Images: make([]Found, 3), TooLarge: 1, OverLimit: 2}, nil)
	want := []string{"這回合產出 3 張圖。", "1 張圖超過 10 MB，沒有收進來。", fmt.Sprintf("每回合最多收 %d 張，另外 2 張沒有收進來。", MaxPerTurn)}
	if !reflect.DeepEqual(all, want) {
		t.Fatalf("notes = %v", all)
	}
}

func TestCollectDueClosesDefersWithBackoffAndGivesUpOldMarks(t *testing.T) {
	d := store(t, turnSQL("ok", "completed")+turnSQL("retry", "completed")+turnSQL("capped", "completed")+turnSQL("old", "completed"))
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	for tid, created := range map[string]string{"ok": "2026-11-26T11:00:00.000Z", "retry": "2026-11-26T11:00:01.000Z", "capped": "2026-11-26T11:00:02.000Z", "old": "2026-11-24T11:59:59.000Z"} {
		if err := MarkOpen(ctx, d, tid, "b1", "local", "c1", nil, nil, false, created); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExecContext(ctx, "UPDATE agy_image_marks SET attempts = 9 WHERE turn_id = 'capped'"); err != nil {
		t.Fatal(err)
	}
	var seen []string
	CollectDue(ctx, d, func() time.Time { return now }, func(_ context.Context, m Mark) (string, error) {
		seen = append(seen, m.TurnID)
		if m.TurnID == "ok" {
			return "done", nil
		}
		return "", errors.New("host is not reachable")
	})
	if len(seen) != 4 {
		t.Fatalf("collected %v", seen)
	}
	if st, _, _, _ := markRow(t, d, "ok"); st != "done" {
		t.Fatalf("ok state = %s", st)
	}
	if st, n, next, _ := markRow(t, d, "retry"); st != "open" || n != 1 || next.String != "2026-11-26T12:00:30.000Z" {
		t.Fatalf("retry = %s %d %s", st, n, next.String)
	}
	if _, n, next, _ := markRow(t, d, "capped"); n != 10 || next.String != "2026-11-26T12:32:00.000Z" {
		t.Fatalf("capped = %d %s", n, next.String)
	}
	if st, _, _, _ := markRow(t, d, "old"); st != "skipped" {
		t.Fatalf("old state = %s", st)
	}
}

func TestCollectDueKeepsAMarkExactlyAtTheGiveUpAge(t *testing.T) {
	d := store(t, turnSQL("edge", "completed"))
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	if err := MarkOpen(ctx, d, "edge", "b1", "local", "c1", nil, nil, false, "2026-11-24T12:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	CollectDue(ctx, d, func() time.Time { return now }, func(context.Context, Mark) (string, error) { return "", errors.New("later") })
	if st, n, _, _ := markRow(t, d, "edge"); st != "open" || n != 1 {
		t.Fatalf("edge = %s %d", st, n)
	}
}

func TestSweepRemovesExpiredAndOverCapFilesOnceAndClosesStaleMarks(t *testing.T) {
	d := store(t, turnSQL("stale", "completed")+turnSQL("fresh", "completed"))
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	file := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	old := file("old.png")
	big := file("big.png")
	keep := file("keep.png")
	addImage(t, d, "b1", "old", 10, "2026-11-26T10:00:00.000Z", old)
	addImage(t, d, "b2", "big", BotCapBytes, "2026-11-26T11:30:00.000Z", big)
	addImage(t, d, "b2", "keep", 10, "2026-11-26T11:31:00.000Z", keep)
	addImage(t, d, "b1", "missing", 10, "2026-11-26T09:00:00.000Z", filepath.Join(dir, "gone.png"))
	if err := MarkOpen(ctx, d, "stale", "b1", "local", "c1", nil, nil, false, "2026-11-24T11:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	if err := MarkOpen(ctx, d, "fresh", "b1", "local", "c1", nil, nil, false, "2026-11-26T11:00:00.000Z"); err != nil {
		t.Fatal(err)
	}
	Sweep(ctx, d, now, func(_ context.Context, p string) error { return os.Remove(p) })
	for _, p := range []string{old, big} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s not removed: %v", p, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("keep removed: %v", err)
	}
	k1, _ := KnownHashes(ctx, d, "b1")
	k2, _ := KnownHashes(ctx, d, "b2")
	if len(k1) != 0 || len(k2) != 1 {
		t.Fatalf("rows left b1=%v b2=%v", k1, k2)
	}
	if st, _, _, _ := markRow(t, d, "stale"); st != "skipped" {
		t.Fatalf("stale = %s", st)
	}
	if st, _, _, _ := markRow(t, d, "fresh"); st != "open" {
		t.Fatalf("fresh = %s", st)
	}
}

func TestSweepPurgesExpiredClearedRowsAndKeepsFreshClearedRows(t *testing.T) {
	d := store(t, "")
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	addImage(t, d, "b1", "old-cleared", 10, "2026-11-26T10:00:00.000Z", "")
	addImage(t, d, "b1", "fresh-cleared", 10, "2026-11-26T11:30:00.000Z", "")
	if err := ClearLocalPath(ctx, d, "att-old-cleared"); err != nil {
		t.Fatal(err)
	}
	if err := ClearLocalPath(ctx, d, "att-fresh-cleared"); err != nil {
		t.Fatal(err)
	}
	var removed []string
	Sweep(ctx, d, now, func(_ context.Context, p string) error {
		removed = append(removed, p)
		return nil
	})
	if len(removed) != 0 {
		t.Fatalf("removed = %v, want none", removed)
	}
	known, err := KnownHashes(ctx, d, "b1")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := known["old-cleared"]; ok {
		t.Fatalf("expired cleared row still known: %v", known)
	}
	if _, ok := known["fresh-cleared"]; !ok {
		t.Fatalf("fresh cleared row dropped early: %v", known)
	}
	var attCount int
	if err := d.QueryRow("SELECT count(*) FROM attachments WHERE id = 'att-old-cleared'").Scan(&attCount); err != nil || attCount != 1 {
		t.Fatalf("attachment row = %d, %v", attCount, err)
	}
}
