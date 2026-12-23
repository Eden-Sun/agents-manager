package quota

import (
	"testing"
	"time"
)

func statuslineReading(pct float64, reset string, at time.Time) Quota {
	return Quota{FiveHour: &Window{UsedPct: pct, ResetsAt: &reset}, Source: "statusline", UpdatedAt: FormatTime(at)}
}

func cachedAt(t *testing.T, e *testEnv, key string) string {
	t.Helper()
	var at string
	if err := e.db.QueryRow("SELECT updated_at FROM quota_cache WHERE key = ?", key).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestARepeatedStatuslineReadingIsKeptInMemoryWithoutAWriteOrABroadcast(t *testing.T) {
	e := newTestEnv(t)
	key := QuotaKey("local", "claude")
	now := clock()
	reset := FormatTime(now.Add(3 * time.Hour))
	first := statuslineReading(10, reset, now.Add(-3*time.Second))

	e.s.Set("local", "claude", first)
	if e.emits.Load() != 1 || cachedAt(t, e, key) != first.UpdatedAt {
		t.Fatalf("the first reading is written and broadcast: emits=%d cache=%s", e.emits.Load(), cachedAt(t, e, key))
	}

	again := statuslineReading(10, reset, now.Add(-2*time.Second))
	e.s.Set("local", "claude", again)
	if e.emits.Load() != 1 || cachedAt(t, e, key) != first.UpdatedAt {
		t.Fatalf("an identical reading must not write or broadcast again: emits=%d cache=%s", e.emits.Load(), cachedAt(t, e, key))
	}
	if got := e.get(t, key).UpdatedAt; got != again.UpdatedAt {
		t.Fatalf("memory must still carry the newest reading time, got %s want %s", got, again.UpdatedAt)
	}

	moved := statuslineReading(11, reset, now.Add(-time.Second))
	e.s.Set("local", "claude", moved)
	if e.emits.Load() != 2 || cachedAt(t, e, key) != moved.UpdatedAt {
		t.Fatalf("a changed reading is written and broadcast at once: emits=%d cache=%s", e.emits.Load(), cachedAt(t, e, key))
	}

	e.s.mu.Lock()
	e.s.flushed[key] = e.s.flushed[key].Add(-RepeatFlushEvery)
	e.s.mu.Unlock()
	late := statuslineReading(11, reset, now)
	e.s.Set("local", "claude", late)
	if e.emits.Load() != 3 || cachedAt(t, e, key) != late.UpdatedAt {
		t.Fatalf("an unchanged reading is still flushed once the interval passes: emits=%d cache=%s", e.emits.Load(), cachedAt(t, e, key))
	}

	usage := late
	usage.Source = "usage-api"
	e.s.Set("local", "claude", usage)
	if e.emits.Load() != 4 {
		t.Fatalf("a reading from another source is never treated as a repeat: emits=%d", e.emits.Load())
	}
}
