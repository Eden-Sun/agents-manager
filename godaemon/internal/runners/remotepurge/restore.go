package remotepurge

import (
	"context"
	"log/slog"
	"time"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
	"github.com/Eden-Sun/agents-manager/godaemon/internal/ports"
)

const (
	RestoreBackoffCap  = 6 * time.Hour
	RestoreGiveUpAfter = 12

	sqlForget = "DELETE FROM remote_bot_dir_purges WHERE bot_id = ? AND host = ?"

	sqlRestoreBackoff = "SELECT attempts, (next_attempt_at IS NULL OR next_attempt_at <= ?) FROM remote_restore_backoff WHERE host = ? AND bot_id = ?"

	sqlRestoreAttempts = "SELECT attempts FROM remote_restore_backoff WHERE host = ? AND bot_id = ?"

	sqlRecordRestoreFailure = `INSERT INTO remote_restore_backoff (host, bot_id, attempts, last_error, next_attempt_at, updated_at)
         VALUES (?, ?, ?, ?, ?, ?)
         ON CONFLICT(host, bot_id) DO UPDATE SET attempts = excluded.attempts, last_error = excluded.last_error,
           next_attempt_at = excluded.next_attempt_at, updated_at = excluded.updated_at`

	sqlClearRestoreFailure = "DELETE FROM remote_restore_backoff WHERE host = ? AND bot_id = ?"
)

func restoreBackoffFor(attempts int64) time.Duration {
	shift := min(max(attempts-1, 0), 16)
	return min(PollEvery*time.Duration(int64(1)<<shift), RestoreBackoffCap)
}

func Forget(ctx context.Context, store *db.CoreStore, bot ports.BotID, host ports.HostID) {
	err := store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlForget, bot, host)
		return err
	})
	if err != nil {
		slog.Warn("could not clear the remote bot dir purge mark of a restored bot", "bot", bot, "error", err)
	}
}

type RestoreBackoffState struct {
	Attempts int64
	Due      bool
}

func RestoreBackoff(ctx context.Context, q db.CoreConn, host ports.HostID, bot ports.BotID) (*RestoreBackoffState, error) {
	var (
		attempts int64
		due      int64
	)
	found, err := scanOne(ctx, q, sqlRestoreBackoff, []any{db.Now(), host, bot}, &attempts, &due)
	if err != nil || !found {
		return nil, err
	}
	return &RestoreBackoffState{Attempts: attempts, Due: due != 0}, nil
}

func scanOne(ctx context.Context, q db.CoreConn, stmt string, args []any, dest ...any) (bool, error) {
	rows, err := q.QueryContext(ctx, stmt, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return false, rows.Err()
	}
	return true, rows.Scan(db.StrictDests(dest...)...)
}

func RecordRestoreFailure(ctx context.Context, store *db.CoreStore, host ports.HostID, bot ports.BotID, reason string) (int64, error) {
	var attempts int64
	err := store.Write(ctx, func(q db.CoreConn) error {
		var prior int64
		if _, err := scanOne(ctx, q, sqlRestoreAttempts, []any{host, bot}, &prior); err != nil {
			return err
		}
		attempts = prior + 1
		next := db.IsoIn(int64(restoreBackoffFor(attempts) / time.Second))
		_, err := q.ExecContext(ctx, sqlRecordRestoreFailure, host, bot, attempts, reason, next, db.Now())
		return err
	})
	if err != nil {
		return 0, err
	}
	return attempts, nil
}

func ClearRestoreFailure(ctx context.Context, store *db.CoreStore, host ports.HostID, bot ports.BotID) error {
	return store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, sqlClearRestoreFailure, host, bot)
		return err
	})
}
