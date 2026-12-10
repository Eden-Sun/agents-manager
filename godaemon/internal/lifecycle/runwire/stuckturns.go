package runwire

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/codexrollout"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stuckturns"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

type StuckHost struct{ B *Base }

var _ stuckturns.Host = StuckHost{}

func (h StuckHost) EmitTurn(ctx context.Context, turn ports.TurnID) {
	if m, err := use(h.B.Peers.Messages); err == nil {
		m.EmitTurn(ctx, turn)
	}
}

func (h StuckHost) EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message) {
	if svc, err := use(h.B.Peers.Messages); err == nil {
		svc.EmitMessageAdded(ctx, bot, m)
	}
}

func (h StuckHost) FlushQueuedLocked(ctx context.Context, guard ports.BotLockGuard) error {
	q, err := use(h.B.Peers.Queue)
	if err != nil {
		return err
	}
	return q.FlushQueuedLocked(ctx, guard)
}

func (h StuckHost) LocalTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	return h.B.localTranscriptAllowed(ctx, bot, path)
}

func (h StuckHost) CodexExactReply(ctx context.Context, bot db.Bot, run db.Run, sent []string) (string, bool) {
	host := h.B.codexHistory()
	if host == nil {
		return "", false
	}
	return codexrollout.ExactReply(ctx, host, bot, run, sent)
}

func (h StuckHost) CodexHome(ctx context.Context, bot db.Bot) (string, bool) {
	host := h.B.codexHistory()
	if host == nil {
		return "", false
	}
	return host.CodexHome(ctx, bot)
}

func (h StuckHost) TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error) {
	return h.B.TurnEchoTexts(ctx, turn)
}

func (h StuckHost) AgyHolds(ctx context.Context, run db.Run, turn ports.TurnID) (bool, error) {
	t, err := use(h.B.Peers.AgyBusy)
	if err != nil {
		return false, err
	}
	return t.IsHeldStored(ctx, run, turn)
}

func (h StuckHost) BeforeIdleClose(ctx context.Context, run db.Run, turn db.Turn) (stuckturns.Recovery, error) {
	if f := h.B.Peers.BeforeIdleClose; f != nil {
		return f(ctx, run, turn)
	}
	return stuckturns.Wait, ErrNotWired
}

func (b *Base) codexHistory() codexrollout.CodexHistoryHost {
	if b.Peers.CodexHistory == nil {
		return nil
	}
	return b.Peers.CodexHistory()
}

func (b *Base) localTranscriptAllowed(ctx context.Context, bot db.Bot, path string) bool {
	if b.Peers.TranscriptRoots == nil {
		return false
	}
	roots := b.Peers.TranscriptRoots(bot)
	if roots == nil {
		return false
	}
	return transcriptread.LocalAllowedFor(ctx, b.RT.LocalFS, roots, path)
}

type StuckHousekeeping struct{ B *Base }

var _ stuckturns.Housekeeping = StuckHousekeeping{}

func (h StuckHousekeeping) SweepDeadPanes(ctx context.Context) {
	if f := h.B.Peers.SweepDeadPanes; f != nil {
		f(ctx)
	}
}

func (h StuckHousekeeping) RetainRuns(ctx context.Context, active []ports.RunID) {
	if t, err := use(h.B.Peers.AgyBusy); err == nil {
		t.RetainRuns(active)
	}
	if f := h.B.Peers.RetainRuns; f != nil {
		f(ctx, active)
	}
}

func (h StuckHousekeeping) RevokeAllOrphanedQueuedTurns(ctx context.Context) {
	if q, err := use(h.B.Peers.Queue); err == nil {
		q.RevokeAllOrphanedQueuedTurns(ctx)
	}
}

func (h StuckHousekeeping) SweepChildAlerts(ctx context.Context) {
	if f := h.B.Peers.SweepChildAlerts; f != nil {
		f(ctx)
	}
}

func (h StuckHousekeeping) SweepChildDone(ctx context.Context) {
	if f := h.B.Peers.SweepChildDone; f != nil {
		f(ctx)
	}
}

func (b *Base) StuckDeps() stuckturns.Deps {
	return stuckturns.Deps{
		Store: b.Store,
		Clock: b.RT.Clock,
		Locks: b.RT.BotLock,
		Files: b.RT.LocalFS,
		Tasks: b.RT.BgTasks,
		Host:  StuckHost{B: b},
		House: StuckHousekeeping{B: b},
	}
}
