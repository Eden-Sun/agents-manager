package historyretention

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	LoopName = "history-retention"

	DeletedChildKeepDays = 30
	JudgeShadowKeepDays  = 30

	FirstAfter = 10 * time.Minute
	Every      = time.Hour
	BatchRows  = 50
	BatchPause = 250 * time.Millisecond

	isoLayout = "2006-01-02T15:04:05.000Z"
)

const expiredChild = `b.managed_by = 'child' AND b.parent_bot_id IS NOT NULL AND b.deleted_at IS NOT NULL
   AND julianday(b.deleted_at) <= julianday(?)
   AND NOT EXISTS (SELECT 1 FROM runs live WHERE live.bot_id = b.id AND live.state IN ('starting','running','stopping'))`

const (
	sqlExpiredChildren = `SELECT b.id FROM bots b WHERE ` + expiredChild + `
   AND (EXISTS (SELECT 1 FROM conversations c WHERE c.bot_id = b.id) OR EXISTS (SELECT 1 FROM runs r WHERE r.bot_id = b.id))
 ORDER BY b.deleted_at, b.id`
	sqlMessageBatch = `SELECT m.id FROM bots b JOIN conversations c ON c.bot_id = b.id JOIN messages m ON m.conversation_id = c.id
 WHERE b.id = ? AND ` + expiredChild + ` LIMIT ?`
	sqlDetachAttachments = "UPDATE attachments SET message_id = NULL WHERE message_id IN (%s)"
	sqlDeleteMessages    = "DELETE FROM messages WHERE id IN (%s)"
	sqlDeleteTurns       = `DELETE FROM turns WHERE id IN (
   SELECT t.id FROM bots b JOIN conversations c ON c.bot_id = b.id JOIN turns t ON t.conversation_id = c.id
    WHERE b.id = ? AND ` + expiredChild + `
      AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.turn_id = t.id) LIMIT ?)`
	sqlDeleteRuns = `DELETE FROM runs WHERE id IN (
   SELECT r.id FROM bots b JOIN runs r ON r.bot_id = b.id
    WHERE b.id = ? AND ` + expiredChild + ` AND r.state IN ('stopped','exited')
      AND NOT EXISTS (SELECT 1 FROM turns t WHERE t.run_id = r.id) LIMIT ?)`
	sqlDeleteConversations = `DELETE FROM conversations WHERE bot_id IN (SELECT b.id FROM bots b WHERE b.id = ? AND ` + expiredChild + ` LIMIT ?)
   AND NOT EXISTS (SELECT 1 FROM turns t WHERE t.conversation_id = conversations.id)
   AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = conversations.id)`
	sqlPruneJudgeShadow = `DELETE FROM judge_shadow WHERE rowid IN (
   SELECT rowid FROM judge_shadow WHERE julianday(at) <= julianday(?) AND COALESCE(error, '') <> 'pending' LIMIT ?)`
)

type Result struct {
	Bots, Messages, Turns, Runs, Conversations, JudgeRows int64
}

func (r Result) Empty() bool { return r == Result{} }

type Sweeper struct {
	Clock ports.Clock
	Store *db.CoreStore
}

func NewSweeper(clock ports.Clock, store *db.CoreStore) Sweeper {
	return Sweeper{Clock: clock, Store: store}
}

func (s Sweeper) Run(ctx context.Context) {
	if s.Clock.Sleep(ctx, FirstAfter) != nil {
		return
	}
	for {
		res, err := s.Sweep(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("history retention sweep failed; the next round retries", "error", err)
		}
		if !res.Empty() {
			slog.Info("history retention removed expired rows", "deleted_child_bots", res.Bots, "messages", res.Messages,
				"turns", res.Turns, "runs", res.Runs, "conversations", res.Conversations, "judge_shadow", res.JudgeRows)
		}
		if s.Clock.Sleep(ctx, Every) != nil {
			return
		}
	}
}

