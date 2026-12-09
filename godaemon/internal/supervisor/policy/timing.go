package policy

import (
	"sort"
	"sync"
	"time"
)

const (
	TimingWindow     = time.Hour
	TimingMaxSamples = 2000

	SlowSegment  = 2 * time.Second
	SlowTick     = 10 * time.Second
	SlowLockWait = time.Second

	TickTotal = "tick:_total"
)

func SegmentKey(name string) string { return "tick:" + name }

func LockWaitKey(site string) string { return "lock:wait:" + site }

func LockHoldKey(site string) string { return "lock:hold:" + site }

type sample struct {
	at time.Time
	ms uint64
}

type Stat struct {
	Count int
	P50   uint64
	P95   uint64
	Max   uint64
}

type Recorder struct {
	mu   sync.Mutex
	now  func() time.Time
	keys map[string][]sample
}

func NewRecorder(now func() time.Time) *Recorder {
	return &Recorder{now: now, keys: make(map[string][]sample)}
}

func (r *Recorder) Record(key string, took time.Duration) {
	now := r.now()
	ms := uint64(0)
	if took > 0 {
		ms = uint64(took.Milliseconds())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	q := append(r.keys[key], sample{at: now, ms: ms})
	for len(q) > 0 && now.Sub(q[0].at) > TimingWindow {
		q = q[1:]
	}
	for len(q) > TimingMaxSamples {
		q = q[1:]
	}
	r.keys[key] = q
}

func Percentile(sorted []uint64, p int) uint64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := (len(sorted)*p+99)/100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx > len(sorted)-1 {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func (r *Recorder) Snapshot(now time.Time) map[string]Stat {
	copied := make(map[string][]uint64)
	r.mu.Lock()
	for key, q := range r.keys {
		var ms []uint64
		for _, s := range q {
			if now.Sub(s.at) <= TimingWindow {
				ms = append(ms, s.ms)
			}
		}
		copied[key] = ms
	}
	r.mu.Unlock()
	out := make(map[string]Stat, len(copied))
	for key, ms := range copied {
		if len(ms) == 0 {
			continue
		}
		sort.Slice(ms, func(i, j int) bool { return ms[i] < ms[j] })
		out[key] = Stat{Count: len(ms), P50: Percentile(ms, 50), P95: Percentile(ms, 95), Max: ms[len(ms)-1]}
	}
	return out
}

func (r *Recorder) SnapshotJSON(now time.Time) map[string]any {
	stats := make(map[string]any)
	for key, s := range r.Snapshot(now) {
		stats[key] = map[string]any{
			"count":  s.Count,
			"p50_ms": s.P50,
			"p95_ms": s.P95,
			"max_ms": s.Max,
		}
	}
	return map[string]any{"window_secs": int64(TimingWindow / time.Second), "stats": stats}
}

func ShouldLogSegment(took time.Duration) bool { return took >= SlowSegment }

func ShouldLogTick(took time.Duration) bool { return took >= SlowTick }

func ShouldLogLockWait(waited time.Duration) bool { return waited >= SlowLockWait }
