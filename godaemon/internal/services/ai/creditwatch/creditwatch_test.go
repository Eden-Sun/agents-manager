package creditwatch

import (
	"testing"
	"time"
)

func TestFirstExhaustionNotifiesOnceUntilCleared(t *testing.T) {
	w := New()
	calls := 0
	w.OnFirst = func() { calls++ }
	if !w.Record() || calls != 1 {
		t.Fatal("first record must notify once", calls)
	}
	if w.Record() || calls != 1 {
		t.Fatal("same exhaustion must not notify again", calls)
	}
	if w.Snapshot() == nil {
		t.Fatal("snapshot must carry the detection time")
	}
	w.Clear()
	if w.Snapshot() != nil {
		t.Fatal("clear must drop the state")
	}
	if !w.Record() || calls != 2 {
		t.Fatal("exhaustion after a clear must notify again", calls)
	}
}

func TestWatcherUsesInjectedClock(t *testing.T) {
	w := New()
	at := time.Date(2026, 12, 13, 1, 2, 3, 0, time.UTC)
	w.now = func() time.Time { return at }
	w.Record()
	if got := w.Snapshot(); got == nil || !got.Equal(at) {
		t.Fatalf("snapshot = %v, want %v", got, at)
	}
	got := w.Snapshot()
	*got = at.Add(time.Hour)
	if again := w.Snapshot(); again == nil || !again.Equal(at) {
		t.Fatalf("snapshot must be a copy, got %v", again)
	}
}
