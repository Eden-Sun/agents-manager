package queue

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/stop"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

type Revoked = stop.Revoked

const stopWhy = "bot 已被停止：這一則是 bot 沒在跑時送的，還在等它起來，沒有送出，一併撤銷，不會再送。"

var _ stop.Queue = (*Service)(nil)

func (s *Service) WithdrawWaitingTx(ctx context.Context, q db.CoreConn, bot ports.BotID) ([]stop.Withdrawn, error) {
	rows, err := queryStrings(ctx, q, 1, "SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n"+
		"          WHERE c.bot_id = ? AND t.status = 'queued' AND t.awaits_start = 1 ORDER BY t.created_at, t.id", bot)
	if err != nil {
		return nil, err
	}
	var withdrawn []stop.Withdrawn
	for _, row := range rows {
		revoked, err := RevokeQueuedTurnTx(ctx, q, row[0].String, stopWhy)
		if err != nil {
			return nil, err
		}
		if revoked != nil {
			withdrawn = append(withdrawn, stop.Withdrawn{TurnID: row[0].String, Revoked: *revoked})
		}
	}
	return withdrawn, nil
}

func queryStrings(ctx context.Context, q db.CoreConn, columns int, query string, args ...any) ([][]sql.NullString, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][]sql.NullString
	for rows.Next() {
		row := make([]sql.NullString, columns)
		dest := make([]any, columns)
		for i := range row {
			dest[i] = &row[i]
		}
		if err := rows.Scan(db.StrictDests(dest...)...); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func queryBool(ctx context.Context, q db.CoreConn, query string, args ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var v bool
	if rows.Next() {
		if err := rows.Scan(db.StrictDests(&v)...); err != nil {
			return false, err
		}
	}
	return v, rows.Err()
}

func (s *Service) AssignmentWithdrawal(ctx context.Context, turn ports.TurnID) (*string, error) {
	var rows [][]sql.NullString
	if err := s.read(func(q db.CoreConn) (err error) {
		rows, err = queryStrings(ctx, q, 4, "SELECT id, status, review_reason, error FROM supervisor_assignments WHERE turn_id=? LIMIT 1", turn)
		return err
	}); err != nil || len(rows) == 0 {
		return nil, err
	}
	id, status, review, failure := rows[0][0].String, rows[0][1].String, rows[0][2], rows[0][3]
	var what string
	var detail sql.NullString
	switch status {
	case "cancelled":
		what, detail = "已取消", review
	case "superseded":
		what, detail = "已被後續交辦取代", review
	case "failed":
		what, detail = "已判定失敗", review
	case "blocked":
		what, detail = "已停在 blocked", failure
	case "quota_blocked":
		what = "在等額度回來，屆時會用新的一則重送"
	default:
		return nil, nil
	}
	why := strings.TrimSpace(detail.String)
	if why != "" {
		why = "（" + why + "）"
	}
	text := fmt.Sprintf("排隊中的這則沒有送出：交辦 %s %s%s，一併撤銷，不會再送。", id, what, why)
	return &text, nil
}

func RevokeQueuedTurnTx(ctx context.Context, q db.CoreConn, turn ports.TurnID, why string) (*Revoked, error) {
	out, err := turnctl.RetractQueued(ctx, q, turn)
	if err != nil || out.Kind != turnctl.Applied {
		return nil, err
	}
	found, bot, err := db.TurnWithOwner(ctx, q, turn)
	if err != nil {
		return nil, err
	}
	if found == nil {
		return nil, fmt.Errorf("turn %s has no owner", turn)
	}
	m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: found.ConversationID, TurnID: &turn, Role: "system", Content: why, Source: "system"})
	if err != nil {
		return nil, err
	}
	return &Revoked{BotID: bot, Message: m}, nil
}

func (s *Service) AnnounceRevoked(ctx context.Context, turn ports.TurnID, revoked Revoked) {
	slog.Info("revoked a queued prompt that will not be sent", "turn", turn, "bot", revoked.BotID)
	s.d.Messages.EmitMessageAdded(ctx, revoked.BotID, revoked.Message)
	s.d.Messages.EmitTurn(ctx, turn)
}

