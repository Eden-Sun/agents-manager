package prompt

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/queue"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type replaced struct {
	bot    string
	turn   string
	run    string
	effect delivery.Effect
	keeps  bool
	note   *db.Message
}

func (p *Prompts) replacing(ctx context.Context, bot, turn, run string, effect delivery.Effect) *replaced {
	if turn == "" {
		return nil
	}
	_, keeps := p.d.KeepsQueued(ctx, ports.BotID(bot))
	return &replaced{bot: bot, turn: turn, run: run, effect: effect, keeps: keeps}
}

func (r *replaced) endTx(ctx context.Context, q db.CoreConn, replacementMsg string) error {
	if _, err := q.ExecContext(ctx, dropReplacedNoteSQL, r.turn, queuedSendNowNote); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, attachBackSQL, r.turn, replacementMsg); err != nil {
		return err
	}
	if r.effect != delivery.NothingTyped {
		var conv string
		if err := queryRow(ctx, q, "SELECT conversation_id FROM turns WHERE id=?", []any{r.turn}, &conv); err != nil {
			return err
		}
		note, err := stop.CloseReplacedUnknownTx(ctx, q, conv, r.turn)
		r.note = note
		return err
	}
	if err := turnctl.ReleaseSendNowHold(ctx, q, r.turn); err != nil || r.keeps {
		return err
	}
	revoked, err := queue.SettleQueuedForEndedRunTx(ctx, q, r.turn, r.run)
	if revoked != nil {
		r.note = &revoked.Message
	}
	return err
}

func (p *Prompts) announceReplaced(ctx context.Context, r *replaced) {
	if r.note != nil {
		_ = p.d.Emit.Emit(ctx, "message_added", map[string]any{"bot_id": r.bot, "message": r.note})
	}
	if err := p.d.Turns.TurnChanged(ctx, ports.TurnID(r.turn)); err != nil {
		slog.Warn("turn_changed after a send-now gave its message back failed", "turn", r.turn, "error", err)
	}
	_ = p.d.Emit.Emit(ctx, "resync", map[string]any{"reason": "turn_retracted", "turn_id": r.turn})
}
