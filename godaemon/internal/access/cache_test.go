package access

import (
	"testing"
	"time"
)

func TestStateCacheAnswersFromOneFetchInsideTheTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	fetches := 0
	c := &stateCache{fetch: func() State { fetches++; return Enabled }, ttl: time.Second, now: func() time.Time { return now }}
	for range 5 {
		if c.get() != Enabled {
			t.Fatal("cached value lost")
		}
	}
	if fetches != 1 {
		t.Fatalf("fetches = %d, want 1", fetches)
	}
}

func TestStateCacheLetsADisableLandWithinOneTTL(t *testing.T) {
	now := time.Unix(1000, 0)
	on := Enabled
	fetches := 0
	c := &stateCache{fetch: func() State { fetches++; return on }, ttl: time.Second, now: func() time.Time { return now }}
	if c.get() != Enabled {
		t.Fatal("first read should be on")
	}
	on = Disabled
	now = now.Add(999 * time.Millisecond)
	if c.get() != Enabled {
		t.Fatal("inside the TTL the old answer may still stand")
	}
	now = now.Add(time.Millisecond)
	if c.get() != Disabled {
		t.Fatal("at the TTL boundary the disable must be visible")
	}
	if fetches != 2 {
		t.Fatalf("fetches = %d, want 2", fetches)
	}
}

func TestStateCacheMeasuresAgeFromTheStartOfTheFetch(t *testing.T) {
	now := time.Unix(1000, 0)
	slow := func() State { now = now.Add(900 * time.Millisecond); return Enabled }
	c := &stateCache{fetch: slow, ttl: time.Second, now: func() time.Time { return now }}
	c.get()
	fetches := 0
	c.fetch = func() State { fetches++; return Enabled }
	now = now.Add(200 * time.Millisecond)
	c.get()
	if fetches != 1 {
		t.Fatalf("a fetch that took 900ms must not keep its value past 1s from its start; fetches = %d", fetches)
	}
}
