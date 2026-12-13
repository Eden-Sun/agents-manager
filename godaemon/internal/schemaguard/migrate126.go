package schemaguard

import (
	"context"
	"database/sql"
)

func migrate126RunsLaunchModel(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "ALTER TABLE runs ADD COLUMN launch_model TEXT")
	return err
}
