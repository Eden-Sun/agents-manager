package runtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
)

const (
	spawnUndoneCode      = "api_spawn_failed"
	providerInitCode     = "api_provider_init_failed:"
	spawnBusyCode        = "api_bot_busy"
	spawnMaintenanceCode = "api_bot_maintenance"

	sqlFailUndoneTurn = "UPDATE turns SET status='failed', delivery='failed', start_error=?, completed_at=? WHERE id=? AND run_id=? AND status='in_flight' AND (delivery='pending' OR (? AND delivery='ok')) AND EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id WHERE r.id=turns.run_id AND r.bot_id=? AND r.state IN ('running','stopping') AND b.deleted_at IS NULL) AND NOT EXISTS(SELECT 1 FROM api_bot_attempts a WHERE a.turn_id=turns.id)"
	sqlRefusedTurn    = "SELECT start_error FROM turns WHERE id=? AND run_id=? AND status='failed' AND delivery='failed' AND start_error IS NOT NULL"
	sqlTurnInFlight   = "SELECT EXISTS(SELECT 1 FROM turns WHERE id=? AND run_id=? AND status='in_flight')"
)

var errRunnerNotJoined = errors.New("api runner not joined")

type spawnUndo struct {
	key        FullKey
	cur        db.Fence
	prev       *db.Fence
	checkpoint string
	events     runner.Events
	code       string
	refused    bool
	handedOver bool
	installed  *Installed
}

type spawnRefusal struct {
	code string
	error
}

func (e *spawnRefusal) Unwrap() error { return e.error }

func refusalCode(err error) string {
	var r *spawnRefusal
	switch {
	case errors.As(err, &r):
		return r.code
	case errors.Is(err, stop.APIBusy):
		return spawnBusyCode
	}
	return spawnUndoneCode
}

func (r *Runtime) RefuseNative(ctx context.Context, events runner.Events, key FullKey, code string) string {
	ctx = context.WithoutCancel(ctx)
	if reason := r.refusedReason(ctx, key); reason != "" {
		return reason
	}
	r.mu.Lock()
	_, pending := r.undos[key]
	r.mu.Unlock()
	if pending {
		return ""
	}
	r.undoSpawn(ctx, &spawnUndo{key: key, events: events, code: code, refused: true})
	return r.refusedReason(ctx, key)
}

func (r *Runtime) refusedReason(ctx context.Context, key FullKey) string {
	var reason string
	if err := r.store.Read(func(q db.CoreConn) error {
		_, err := scanRow(ctx, q, sqlRefusedTurn, []any{key.TurnID, key.RunID}, &reason)
		return err
	}); err != nil {
		return ""
	}
	return reason
}

func (r *Runtime) undoSpawn(ctx context.Context, u *spawnUndo) {
	ctx = context.WithoutCancel(ctx)
	if u.code == "" {
		u.code = spawnUndoneCode
	}
	err := r.tryUndo(ctx, u)
	for n := 1; err != nil && n < CompletionMaxAttempts; n++ {
		time.Sleep(CompletionBaseDelay)
		err = r.tryUndo(ctx, u)
	}
	if err == nil {
		return
	}
	slog.Warn("API bot session not restored after a failed spawn; retrying", "bot", u.key.BotID, "run", u.key.RunID, "turn", u.key.TurnID, "runner_joined", !errors.Is(err, errRunnerNotJoined))
	if r.ShuttingDown() {
		return
	}
	r.mu.Lock()
	r.undos[u.key] = u
	r.mu.Unlock()
	r.owners.Add(1)
	go func() {
		defer gosafe.Recover("runtime.Runtime.undoSpawn")
		defer r.owners.Done()
		r.retryUndo(u.key)
	}()
}

func (r *Runtime) retryUndo(key FullKey) {
	for failures := CompletionMaxAttempts; ; failures++ {
		timer := time.NewTimer(RetryDelayFor(failures))
		select {
		case <-timer.C:
		case <-r.shutdown.Done():
			timer.Stop()
			return
		}
		release, err := r.bothGates(r.shutdown, RunKey{BotID: key.BotID, RunID: key.RunID})
		if err != nil {
			return
		}
		err = r.settleUndos(r.shutdown, key.BotID)
		release()
		if err == nil {
			return
		}
	}
}

func (r *Runtime) settleUndos(ctx context.Context, bot string) error {
	var pending []*spawnUndo
	r.mu.Lock()
	for k, u := range r.undos {
		if k.BotID == bot {
			pending = append(pending, u)
		}
	}
	r.mu.Unlock()
	for _, u := range pending {
		if err := r.tryUndo(ctx, u); err != nil {
			return err
		}
		r.mu.Lock()
		delete(r.undos, u.key)
		r.mu.Unlock()
	}
	return nil
}

func (r *Runtime) tryUndo(ctx context.Context, u *spawnUndo) error {
	if u.installed != nil && !u.installed.Joined.get().Joined() {
		return errRunnerNotJoined
	}
	var restored, inFlight bool
	var failed int64
	err := r.store.Write(ctx, func(q db.CoreConn) error {
		if !u.refused {
			reverted, already, err := db.APIBotRevertOwnerOn(ctx, q, u.cur, u.prev, u.checkpoint)
			if err != nil {
				return err
			}
			restored = reverted || (already && u.handedOver)
		}
		res, err := q.ExecContext(ctx, sqlFailUndoneTurn, u.code, db.Now(), u.key.TurnID, u.key.RunID, restored && u.installed != nil, u.key.BotID)
		if err != nil {
			return err
		}
		if failed, err = res.RowsAffected(); err != nil {
			return err
		}
		inFlight, err = scalarOn(ctx, q, sqlTurnInFlight, u.key.TurnID, u.key.RunID)
		return err
	})
	if err != nil {
		return err
	}
	if !restored && u.handedOver {
		slog.Warn("API bot session not restored after a failed spawn; it changed hands", "bot", u.key.BotID, "run", u.key.RunID, "turn", u.key.TurnID)
	}
	slog.Warn("API turn failed before handoff", "reason", u.code, "bot_id", u.key.BotID, "run_id", u.key.RunID, "turn_id", u.key.TurnID, "changed", failed)
	if inFlight {
		return nil
	}
	if restored && u.installed != nil {
		r.uninstall(*u.installed)
		if !r.ShuttingDown() {
			runner.SetRunAgentStatus(ctx, r.store, u.events, u.key.BotID, u.key.RunID, "idle")
		}
	}
	if failed == 1 || restored {
		u.events.EmitTurn(ctx, u.key.TurnID)
	}
	if failed == 1 {
		runner.PostFailureNotice(ctx, r.store, u.events, runner.TurnKey{BotID: u.key.BotID, RunID: u.key.RunID, TurnID: u.key.TurnID}, u.code)
	}
	return nil
}
