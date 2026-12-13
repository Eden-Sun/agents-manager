package drafts

import (
	"context"
	"log/slog"

	"github.com/Eden-Sun/agents-manager/godaemon/internal/db"
)

type Emitter interface {
	Emit(ctx context.Context, kind string, payload any) error
}

func ShellKey(host, paneID string) string {
	return "shell:" + host + "/" + paneID
}

func ClearShell(ctx context.Context, store *db.CoreStore, events Emitter, host, paneID string) {
	ClearKeys(ctx, store, events, []string{ShellKey(host, paneID)})
}

func ClearKeys(ctx context.Context, store *db.CoreStore, events Emitter, keys []string) {
	for _, key := range keys {
		d, err := clearKey(ctx, store, key)
		if err != nil {
			slog.Warn("could not clear the draft of a deleted bot or project", "key", key, "error", err)
			continue
		}
		if d != nil {
			if err := events.Emit(ctx, "draft_updated", updated{d.Key, d.Text, d.Rev, "", d.UpdatedAt}); err != nil {
				slog.Warn("draft_updated emit failed; the clear stands", "key", key, "error", err)
			}
		}
	}
}

func clearKey(ctx context.Context, store *db.CoreStore, key string) (*draft, error) {
	var out *draft
	err := store.Write(ctx, func(q db.CoreConn) error {
		rows, err := q.QueryContext(ctx, clearDraftSQL, db.Now(), key)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			var d draft
			if err := rows.Scan(db.StrictDests(&d.Key, &d.Text, &d.Rev, &d.UpdatedAt)...); err != nil {
				return err
			}
			out = &d
		}
		return rows.Err()
	})
	return out, err
}
