package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/messages"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/lifecycle/turnctl"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	queueRetryBase         = 15 * time.Second
	queueRetryMax          = 300 * time.Second
	RetryLimit       int64 = 12
	NoticeRetryLimit int64 = 3
)

func RetryDelay(retries int64) time.Duration {
	shift := min(max(retries, 0), 16)
	return min(queueRetryBase*(1<<shift), queueRetryMax)
}

func noticeGaveUpHint(reason string) string {
	return fmt.Sprintf("daemon 自動通知沒有送出：試了 %d 次都沒辦法打字（最後一次是 %s），已放棄，讓後面排著的訊息先送。通知的內容仍在上面，需要的話自己轉告 agent。", NoticeRetryLimit, reason)
}

type deferred struct {
	requeued time.Duration
	gaveUp   *db.Message
	settled  *turnctl.Outcome
}

var errRollback = errors.New("queue: rollback")

func (s *Service) writeUnlessRolledBack(ctx context.Context, fn func(q db.CoreConn) error) error {
	err := s.d.Store.Write(ctx, fn)
	if errors.Is(err, errRollback) {
		return nil
	}
	return err
}

func (s *Service) PutBack(ctx context.Context, bot ports.BotID, conv string, turn ports.TurnID, reason, waitKey string) error {
	d, err := s.deferQueuedTurn(ctx, conv, turn, reason, waitKey)
	if err != nil {
		return err
	}
	switch {
	case d.settled != nil:
		slog.Info("要放回佇列時已經被別的路徑收掉：不重試", "bot", bot, "turn", turn, "reason", reason, "now", *d.settled)
	case d.gaveUp != nil:
		slog.Warn("queued prompt gave up after its retry limit", "bot", bot, "turn", turn, "reason", reason)
		s.d.Messages.EmitMessageAdded(ctx, bot, *d.gaveUp)
		if reason == "composer_unreadable" || reason == "pane not ready for a prompt: composer_unreadable" {
			s.warnUnreadableComposer(ctx, bot, turn)
		}
	default:
		slog.Warn("queued prompt put back on the queue", "bot", bot, "turn", turn, "reason", reason, "retry_in", d.requeued)
		s.ScheduleFlushRetry(bot, d.requeued)
	}
	return nil
}

func (s *Service) warnUnreadableComposer(ctx context.Context, bot ports.BotID, turn ports.TurnID) {
	var found *db.Turn
	err := s.read(func(q db.CoreConn) (err error) {
		found, err = db.Fetch[db.Turn](ctx, q, turn)
		return err
	})
	if err != nil || found == nil || found.RunID == nil || !s.d.After.MarkComposerWarning(*found.RunID) {
		return
	}
	s.botStatusChanged(ctx, bot)
}

func (s *Service) botStatusChanged(ctx context.Context, bot ports.BotID) {
	if err := s.d.Status.BotStatusChanged(ctx, bot); err != nil {
		slog.Warn("bot_status not emitted", "bot", bot, "error", err)
	}
}

func (s *Service) deferQueuedTurn(ctx context.Context, conv string, turnID ports.TurnID, reason, waitKey string) (d deferred, err error) {
	if s.beforeDefer != nil {
		s.beforeDefer(turnID)
	}
	err = s.writeUnlessRolledBack(ctx, func(q db.CoreConn) error {
		turn, err := db.Fetch[db.Turn](ctx, q, turnID)
		if err != nil {
			return err
		}
		if turn == nil {
			return fmt.Errorf("turn %s not found", turnID)
		}
		notice := turn.QueueClass == ports.QueueClassDaemonNotice.String()
		limit := RetryLimit
		if notice {
			limit = NoticeRetryLimit
		}
		if turn.FlushRetries >= limit {
			out, err := turnctl.FailOn(ctx, q, turnID, turnctl.DeliveryFailed, "退避次數用完")
			if err != nil {
				return err
			}
			if out.Kind != turnctl.Applied {
				d.settled = &out
				return errRollback
			}
			hint := fmt.Sprintf("沒有送出：試了 %d 次都沒辦法打字（最後一次是 %s），已停止自動重試。請清空輸入框後重送。", RetryLimit, reason)
			if notice {
				hint = noticeGaveUpHint(reason)
			}
			m, err := messages.InsertTx(ctx, q, messages.NewMessage{ConversationID: conv, TurnID: &turnID, Role: "system", Content: hint, Source: "system"})
			if err != nil {
				return err
			}
			d.gaveUp = &m
			return nil
		}
		d.requeued = RetryDelay(turn.FlushRetries)
		out, err := turnctl.ReturnToQueue(ctx, q, turnID, isoAt(s.d.Clock.Now().Add(d.requeued)))
		if err != nil {
			return err
		}
		if out.Kind != turnctl.Applied {
			d.settled = &out
			return errRollback
		}
		if reason == "codex_log_not_ready" {
			if _, err := q.ExecContext(ctx, "UPDATE turns SET rollout_waits = CASE WHEN rollout_wait_key = ? THEN rollout_waits + 1 ELSE 1 END,\n"+
				"                              rollout_wait_key = ?\n              WHERE id = ?", waitKey, waitKey, turnID); err != nil {
				return err
			}
		}
		return nil
	})
	return d, err
}

func (s *Service) ReleaseClaim(ctx context.Context, bot ports.BotID, turn ports.TurnID, at string) error {
	applied := false
	err := s.writeUnlessRolledBack(ctx, func(q db.CoreConn) error {
		out, err := turnctl.ReturnToQueueUnspent(ctx, q, turn, at)
		if err != nil {
			return err
		}
		if out.Kind != turnctl.Applied {
			return errRollback
		}
		applied = true
		return nil
	})
	if err != nil {
		return err
	}
	if !applied {
		slog.Info("要放回佇列時已經被別的路徑收掉：不掛 timer", "turn", turn)
		return nil
	}
	delay, _ := until(at, s.d.Clock.Now())
	delay = max(delay, 0)
	slog.Info("維護窗口握著：排隊的 prompt 放回佇列，不花送達重試", "bot", bot, "turn", turn, "retry_in", delay)
	s.ScheduleFlushRetry(bot, delay)
	return nil
}
