package transcript

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/transcriptread"
)

func (e Env) markScheduled(ctx context.Context, bot BotRow, body string) error {
	rows := transcriptread.ScheduledRows(body)
	if len(rows) == 0 {
		return nil
	}
	conv, err := db.EnsureConversationID(ctx, e.Store, bot.ID)
	if err != nil {
		return err
	}
	var marked []db.Message
	if err := e.Store.Write(ctx, func(q db.CoreConn) error {
		marked = nil
		for _, row := range rows {
			m, err := turnclose.MarkScheduled(ctx, q, conv, row)
			if err != nil {
				return err
			}
			marked = append(marked, m...)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, m := range marked {
		e.H.MessageAdded(ctx, bot.ID, m.ID)
	}
	return nil
}
