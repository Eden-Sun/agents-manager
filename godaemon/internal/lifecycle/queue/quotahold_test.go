package queue

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/appstate"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/quota"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/serdejson"
)

func later(e *env, d time.Duration) *string { return ptr(isoAt(e.clock.Now().Add(d))) }

func limit(until *string, bucket string) *quota.LimitHit {
	h := &quota.LimitHit{Message: "You've hit your session limit", Until: until, At: db.Now()}
	if bucket != "" {
		h.Bucket = &bucket
	}
	return h
}

func oldHold(e *env, identity string, until *string, bucket string) held {
	h := held{Identity: &identity, Message: "You've hit your limit", Until: until, At: isoAt(e.clock.Now().Add(-10 * time.Minute)),
		HeldAt: isoAt(e.clock.Now().Add(-5 * time.Minute)), Boot: "previous-boot"}
	if bucket != "" {
		h.Bucket = &bucket
	}
	return h
}

func putHold(e *env, h held) {
	raw, err := serdejson.MarshalString(h)
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec("UPDATE turns SET quota_hold=? WHERE id='q'", raw)
}

func blocked(e *env) bool {
	turn := e.turn("q")
	return turn.Status == "queued" && turn.FlushRetries == 0 && e.f.typedCount() == 0
}

func theBot(e *env) db.Bot {
	bot, err := db.Fetch[db.Bot](context.Background(), e.raw, "b")
	if err != nil {
		e.t.Fatal(err)
	}
	return *bot
}

func blockingHit(e *env) *quota.LimitHit {
	return e.s.BlockingHit(context.Background(), theBot(e), "q")
}

func TestTheRecheckFollowsTheLimitButNeverSleepsPastFiveMinutes(t *testing.T) {
	now := time.Date(2026, 9, 18, 10, 0, 0, 0, time.UTC)
	for until, want := range map[string]time.Duration{
		"2026-09-18T10:00:40Z": 40 * time.Second,
		"2026-09-18T15:00:00Z": RecheckMax,
		"2026-09-18T09:00:00Z": time.Second,
		"not a time":           RecheckMax,
	} {
		if got := RecheckIn(&until, now); got != want {
			t.Fatal(until, got)
		}
	}
	if RecheckIn(nil, now) != RecheckMax {
		t.Fatal("nil")
	}
}

func TestOnlyALimitThatEndsInsideTheWaitBudgetIsBounded(t *testing.T) {
	now := time.Date(2026, 9, 18, 10, 0, 0, 0, time.UTC)
	hit := func(until string) quota.LimitHit { return quota.LimitHit{Until: &until} }
	if !Bounded(hit("2026-09-18T14:59:00Z"), now, 6*time.Hour) || Bounded(hit("2026-09-25T10:00:00Z"), now, 6*time.Hour) || Bounded(quota.LimitHit{}, now, 6*time.Hour) {
		t.Fatal("bounded")
	}
}

func TestTheHoldIsSerializedLikeRust(t *testing.T) {
	raw, err := serdejson.MarshalString(held{Message: "m", At: "a", HeldAt: "h", Boot: "x"})
	if err != nil || raw != `{"identity":null,"message":"m","until":null,"at":"a","bucket":null,"held_at":"h","boot":"x"}` {
		t.Fatal(raw, err)
	}
}

func TestAQueuedPromptWaitsWhileItsIdentityHasNoQuota(t *testing.T) {
	e := newEnv(t)
	e.f.hits[""] = limit(later(e, 2*time.Hour), "five_hour")
	e.flush()
	e.expect("q", "queued/pending/-")
	if e.expectTimer() > RecheckMax || !e.s.RecentlyHeld("b") || e.turn("q").QuotaHold == nil || e.f.typedCount() != 0 {
		t.Fatal("hold")
	}
	delete(e.f.hits, "")
	e.flush()
	e.expect("q", "in_flight/ok/r")
	if e.turn("q").QuotaHold != nil {
		t.Fatal("hold not cleared")
	}
	e.clock.Advance(RecheckMax + 61*time.Second)
	if e.s.RecentlyHeld("b") {
		t.Fatal("held forever")
	}
}