func (s Sweeper) cutoff(days int) string {
	return s.Clock.Now().UTC().AddDate(0, 0, -days).Format(isoLayout)
}

func (s Sweeper) Sweep(ctx context.Context) (Result, error) {
	var res Result
	var errs []error
	n, err := s.drain(ctx, sqlPruneJudgeShadow, s.cutoff(JudgeShadowKeepDays))
	res.JudgeRows = n
	if err != nil {
		errs = append(errs, fmt.Errorf("judge_shadow: %w", err))
	}
	cutoff := s.cutoff(DeletedChildKeepDays)
	bots, err := s.expiredChildren(ctx, cutoff)
	if err != nil {
		return res, errors.Join(append(errs, err)...)
	}
	for _, bot := range bots {
		if ctx.Err() != nil {
			return res, errors.Join(append(errs, ctx.Err())...)
		}
		if err := s.purge(ctx, bot, cutoff, &res); err != nil {
			errs = append(errs, fmt.Errorf("bot %s: %w", bot, err))
		}
	}
	return res, errors.Join(errs...)
}

func (s Sweeper) expiredChildren(ctx context.Context, cutoff string) ([]string, error) {
	var bots []string
	err := s.Store.Read(func(q db.CoreConn) error {
		var err error
		bots, err = ids(ctx, q, sqlExpiredChildren, cutoff)
		return err
	})
	return bots, err
}

func (s Sweeper) purge(ctx context.Context, bot, cutoff string, res *Result) error {
	before := *res
	n, err := s.drainMessages(ctx, bot, cutoff)
	res.Messages += n
	if err != nil {
		return err
	}
	for _, stage := range []struct {
		query string
		count *int64
	}{{sqlDeleteTurns, &res.Turns}, {sqlDeleteRuns, &res.Runs}, {sqlDeleteConversations, &res.Conversations}} {
		n, err := s.drain(ctx, stage.query, bot, cutoff)
		*stage.count += n
		if err != nil {
			return err
		}
	}
	if *res != before {
		res.Bots++
	}
	return nil
}

func (s Sweeper) drain(ctx context.Context, query string, args ...any) (int64, error) {
	return s.batches(ctx, func(q db.CoreConn, limit int) (int64, error) {
		r, err := q.ExecContext(ctx, query, append(args[:len(args):len(args)], limit)...)
		if err != nil {
			return 0, err
		}
		return r.RowsAffected()
	})
}

func (s Sweeper) drainMessages(ctx context.Context, bot, cutoff string) (int64, error) {
	return s.batches(ctx, func(q db.CoreConn, limit int) (int64, error) {
		batch, err := ids(ctx, q, sqlMessageBatch, bot, cutoff, limit)
		if err != nil || len(batch) == 0 {
			return 0, err
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		if _, err := q.ExecContext(ctx, fmt.Sprintf(sqlDetachAttachments, marks), args...); err != nil {
			return 0, err
		}
		r, err := q.ExecContext(ctx, fmt.Sprintf(sqlDeleteMessages, marks), args...)
		if err != nil {
			return 0, err
		}
		return r.RowsAffected()
	})
}

func (s Sweeper) batches(ctx context.Context, batch func(q db.CoreConn, limit int) (int64, error)) (int64, error) {
	var total int64
	limit := BatchRows
	for {
		var n int64
		err := s.Store.Write(ctx, func(q db.CoreConn) error {
			var err error
			n, err = batch(q, limit)
			return err
		})
		switch {
		case errors.Is(err, db.ErrWriteTxBudget) && limit > 1 && ctx.Err() == nil:
			limit /= 2
			continue
		case err != nil:
			return total, err
		}
		total += n
		if n < int64(limit) {
			return total, nil
		}
		if err := s.Clock.Sleep(ctx, BatchPause); err != nil {
			return total, err
		}
	}
}

func ids(ctx context.Context, q db.CoreConn, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id.Valid {
			out = append(out, id.String)
		}
	}
	return out, rows.Err()
}