func (s *Service) RevokeQueuedTurn(ctx context.Context, turn ports.TurnID, why string) (bool, error) {
	var revoked *Revoked
	if err := s.d.Store.Write(ctx, func(q db.CoreConn) (err error) {
		revoked, err = RevokeQueuedTurnTx(ctx, q, turn, why)
		return err
	}); err != nil || revoked == nil {
		return false, err
	}
	s.AnnounceRevoked(ctx, turn, *revoked)
	return true, nil
}

func (s *Service) withdrawInvalidSchedule(ctx context.Context, turn ports.TurnID) (bool, error) {
	const why = "排程已停用、刪除或修改，尚未送出的任務已撤回"
	allowed := false
	var revoked *Revoked
	err := s.d.Store.Write(ctx, func(q db.CoreConn) error {
		var err error
		if allowed, err = queryBool(ctx, q, "SELECT "+turnctl.ScheduledTurnAllowedSQL("?"), turn); err != nil || allowed {
			return err
		}
		if revoked, err = RevokeQueuedTurnTx(ctx, q, turn, why); err != nil || revoked == nil {
			return err
		}
		_, err = q.ExecContext(ctx, "UPDATE schedule_occurrences SET status='cancelled', error=?, updated_at=? WHERE turn_id=? AND status IN ('pending','queued')", why, db.Now(), turn)
		return err
	})
	if err != nil || allowed {
		return false, err
	}
	if revoked != nil {
		s.AnnounceRevoked(ctx, turn, *revoked)
	}
	return true, nil
}

func (s *Service) RevokeOrphanedQueuedTurns(ctx context.Context, bot ports.BotID, why string) []ports.TurnID {
	if run, err := s.activeRun(ctx, bot); err != nil || run != nil {
		return nil
	}
	if s.d.OnPhone != nil && s.d.OnPhone(bot) {
		slog.Info("電話模式：排著的 prompt 等 bot 回到正常再送，不當孤兒撤掉", "bot", bot, "why", why)
		return nil
	}
	if s.d.Runs.RestartInProgress(bot) {
		slog.Info("重啟中：排著的 prompt 留給新的 run，不當孤兒撤掉", "bot", bot, "why", why)
		return nil
	}
	if s.metaDueKeepQueued(ctx, bot) {
		slog.Info("Meta API 到期已停：排著的 prompt 保留不撤，等使用者調整後再送", "bot", bot, "why", why)
		return nil
	}
	s.d.Runs.NoteRunGone(ctx, bot, why)
	var revoked []ports.TurnID
	for _, id := range s.firstColumn(ctx, "SELECT t.id FROM turns t JOIN conversations c ON c.id = t.conversation_id WHERE c.bot_id = ? AND t.status = 'queued' AND t.awaits_start = 0 ORDER BY t.created_at, t.id", bot) {
		text := "排隊中的這則沒有送出：" + why + "，這顆 bot 已經沒有在跑，一併撤銷，不會再送。"
		ok, err := s.RevokeQueuedTurn(ctx, id, text)
		if err != nil {
			slog.Error("could not revoke an orphaned queued prompt", "bot", bot, "turn", id, "error", err)
		}
		if ok {
			revoked = append(revoked, id)
		}
	}
	return revoked
}

func (s *Service) RevokeAllOrphanedQueuedTurns(ctx context.Context) []ports.TurnID {
	var revoked []ports.TurnID
	for _, bot := range s.firstColumn(ctx, "SELECT DISTINCT c.bot_id FROM turns t JOIN conversations c ON c.id = t.conversation_id\n"+
		"          WHERE t.status = 'queued'\n"+
		"            AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = c.bot_id AND r.state IN ('starting','running','stopping'))") {
		revoked = append(revoked, s.RevokeOrphanedQueuedTurns(ctx, bot, "它的 run 已經結束")...)
	}
	return revoked
}

func (s *Service) firstColumn(ctx context.Context, query string, args ...any) []string {
	var rows [][]sql.NullString
	if err := s.read(func(q db.CoreConn) (err error) {
		rows, err = queryStrings(ctx, q, 1, query, args...)
		return err
	}); err != nil {
		return nil
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r[0].String
	}
	return out
}
