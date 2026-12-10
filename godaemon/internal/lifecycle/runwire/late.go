package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/hookrecv"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/spoolreplay"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/start"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type LateQueue struct{ B *Base }

var (
	_ start.Queue = LateQueue{}
	_ stop.Queue  = LateQueue{}
)

func (q LateQueue) ScheduleFlushQueued(bot ports.BotID) {
	if in, err := use(q.B.Peers.Queue); err == nil {
		in.ScheduleFlushQueued(bot)
	}
}

func (q LateQueue) RevokeOrphanedQueuedTurns(ctx context.Context, bot ports.BotID, why string) []ports.TurnID {
	if in, err := use(q.B.Peers.Queue); err == nil {
		return in.RevokeOrphanedQueuedTurns(ctx, bot, why)
	}
	return nil
}

func (q LateQueue) RevokeQueuedTurn(ctx context.Context, turn ports.TurnID, why string) (bool, error) {
	in, err := use(q.B.Peers.Queue)
	if err != nil {
		return false, err
	}
	return in.RevokeQueuedTurn(ctx, turn, why)
}

func (q LateQueue) WithdrawWaitingTx(ctx context.Context, conn db.CoreConn, bot ports.BotID) ([]stop.Withdrawn, error) {
	in, err := use(q.B.Peers.Queue)
	if err != nil {
		return nil, err
	}
	return in.WithdrawWaitingTx(ctx, conn, bot)
}

func (q LateQueue) AnnounceRevoked(ctx context.Context, turn ports.TurnID, revoked stop.Revoked) {
	if in, err := use(q.B.Peers.Queue); err == nil {
		in.AnnounceRevoked(ctx, turn, revoked)
	}
}

type LateAPIBots struct{ B *Base }

var _ stop.APIBots = LateAPIBots{}

func (a LateAPIBots) inner() stop.APIBots {
	if a.B.Peers.StopAPIBots == nil {
		return nil
	}
	return a.B.Peers.StopAPIBots()
}

func (a LateAPIBots) RecoveryReady() bool {
	in := a.inner()
	return in != nil && in.RecoveryReady()
}

func (a LateAPIBots) BeginStop(ctx context.Context, key stop.APIRunKey, mode stop.APIBeginStopMode) (stop.APIBeginStopResult, error) {
	if in := a.inner(); in != nil {
		return in.BeginStop(ctx, key, mode)
	}
	return stop.APIBeginStopResult{}, ErrNotWired
}

func (a LateAPIBots) StopProof(ctx context.Context, key stop.APIRunKey) (stop.APIRunKey, error) {
	if in := a.inner(); in != nil {
		return in.StopProof(ctx, key)
	}
	return stop.APIRunKey{}, ErrNotWired
}

func (a LateAPIBots) CancelAndJoin(ctx context.Context, key stop.APITurnKey) error {
	if in := a.inner(); in != nil {
		return in.CancelAndJoin(ctx, key)
	}
	return ErrNotWired
}

func (a LateAPIBots) InterruptTurn(ctx context.Context, key stop.APITurnKey) (bool, error) {
	if in := a.inner(); in != nil {
		return in.InterruptTurn(ctx, key)
	}
	return false, ErrNotWired
}

func (a LateAPIBots) RecoverUnknown(ctx context.Context, run ports.RunID) error {
	if in := a.inner(); in != nil {
		return in.RecoverUnknown(ctx, run)
	}
	return ErrNotWired
}

type LateHookProcessor struct{ B *Base }

var _ spoolreplay.Processor = LateHookProcessor{}

func (p LateHookProcessor) ProcessLocked(ctx context.Context, guard ports.BotLockGuard, body hookrecv.HookBody) error {
	if p.B.Peers.HookProcessor == nil {
		return ErrNotWired
	}
	in := p.B.Peers.HookProcessor()
	if in == nil {
		return ErrNotWired
	}
	return in.ProcessLocked(ctx, guard, body)
}
