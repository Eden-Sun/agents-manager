package turnerror

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/kinds"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/classify"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type CaptureHost interface {
	ReadRunPaneRecentUnwrapped(ctx context.Context, run db.Run, pane string, lines int) (string, bool, error)
	TurnEchoTexts(ctx context.Context, turn ports.TurnID) ([]string, error)
	CodexPartialReply(screen string, sent []string) (string, bool)
	MarkClaudeLimitHit(ctx context.Context, bot db.Bot, line string) error
	MarkAgyLimitHit(ctx context.Context, bot db.Bot, line string) error
	ClearAgyBusyForFailedTurn(ctx context.Context, turn ports.TurnID) error
	EmitMessageAdded(ctx context.Context, bot ports.BotID, m db.Message)
	TurnChanged(ctx context.Context, turn ports.TurnID) error
	EmitBotStatus(ctx context.Context, bot ports.BotID)
}

const (
	sqlSetTurnError   = "UPDATE runs SET turn_error = ? WHERE id = ?"
	sqlLastTurn       = "SELECT id FROM turns WHERE run_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1"
	sqlHasAnswer      = "SELECT EXISTS(SELECT 1 FROM messages WHERE turn_id = ? AND role = 'assistant')"
	sqlConversationOf = "SELECT id FROM conversations WHERE bot_id = ?"
	sqlInsertMessage  = "INSERT INTO messages (id, conversation_id, turn_id, role, content, source, incomplete, terminal_snapshot, created_at) VALUES (?,?,?,?,?,?,?,?,?)"
)

func Capture(ctx context.Context, store *db.CoreStore, h CaptureHost, botID, expectedRun string) (bool, error) {
	var run *db.Run
	var bot *db.Bot
	var turn *db.Turn
	var conv string
	err := store.Read(func(q db.CoreConn) error {
		r, err := db.ActiveRun(ctx, q, botID)
		if err != nil || r == nil || r.ID != expectedRun {
			return err
		}
		run = r
		if bot, err = db.Fetch[db.Bot](ctx, q, botID); err != nil {
			return err
		}
		if _, err := one(ctx, q, sqlConversationOf, []any{botID}, &conv); err != nil {
			return err
		}
		var id string
		found, err := one(ctx, q, sqlLastTurn, []any{r.ID}, &id)
		if err != nil || !found {
			return err
		}
		turn, err = db.Fetch[db.Turn](ctx, q, id)
		return err
	})
	if err != nil || run == nil || bot == nil || run.PaneID == nil {
		return false, err
	}
	screen, ok, err := h.ReadRunPaneRecentUnwrapped(ctx, *run, *run.PaneID, 200)
	if err != nil || !ok {
		return false, err
	}
	line, ok := classify.APIErrorLine(screen)
	if !ok || (run.TurnError != nil && *run.TurnError == line) {
		return false, nil
	}
	if conv == "" {
		conv, err = EnsureConversation(ctx, store, botID)
		if err != nil {
			return false, err
		}
	}
	partial := ""
	if bot.Kind == "codex" && turn != nil {
		if sent, err := h.TurnEchoTexts(ctx, ports.TurnID(turn.ID)); err != nil {
			slog.Debug("partial Codex reply could not be matched to its prompt", "turn", turn.ID, "error", err)
		} else if p, ok := h.CodexPartialReply(screen, sent); ok {
			partial = p
		}
	}
	var marked error
	if classify.IsQuotaLimit(line) {
		switch kinds.Harness(bot.Kind) {
		case "claude":
			marked = h.MarkClaudeLimitHit(ctx, *bot, line)
		case "agy":
			marked = h.MarkAgyLimitHit(ctx, *bot, line)
		}
	}
	var messages []db.Message
	var failed *string
	err = store.Write(ctx, func(q db.CoreConn) error {
		messages, failed = nil, nil
		if _, err := q.ExecContext(ctx, sqlSetTurnError, line, run.ID); err != nil {
			return err
		}
		var turnID *string
		if turn != nil {
			turnID = &turn.ID
		}
		if turn != nil && partial != "" {
			var has bool
			if _, err := one(ctx, q, sqlHasAnswer, []any{turn.ID}, &has); err != nil {
				return err
			}
			if !has {
				m, err := insertMessage(ctx, q, conv, turnID, "assistant", partial, "terminal_fallback", screen)
				if err != nil {
					return err
				}
				messages = append(messages, *m)
			}
		}
		m, err := insertMessage(ctx, q, conv, turnID, "system", line, "system", screen)
		if err != nil {
			return err
		}
		messages = append(messages, *m)
		if turn != nil && turn.Status == "in_flight" {
			out, err := turnctl.FailOn(ctx, q, turn.ID, turnctl.DeliveryKeep, "CLI 回報這一回合出錯")
			if err != nil {
				return err
			}
			if out.Kind == turnctl.Applied {
				failed = &turn.ID
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	if failed != nil {
		if err := h.ClearAgyBusyForFailedTurn(ctx, ports.TurnID(*failed)); err != nil {
			slog.Warn("could not clear the agy busy evidence of a turn cut short", "bot", botID, "turn", *failed, "error", err)
		}
	}
	slog.Warn("turn cut short by an API error", "bot", botID, "run", run.ID, "error", line)
	for _, m := range messages {
		h.EmitMessageAdded(ctx, ports.BotID(botID), m)
	}
	if failed != nil {
		if err := h.TurnChanged(ctx, ports.TurnID(*failed)); err != nil {
			return false, err
		}
	}
	h.EmitBotStatus(ctx, ports.BotID(botID))
	if marked != nil {
		return false, marked
	}
	return true, nil
}

func EnsureConversation(ctx context.Context, store *db.CoreStore, bot string) (string, error) {
	var conv string
	err := store.Write(ctx, func(q db.CoreConn) error {
		if _, err := q.ExecContext(ctx, "INSERT INTO conversations (id, bot_id, created_at) VALUES (?,?,?) ON CONFLICT(bot_id) DO NOTHING", db.NewULID(), bot, db.Now()); err != nil {
			return err
		}
		_, err := one(ctx, q, sqlConversationOf, []any{bot}, &conv)
		return err
	})
	return conv, err
}

func insertMessage(ctx context.Context, q db.CoreConn, conv string, turn *string, role, content, source, screen string) (*db.Message, error) {
	id := db.NewULID()
	if _, err := q.ExecContext(ctx, sqlInsertMessage, id, conv, turn, role, content, source, 1, screen, db.Now()); err != nil {
		return nil, err
	}
	return db.Fetch[db.Message](ctx, q, id)
}

func one(ctx context.Context, q db.CoreConn, query string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
		return false, err
	}
	return true, rows.Err()
}
