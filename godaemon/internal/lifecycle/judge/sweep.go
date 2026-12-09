package judge

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	SweepMaxPerRound  = 10
	SweepSeenCooldown = 120 * time.Second
)

type Sweeper struct {
	svc  *Service
	busy atomic.Bool
	mu   sync.Mutex
	seen map[string]time.Time
}

func NewSweeper(svc *Service) *Sweeper {
	return &Sweeper{svc: svc, seen: map[string]time.Time{}}
}

func (w *Sweeper) Tick(ctx context.Context, spawn Spawner, cfg func(context.Context) Config, deps StuckDeps) {
	if !w.busy.CompareAndSwap(false, true) {
		return
	}
	spawn.Go(context.WithoutCancel(ctx), "judge task", func(bg context.Context) {
		defer w.busy.Store(false)
		w.Round(bg, cfg(bg), deps, time.Now())
	})
}

func (w *Sweeper) Round(ctx context.Context, cfg Config, deps StuckDeps, now time.Time) {
	if !cfg.Enabled {
		return
	}
	cands, err := StuckCandidates(ctx, w.svc.store, now, StuckAfterSecs)
	if err != nil {
		return
	}
	for _, c := range w.pick(cands, now) {
		_, _ = w.svc.InspectStuck(ctx, cfg, deps, c)
	}
}

func (w *Sweeper) pick(cands []Stuck, now time.Time) []Stuck {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, at := range w.seen {
		if now.Sub(at) >= SweepSeenCooldown {
			delete(w.seen, id)
		}
	}
	var due []Stuck
	for _, c := range cands {
		if len(due) == SweepMaxPerRound {
			break
		}
		if _, ok := w.seen[c.TurnID]; ok {
			continue
		}
		w.seen[c.TurnID] = now
		due = append(due, c)
	}
	return due
}

type CollisionSpawner struct {
	svc   *Service
	spawn Spawner
	cfg   func(context.Context) Config
}

func NewCollisionSpawner(svc *Service, spawn Spawner, cfg func(context.Context) Config) *CollisionSpawner {
	return &CollisionSpawner{svc: svc, spawn: spawn, cfg: cfg}
}

func (c *CollisionSpawner) ScheduleAssignment(ctx context.Context, deps CollisionDeps, assignmentID string) {
	c.spawn.Go(context.WithoutCancel(ctx), "judge same_work", func(bg context.Context) {
		_ = c.svc.CheckAssignment(bg, c.cfg(bg), deps, assignmentID)
	})
}

func (c *CollisionSpawner) ScheduleClaim(ctx context.Context, deps CollisionDeps, ask ClaimAsk) {
	c.spawn.Go(context.WithoutCancel(ctx), "judge claim", func(bg context.Context) {
		_ = c.svc.CheckClaim(bg, c.cfg(bg), deps, ask)
	})
}

func (c *CollisionSpawner) ScheduleReport(ctx context.Context, deps ReportDeps, settled ReportSettled) {
	if settled.TurnStatus != "completed" {
		return
	}
	report := ""
	if settled.Result != nil {
		report = strings.TrimSpace(*settled.Result)
	}
	if report == "" || !c.cfg(ctx).Enabled {
		return
	}
	smp := ReportSample{AssignmentID: settled.AssignmentID, BotID: settled.BotID, TurnID: settled.TurnID, Report: report}
	c.spawn.Go(context.WithoutCancel(ctx), "judge report", func(bg context.Context) {
		_, _ = c.svc.ObserveReport(bg, c.cfg(bg), deps, smp)
	})
}
