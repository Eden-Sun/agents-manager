package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/policy"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	tickInterval     = 10 * time.Second
	currentReadRetry = 2 * time.Second
	backfillRetry    = 30 * time.Second
)

var (
	respawnRetry = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 60 * time.Second}
	panicRetry   = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}
)

type TurnEvent struct {
	BotID  string
	TurnID string
	Status string
	Done   bool
}

type FeedItem struct {
	Event  *TurnEvent
	Lagged uint64
}

type TurnFeed interface {
	Subscribe() (<-chan FeedItem, func())
}

type Segments interface {
	ClassifyRoles(ctx context.Context) error
	CoalescePatrol(ctx context.Context) error
	ResponderUnavailable(ctx context.Context) bool
	ReassignStaleApprovals(ctx context.Context, responderUnavailable bool)
	ResponderNotify(ctx context.Context)
	Watchdog(ctx context.Context)
	ResponderWatchdog(ctx context.Context)
	IdleSleep(ctx context.Context)
	PrimaryKeepWarm(ctx context.Context)
}

type RuntimeDeps struct {
	Feed      TurnFeed
	Segments  Segments
	Timing    *policy.Recorder
	StartedAt func() *time.Time
	Tick      time.Duration
	Retry     time.Duration
	Respawn   []time.Duration
	Panic     []time.Duration
	Backfill  time.Duration
}

var ErrMissingRuntimeDeps = errors.New("supervisor controller runtime: missing dependencies")

type Runtime struct {
	c        *Controller
	d        RuntimeDeps
	live     atomic.Int64
	ticking  atomic.Bool
	classify ClassifyFailures
	wg       sync.WaitGroup

	mu         sync.Mutex
	backfilled map[string]struct{}
}

func NewRuntime(c *Controller, d RuntimeDeps) (*Runtime, error) {
	var missing []string
	if c == nil {
		missing = append(missing, "Controller")
	}
	if d.Feed == nil {
		missing = append(missing, "Feed")
	}
	if d.Segments == nil {
		missing = append(missing, "Segments")
	}
	if d.Timing == nil {
		missing = append(missing, "Timing")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrMissingRuntimeDeps, strings.Join(missing, ", "))
	}
	if d.Tick <= 0 {
		d.Tick = tickInterval
	}
	if d.Retry <= 0 {
		d.Retry = currentReadRetry
	}
	if len(d.Respawn) == 0 {
		d.Respawn = respawnRetry
	}
	if len(d.Panic) == 0 {
		d.Panic = panicRetry
	}
	if d.Backfill <= 0 {
		d.Backfill = backfillRetry
	}
	if d.StartedAt == nil {
		d.StartedAt = func() *time.Time { return nil }
	}
	r := &Runtime{c: c, d: d, backfilled: map[string]struct{}{}}
	r.live.Store(-1)
	return r, nil
}

func (r *Runtime) LiveGeneration() int64 { return r.live.Load() }

func (r *Runtime) ClassifyFailures() uint32 { return r.classify.Load() }

func (r *Runtime) Wait() { r.wg.Wait() }

func (r *Runtime) Spawn(ctx context.Context, generation int64) bool {
	if ctx.Err() != nil {
		return false
	}
	for {
		cur := r.live.Load()
		if cur >= generation {
			return false
		}
		if r.live.CompareAndSwap(cur, generation) {
			break
		}
	}
	r.wg.Add(1)
	go func() {
		defer gosafe.Recover("controller.Runtime.Spawn")
		defer r.wg.Done()
		defer r.live.CompareAndSwap(generation, -1)
		r.restartLoop(ctx, generation)
	}()
	return true
}

func (r *Runtime) restartLoop(ctx context.Context, generation int64) {
	failures := 0
	for ctx.Err() == nil {
		panicked := r.runOnce(ctx, generation)
		if !panicked {
			return
		}
		delay := r.d.Panic[min(failures, len(r.d.Panic)-1)]
		failures++
		r.c.d.Log.Error("background loop panicked; restarting", "loop_name", "supervisor controller", "retry_ms", delay.Milliseconds())
		if !sleepCtx(ctx, delay) {
			return
		}
	}
}

