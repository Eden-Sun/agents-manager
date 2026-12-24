package stop

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	sqlAbandonConversation = "SELECT conversation_id FROM turns WHERE id=?"
	sqlAbandonBot          = "SELECT bot_id FROM conversations WHERE id=?"
	sqlAbandonTurn         = "SELECT id, conversation_id, run_id, status FROM turns WHERE id=?"
	abandonRefusal         = "turn is neither in-flight nor of unknown delivery"
	abandonWhy             = "使用者放棄這一回合"
	abandonNote            = "turn abandoned by user"
)

func (s *Service) AbandonTurn(ctx context.Context, turn ports.TurnID) error {
	var conversation string
	found, err := s.queryRow(ctx, sqlAbandonConversation, []any{turn}, &conversation)
	if err != nil {
		return up(err)
	}
	if !found {
		return notFound("turn")
	}
	var bot string
	found, err = s.queryRow(ctx, sqlAbandonBot, []any{conversation}, &bot)
	if err != nil {
		return up(err)
	}
	if !found {
		return up(sql.ErrNoRows)
	}
	guard, err := s.d.Locks.LockBot(ctx, bot)
	if err != nil {
		return up(err)
	}
	defer guard.Unlock()
	var id, conv, status string
	var run sql.NullString
	found, err = s.queryRow(ctx, sqlAbandonTurn, []any{turn}, &id, &conv, &run, &status)
	if err != nil {
		return up(err)
	}
	if !found {
		return notFound("turn")
	}
	if status != "in_flight" {
		return conflict(abandonRefusal, map[string]any{"turn_id": id})
	}
	var out turnctl.Outcome
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		out, err = turnctl.FailOn(ctx, q, turn, turnctl.DeliveryFailedIfUnknown, abandonWhy)
		return err
	}); err != nil {
		return up(err)
	}
	if out.Kind != turnctl.Applied {
		return conflict(abandonRefusal, map[string]any{"turn_id": id})
	}
	var busyErr error
	if run.Valid {
		busyErr = s.d.Turns.ClearAgyBusy(ctx, run.String)
	}
	var note db.Message
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		note, err = messages.InsertTx(ctx, q, systemNote(conv, turn, abandonNote))
		return err
	}); err != nil {
		slog.Warn("abandon note not recorded", "turn", turn, "error", err)
	} else {
		s.d.Events.EmitMessageAdded(ctx, bot, note)
	}
	s.d.Events.EmitTurn(ctx, turn)
	if busyErr != nil {
		return up(busyErr)
	}
	return nil
}
