package runtime

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/apibot/runner"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/gosafe"
)

const (
	spawnUndoneCode = "api_spawn_failed"

	sqlFailUndoneTurn = "UPDATE turns SET status='failed', delivery='failed', start_error=?, completed_at=? WHERE id=? AND run_id=? AND status='in_flight' AND (delivery='pending' OR (? AND delivery='ok')) AND EXISTS(SELECT 1 FROM runs r JOIN bots b ON b.id=r.bot_id WHERE r.id=turns.run_id AND r.bot_id=? AND r.state='running' AND b.deleted_at IS NULL)"
	sqlTurnInFlight   = "SELECT EXISTS(SELECT 1 FROM turns WHERE id=? AND run_id=? AND status='in_flight')"
)

var errRunnerNotJoined = errors.New("api runner not joined")

type spawnUndo struct {
	key        FullKey
	cur        db.Fence
	prev       *db.Fence
	checkpoint string
	events     runner.Events
	handedOver bool
	installed  *Installed
}

func (r *Runtime) undoSpawn(ctx context.Context, u *spawnUndo) {
	ctx = context.WithoutCancel(ctx)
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
		reverted, already, err := db.APIBotRevertOwnerOn(ctx, q, u.cur, u.prev, u.checkpoint)
		if err != nil {
			return err
		}
		if restored = reverted || (already && u.handedOver); !restored {
			return nil
		}
		res, err := q.ExecContext(ctx, sqlFailUndoneTurn, spawnUndoneCode, db.Now(), u.key.TurnID, u.key.RunID, u.installed != nil, u.key.BotID)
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
	if !restored {
		if u.handedOver {
			slog.Warn("API bot session not restored after a failed spawn; it changed hands", "bot", u.key.BotID, "run", u.key.RunID, "turn", u.key.TurnID)
		}
		return nil
	}
	slog.Warn("API turn failed before handoff", "reason", spawnUndoneCode, "bot_id", u.key.BotID, "run_id", u.key.RunID, "turn_id", u.key.TurnID, "changed", failed)
	if inFlight {
		return nil
	}
	if u.installed != nil {
		r.uninstall(*u.installed)
		if !r.ShuttingDown() {
			runner.SetRunAgentStatus(ctx, r.store, u.events, u.key.BotID, u.key.RunID, "idle")
		}
	}
	u.events.EmitTurn(ctx, u.key.TurnID)
	return nil
}
