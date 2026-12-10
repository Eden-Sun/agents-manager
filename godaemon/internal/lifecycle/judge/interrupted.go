package judge

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

const sqlSettleInterrupted = "UPDATE judge_shadow SET error='interrupted' WHERE error='pending'"

func (s *Service) SettleInterrupted(ctx context.Context) (int64, error) {
	var n int64
	err := s.store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlSettleInterrupted)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if err != nil {
		return 0, err
	}
	if n > 0 {
		slog.Info("judge shadow：上一輪留下的占位列收成 interrupted", "rows", n)
	}
	return n, nil
}
