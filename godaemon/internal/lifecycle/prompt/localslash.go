package prompt

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/delivery"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/localslash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (o *Orchestrator) settleLocalSlash(ctx context.Context, req PromptRequest, r ready, turnID, msgID, cmd string, res delivery.Delivered, resErr error) (ports.PromptOut, error) {
	bot, turn := ports.BotID(req.BotID), ports.TurnID(turnID)
	defer o.d.Flush.ScheduleFlushQueued(bot)
	if !localslash.Ran(res, resErr) {
		closed, err := o.d.Owed.Closed(ctx, bot, turn, "unknown", localslash.UnknownNote(cmd, res, resErr))
		switch {
		case err != nil:
			return ports.PromptOut{}, o.uncommitted(r.run.ID, turnID, msgID, "unknown", err)
		case closed:
			return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: "unknown", SendNow: r.sendNow}, nil
		}
		return o.d.Prompts.AnswerForTurnID(ctx, turnID)
	}
	rec, outcome := localslash.Record(res, cmd, r.run.ID)
	if err := o.d.Owed.Delivered(ctx, bot, turn, rec); err != nil {
		return ports.PromptOut{}, o.uncommitted(r.run.ID, turnID, msgID, outcome, err)
	}
	note, err := localslash.Complete(ctx, o.d.Store, turn, r.run.ID, localslash.DoneNote(cmd))
	if err != nil {
		slog.Warn("local slash command sent but its turn could not be closed; leaving it to the stall watch", "bot", req.BotID, "turn", turnID, "error", err)
		o.d.Watch.ArmStall(ctx, ports.RunID(r.run.ID), bot, turn)
		o.d.Watch.ArmProgress(ctx, ports.RunID(r.run.ID), bot, turn)
		return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: outcome, SendNow: r.sendNow}, nil
	}
	if note != nil {
		o.d.Prompts.PublishPromptMessage(ctx, req.BotID, note.ID)
	}
	if err := o.d.Prompts.d.Turns.TurnChanged(ctx, turn); err != nil {
		slog.Warn("turn_changed after a local slash command failed", "turn", turnID, "error", err)
	}
	return ports.PromptOut{TurnID: turnID, MessageID: msgID, Delivery: outcome, SendNow: r.sendNow}, nil
}
