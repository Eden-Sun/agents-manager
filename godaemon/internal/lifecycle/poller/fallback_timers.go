package poller

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type FallbackTimerHost interface {
	CaptureHookless(ctx context.Context, run ports.RunID) error
	AskAnswers(ctx context.Context, bot ports.BotID, run ports.RunID, turn ports.TurnID) error
	CaptureUsageNotices(ctx context.Context, bot ports.BotID, run ports.RunID) error
	CaptureTurnError(ctx context.Context, bot ports.BotID, run ports.RunID) error
}

type TimerGens interface {
	Arm(key string) uint64
	IsCurrent(key string, gen uint64) bool
	Cancel(key string)
	Finish(key string, gen uint64)
}

type FallbackTimerDeps struct {
	Clock    ports.Clock
	Locks    ports.BotLock
	Tasks    ports.BgTasks
	Gens     TimerGens
	State    State
	Fallback Fallback
	Host     FallbackTimerHost
}

type FallbackTimers struct{ d FallbackTimerDeps }

func NewFallbackTimers(d FallbackTimerDeps) *FallbackTimers { return &FallbackTimers{d: d} }

func (t *FallbackTimers) Disarm(_ context.Context, run ports.RunID) { t.d.Gens.Cancel(run) }

func (t *FallbackTimers) Arm(ctx context.Context, run ports.RunID, bot ports.BotID) {
	if b, err := t.d.State.Bot(ctx, bot); err == nil && b != nil && kinds.IsAPI(b.Kind) {
		return
	}
	turn, err := t.d.State.InFlightTurn(ctx, run)
	if err != nil {
		slog.Warn("cannot tell which turn the terminal fallback is for; not arming it", "run_id", run, "error", err)
		return
	}
	armedFor := armedTurn(turn)
	gen := t.d.Gens.Arm(run)
	t.d.Tasks.Go(context.Background(), "terminal-fallback", func(life context.Context) {
		if err := t.d.Clock.Sleep(life, FallbackDelay); err != nil {
			t.d.Gens.Finish(run, gen)
			return
		}
		t.fire(life, run, bot, armedFor, gen)
	})
}

func armedTurn(turn *db.Turn) *ports.TurnID {
	if turn == nil || turn.Delivery != "ok" {
		return nil
	}
	return &turn.ID
}

func (t *FallbackTimers) fire(ctx context.Context, run ports.RunID, bot ports.BotID, armedFor *ports.TurnID, gen uint64) {
	guard, err := t.d.Locks.LockBot(ctx, bot)
	if err != nil {
		t.d.Gens.Finish(run, gen)
		return
	}
	defer guard.Unlock()
	if !t.d.Gens.IsCurrent(run, gen) {
		return
	}
	defer t.d.Gens.Finish(run, gen)
	if r, err := t.d.State.Run(ctx, run); err == nil && r != nil && (r.AgentStatus == "working" || r.AgentStatus == "blocked") {
		return
	}
	done, err := t.d.Fallback.TryFallback(ctx, run, armedFor)
	switch {
	case err != nil:
		slog.Warn("terminal fallback failed", "run_id", run, "error", err)
	case !done:
		if err := t.d.Host.CaptureHookless(ctx, run); err != nil {
			slog.Warn("hookless terminal capture failed", "run_id", run, "error", err)
		}
	case armedFor != nil:
		if err := t.d.Host.AskAnswers(ctx, bot, run, *armedFor); err != nil {
			slog.Warn("ask answers after the terminal fallback failed", "run_id", run, "error", err)
		}
	}
	if err := t.d.Host.CaptureUsageNotices(ctx, bot, run); err != nil {
		slog.Debug("codex notice capture failed", "run_id", run, "error", err)
	}
	if err := t.d.Host.CaptureTurnError(ctx, bot, run); err != nil {
		slog.Debug("turn error capture failed", "run_id", run, "error", err)
	}
}
