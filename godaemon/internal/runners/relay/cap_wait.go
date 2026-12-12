package relay

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type capWaitContextKey struct{}

func CapWaitContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, capWaitContextKey{}, true)
}

func IsCapWaitContext(ctx context.Context) bool {
	return ctx.Value(capWaitContextKey{}) == true
}

const capUnreadablePrefix = "api_cap_settings_unreadable\n"

func CapUnreadable(ctx context.Context, store *db.CoreStore, id string) error {
	var changed int64
	err := store.Write(ctx, func(q db.CoreConn) error {
		result, err := q.ExecContext(ctx, "UPDATE relay_requests SET error=?||COALESCE(error,'') WHERE id=? AND state='pending' AND to_turn_id IS NULL AND substr(COALESCE(error,''),1,?)<>?", capUnreadablePrefix, id, len(capUnreadablePrefix), capUnreadablePrefix)
		if err != nil {
			return err
		}
		changed, err = result.RowsAffected()
		return err
	})
	if err == nil && changed == 1 {
		slog.Warn("API bot request is waiting because the spending cap configuration is unreadable", "request", id, "reason", "cap_settings_unreadable")
	}
	return err
}

func CapReadable(ctx context.Context, store *db.CoreStore, id string) error {
	return store.Write(ctx, func(q db.CoreConn) error {
		_, err := q.ExecContext(ctx, "UPDATE relay_requests SET error=NULLIF(substr(error, ?),'') WHERE id=? AND state='pending' AND substr(COALESCE(error,''),1,?)=?", len(capUnreadablePrefix)+1, id, len(capUnreadablePrefix), capUnreadablePrefix)
		return err
	})
}
