package turnports

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/prompt"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type LockedSender interface {
	PromptExpectRunLocked(ctx context.Context, guard ports.BotLockGuard, bot, text, crid, expectedRun string) (ports.PromptOut, error)
	CompactLocked(ctx context.Context, guard ports.BotLockGuard, bot string, expectedRunID *string) (prompt.LoginOut, error)
}

type KeepWarmDeps struct {
	Control *Control
	Locks   ports.BotLock
	Store   *db.CoreStore
	Locked  LockedSender
}

type KeepWarm struct {
	*Control
	locks  ports.BotLock
	store  *db.CoreStore
	locked LockedSender
}

func NewKeepWarm(d KeepWarmDeps) (*KeepWarm, error) {
	if anyNil(d.Control, d.Locks, d.Store, d.Locked) {
		return nil, ErrMissingDeps
	}
	return &KeepWarm{Control: d.Control, locks: d.Locks, store: d.Store, locked: d.Locked}, nil
}

func (k *KeepWarm) stillIdle(ctx context.Context, bot ports.BotID, run ports.RunID) (bool, error) {
	busy := false
	err := k.store.Read(func(q db.CoreConn) error {
		turn, err := db.InFlightTurn(ctx, q, string(run))
		if err != nil || turn != nil {
			busy = turn != nil
			return err
		}
		queued, err := db.QueuedTurnForBot(ctx, q, string(bot))
		busy = queued != nil
		return err
	})
	return !busy, err
}

func (k *KeepWarm) underLock(ctx context.Context, bot ports.BotID, run *ports.RunID, send func(ports.BotLockGuard) error) error {
	if run == nil {
		return ports.NewTurnError(ports.TurnInvalidRequest, bot, "keep-warm needs the run it planned against")
	}
	guard, err := k.locks.LockBot(ctx, bot)
	if err != nil {
		return MapError(bot, err)
	}
	defer guard.Unlock()
	idle, err := k.stillIdle(ctx, bot, *run)
	if err != nil {
		return ports.NewTurnErrorCause(ports.TurnUnavailable, bot, err.Error(), err)
	}
	if !idle {
		return ports.NewTurnError(ports.TurnBusy, bot, "a turn is in flight or queued")
	}
	if err := send(guard); err != nil {
		return MapError(bot, err)
	}
	return nil
}

func (k *KeepWarm) SendPrompt(ctx context.Context, req ports.PromptRequest) (ports.TurnID, error) {
	var turn ports.TurnID
	err := k.underLock(ctx, req.BotID, req.ExpectedRunID, func(g ports.BotLockGuard) error {
		out, err := k.locked.PromptExpectRunLocked(ctx, g, string(req.BotID), req.Text, requestID(req.ClientRequestID), string(*req.ExpectedRunID))
		turn = out.TurnID
		return err
	})
	if err != nil {
		return "", err
	}
	return turn, nil
}

func (k *KeepWarm) CompactBot(ctx context.Context, bot ports.BotID, expectedRunID *ports.RunID) error {
	return k.underLock(ctx, bot, expectedRunID, func(g ports.BotLockGuard) error {
		_, err := k.locked.CompactLocked(ctx, g, string(bot), expected(expectedRunID))
		return err
	})
}