func (r *Runtime) runOnce(ctx context.Context, generation int64) (panicked bool) {
	defer func() {
		if v := recover(); v != nil {
			r.c.d.Log.Error("supervisor controller panicked", "generation", generation, "panic", v)
			panicked = true
		}
	}()
	r.loop(ctx, generation)
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (r *Runtime) loop(ctx context.Context, generation int64) {
	feed, cancel := r.d.Feed.Subscribe()
	defer cancel()
	sched := newTickSchedule(time.Now(), r.d.Tick)
	tick := time.NewTimer(0)
	defer tick.Stop()
	r.c.Reconcile(ctx)
	for {
		ok, err := r.c.Current(ctx, generation)
		switch {
		case err != nil:
			r.c.d.Log.Warn("supervisor generation could not be read; skipping this controller tick", "error", err, "generation", generation)
			if !sleepCtx(ctx, r.d.Retry) {
				return
			}
			continue
		case !ok:
			r.c.d.Log.Info("supervisor controller retiring: newer generation took over", "generation", generation)
			return
		}
		select {
		case <-ctx.Done():
			return
		case item, open := <-feed:
			if !open {
				return
			}
			if item.Event != nil {
				r.HandleTurnEvent(ctx, *item.Event)
			} else {
				r.c.d.Log.Warn("supervisor missed turn events; reconciling from the database", "dropped", item.Lagged)
				r.c.Reconcile(ctx)
			}
		case <-tick.C:
			next := sched.fired(time.Now())
			r.TickOnce(ctx)
			tick.Reset(time.Until(next))
		}
	}
}

const missedTickSlack = 5 * time.Millisecond

type tickSchedule struct {
	deadline time.Time
	period   time.Duration
}

func newTickSchedule(start time.Time, period time.Duration) *tickSchedule {
	return &tickSchedule{deadline: start, period: period}
}

func (s *tickSchedule) fired(now time.Time) time.Time {
	if now.After(s.deadline.Add(missedTickSlack)) {
		s.deadline = now.Add(s.period)
	} else {
		s.deadline = s.deadline.Add(s.period)
	}
	return s.deadline
}

func (r *Runtime) HandleTurnEvent(ctx context.Context, ev TurnEvent) {
	if !ev.Done || r.c.IsManager(ctx, ev.BotID) {
		return
	}
	r.c.OnTurnDone(ctx, ev.TurnID, ev.Status)
	r.c.LateReplyForTurn(ctx, ev.TurnID, ev.Status)
}

func (r *Runtime) seg(ctx context.Context, name string, f func()) {
	if ctx.Err() != nil {
		return
	}
	started := time.Now()
	f()
	took := time.Since(started)
	r.d.Timing.Record(policy.SegmentKey(name), took)
	if policy.ShouldLogSegment(took) {
		r.c.d.Log.Warn("supervisor tick segment was slow", "segment", name, "took_ms", took.Milliseconds())
	}
}

func (r *Runtime) TickOnce(ctx context.Context) bool {
	if !r.ticking.CompareAndSwap(false, true) {
		return false
	}
	defer r.ticking.Store(false)
	started := time.Now()
	s := r.d.Segments
	r.seg(ctx, "quota_policy", func() { r.tickQuotaPolicy(ctx) })
	r.seg(ctx, "reconcile", func() { r.c.Reconcile(ctx) })
	r.seg(ctx, "resume_quota_blocked", func() { r.c.ResumeQuotaBlocked(ctx) })
	r.seg(ctx, "block_stale_queues", func() { r.c.BlockStaleQueues(ctx) })
	r.seg(ctx, "judge_stuck_sweep", func() {
		if err := r.c.d.Judge.StuckSweep(ctx); err != nil {
			r.c.d.Log.Warn("judge stuck sweep failed", "error", err)
		}
	})
	r.seg(ctx, "drain_queue", func() { r.c.DrainQueue(ctx) })
	r.seg(ctx, "recover_unacked", func() { r.c.RecoverUnacked(ctx) })
	var classifyErr error
	r.seg(ctx, "roles_classify", func() { classifyErr = s.ClassifyRoles(ctx) })
	if ctx.Err() == nil {
		r.c.NoteClassifyResult(&r.classify, classifyErr)
	}
	r.seg(ctx, "roles_coalesce_patrol", func() {
		if err := s.CoalescePatrol(ctx); err != nil {
			r.c.d.Log.Warn("巡檢的重複事件沒合併成功（roles::coalesce_patrol 失敗）", "error", err)
		}
	})
	var unavailable bool
	r.seg(ctx, "responder_unavailable", func() { unavailable = s.ResponderUnavailable(ctx) })
	r.seg(ctx, "reassign_stale_approvals", func() { s.ReassignStaleApprovals(ctx, unavailable) })
	r.seg(ctx, "notify", func() { r.c.Notify(ctx) })
	r.seg(ctx, "responder_notify", func() { s.ResponderNotify(ctx) })
	r.seg(ctx, "watchdog", func() { s.Watchdog(ctx) })
	r.seg(ctx, "responder_watchdog", func() { s.ResponderWatchdog(ctx) })
	r.seg(ctx, "idle_sleep", func() { s.IdleSleep(ctx) })
	r.seg(ctx, "primary_keep_warm", func() { s.PrimaryKeepWarm(ctx) })
	took := time.Since(started)
	r.d.Timing.Record(policy.TickTotal, took)
	if policy.ShouldLogTick(took) {
		r.c.d.Log.Warn("supervisor tick took longer than one heartbeat", "took_ms", took.Milliseconds(), "budget_ms", policy.SlowTick.Milliseconds())
	}
	return true
}

func (r *Runtime) tickQuotaPolicy(ctx context.Context) {
	unlock, err := r.c.d.Lock.Lock(ctx)
	if err != nil {
		return
	}
	defer unlock()
	_, err = r.c.ApplyQuotaPolicy(ctx)
	var lc *ports.LcError
	if err != nil && !(errors.As(err, &lc) && lc.Kind == ports.LcConflict) {
		r.c.d.Log.Warn("supervisor quota policy failed", "error", err)
	}
}

func (r *Runtime) Respawn(ctx context.Context) {
	sup, err := store.GetOrInit(ctx, r.c.d.Store)
	if err == nil {
		if sup.BotID != nil {
			r.Spawn(ctx, sup.Generation)
		}
		return
	}
	r.c.d.Log.Warn("cannot read the supervisor row at startup; the AGM controller will be retried in the background", "error", err)
	r.wg.Add(1)
	go func() {
		defer gosafe.Recover("controller.Runtime.Respawn")
		defer r.wg.Done()
		for attempt := 0; ; attempt++ {
			if !sleepCtx(ctx, r.d.Respawn[min(attempt, len(r.d.Respawn)-1)]) {
				return
			}
			sup, err := store.GetOrInit(ctx, r.c.d.Store)
			if err != nil {
				r.c.d.Log.Warn("supervisor row still unreadable; will retry", "attempt", attempt, "error", err)
				continue
			}
			r.c.d.Log.Info("supervisor row readable again; starting the AGM controller", "attempt", attempt)
			if sup.BotID != nil {
				r.Spawn(ctx, sup.Generation)
			}
			return
		}
	}()
}

func (r *Runtime) BackfillQuotaLimitsOnce(ctx context.Context, host string) {
	r.mu.Lock()
	if _, done := r.backfilled[host]; done {
		r.mu.Unlock()
		return
	}
	r.backfilled[host] = struct{}{}
	r.mu.Unlock()
	if err := r.c.BackfillQuotaLimits(ctx, host, r.d.StartedAt()); err != nil {
		r.c.d.Log.Warn("開機回填讀不到它要的東西：這台主機這一輪不算回填完，稍後重跑", "host", host, "error", err)
		r.mu.Lock()
		delete(r.backfilled, host)
		r.mu.Unlock()
		r.retryBackfill(ctx, host)
	}
}

func (r *Runtime) retryBackfill(ctx context.Context, host string) {
	if ctx.Err() != nil {
		return
	}
	r.wg.Add(1)
	go func() {
		defer gosafe.Recover("controller.Runtime.retryBackfill")
		defer r.wg.Done()
		if sleepCtx(ctx, r.d.Backfill) {
			r.BackfillQuotaLimitsOnce(ctx, host)
		}
	}()
}