func TestMuseAPIBotIsNeverHeldBySubscriptionQuota(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='muse', model='muse-ember-1.1-api' WHERE id='b'")
	e.f.hits[""] = limit(later(e, 2*time.Hour), "five_hour")
	putHold(e, oldHold(e, "", later(e, 2*time.Hour), "five_hour"))
	if hit := blockingHit(e); hit != nil {
		t.Fatalf("api bot must not be held by subscription quota, got %+v", hit)
	}
	e.exec("UPDATE bots SET model='muse-ember-1.1' WHERE id='b'")
	if hit := blockingHit(e); hit == nil {
		t.Fatal("subscription bot with the same hold must be held")
	}
}

func TestClaudeMetaAPIBotIsNeverHeldBySubscriptionQuota(t *testing.T) {
	e := newEnv(t)
	e.exec("UPDATE bots SET kind='muse-claude', model='muse-ember-1.1-api' WHERE id='b'")
	e.f.hits[""] = limit(later(e, 2*time.Hour), "five_hour")
	putHold(e, oldHold(e, "", later(e, 2*time.Hour), "five_hour"))
	if hit := blockingHit(e); hit != nil {
		t.Fatalf("muse-claude bot must not be held by the default account quota, got %+v", hit)
	}
	e.f.hits["cc1"] = limit(later(e, 2*time.Hour), "five_hour")
	e.exec("UPDATE bots SET identity='cc1' WHERE id='b'")
	putHold(e, oldHold(e, "cc1", later(e, 2*time.Hour), "five_hour"))
	if hit := blockingHit(e); hit != nil {
		t.Fatalf("muse-claude bot must not be held by the cc1 quota, got %+v", hit)
	}
	e.exec("UPDATE bots SET kind='claude', model='sonnet' WHERE id='b'")
	if hit := blockingHit(e); hit == nil {
		t.Fatal("plan claude bot with the same hold must be held")
	}
}

func TestAHoldFromThePreviousBootHoldsUntilTheBackfillThenMemoryTakesOver(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	until := later(e, 2*time.Hour)
	e.f.hits["cc-a"] = limit(until, "five_hour")
	e.flush()
	if !blocked(e) || e.turn("q").QuotaHold == nil {
		t.Fatal("not persisted")
	}
	delete(e.f.hits, "cc-a")
	e.restart("boot-2")
	e.flush()
	if !blocked(e) || !e.s.RecentlyHeld("b") {
		t.Fatal("previous boot hold ignored")
	}
	e.stopTasks()
	e.s.BackfillOnce(context.Background(), "local")
	if restored := e.f.hits["cc-a"]; restored == nil || *restored.Until != *until || len(e.f.restored) != 1 || e.f.restored[0] != "claude:cc-a" {
		t.Fatal("not restored", e.f.restored)
	}
	e.flush()
	if !blocked(e) {
		t.Fatal("released right after the backfill")
	}
	delete(e.f.hits, "cc-a")
	e.flush()
	e.expect("q", "in_flight/ok/r")
	if e.turn("q").QuotaHold != nil {
		t.Fatal("hold not cleared")
	}
}

