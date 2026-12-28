package transcript

import (
	"context"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnclose"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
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
		marked, err = turnclose.MarkScheduled(ctx, q, conv, rows)
		return err
	}); err != nil {
		return err
	}
	for _, m := range marked {
		e.H.MessageAdded(ctx, bot.ID, m.ID)
	}
	return nil
}

const scheduledTurnSQL = `SELECT t.id, t.status, t.conversation_id FROM turns t JOIN conversations c ON c.id = t.conversation_id
	JOIN hook_events h ON h.id = t.claude_submit_event_id
	WHERE c.bot_id = ? AND t.origin = 'external' AND t.status IN ('in_flight', 'completed_fallback')
	AND json_extract(h.body_json, '$.payload.prompt_id') = ?`

func (e Env) recoverScheduled(ctx context.Context, bot BotRow, sid string, ex Exchange, key string) (bool, error) {
	if ex.Reply == nil {
		return false, nil
	}
	var turnID, messageID string
	err := e.Store.Write(ctx, func(q db.CoreConn) error {
		turnID, messageID = "", ""
		var id, status, conv string
		found, err := queryOne(ctx, q, scheduledTurnSQL, []any{bot.ID, ex.ScheduledPromptID}, &id, &status, &conv)
		if err != nil || !found {
			return err
		}
		replies, err := assistantRows(ctx, q, id)
		if err != nil || len(replies) > 0 && !allTerminalFallback(replies) {
			return err
		}
		out, err := turnctl.SetStatusOn(ctx, q, id, status, "completed", "transcript reply of a scheduled wakeup")
		if err != nil || out.Kind != turnctl.Applied {
			return err
		}
		if len(replies) > 0 {
			messageID, err = replies[0].ID, replaceAssistant(ctx, q, replies[0].ID, *ex.Reply)
		} else {
			messageID, err = insertAssistant(ctx, q, conv, id, *ex.Reply)
		}
		if err != nil {
			return err
		}
		turnID = id
		_, err = q.ExecContext(ctx, "UPDATE turns SET native_session_id = ?, native_turn_id = ? WHERE id = ?", sid, key, id)
		return err
	})
	if err != nil || turnID == "" {
		return false, err
	}
	e.H.MessageAdded(ctx, bot.ID, messageID)
	e.H.TurnUpdated(ctx, turnID)
	return true, nil
}
