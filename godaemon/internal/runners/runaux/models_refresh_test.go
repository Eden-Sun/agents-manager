package runaux

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports/portstest"
)

func refreshKey() string {
	return CacheKey("local", "codex", nil)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func newTestLedger(minInterval, fetchTimeout time.Duration) (*Ledger, *portstest.FakeClock) {
	clock := portstest.NewFakeClock(1_000_000)
	return NewLedgerWithTimings(context.Background(), clock, fakeBg{}, minInterval, fetchTimeout), clock
}

func TestBackoffDoublesAndIsCapped(t *testing.T) {
	cases := map[uint32]time.Duration{1: 60 * time.Second, 2: 120 * time.Second, 3: 240 * time.Second, 4: 480 * time.Second, 5: backoffCap}
	for n, want := range cases {
		if got := Backoff(n); got != want {
			t.Errorf("Backoff(%d)=%v want %v", n, got, want)
		}
	}
	if Backoff(^uint32(0)) != backoffCap {
		t.Fatal("huge failure counts must cap, not overflow")
	}
}

func TestOneCellRunsAtMostOneRefreshAtATime(t *testing.T) {
	l, _ := newTestLedger(0, 5*time.Second)
	var calls atomic.Int32
	release := make(chan struct{})
	first := l.Schedule(refreshKey(), func(context.Context) error {
		calls.Add(1)
		<-release
		return nil
	})
	if first.State != RefreshQueued {
		t.Fatalf("first=%+v", first)
	}
	again := l.Schedule(refreshKey(), func(context.Context) error {
		calls.Add(1)
		return nil
	})
	if again.State != RefreshQueued && again.State != RefreshRunning {
		t.Fatalf("again=%+v", again)
	}
	close(release)
	eventually(t, "cell idle", func() bool { return l.Status(refreshKey()).State == RefreshNone })
	if calls.Load() != 1 {
		t.Fatalf("single-flight broken: %d calls", calls.Load())
	}
}

func TestOneCellStartsAtMostOncePerMinInterval(t *testing.T) {
	l, _ := newTestLedger(time.Hour, 5*time.Second)
	var calls atomic.Int32
	l.Schedule(refreshKey(), func(context.Context) error {
		calls.Add(1)
		return nil
	})
	eventually(t, "waiting", func() bool { return l.Status(refreshKey()).State == RefreshWaiting })
	held := l.Schedule(refreshKey(), func(context.Context) error {
		calls.Add(1)
		return nil
	})
	if held.State != RefreshWaiting || !held.HasRetry || held.RetryAfter <= 3000*time.Second {
		t.Fatalf("held=%+v", held)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls=%d", calls.Load())
	}
	other := CacheKey("local", "grok", nil)
	started := l.Schedule(other, func(context.Context) error { return nil })
	if started.State != RefreshQueued {
		t.Fatalf("other cell must not be held: %+v", started)
	}
}

func TestAFailedRefreshBacksOffAndNeverProbesDuringBackoff(t *testing.T) {
	l, _ := newTestLedger(0, 5*time.Second)
	var calls atomic.Int32
	l.Schedule(refreshKey(), func(context.Context) error {
		calls.Add(1)
		return errors.New("codex app-server exploded")
	})
	eventually(t, "failed", func() bool { return l.Status(refreshKey()).State == RefreshFailed })
	failed := l.Status(refreshKey())
	if failed.Error == "" || failed.RetryAfter <= 30*time.Second {
		t.Fatalf("failed=%+v", failed)
	}
	during := l.Schedule(refreshKey(), func(context.Context) error {
		calls.Add(1)
		return nil
	})
	if during.State != RefreshFailed {
		t.Fatalf("during=%+v", during)
	}
	if calls.Load() != 1 {
		t.Fatalf("fetch ran during backoff: %d", calls.Load())
	}
	l.mu.Lock()
	failures := l.slots[refreshKey()].failures
	l.mu.Unlock()
	if failures != 1 {
		t.Fatalf("failures=%d", failures)
	}
}

func TestAHungRefreshTimesOutAndCountsAsAFailure(t *testing.T) {
	l, _ := newTestLedger(0, 50*time.Millisecond)
	l.Schedule(refreshKey(), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	eventually(t, "failed", func() bool { return l.Status(refreshKey()).State == RefreshFailed })
	if got := l.Status(refreshKey()); got.Error == "" || !strings.Contains(got.Error, "timed out") {
		t.Fatalf("%+v", got)
	}
	other := CacheKey("local", "grok", nil)
	l.Schedule(other, func(context.Context) error { return nil })
	eventually(t, "other idle", func() bool { return l.Status(other).State == RefreshNone })
}

func TestAStuckInFlightCellIsRescheduled(t *testing.T) {
	l, clock := newTestLedger(0, 5*time.Second)
	now := clock.MonoNow()
	l.mu.Lock()
	l.slots[refreshKey()] = &refreshSlot{
		phase:       phaseRunning,
		since:       now,
		lastStarted: now,
		hasStarted:  true,
	}
	l.mu.Unlock()
	clock.Advance(stuckAfter + time.Second)
	status := l.Schedule(refreshKey(), func(context.Context) error { return nil })
	if status.State != RefreshQueued {
		t.Fatalf("status=%+v", status)
	}
}

func TestStatusJSONShape(t *testing.T) {
	st := RefreshStatus{State: RefreshFailed, RetryAfter: 1500 * time.Millisecond, HasRetry: true, Error: "boom", HasError: true}
	id := "ag1"
	got := st.JSON("m4p", "agy", &id)
	if got["state"] != "failed" || got["retry_after_secs"] != uint64(2) || got["error"] != "boom" || got["identity"] != "ag1" {
		t.Fatalf("%v", got)
	}
	none := RefreshStatus{State: RefreshNone}.JSON("local", "codex", nil)
	if none["state"] != "none" || none["retry_after_secs"] != nil || none["identity"] != nil || none["error"] != nil {
		t.Fatalf("%v", none)
	}
}

func TestRefreshErrorTextIsTruncatedToRunes(t *testing.T) {
	long := ""
	for i := 0; i < 400; i++ {
		long += "é"
	}
	if got := truncateRunes(long, maxRefreshErrorRunes); len([]rune(got)) != maxRefreshErrorRunes {
		t.Fatalf("len=%d", len([]rune(got)))
	}
}

var _ ports.BgTasks = fakeBg{}

func TestAFetchThatIgnoresItsContextStillFailsAndFreesThePermit(t *testing.T) {
	l, _ := newTestLedger(0, 50*time.Millisecond)
	release := make(chan struct{})
	defer close(release)
	hung := func(context.Context) error {
		<-release
		return nil
	}
	keys := []string{
		CacheKey("local", "codex", nil),
		CacheKey("local", "grok", nil),
	}
	for _, k := range keys {
		l.Schedule(k, hung)
	}
	for _, k := range keys {
		eventually(t, "timed out "+k, func() bool { return l.Status(k).State == RefreshFailed })
		if got := l.Status(k); !strings.Contains(got.Error, "timed out") {
			t.Fatalf("%+v", got)
		}
	}
	third := CacheKey("local", "claude", nil)
	l.Schedule(third, func(context.Context) error { return nil })
	eventually(t, "third cell runs after both permits are freed", func() bool { return l.Status(third).State == RefreshNone })
}
