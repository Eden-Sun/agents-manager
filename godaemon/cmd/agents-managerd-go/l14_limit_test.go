package main

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const l14Banner = "You've hit your 5-hour limit · resets 5pm (UTC)"

func TestAQueuedPromptGetsTheOriginalClaudeHitAfterItsFirstStampFailed(t *testing.T) {
	w := l12Core(t, `INSERT INTO turns(id,conversation_id,run_id,origin,status,delivery,created_at) VALUES ('q','c','r','web','queued','pending','t');`)
	defer l12Stop(t, w)
	l12DDL(t, w.core, "CREATE TRIGGER miss_stamp BEFORE UPDATE OF quota_hold ON turns BEGIN SELECT RAISE(ABORT,'stamp refused'); END")
	bot := db.Bot{ID: "b", Kind: "claude"}
	m := w.lcErr.marks
	if err := m.MarkClaudeLimitHit(t.Context(), bot, l14Banner); err == nil {
		t.Fatal("stamp failure disappeared")
	}
	q, ok := w.run.quotaStore.Get("claude")
	if !ok || q.LimitHit == nil || q.LimitHit.Message != l14Banner || q.LimitHit.At == "" {
		t.Fatalf("quota was not stored before the stamp: %+v", q)
	}
	l12Want(t, "failed stamp", l12Rows(t, w.core, "SELECT id FROM turns WHERE quota_hold IS NOT NULL"))
	if hit := m.OwedLimitHit(t.Context(), bot, nil); hit == nil || hit.At != q.LimitHit.At {
		t.Fatalf("outstanding hit = %+v", hit)
	}
	l12DDL(t, w.core, "DROP TRIGGER miss_stamp")
	if hit, err := w.lcErr.hits.TryLimitHitForBot(t.Context(), bot); err != nil || hit == nil || hit.At != q.LimitHit.At {
		t.Fatalf("quota after repair = %+v, %v", hit, err)
	}
	const stamp = "SELECT json_extract(quota_hold,'$.at') || ' ' || json_extract(quota_hold,'$.message') FROM turns WHERE id='q'"
	l12Want(t, "repaired stamp", l12Rows(t, w.core, stamp), q.LimitHit.At+" "+l14Banner)
	l12Want(t, "stamp ownership", l12Rows(t, w.core, "SELECT json_extract(quota_hold,'$.boot') FROM turns WHERE id='q' AND json_type(quota_hold,'$.identity')='null'"), w.state.BootID())
	l12Exec(t, w.core, "UPDATE turns SET quota_hold=NULL WHERE id='q'")
	if hit := m.OwedLimitHit(t.Context(), bot, nil); hit != nil {
		t.Fatalf("paid twice: %+v", hit)
	}
	l12Want(t, "no second stamp", l12Rows(t, w.core, "SELECT id FROM turns WHERE quota_hold IS NOT NULL"))
}

func TestAClaudeFiveHourHitHoldsSendingAndTypesNothing(t *testing.T) {
	w := l12Core(t, "")
	defer l12Stop(t, w)
	bot := db.Bot{ID: "b", Kind: "claude"}
	for range 2 {
		if err := w.lcErr.marks.MarkClaudeLimitHit(t.Context(), bot, l14Banner); err != nil {
			t.Fatal(err)
		}
	}
	hit, err := w.lcErr.hits.TryLimitHitForBot(t.Context(), bot)
	if err != nil || hit == nil || hit.Bucket == nil || *hit.Bucket != "five_hour" {
		t.Fatalf("a five-hour hit must hold sending: %+v, %v", hit, err)
	}
	if left := w.state.Background.WaitFor(10 * time.Second); len(left) != 0 {
		t.Fatalf("unfinished: %v", left)
	}
	l12Want(t, "text", w.pane.typed)
	l12Want(t, "keys", w.pane.keyed)
}
