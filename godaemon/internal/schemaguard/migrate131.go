package schemaguard

import (
	"context"
	"database/sql"
)

func migrate131ProjectsWorkMode(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "ALTER TABLE projects ADD COLUMN work_mode INTEGER NOT NULL DEFAULT 0")
	return err
}
