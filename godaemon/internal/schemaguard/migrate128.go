package schemaguard

import (
	"context"
	"database/sql"
)

func migrate128ThreeQueuedUserTurns(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "DROP INDEX turns_one_queued_user")
	return err
}
