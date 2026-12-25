package reconcile

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	freshTurnMaxAge = 120 * time.Second

	sqlAdoptOrphanDelivery = "UPDATE turns SET delivery='unknown', auto_resend=0, delivered_at=COALESCE(delivered_at, ?) WHERE id = ? AND status='in_flight' AND delivery='pending'"
)

type TurnCommands interface {
	AdoptUnboundSendNows(ctx context.Context, boot string) bool
	RearmQueueRetries(ctx context.Context) error
	AdoptTurnsOfEndedRuns(ctx context.Context, boot string) bool
	RearmQueuedPromptRestamps(ctx context.Context) error
	SettleOwedDeliveries(ctx context.Context, botID string) error
	HasProgressPoller(runID string) bool
	AdoptInterruptedOnRestart(ctx context.Context, run db.Run, turn db.Turn) (bool, error)
	ArmProgress(ctx context.Context, runID, botID, turnID string)
	ArmStall(ctx context.Context, runID, botID, turnID string)
	EmitTurn(ctx context.Context, turnID string)
}

type RecoveryDeps struct {
	Store *db.CoreStore
	Turns TurnCommands
	Locks ports.BotLock
}

type Recovery struct {
	deps                 RecoveryDeps
	boot                 string
	runs                 map[string]struct{}
	runsKnown            bool
	queue                bool
	sendNows             bool
	endedRuns            bool
	queuedPromptRestamps bool
	now                  func() time.Time
}

func NewRecovery(deps RecoveryDeps) (*Recovery, error) {
	if deps.Store == nil || deps.Turns == nil || deps.Locks == nil {
		return nil, ErrNotReady
	}
	return &Recovery{deps: deps, boot: db.Now(), queue: true, sendNows: true, endedRuns: true, queuedPromptRestamps: true, now: time.Now}, nil
}

func (r *Recovery) Pass(ctx context.Context) bool {
	if r == nil || r.deps.Store == nil {
		return false
	}
	if r.sendNows {
		r.sendNows = !r.deps.Turns.AdoptUnboundSendNows(ctx, r.boot)
	}
	r.rearmInFlight(ctx)
	if r.queue {
		if err := r.deps.Turns.RearmQueueRetries(ctx); err != nil {
			slog.Warn("cannot re-arm queued prompt retries yet", "error", err)
		} else {
			r.queue = false
		}
	}
	if r.endedRuns {
		r.endedRuns = !r.deps.Turns.AdoptTurnsOfEndedRuns(ctx, r.boot)
	}
	if r.queuedPromptRestamps {
		if err := r.deps.Turns.RearmQueuedPromptRestamps(ctx); err != nil {
			slog.Warn("cannot re-arm queued prompt restamps yet", "error", err)
		} else {
			r.queuedPromptRestamps = false
		}
	}
	return r.runsKnown && len(r.runs) == 0 && !r.queue && !r.sendNows && !r.endedRuns && !r.queuedPromptRestamps
}

func (r *Recovery) rearmInFlight(ctx context.Context) {
	if r.runsKnown && len(r.runs) == 0 {
		return
	}
	var runs []db.Run
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		runs, err = db.AllActiveRuns(ctx, q)
		return err
	}); err != nil {
		slog.Warn("cannot re-arm progress pollers yet", "error", err)
		return
	}
	still := map[string]struct{}{}
	for _, run := range runs {
		var owed bool
		if r.runsKnown {
			_, owed = r.runs[run.ID]
		} else {
			owed = run.StartedAt <= r.boot
		}
		if !owed {
			continue
		}
		var bot *db.Bot
		err := r.deps.Store.Read(func(q db.CoreConn) error {
			var err error
			bot, err = db.Fetch[db.Bot](ctx, q, run.BotID)
			return err
		})
		if err != nil || bot == nil {
			still[run.ID] = struct{}{}
			continue
		}
		if kinds.IsAPI(bot.Kind) {
			continue
		}
		if !r.rearmRun(ctx, run) {
			still[run.ID] = struct{}{}
		}
	}
	r.runs, r.runsKnown = still, true
}

func (r *Recovery) rearmRun(ctx context.Context, run db.Run) bool {
	guard, err := r.deps.Locks.LockBot(ctx, run.BotID)
	if err != nil {
		return false
	}
	defer guard.Unlock()
	if err := r.deps.Turns.SettleOwedDeliveries(ctx, run.BotID); err != nil {
		slog.Warn("cannot settle this bot's owed delivery results yet; its in-flight turn waits", "run", run.ID, "error", err)
		return false
	}
	if r.deps.Turns.HasProgressPoller(run.ID) {
		return true
	}
	var turn *db.Turn
	if err := r.deps.Store.Read(func(q db.CoreConn) error {
		var err error
		turn, err = db.InFlightTurn(ctx, q, run.ID)
		return err
	}); err != nil {
		slog.Warn("cannot read this run's in-flight turn yet", "run", run.ID, "error", err)
		return false
	}
	if !r.adoptOrphanDelivery(ctx, run, turn) {
		return false
	}
	if turn == nil {
		return true
	}
	slog.Info("re-arming progress poller after restart", "run", run.ID, "turn", turn.ID)
	adopted, err := r.deps.Turns.AdoptInterruptedOnRestart(ctx, run, *turn)
	if err != nil {
		slog.Warn("cannot check whether this turn was interrupted before the restart yet", "run", run.ID, "turn", turn.ID, "error", err)
		return false
	}
	if adopted {
		return true
	}
	r.deps.Turns.ArmProgress(ctx, run.ID, run.BotID, turn.ID)
	sent := turn.CreatedAt
	if turn.DeliveredAt != nil {
		sent = *turn.DeliveredAt
	}
	if turn.Delivery == "ok" && freshEnoughAt(sent, r.now()) {
		r.deps.Turns.ArmStall(ctx, run.ID, run.BotID, turn.ID)
	}
	return true
}

func (r *Recovery) adoptOrphanDelivery(ctx context.Context, run db.Run, turn *db.Turn) bool {
	var n int64
	var waiters []string
	if err := r.deps.Store.Write(ctx, func(q db.CoreConn) error {
		if turn != nil && turn.Delivery == "pending" {
			res, err := q.ExecContext(ctx, sqlAdoptOrphanDelivery, db.Now(), turn.ID)
			if err != nil {
				return err
			}
			if n, err = res.RowsAffected(); err != nil {
				return err
			}
		}
		var err error
		waiters, err = turnctl.WaitersFollowFirstSent(ctx, q, run.ID)
		return err
	}); err != nil {
		slog.Warn("cannot settle what this run was sending when the daemon stopped yet", "run", run.ID, "error", err)
		return false
	}
	for _, id := range waiters {
		r.deps.Turns.EmitTurn(ctx, id)
	}
	if n > 0 {
		slog.Warn("a prompt was mid-delivery when the daemon stopped; marked unknown so somebody can decide", "turn", turn.ID)
		r.deps.Turns.EmitTurn(ctx, turn.ID)
	}
	return true
}

func freshEnoughAt(createdAt string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return false
	}
	age := now.Sub(t)
	return age >= 0 && age.Truncate(time.Second) <= freshTurnMaxAge
}
