package health

import (
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

func wdSup(wanted bool, status string, attempts int64, next *string) store.Supervisor {
	bot := "b1"
	var desired int64
	if wanted {
		desired = 1
	}
	return store.Supervisor{
		ID:               store.SupervisorID,
		BotID:            &bot,
		Identity:         "cc0",
		Effort:           "low",
		ActiveModel:      "fable",
		Generation:       1,
		Status:           status,
		DesiredRunning:   desired,
		WatchdogAttempts: attempts,
		WatchdogNextAt:   next,
		CreatedAt:        "now",
		UpdatedAt:        "now",
	}
}

func strp(s string) *string { return &s }

var alwaysDue = func(string) bool { return true }

func TestADeadlineStaysDueAfterTheWallClockMovesBack(t *testing.T) {
	var c DeadlineCache
	wall := mustTime(t, "2026-10-03T12:00:00Z")
	mono := ports.MonoTime(1_000_000_000_000)
	at := "2026-10-03T12:00:30Z"
	c.schedule("patrol", at, mono+ports.MonoTime(30*time.Second))

	if c.pastAt("patrol", at, wall.Add(29*time.Second), mono+ports.MonoTime(29*time.Second)) {
		t.Fatal("29s into a 30s deadline must not be due")
	}
	if !c.pastAt("patrol", at, wall.Add(-5*time.Minute), mono+ports.MonoTime(30*time.Second)) {
		t.Fatal("a backward wall-clock step must not extend the remaining delay")
	}
}

func TestTheWatchdogDeadlineFollowsThePortClockNotTheWallClock(t *testing.T) {
	clock := portstest.NewFakeClock(mustTime(t, "2026-10-03T12:00:00Z").UnixMilli())
	var c DeadlineCache
	at := "2026-10-03T12:00:30Z"
	c.Remember(clock, "patrol", at, 30*time.Second)
	clock.Advance(29 * time.Second)
	if c.Past(clock, "patrol", at) {
		t.Fatal("not due after 29s")
	}
	clock.Set(mustTime(t, "2026-10-03T11:55:00Z").UnixMilli())
	clock.Advance(time.Second)
	if !c.Past(clock, "patrol", at) {
		t.Fatal("due once the monotonic 30s has passed, whatever the wall clock says")
	}
	c.Clear("patrol")
	if !c.Past(clock, "patrol", "2026-10-03T11:00:00Z") {
		t.Fatal("an unparseable or past timestamp is due at once")
	}
}

func TestTheBackoffIs30_60_120_300AndThenFlat(t *testing.T) {
	got := []int64{BackoffSecs(0), BackoffSecs(1), BackoffSecs(2), BackoffSecs(3), BackoffSecs(4), BackoffSecs(9), BackoffSecs(-3)}
	want := []int64{30, 60, 120, 300, 300, 300, 30}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("BackoffSecs[%d] = %d, want %d", i, got[i], want[i])
		}
	}
}

func TestAManagerTheUserStoppedStaysStopped(t *testing.T) {
	if p := PlanManager(wdSup(false, "", 0, nil), "stopped", alwaysDue); p != PlanIdle {
		t.Fatalf("plan = %v, want idle", p)
	}
	s := wdSup(false, "", 0, nil)
	s.Generation = 0
	if p := PlanManager(s, "stopped", alwaysDue); p != PlanIdle {
		t.Fatalf("plan = %v, want idle", p)
	}
}

func TestWaitingForQuotaIsNotAnOutage(t *testing.T) {
	if p := PlanManager(wdSup(true, "waiting_quota", 0, nil), "stopped", alwaysDue); p != PlanIdle {
		t.Fatalf("plan = %v, want idle", p)
	}
}

func TestARunningManagerNeedsNothing(t *testing.T) {
	for _, l := range []string{"idle", "busy", "starting"} {
		if p := PlanManager(wdSup(true, "", 2, strp("x")), l, alwaysDue); p != PlanIdle {
			t.Fatalf("liveness %s: plan = %v, want idle", l, p)
		}
	}
}

func TestTheFirstObservationSchedulesAndTheDeadlineStarts(t *testing.T) {
	if p := PlanManager(wdSup(true, "", 0, nil), "stopped", alwaysDue); p != PlanWaitSchedule {
		t.Fatalf("first observation = %v, want schedule", p)
	}
	notYet := func(string) bool { return false }
	if p := PlanManager(wdSup(true, "", 0, strp("later")), "stopped", notYet); p != PlanWait {
		t.Fatalf("before the deadline = %v, want wait", p)
	}
	if p := PlanManager(wdSup(true, "", 0, strp("earlier")), "stopped", alwaysDue); p != PlanStart {
		t.Fatalf("after the deadline = %v, want start", p)
	}
}

func TestFiveFailuresAndItStopsTrying(t *testing.T) {
	if p := PlanManager(wdSup(true, "", 4, strp("earlier")), "stopped", alwaysDue); p != PlanStart {
		t.Fatalf("fourth failure = %v, want start", p)
	}
	if p := PlanManager(wdSup(true, "", 5, nil), "stopped", alwaysDue); p != PlanGaveUp {
		t.Fatalf("fifth failure = %v, want give up", p)
	}
	if p := PlanManager(wdSup(true, "", 5, strp("earlier")), "stopped", alwaysDue); p != PlanGaveUp {
		t.Fatalf("fifth failure with a due time = %v, want give up", p)
	}
}

func TestAStartThatSucceededAndThenDiedStillEndsInGiveUpOnEveryLaterTick(t *testing.T) {
	afterOK := wdSup(true, "", 5, strp("2026-09-13T00:00:00Z"))
	for i := 0; i < 10; i++ {
		if p := PlanManager(afterOK, "stopped", alwaysDue); p != PlanGaveUp {
			t.Fatalf("tick %d = %v, want give up", i, p)
		}
	}
	if p := PlanManager(afterOK, "idle", alwaysDue); p != PlanIdle {
		t.Fatalf("idle = %v, want idle", p)
	}
	if p := PlanManager(afterOK, "busy", alwaysDue); p != PlanIdle {
		t.Fatalf("busy = %v, want idle", p)
	}
	if p := PlanManager(wdSup(true, "", 0, nil), "stopped", alwaysDue); p != PlanWaitSchedule {
		t.Fatalf("fresh outage = %v, want schedule", p)
	}
}

func TestIsoInReadsThePortClock(t *testing.T) {
	clock := portstest.NewFakeClock(mustTime(t, "2026-10-03T12:00:00Z").UnixMilli())
	if got, want := IsoIn(clock, 30), "2026-10-03T12:00:30.000Z"; got != want {
		t.Fatalf("IsoIn = %q, want %q", got, want)
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
