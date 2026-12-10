package turnerror

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const sqlClear = "UPDATE runs SET turn_error = NULL WHERE id = ? AND turn_error IS NOT NULL"

func Clear(ctx context.Context, store *db.CoreStore, emitBotStatus func(ctx context.Context, bot ports.BotID), run ports.RunID, bot ports.BotID) error {
	var n int64
	err := store.Write(ctx, func(q db.CoreConn) error {
		res, err := q.ExecContext(ctx, sqlClear, run)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	if err != nil {
		slog.Warn("the previous turn's error could not be cleared; retrying while this turn runs", "run", run, "error", err)
		return err
	}
	if n > 0 {
		emitBotStatus(ctx, bot)
	}
	return nil
}