func TestDaemonBootRestoresOnlyEarlierQuotaHolds(t *testing.T) {
	boot := appstate.Daemon().BootID()
	for _, c := range []struct {
		name    string
		owner   string
		restore bool
	}{
		{"previous", appstate.New("").BootID(), true},
		{"legacy", "daemon", true},
		{"current", boot, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.f.identity = ptr("cc-a")
			e.restart(c.owner)
			until := later(e, 2*time.Hour)
			if err := e.s.StampQueued(t.Context(), "b", e.f.identity, *limit(until, "five_hour")); err != nil {
				t.Fatal(err)
			}
			stamped := e.turn("q").QuotaHold
			if stamped == nil {
				t.Fatal("quota hold was not persisted")
			}
			e.restart(boot)
			e.stopTasks()
			if got := blockingHit(e); (got != nil) != c.restore || got != nil && (got.Until == nil || *got.Until != *until) {
				t.Fatalf("quota hold at startup = %v, want prior hold = %v", got, c.restore)
			}
			e.exec("UPDATE turns SET quota_hold=? WHERE id='q'", *stamped)
			e.s.BackfillOnce(t.Context(), "local")
			e.s.BackfillOnce(t.Context(), "local")
			want := 0
			if c.restore {
				want = 1
			}
			if got := len(e.f.restored); got != want {
				t.Fatalf("quota hold restored %d times, want %d", got, want)
			}
		})
	}
}

func TestAPreviousBootHoldDoesNotOutliveASwitchAnExpiryOrASuccessfulTurn(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	own := oldHold(e, "cc-a", later(e, 2*time.Hour), "")
	own.Boot = "boot-1"
	for _, c := range []struct {
		why   string
		hold  held
		model string
		want  bool
	}{
		{"same identity", oldHold(e, "cc-a", later(e, 2*time.Hour), "five_hour"), "", true},
		{"no time", oldHold(e, "cc-a", nil, ""), "", true},
		{"switched", oldHold(e, "cc-b", later(e, 2*time.Hour), ""), "", false},
		{"expired", oldHold(e, "cc-a", later(e, -time.Second), ""), "", false},
		{"fable bucket on opus", oldHold(e, "cc-a", later(e, 2*time.Hour), "fable"), "opus", false},
		{"fable bucket on fable", oldHold(e, "cc-a", later(e, 2*time.Hour), "fable"), "fable", true},
		{"this boot", own, "", false},
	} {
		e.f.model = nil
		if c.model != "" {
			e.f.model = &c.model
		}
		putHold(e, c.hold)
		got := blockingHit(e) != nil
		if got != c.want || (e.turn("q").QuotaHold != nil) != c.want {
			t.Fatal(c.why, got)
		}
	}
	e.f.model = nil
	putHold(e, oldHold(e, "cc-a", later(e, 2*time.Hour), ""))
	e.f.cleared = true
	if blockingHit(e) != nil {
		t.Fatal("cleared by a successful turn")
	}
}

func TestTheBackfillRunsOncePerBootAndSkipsWhatNoLongerHolds(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	putHold(e, oldHold(e, "cc-b", later(e, 2*time.Hour), ""))
	e.stopTasks()
	e.s.BackfillOnce(context.Background(), "local")
	if len(e.f.restored) != 0 {
		t.Fatal("switched identity restored")
	}
	e.restart("boot-2")
	putHold(e, oldHold(e, "cc-a", nil, ""))
	e.stopTasks()
	e.s.BackfillOnce(context.Background(), "local")
	if len(e.f.restored) != 1 || e.f.hits["cc-a"].Until != nil {
		t.Fatal("not restored")
	}
	delete(e.f.hits, "cc-a")
	e.s.BackfillOnce(context.Background(), "local")
	if len(e.f.restored) != 1 {
		t.Fatal("ran twice")
	}
	if blockingHit(e) != nil {
		t.Fatal("memory decides after the backfill")
	}
}

func TestAPreviousBootHoldOnlyCountsWhileTheHostPointsAtTheSameMachine(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	e.f.target = "target-a:22/agents-manager"
	if err := e.s.StampQueued(context.Background(), "b", ptr("cc-a"), *limit(later(e, 2*time.Hour), "")); err != nil {
		t.Fatal(err)
	}
	stamped := *e.turn("q").QuotaHold
	e.restart("boot-2")
	e.stopTasks()
	if blockingHit(e) == nil {
		t.Fatal("same machine")
	}
	e.f.target = "target-b:22/agents-manager"
	e.exec("UPDATE turns SET quota_hold=?", stamped)
	if blockingHit(e) != nil || e.turn("q").QuotaHold != nil {
		t.Fatal("moved host")
	}
	e.exec("UPDATE turns SET quota_hold=?", stamped)
	e.s.BackfillOnce(context.Background(), "local")
	if len(e.f.restored) != 0 {
		t.Fatal("restored onto the new machine")
	}
}

