package health

import (
	"math"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/rstime"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const MaxAttempts int64 = 5

var backoffTable = [...]int64{30, 60, 120, 300}

const isoLayout = "2006-01-02T15:04:05.000Z"

const maxIsoSecs = math.MaxInt64 / int64(time.Second)

func BackoffSecs(failures int64) int64 {
	return backoffTable[min(max(failures, 0), int64(len(backoffTable)-1))]
}

func IsoIn(clock ports.Clock, secs int64) string {
	now := clock.Now().UTC()
	if secs > maxIsoSecs || secs < -maxIsoSecs {
		return now.Format(isoLayout)
	}
	return now.Add(time.Duration(secs) * time.Second).Format(isoLayout)
}

type Plan int

const (
	PlanIdle Plan = iota
	PlanWaitSchedule
	PlanWait
	PlanStart
	PlanGaveUp
)

type Watched struct {
	Configured   bool
	Wanted       bool
	WaitingQuota bool
	Attempts     int64
	NextAt       *string
}

func PlanFor(w Watched, liveness string, nowPast func(string) bool) Plan {
	if !w.Configured || !w.Wanted || w.WaitingQuota {
		return PlanIdle
	}
	if liveness != "stopped" {
		return PlanIdle
	}
	if w.Attempts >= MaxAttempts {
		return PlanGaveUp
	}
	switch {
	case w.NextAt == nil:
		return PlanWaitSchedule
	case !nowPast(*w.NextAt):
		return PlanWait
	default:
		return PlanStart
	}
}

func PlanManager(s store.Supervisor, liveness string, nowPast func(string) bool) Plan {
	return PlanFor(Watched{
		Configured:   s.BotID != nil,
		Wanted:       s.WantsRunning(),
		WaitingQuota: s.Status == "waiting_quota",
		Attempts:     s.WatchdogAttempts,
		NextAt:       s.WatchdogNextAt,
	}, liveness, nowPast)
}

type deadline struct {
	at  string
	due ports.MonoTime
}

type DeadlineCache struct {
	mu      sync.Mutex
	entries map[string]deadline
}

func (c *DeadlineCache) schedule(lane, at string, due ports.MonoTime) {
	if c.entries == nil {
		c.entries = map[string]deadline{}
	}
	c.entries[lane] = deadline{at: at, due: due}
}

func (c *DeadlineCache) clear(lane string) {
	delete(c.entries, lane)
}

func (c *DeadlineCache) pastAt(lane, at string, wall time.Time, mono ports.MonoTime) bool {
	parsed, ok := rstime.ParseRFC3339(at)
	if !ok {
		return true
	}
	if parsed.Compare(rstime.Time{Instant: wall}) <= 0 {
		return true
	}
	if e, ok := c.entries[lane]; ok && e.at == at {
		return mono >= e.due
	}
	remaining := wallRemaining(parsed, wall)
	if int64(remaining) > math.MaxInt64-int64(mono) {
		return false
	}
	due := mono + ports.MonoTime(remaining)
	c.schedule(lane, at, due)
	return mono >= due
}

func wallRemaining(t rstime.Time, wall time.Time) time.Duration {
	ts, tn := t.Split()
	ws, wn := rstime.Time{Instant: wall}.Split()
	d := time.Duration(ts-ws)*time.Second + time.Duration(tn-wn)
	return max(d, 0)
}

func (c *DeadlineCache) Past(clock ports.Clock, lane, at string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pastAt(lane, at, clock.Now(), clock.MonoNow())
}

func (c *DeadlineCache) Remember(clock ports.Clock, lane, at string, delay time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.schedule(lane, at, clock.MonoNow()+ports.MonoTime(delay))
}

func (c *DeadlineCache) Clear(lane string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clear(lane)
}
