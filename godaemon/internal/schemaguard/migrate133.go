package schemaguard

import (
	"context"
	"database/sql"
)

func migrate133CodexSteersAttachmentsBound(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "ALTER TABLE codex_steers ADD COLUMN attachments_bound INTEGER NOT NULL DEFAULT 1")
	return err
}
