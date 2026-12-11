package supapi

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/supervisor/store"
)

const (
	controllerTick   = 10 * time.Second
	currentReadRetry = 2 * time.Second
	controllerName   = "supervisor controller"
	startupRetryName = "supervisor controller startup retry"
)

var RespawnRetry = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 60 * time.Second}

var panicRetry = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second}

var LiveGeneration atomic.Int64

func init() {
	LiveGeneration.Store(-1)
}

type Spawner interface {
	Go(ctx context.Context, name string, fn func(context.Context))
	SpawnRestartable(name string, factory func(context.Context))
	Shutdown() <-chan struct{}
}

type LoopController interface {
	Reconcile(ctx context.Context)
	Tick(ctx context.Context)
	OnTurnDone(ctx context.Context, turnID, status string)
	LateReplyForTurn(ctx context.Context, turnID, status string)
}

type Loop struct {
	Store      *db.CoreStore
	Spawner    Spawner
	Turns      *eventbus.TurnBus
	Controller LoopController

	tick       time.Duration
	readRetry  time.Duration
	panicDelay []time.Duration
	enter      func(generation int64)
	readFailed func()
	retired    func(generation int64)
	after      func(d time.Duration) <-chan time.Time
	retryEnded func()
}

func (l *Loop) wait(ctx context.Context, d time.Duration) bool {
	if l.after != nil {
		select {
		case <-ctx.Done():
			return false
		case <-l.after(d):
			return true
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (l *Loop) tickEvery() time.Duration {
	if l.tick > 0 {
		return l.tick
	}
	return controllerTick
}

func (l *Loop) readRetryEvery() time.Duration {
	if l.readRetry > 0 {
		return l.readRetry
	}
	return currentReadRetry
}

func (l *Loop) panicDelays() []time.Duration {
	if len(l.panicDelay) > 0 {
		return l.panicDelay
	}
	return panicRetry
}

func shuttingDown(sp Spawner) bool {
	select {
	case <-sp.Shutdown():
		return true
	default:
		return false
	}
}

func (l *Loop) Spawn(generation int64) {
	if shuttingDown(l.Spawner) {
		return
	}
	if LiveGeneration.Swap(generation) == generation {
		return
	}
	l.Spawner.Go(context.Background(), controllerName, func(ctx context.Context) {
		defer func() {
			LiveGeneration.CompareAndSwap(generation, -1)
			if l.retired != nil {
				l.retired(generation)
			}
		}()
		l.restartLoop(ctx, generation)
	})
}

func (l *Loop) restartLoop(ctx context.Context, generation int64) {
	delays := l.panicDelays()
	for failures := 0; ctx.Err() == nil; failures++ {
		if !l.runGuarded(ctx, generation) {
			return
		}
		t := time.NewTimer(delays[min(failures, len(delays)-1)])
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (l *Loop) runGuarded(ctx context.Context, generation int64) (panicked bool) {
	defer func() {
		if r := recover(); r != nil {
			panicked = true
			slog.Error("background loop panicked; restarting", "loop", controllerName, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	l.controllerLoop(ctx, generation)
	return false
}

func isCurrentGeneration(ctx context.Context, s *db.CoreStore, generation int64) (bool, error) {
	sup, err := store.GetOrInit(ctx, s)
	if err != nil {
		return false, err
	}
	return sup.Generation == generation, nil
}

func (l *Loop) controllerLoop(ctx context.Context, generation int64) {
	if l.enter != nil {
		l.enter(generation)
	}
	rx := l.Turns.Subscribe()
	defer rx.Close()
	tick := time.NewTimer(0)
	defer tick.Stop()
	l.Controller.Reconcile(ctx)
	for {
		ok, err := isCurrentGeneration(ctx, l.Store, generation)
		if err != nil {
			if l.readFailed != nil {
				l.readFailed()
			}
			slog.Warn("supervisor generation could not be read; skipping this controller tick", "error", err, "generation", generation)
			t := time.NewTimer(l.readRetryEvery())
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			continue
		}
		if !ok {
			slog.Info("supervisor controller retiring: newer generation took over", "generation", generation)
			return
		}
		if !l.step(ctx, rx, tick) {
			return
		}
	}
}

func (l *Loop) step(ctx context.Context, rx *eventbus.Receiver[eventbus.TurnEvent], tick *time.Timer) bool {
	for {
		ev, wake, err := rx.Poll()
		var lagged *eventbus.LaggedError
		switch {
		case err == nil:
			l.handleTurnEvent(ctx, ev)
			return true
		case errors.As(err, &lagged):
			slog.Warn("supervisor missed turn events; reconciling from the database", "dropped", lagged.Missed)
			l.Controller.Reconcile(ctx)
			return true
		case !errors.Is(err, eventbus.ErrEmpty):
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		case <-tick.C:
			tick.Reset(l.tickEvery())
			l.Controller.Tick(ctx)
			return true
		}
	}
}

func (l *Loop) handleTurnEvent(ctx context.Context, ev eventbus.TurnEvent) {
	if !ev.IsDone() {
		return
	}
	if isManager(ctx, l.Store, string(ev.BotID)) {
		return
	}
	l.Controller.OnTurnDone(ctx, string(ev.TurnID), ev.Status)
	l.Controller.LateReplyForTurn(ctx, string(ev.TurnID), ev.Status)
}

func isManager(ctx context.Context, s *db.CoreStore, botID string) bool {
	role, err := store.RoleOfBot(ctx, s, botID)
	return err == nil && role != nil
}

func (l *Loop) Respawn(ctx context.Context) {
	l.RespawnWith(ctx, RespawnRetry)
}

func (l *Loop) RespawnWith(ctx context.Context, delays []time.Duration) {
	sup, err := store.GetOrInit(ctx, l.Store)
	if err == nil {
		if sup.BotID != nil {
			l.Spawn(sup.Generation)
		}
		return
	}
	slog.Warn("cannot read the supervisor row at startup; the AGM controller will be retried in the background", "error", err)
	l.Spawner.SpawnRestartable(startupRetryName, func(ctx context.Context) {
		for attempt := 0; ; attempt++ {
			if !l.wait(ctx, delays[min(attempt, len(delays)-1)]) {
				return
			}
			sup, err := store.GetOrInit(ctx, l.Store)
			if err != nil {
				slog.Warn("supervisor row still unreadable; will retry", "attempt", attempt, "error", err)
				continue
			}
			slog.Info("supervisor row readable again; starting the AGM controller", "attempt", attempt)
			if sup.BotID != nil {
				l.Spawn(sup.Generation)
			}
			if l.retryEnded != nil {
				l.retryEnded()
			}
			return
		}
	})
}
