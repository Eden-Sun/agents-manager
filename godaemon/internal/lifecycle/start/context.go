package start

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/eventbus"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const ContextLostPrefix = "⚠️ 接不回原本的對話"

func contextLostReason(why string) string {
	switch why {
	case "no_session_id":
		return "沒有記到上一段對話的 session id"
	case "transcript_missing":
		return "上一段對話的紀錄檔不見了（換身份時可能沒搬過去，或檔案被清掉）"
	case "resume_mismatch":
		return "接回去之後，實際回報的對話跟原本要接的不是同一個"
	case "unsupported_kind":
		return "這個 CLI 種類不支援接續原生對話"
	case "conversation_archived":
		return "上一段 agy 對話已經封存，agy 不再接回封存的對話"
	}
	return why
}

func (s *Service) ContextLost(ctx context.Context, bot db.Bot, why string, failedSession *string) error {
	slog.Warn("native session continuation unavailable; starting a new conversation", "bot", bot.Name, "why", why, "failed_session", failedSession)
	conv, err := s.conversationID(ctx, bot.ID)
	if err != nil {
		return up(err)
	}
	var failed any
	if failedSession != nil {
		if f := strings.TrimSpace(*failedSession); f != "" {
			failed = f
		}
	}
	var msg db.Message
	if err := s.write(ctx, func(q db.CoreConn) error {
		var err error
		msg, err = messages.InsertTx(ctx, q, messages.NewMessage{
			ConversationID: conv, Role: "system", Source: "system",
			Content: ContextLostPrefix + "（" + contextLostReason(why) + "），已經開了新的對話——前面的脈絡沒有帶過來。",
		})
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, sqlInsertContextLost, db.NewULID(), bot.ID, failed, msg.ID, db.Now())
		return err
	}); err != nil {
		return up(err)
	}
	s.d.Events.EmitMessageAdded(ctx, bot.ID, msg)
	return nil
}

func (s *Service) RetireContextLost(ctx context.Context, botID ports.BotID, sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	var notes, deleted int64
	err := s.write(ctx, func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, sqlContextLostNotes, botID, sessionID)
		if err != nil {
			slog.Warn("could not query context-lost notices", "bot", botID, "error", err)
			return err
		}
		var pairs [][2]string
		for rows.Next() {
			var id, msg sql.NullString
			if err := rows.Scan(db.StrictDests(&id, &msg)...); err != nil {
				rows.Close()
				return err
			}
			pairs = append(pairs, [2]string{id.String, msg.String})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		notes = int64(len(pairs))
		now := db.Now()
		for _, p := range pairs {
			if _, err := q.ExecContext(ctx, sqlRetireNotice, now, p[0]); err != nil {
				slog.Warn("could not mark context-lost notice as retired", "bot", botID, "error", err)
				return err
			}
			res, err := q.ExecContext(ctx, sqlDeleteMessage, p[1])
			if err != nil {
				slog.Warn("could not remove context-lost message", "bot", botID, "error", err)
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			deleted += n
		}
		return nil
	})
	if err != nil {
		slog.Warn("could not retire context-lost notes", "bot", botID, "error", err)
		return
	}
	if notes == 0 {
		return
	}
	slog.Info("resumed the lost conversation; retired its context-lost notes", "bot", botID, "session", sessionID, "n", notes, "deleted", deleted)
	if deleted > 0 {
		s.d.Events.Emit(ctx, eventbus.KindResync, nil, map[string]any{"reason": "context_lost_retired", "bot_id": botID})
	}
}
