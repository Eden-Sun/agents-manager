package schemaguard

import (
	"context"
	"database/sql"
)

func migrate133CodexSteersAttachments(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{
		"ALTER TABLE codex_steers ADD COLUMN attachments_bound INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE codex_steers ADD COLUMN pending_attachments_json TEXT",
	} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
