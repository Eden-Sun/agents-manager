package schemaguard

import (
	"context"
	"database/sql"
)

func migrate132ProjectsWorkModeSince(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, "ALTER TABLE projects ADD COLUMN work_mode_since TEXT"); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE projects SET work_mode_since = strftime('%Y-%m-%dT%H:%M:%fZ','now') WHERE work_mode = 1")
	return err
}