func TestAQueuedPromptIsHeldWhenItsQuotaStateCannotBeRead(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	putHold(e, oldHold(e, "cc-a", later(e, 2*time.Hour), "five_hour"))
	e.exec("ALTER TABLE projects RENAME TO projects_unreadable")
	hit := blockingHit(e)
	if hit == nil || !Bounded(*hit, e.clock.Now(), time.Minute) {
		t.Fatal("host unreadable", hit)
	}
	e.exec("ALTER TABLE projects_unreadable RENAME TO projects")

	e.f.hitErr = errBoom
	e.flush()
	if !blocked(e) || e.expectTimer() > UnverifiedRetry {
		t.Fatal("lookup failed")
	}
	e.f.hitErr = nil

	bot := theBot(e)
	e.exec("ALTER TABLE turns RENAME TO turns_unreadable")
	if e.s.BlockingHit(context.Background(), bot, "q") == nil {
		t.Fatal("row unreadable")
	}
	e.exec("ALTER TABLE turns_unreadable RENAME TO turns")

	e.exec("UPDATE turns SET quota_hold='not json'")
	if blockingHit(e) == nil {
		t.Fatal("unparsable before backfill")
	}
	e.s.BackfillOnce(context.Background(), "local")
	if blockingHit(e) == nil || *e.turn("q").QuotaHold != "not json" {
		t.Fatal("unparsable after backfill")
	}
}

func TestAHoldThatCannotBePersistedIsWrittenAgainSoon(t *testing.T) {
	e := newEnv(t)
	e.f.hits[""] = limit(later(e, 2*time.Hour), "five_hour")
	e.exec("CREATE TRIGGER refuse BEFORE UPDATE OF quota_hold ON turns BEGIN SELECT RAISE(ABORT, 'injected'); END")
	e.flush()
	if !blocked(e) || e.turn("q").QuotaHold != nil || e.expectTimer() > PersistRetry {
		t.Fatal("persist retry")
	}
	e.exec("DROP TRIGGER refuse")
	e.forgetTimer()
	e.flush()
	if !blocked(e) || e.turn("q").QuotaHold == nil || e.expectTimer() <= PersistRetry {
		t.Fatal("written")
	}
}

func TestABackfillThatCannotReadIsNotCountedAsDone(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	putHold(e, oldHold(e, "cc-a", later(e, 2*time.Hour), ""))
	e.exec("ALTER TABLE conversations RENAME TO conversations_unreadable")
	e.s.BackfillOnce(context.Background(), ports.HostID("local"))
	if e.s.backfilled("local") {
		t.Fatal("counted as done")
	}
	e.exec("ALTER TABLE conversations_unreadable RENAME TO conversations")
	if blockingHit(e) == nil {
		t.Fatal("own evidence ignored")
	}
	e.clock.Advance(backfillRetry)
	eventually(t, "retry", func() bool { return e.s.backfilled("local") })
	if len(e.f.restored) != 1 {
		t.Fatal("not restored")
	}
}

func TestABackfillThatPanicsIsNotCountedAsStartedForever(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	putHold(e, oldHold(e, "cc-a", later(e, 2*time.Hour), ""))
	e.f.restoreBoom = true
	func() {
		defer func() { _ = recover() }()
		e.s.BackfillOnce(context.Background(), ports.HostID("local"))
	}()
	if e.s.backfilled("local") {
		t.Fatal("counted as done")
	}
	e.f.restoreBoom = false
	e.clock.Advance(backfillRetry)
	eventually(t, "retry", func() bool { return e.s.backfilled("local") })
	if len(e.f.restored) != 1 {
		t.Fatal("not restored")
	}
}
