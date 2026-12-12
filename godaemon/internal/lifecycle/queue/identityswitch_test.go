package queue

import (
	"context"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func TestAHeldDispatchGoesToIdentityBAfterTheSwitchExactlyOnce(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	e.f.hits["cc-a"] = limit(later(e, 2*time.Hour), "five_hour")
	e.flush()
	if !blocked(e) || e.turn("q").QuotaHold == nil {
		t.Fatal("held for identity a")
	}
	e.f.identity = ptr("cc-b")
	for range 3 {
		e.flush()
	}
	e.expect("q", "in_flight/ok/r")
	if e.f.typedCount() != 1 || e.turn("q").QuotaHold != nil {
		t.Fatalf("sent to b exactly once and cleared: typed=%d hold=%v", e.f.typedCount(), e.turn("q").QuotaHold)
	}
}

func TestAQuotaHoldSurvivesRestartThenGoesToIdentityBExactlyOnce(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	e.f.hits["cc-a"] = limit(later(e, 2*time.Hour), "five_hour")
	e.flush()
	if !blocked(e) || e.turn("q").QuotaHold == nil {
		t.Fatal("held and persisted before the restart")
	}
	delete(e.f.hits, "cc-a")
	e.restart("boot-2")
	e.flush()
	if !blocked(e) {
		t.Fatal("previous boot hold must keep blocking before the backfill")
	}
	_ = e.expectTimer()
	e.stopTasks()
	e.s.BackfillOnce(context.Background(), ports.HostID("local"))
	if len(e.f.restored) != 1 || e.f.hits["cc-a"] == nil {
		t.Fatal("backfill restores the limit hit")
	}
	e.flush()
	if !blocked(e) {
		t.Fatal("still held after the backfill")
	}
	e.f.identity = ptr("cc-b")
	for range 3 {
		e.flush()
	}
	e.expect("q", "in_flight/ok/r")
	if e.f.typedCount() != 1 || e.turn("q").QuotaHold != nil {
		t.Fatalf("sent to b exactly once: typed=%d", e.f.typedCount())
	}
}

func TestACorruptQuotaHoldIsNotReleasedAfterARestart(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	e.f.hits["cc-a"] = limit(later(e, 2*time.Hour), "five_hour")
	e.flush()
	if !blocked(e) {
		t.Fatal("held before the restart")
	}
	delete(e.f.hits, "cc-a")
	e.restart("boot-2")
	e.exec("UPDATE turns SET quota_hold='{' WHERE id='q'")
	e.stopTasks()
	e.s.BackfillOnce(context.Background(), ports.HostID("local"))
	if len(e.f.restored) != 0 {
		t.Fatal("an unreadable hold must not be seeded back")
	}
	e.flush()
	if !blocked(e) {
		t.Fatal("unprovable quota keeps holding after the restart")
	}
	if got := e.scalar("SELECT quota_hold FROM turns WHERE id='q'"); got != "{" {
		t.Fatalf("the only evidence must not be forgotten, got %q", got)
	}
	_ = e.expectTimer()
}

func TestAQueuedDispatchSurvivesRestartAndIdentitySwitchExactlyOnce(t *testing.T) {
	e := newEnv(t)
	e.f.identity = ptr("cc-a")
	e.restart("boot-2")
	e.f.identity = ptr("cc-b")
	for range 3 {
		e.flush()
	}
	e.expect("q", "in_flight/ok/r")
	if e.f.typedCount() != 1 {
		t.Fatalf("exactly once across the restart and the switch: typed=%d", e.f.typedCount())
	}
}
