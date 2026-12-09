package stuckturns

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
)

const (
	IdleMinsDefault uint64 = 5
	IdleMinsEnv            = "AM_STUCK_TURN_IDLE_MINS"
	SweepEvery             = 60 * time.Second
	logTailBytes    int64  = 8 * 1024 * 1024
)

func ParseIdleMins(raw *string) uint64 {
	if raw == nil {
		return IdleMinsDefault
	}
	n, err := strconv.ParseInt(strings.TrimSpace(*raw), 10, 64)
	if err != nil || n <= 0 {
		return IdleMinsDefault
	}
	return uint64(n)
}

func IdleThreshold() time.Duration {
	var raw *string
	if v, ok := os.LookupEnv(IdleMinsEnv); ok {
		raw = &v
	}
	return time.Duration(ParseIdleMins(raw)) * time.Minute
}

type IdleTimers struct {
	mu    sync.Mutex
	since map[ports.RunID]ports.MonoTime
}

func NewIdleTimers() *IdleTimers {
	return &IdleTimers{since: map[ports.RunID]ports.MonoTime{}}
}

func (t *IdleTimers) Observe(run ports.RunID, agentStatus string, at ports.MonoTime) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if agentStatus != "idle" {
		delete(t.since, run)
		return
	}
	if _, ok := t.since[run]; !ok {
		t.since[run] = at
	}
}

func (t *IdleTimers) RetainRuns(active []ports.RunID) {
	t.mu.Lock()
	defer t.mu.Unlock()
	keep := make(map[ports.RunID]bool, len(active))
	for _, id := range active {
		keep[id] = true
	}
	for id := range t.since {
		if !keep[id] {
			delete(t.since, id)
		}
	}
}

func (t *IdleTimers) IdleFor(run ports.RunID, now ports.MonoTime) (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	since, ok := t.since[run]
	if !ok {
		return 0, false
	}
	return max(time.Duration(now-since), 0), true
}

func (t *IdleTimers) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.since)
}

func StuckFor(runIdle time.Duration, sinceSent *time.Duration) time.Duration {
	if sinceSent == nil {
		return 0
	}
	return min(runIdle, *sinceSent)
}

func turnAge(turn db.Turn, nowWall time.Time) *time.Duration {
	at := turn.CreatedAt
	if turn.DeliveredAt != nil {
		at = *turn.DeliveredAt
	}
	parsed, ok := rstime.ParseRFC3339(at)
	if !ok {
		return nil
	}
	age := max(nowWall.Sub(parsed.Instant), 0)
	return &age
}
