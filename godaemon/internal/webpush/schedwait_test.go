package webpush

import (
	"context"
	"testing"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/localfs"
)

func TestScheduleBotUnavailablePushWaitsForSchedulesSetting(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	if err := WritePrivate(ctx, localfs.New(), settingsPath(h.dir), []byte(`{"schedules":false}`)); err != nil {
		t.Fatal(err)
	}
	h.s.SpawnScheduleBotUnavailablePush(ctx, "S1", "日報", "bot 已刪除", "p1", "sch1", "occ1")
	if n := len(h.http.Requests()); n != 0 {
		t.Fatalf("setting off must not push, reqs=%d", n)
	}
	if err := WritePrivate(ctx, localfs.New(), settingsPath(h.dir), []byte(`{"schedules":true}`)); err != nil {
		t.Fatal(err)
	}
	h.s.SpawnScheduleBotUnavailablePush(ctx, "S1", "日報", "bot 已刪除", "p1", "sch1", "occ1")
	h.s.SpawnScheduleBotUnavailablePush(ctx, "S1", "日報", "bot 已刪除", "p1", "sch1", "occ1")
	if n := len(h.http.Requests()); n != 1 {
		t.Fatalf("wait still open after setting on must push once, reqs=%d", n)
	}
}

func TestScheduleBotUnavailablePushForgetsSettledOccurrences(t *testing.T) {
	ctx := context.Background()
	h := newDBHarness(t)
	for _, id := range []string{"occ-done", "occ-queued", "occ-pending", "occ-gone"} {
		h.exec(t, "INSERT INTO schedules (id, project_id, bot_id, name, prompt, mode, tz, spec_json, created_at, updated_at) VALUES (?,'p1','b-primary','日報','hi','daily','UTC','{}','t0','t0')", "sch-"+id)
		h.exec(t, "INSERT INTO schedule_occurrences (id, schedule_id, source, scheduled_for, generation, bot_id, prompt, waiting_reason, created_at, updated_at) VALUES (?,?,'scheduled','t0',1,'b-primary','hi','bot_unavailable','t0','t0')", id, "sch-"+id)
		h.s.SpawnScheduleBotUnavailablePush(ctx, "S1", "日報", "bot 已刪除", "p1", "sch1", id)
	}
	if n := len(h.http.Requests()); n != 4 {
		t.Fatalf("each waiting occurrence must push once, reqs=%d", n)
	}
	h.exec(t, "UPDATE schedule_occurrences SET status = 'done', waiting_reason = NULL WHERE id = 'occ-done'")
	h.exec(t, "UPDATE schedule_occurrences SET status = 'queued', waiting_reason = NULL WHERE id = 'occ-queued'")
	h.exec(t, "DELETE FROM schedule_occurrences WHERE id = 'occ-gone'")

	h.s.SpawnScheduleBotUnavailablePush(ctx, "S1", "日報", "bot 已刪除", "p1", "sch1", "occ-pending")
	if n := len(h.http.Requests()); n != 4 {
		t.Fatalf("pending occurrence must not push twice, reqs=%d", n)
	}
	h.s.schedWaitMu.Lock()
	got := len(h.s.schedWaitNotified)
	_, keptQueued := h.s.schedWaitNotified["occ-queued"]
	_, keptDone := h.s.schedWaitNotified["occ-done"]
	_, keptGone := h.s.schedWaitNotified["occ-gone"]
	h.s.schedWaitMu.Unlock()
	if got != 2 || !keptQueued || keptDone || keptGone {
		t.Fatalf("settled occurrences must be dropped, size=%d queued=%v done=%v gone=%v", got, keptQueued, keptDone, keptGone)
	}
	h.s.SpawnScheduleBotUnavailablePush(ctx, "S1", "日報", "bot 已刪除", "p1", "sch1", "occ-queued")
	if n := len(h.http.Requests()); n != 4 {
		t.Fatalf("open occurrence must stay deduped, reqs=%d", n)
	}
}
