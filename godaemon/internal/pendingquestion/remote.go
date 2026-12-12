package pendingquestion

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/transcript"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	FreshFor    = 4 * time.Second
	maxTailRuns = 256
)

type tailSlot struct {
	mu    sync.Mutex
	users int
	has   bool
	at    time.Time
	log   string
	ok    bool
}

type TailCache struct {
	mu    sync.Mutex
	slots map[string]*tailSlot
}

func (c *TailCache) slot(key string, now time.Time) *tailSlot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.slots == nil {
		c.slots = map[string]*tailSlot{}
	}
	if _, ok := c.slots[key]; !ok && len(c.slots) >= maxTailRuns {
		for k, s := range c.slots {
			if s.users > 0 || !s.mu.TryLock() {
				continue
			}
			fresh := s.has && now.Sub(s.at) < FreshFor
			s.mu.Unlock()
			if !fresh {
				delete(c.slots, k)
			}
		}
	}
	s := c.slots[key]
	if s == nil {
		s = &tailSlot{}
		c.slots[key] = s
	}
	s.users++
	return s
}

func (c *TailCache) release(s *tailSlot) {
	c.mu.Lock()
	s.users--
	c.mu.Unlock()
}

func (c *TailCache) ReadThrough(ctx context.Context, key string, clock func() time.Time, fetch func() (string, bool)) (log string, ok, fresh bool) {
	s := c.slot(key, clock())
	defer c.release(s)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.has && clock().Sub(s.at) < FreshFor {
		return s.log, s.ok, false
	}
	if ctx.Err() != nil {
		return "", false, false
	}
	log, ok = fetch()
	if ctx.Err() != nil {
		return "", false, false
	}
	s.has, s.at, s.log, s.ok = true, clock(), log, ok
	return log, ok, true
}

func CacheKey(runID, startedAt string, pane *string, host, hostID string, generation uint64, session string) string {
	p := ""
	if pane != nil {
		p = *pane
	}
	return runID + "\x00" + startedAt + "\x00" + p + "\x00" + host + "\x00" + hostID + "\x00" + strconv.FormatUint(generation, 10) + "\x00" + session
}

type RemoteDeps interface {
	Run(ctx context.Context, id string) (*db.Run, error)
	BotHost(ctx context.Context, botID string) (string, error)
	Fence(ctx context.Context, host string) (*ports.HostFence, error)
	IsCurrent(ctx context.Context, fence ports.HostFence) bool
	LiveSession(ctx context.Context, run db.Run) (string, bool)
	TailForSession(ctx context.Context, bot db.Bot, run db.Run, host, session string, max int64) (string, bool, error)
}

type Remote struct {
	D       RemoteDeps
	Tasks   ports.BgTasks
	Cache   *TailCache
	Clock   func(runID string) time.Time
	Timeout time.Duration
}

func NewRemote(d RemoteDeps, tasks ports.BgTasks) *Remote {
	return &Remote{D: d, Tasks: tasks, Cache: &TailCache{}, Clock: func(string) time.Time { return time.Now() }, Timeout: RemoteReadTimeout}
}

func (r *Remote) liveSession(ctx context.Context, run db.Run) (string, bool) {
	sid, ok := r.D.LiveSession(ctx, run)
	if !ok || !transcript.ValidSessionID(sid) {
		return "", false
	}
	return sid, true
}

func (r *Remote) PendingTail(ctx context.Context, bot db.Bot, run db.Run, host string) (string, bool, bool) {
	if !r.runIsCurrent(ctx, bot, run, host) {
		return "", false, false
	}
	fence, err := r.D.Fence(ctx, host)
	if err != nil || fence == nil {
		return "", false, false
	}
	session, ok := r.liveSession(ctx, run)
	if !ok {
		return "", false, false
	}
	if !r.D.IsCurrent(ctx, *fence) || !r.runIsCurrent(ctx, bot, run, host) {
		return "", false, false
	}
	key := CacheKey(run.ID, run.StartedAt, run.PaneID, host, fence.HostID, fence.Generation, session)
	moved := false
	log, ok, fresh := r.Cache.ReadThrough(ctx, key, func() time.Time { return r.Clock(run.ID) }, func() (string, bool) {
		log, ok := Bounded(ctx, r.Tasks, r.Timeout, func(ctx context.Context) (string, bool, error) {
			return r.D.TailForSession(ctx, bot, run, host, session, TailBytes)
		})
		if !r.D.IsCurrent(ctx, *fence) || !r.runIsCurrent(ctx, bot, run, host) {
			moved = true
			return "", false
		}
		if live, liveOK := r.liveSession(ctx, run); !liveOK || live != session {
			moved = true
			return "", false
		}
		return log, ok
	})
	if moved {
		return "", false, false
	}
	return log, ok, fresh
}

func (r *Remote) RemotePendingTail(ctx context.Context, bot db.Bot, run db.Run, host string, max int64) (string, bool, error) {
	session, ok := r.liveSession(ctx, run)
	if !ok {
		return "", false, nil
	}
	return r.D.TailForSession(ctx, bot, run, host, session, max)
}

func (r *Remote) runIsCurrent(ctx context.Context, bot db.Bot, run db.Run, host string) bool {
	if run.State != "starting" && run.State != "running" {
		return false
	}
	cur, err := r.D.Run(ctx, run.ID)
	if err != nil || cur == nil {
		return false
	}
	if cur.BotID != bot.ID || cur.State != run.State || cur.StartedAt != run.StartedAt || !sameOptional(cur.PaneID, run.PaneID) {
		return false
	}
	current, err := r.D.BotHost(ctx, bot.ID)
	return err == nil && current == host
}

func sameOptional(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
