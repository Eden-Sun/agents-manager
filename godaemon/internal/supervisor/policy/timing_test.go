package policy

import (
	"testing"
	"time"
)

func clock(at time.Time) (func() time.Time, *time.Time) {
	cur := at
	return func() time.Time { return cur }, &cur
}

func TestPercentilesPickASampleThatReallyHappened(t *testing.T) {
	var hundred []uint64
	for i := uint64(1); i <= 100; i++ {
		hundred = append(hundred, i)
	}
	cases := []struct {
		s    []uint64
		p    int
		want uint64
	}{
		{hundred, 50, 50}, {hundred, 95, 95}, {hundred, 100, 100},
		{[]uint64{7}, 50, 7}, {[]uint64{7}, 95, 7},
		{nil, 50, 0}, {[]uint64{1, 2, 3}, 95, 3}, {[]uint64{1, 2, 3}, 50, 2},
	}
	for _, c := range cases {
		if got := Percentile(c.s, c.p); got != c.want {
			t.Fatalf("Percentile(p=%d) = %d want %d", c.p, got, c.want)
		}
	}
}

func TestSnapshotReportsP50P95AndMaxAndOnlyStats(t *testing.T) {
	now, _ := clock(time.Unix(1_000_000, 0))
	r := NewRecorder(now)
	for _, ms := range []int{10, 20, 30, 40, 1000} {
		r.Record("tick:demo", time.Duration(ms)*time.Millisecond)
	}
	s := r.Snapshot(now())["tick:demo"]
	if s.Count != 5 || s.P50 != 30 || s.P95 != 1000 || s.Max != 1000 {
		t.Fatalf("stat = %+v", s)
	}
	j := r.SnapshotJSON(now())
	if j["window_secs"] != int64(3600) {
		t.Fatalf("window_secs = %v", j["window_secs"])
	}
	if _, ok := j["stats"].(map[string]any)["tick:demo"].(map[string]any)["samples"]; ok {
		t.Fatal("stats must not expose samples")
	}
}

func TestKeysAreCountedSeparately(t *testing.T) {
	now, _ := clock(time.Unix(1_000_000, 0))
	r := NewRecorder(now)
	r.Record("lock:wait:a.go", 5*time.Millisecond)
	r.Record("lock:wait:a.go", 15*time.Millisecond)
	r.Record("lock:hold:a.go", 900*time.Millisecond)
	snap := r.Snapshot(now())
	if snap["lock:wait:a.go"].Count != 2 || snap["lock:wait:a.go"].Max != 15 {
		t.Fatalf("wait = %+v", snap["lock:wait:a.go"])
	}
	if snap["lock:hold:a.go"].Max != 900 {
		t.Fatalf("hold = %+v", snap["lock:hold:a.go"])
	}
}

func TestSamplesAreCappedPerKeyAndDropOldest(t *testing.T) {
	now, _ := clock(time.Unix(1_000_000, 0))
	r := NewRecorder(now)
	for i := 0; i < TimingMaxSamples+500; i++ {
		r.Record("tick:flood", time.Duration(i)*time.Millisecond)
	}
	s := r.Snapshot(now())["tick:flood"]
	if s.Count != TimingMaxSamples {
		t.Fatalf("count = %d", s.Count)
	}
	if s.Max != uint64(TimingMaxSamples+499) {
		t.Fatalf("max = %d", s.Max)
	}
}

func TestSamplesOlderThanTheWindowAreDropped(t *testing.T) {
	now, cur := clock(time.Unix(1_000_000, 0))
	r := NewRecorder(now)
	r.Record("tick:old", 5*time.Millisecond)
	*cur = cur.Add(TimingWindow + time.Second)
	r.Record("tick:old", 7*time.Millisecond)
	if s := r.Snapshot(now())["tick:old"]; s.Count != 1 || s.Max != 7 {
		t.Fatalf("stat = %+v", s)
	}
}

func TestOnlyALongLockWaitIsLoggedAndTheThresholdIsInclusive(t *testing.T) {
	if ShouldLogLockWait(SlowLockWait - time.Millisecond) {
		t.Fatal("short waits are not logged")
	}
	if !ShouldLogLockWait(SlowLockWait) {
		t.Fatal("exactly the threshold is logged")
	}
	if ShouldLogSegment(SlowSegment-time.Millisecond) || !ShouldLogSegment(SlowSegment) {
		t.Fatal("segment threshold")
	}
	if ShouldLogTick(SlowTick-time.Millisecond) || !ShouldLogTick(SlowTick) {
		t.Fatal("tick threshold")
	}
}

func TestKeyNamesStayStable(t *testing.T) {
	if SegmentKey("controller") != "tick:controller" || LockWaitKey("a.go") != "lock:wait:a.go" || LockHoldKey("a.go") != "lock:hold:a.go" {
		t.Fatal("key names are part of the health contract")
	}
	if TickTotal != "tick:_total" {
		t.Fatal("tick total key")
	}
}
