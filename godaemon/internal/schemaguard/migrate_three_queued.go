package schemaguard

import (
	"context"
	"database/sql"
)

const threeQueuedVersion = 129

func migrateThreeQueuedUserTurns(ctx context.Context, tx *sql.Tx) error {
	for _, stmt := range []string{"DROP INDEX turns_one_queued_user", "ALTER TABLE runs ADD COLUMN up_at TEXT"} {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
