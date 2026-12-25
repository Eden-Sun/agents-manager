package queue

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/localslash"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

func (s *Service) settleLocalSlash(ctx context.Context, run db.Run, bot ports.BotID, turn ports.TurnID, cmd string, result Delivered, deliverErr error) error {
	defer s.ScheduleFlushQueued(bot)
	if !localslash.Ran(result, deliverErr) {
		if _, err := s.d.Owed.CloseOwed(ctx, bot, turn, "unknown", localslash.UnknownNote(cmd, result, deliverErr)); err != nil {
			return fmt.Errorf("排隊的本機指令送達不明，回合卻收不掉（記成欠著）: %w", err)
		}
		return nil
	}
	rec, _ := localslash.Record(result, cmd, run.ID)
	if err := s.d.Owed.DeliveredOwed(ctx, bot, turn, rec); err != nil {
		return fmt.Errorf("排隊的本機指令送出去了，送達結果卻寫不進去（記成欠著）: %w", err)
	}
	note, err := localslash.Complete(ctx, s.d.Store, turn, run.ID, localslash.DoneNote(cmd))
	if err != nil {
		slog.Warn("queued local slash command sent but its turn could not be closed; leaving it to the stall watch", "bot", bot, "turn", turn, "error", err)
		s.d.After.ArmStallAndProgress(ctx, ports.RunID(run.ID), bot, turn)
		return nil
	}
	if note != nil {
		s.d.Messages.EmitMessageAdded(ctx, bot, *note)
	}
	s.d.Messages.EmitTurn(ctx, turn)
	return nil
}
