package creditwatch

import (
	"testing"
	"time"
)

func TestFirstExhaustionNotifiesOnceUntilCleared(t *testing.T) {
	w := New()
	var seen []string
	w.OnFirst = func(provider string) { seen = append(seen, provider) }
	if !w.Record(ProviderOpenAI) || len(seen) != 1 || seen[0] != ProviderOpenAI {
		t.Fatal("first record must notify once with its provider", seen)
	}
	if w.Record(ProviderOpenAI) || len(seen) != 1 {
		t.Fatal("same exhaustion must not notify again", seen)
	}
	if w.Snapshot(ProviderOpenAI) == nil {
		t.Fatal("snapshot must carry the detection time")
	}
	w.Clear(ProviderOpenAI)
	if w.Snapshot(ProviderOpenAI) != nil {
		t.Fatal("clear must drop the state")
	}
	if !w.Record(ProviderOpenAI) || len(seen) != 2 {
		t.Fatal("exhaustion after a clear must notify again", seen)
	}
}

func TestProvidersAreIndependent(t *testing.T) {
	w := New()
	w.Record(ProviderOpenAI)
	if w.Snapshot(ProviderGemini) != nil {
		t.Fatal("gemini must not inherit openai exhaustion")
	}
	if !w.Record(ProviderGemini) {
		t.Fatal("gemini first record must count on its own")
	}
	w.Clear(ProviderOpenAI)
	if w.Snapshot(ProviderOpenAI) != nil || w.Snapshot(ProviderGemini) == nil {
		t.Fatal("clearing one provider must leave the other untouched")
	}
}

func TestWatcherUsesInjectedClock(t *testing.T) {
	w := New()
	at := time.Date(2026, 12, 13, 1, 2, 3, 0, time.UTC)
	w.now = func() time.Time { return at }
	w.Record(ProviderOpenAI)
	if got := w.Snapshot(ProviderOpenAI); got == nil || !got.Equal(at) {
		t.Fatalf("snapshot = %v, want %v", got, at)
	}
	got := w.Snapshot(ProviderOpenAI)
	*got = at.Add(time.Hour)
	if again := w.Snapshot(ProviderOpenAI); again == nil || !again.Equal(at) {
		t.Fatalf("snapshot must be a copy, got %v", again)
	}
}
